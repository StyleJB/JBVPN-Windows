// Package core: разбор VLESS-ссылки и сборка конфига Xray-core.
// Клиент использует то же ядро (Xray), что и Android-приложение, поэтому
// Reality/Vision-параметры узлов ведут себя идентично.
package core

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// VLESS — параметры из ссылки vless:// (vpncore/config.py::vless_url).
type VLESS struct {
	UUID     string
	Host     string
	Port     int
	Network  string
	Security string
	PBK      string
	FP       string
	SNI      string
	SID      string
	Flow     string
	SPX      string
	WSHost   string
	WSPath   string
	Label    string
}

func ParseVLESS(link string) (*VLESS, error) {
	u, err := url.Parse(strings.TrimSpace(link))
	if err != nil {
		return nil, fmt.Errorf("не разобрана ссылка: %w", err)
	}
	if !strings.EqualFold(u.Scheme, "vless") {
		return nil, fmt.Errorf("ожидалась ссылка vless://, получено %q", u.Scheme)
	}
	if u.User == nil || u.User.Username() == "" {
		return nil, fmt.Errorf("в ссылке нет UUID")
	}
	host := u.Hostname()
	if host == "" {
		return nil, fmt.Errorf("в ссылке нет адреса сервера")
	}
	port := 443
	if p := u.Port(); p != "" {
		port, err = strconv.Atoi(p)
		if err != nil || port <= 0 {
			return nil, fmt.Errorf("некорректный порт %q", p)
		}
	}
	q := u.Query()
	get := func(k, def string) string {
		if v := q.Get(k); v != "" {
			return v
		}
		return def
	}
	v := &VLESS{
		UUID:     u.User.Username(),
		Host:     host,
		Port:     port,
		Network:  get("type", "tcp"),
		Security: get("security", "reality"),
		PBK:      get("pbk", ""),
		FP:       get("fp", "chrome"),
		SNI:      get("sni", host),
		SID:      get("sid", ""),
		Flow:     get("flow", ""),
		SPX:      get("spx", "/"),
		Label:    u.Fragment,
	}
	if v.Network == "ws" || v.Network == "httpupgrade" {
		v.WSHost = get("host", v.SNI)
		v.WSPath = get("path", "/")
		if v.WSPath == "" {
			v.WSPath = "/"
		}
	}
	if v.Security == "reality" && v.PBK == "" {
		return nil, fmt.Errorf("в ссылке нет Reality public key (pbk)")
	}
	return v, nil
}

const (
	ModeTun   = "tun"
	ModeProxy = "proxy"

	// HTTP-прокси для системных настроек Windows.
	ProxyPort = 10808
	// SOCKS5 — для приложений, которые умеют socks.
	SocksPort = 10809
	// StatsPort — служебный Statistics API ядра (только localhost).
	// Через него клиент считает входящий и исходящий трафик сессии.
	StatsPort = 10085
)

// geoDirectDomains — списки из geosite.dat (файл лежит рядом с ядром), которые
// должны идти мимо туннеля. Узлы у нас зарубежные (NL/CZ/US), поэтому
// российские сайты при выходе через узел видят иностранный IP и отказывают:
// госуслуги, банки, маркетплейсы, онлайн-кинотеатры. TLD-RU закрывает все
// .ru/.su/.рф — это основной массив, остальные категории добавлены для
// сервисов на других доменах.
var geoDirectDomains = []string{
	"ext:geosite.dat:PRIVATE",
	"ext:geosite.dat:CATEGORY-GOV-RU",
	"ext:geosite.dat:CATEGORY-BANK-RU",
	"ext:geosite.dat:CATEGORY-RETAIL-RU",
	"ext:geosite.dat:CATEGORY-ECOMMERCE-RU",
	"ext:geosite.dat:CATEGORY-MEDIA-RU",
	"ext:geosite.dat:TLD-RU",
}

// geoBlockDomains — реклама и трекеры: рвём соединение сами, до узла.
var geoBlockDomains = []string{"ext:geosite.dat:CATEGORY-ADS-ALL"}

// buildDNS — DNS-часть конфига.
//
// Раньше здесь были только DoH-серверы (dns.google, Yandex DoT). В РФ запрос
// к dns.google режется, и ядро на старте сыпало «context deadline exceeded»,
// а первые секунды резолв вообще не работал. Теперь резолвим обычным DNS через
// сам туннель (для зарубежных доменов) и российским 77.88.8.8 (для РФ-доменов,
// чтобы CDN отдавал площадку рядом). Трафик DNS всё равно идёт внутри
// VLESS-туннеля, открытым текстом к провайдеру он не уходит: udp/53
// перехватывается правилом dns-out.
func buildDNS() map[string]any {
	return map[string]any{
		"servers": []any{
			map[string]any{
				"address":      "77.88.8.8",
				"domains":      []string{"geosite:category-gov-ru", "geosite:category-bank-ru", "geosite:tld-ru"},
				"skipFallback": true,
			},
			"1.1.1.1",
			"8.8.8.8",
		},
		"queryStrategy": "UseIPv4",
	}
}

// buildRules — порядок важен: сначала служебные и блокирующие правила, потом
// direct для своей сети и РФ, в конце — default (первый outbound, т.е. proxy).
func buildRules() []any {
	return []any{
		// Служебный запрос к Statistics API не должен уходить в туннель.
		map[string]any{"type": "field", "inboundTag": []string{"api"}, "outboundTag": "api"},
		// DNS-запросы клиентов (UDP/53 из системы и приложений) забираем внутрь
		// ядра: тогда они уходят по DoH через туннель, а не открытым текстом к
		// провайдеру, который их подменяет. Только UDP — TCP/53 и DoT/DoH не
		// трогаем, иначе ломаются резолверы, ходящие на 853/443.
		map[string]any{"type": "field", "network": "udp", "port": 53, "outboundTag": "dns-out"},
		// Реклама и трекеры — в blackhole, ещё до выбора direct/proxy.
		map[string]any{"type": "field", "outboundTag": "block", "domain": geoBlockDomains},
		// Широковещательный и групповой трафик (NetBIOS 137/138,
		// mDNS, SSDP) не должен уходить в туннель: раньше он лавиной
		// шёл в direct, забивал сокеты (WSAENOBUFS) и раздувал журнал.
		map[string]any{"type": "field", "outboundTag": "block", "ip": []string{
			"255.255.255.255/32", "169.254.255.255/32", "224.0.0.0/4",
		}},
		// Российские и приватные домены — напрямую.
		map[string]any{"type": "field", "outboundTag": "direct", "domain": geoDirectDomains},
		// Локальные сети и российские IP — напрямую. При domainStrategy=AsIs
		// IP-правила срабатывают для соединений по «голому» IP и после
		// восстановления домена сниффером.
		map[string]any{"type": "field", "outboundTag": "direct", "ip": []string{
			"127.0.0.0/8", "10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16",
			"169.254.0.0/16", "::1/128", "fc00::/7", "fe80::/10",
			"ext:geoip.dat:ru",
		}},
	}
}

// BuildXray собирает конфиг Xray-core: vless/reality outbound + tun или socks/http inbound.
func BuildXray(v *VLESS, mode, hostIP string) ([]byte, error) {
	return BuildXrayOpts(v, mode, hostIP, true)
}

// BuildXrayOpts — как BuildXray, но с возможностью отключить WFP-фильтры утечек
// (на некоторых машинах они не ставятся, тогда TUN запускается без них).
func BuildXrayOpts(v *VLESS, mode, hostIP string, leakProtect bool) ([]byte, error) {
	return buildXray([]*VLESS{v}, []string{hostIP}, mode, leakProtect, 0)
}

// BuildXrayMulti собирает конфиг с несколькими исходящими и balancer'ом
// leastPing: Xray сам проверяет узлы через observatory и направляет новые
// соединения на самый быстрый живой. Старые соединения к упавшему узлу могут
// оборваться — это ограничение TCP, а не клиента; TUN и sing-box при этом
// не перезапускаются.
func BuildXrayMulti(vs []*VLESS, mode string, hostIPs []string, probeIntervalSec int) ([]byte, error) {
	if len(vs) == 0 {
		return nil, fmt.Errorf("нет узлов для автовыбора")
	}
	if probeIntervalSec <= 0 {
		probeIntervalSec = 10
	}
	return buildXray(vs, hostIPs, mode, true, probeIntervalSec)
}

func buildXray(vs []*VLESS, hostIPs []string, mode string, leakProtect bool, probeIntervalSec int) ([]byte, error) {
	if len(vs) == 0 {
		return nil, fmt.Errorf("нет узлов для подключения")
	}
	// AsIs: домены не резолвятся локально, их разрешает узел. Иначе при
	// сломанном/подменённом DNS в логе сыпется «lookup ...: no such host»
	// и часть сайтов не открывается даже при живом туннеле.
	strategy := "AsIs"
	// Statistics API: нужно, чтобы клиент показывал реальный трафик сессии.
	// Порт слушает только 127.0.0.1 и наружу не выходит.
	exp := map[string]any{
		"stats": map[string]any{},
		"api": map[string]any{
			"tag":      "api",
			"services": []any{"StatsService"},
		},
		"policy": map[string]any{
			"system": map[string]any{
				"statsInboundUplink":   true,
				"statsInboundDownlink": true,
			},
		},
		"log": map[string]any{"loglevel": "warning"},
		"dns": buildDNS(),
		"routing": map[string]any{
			"domainStrategy": strategy,
			"rules":          buildRules(),
		},
	}

	multi := len(vs) > 1
	outbounds := make([]any, 0, len(vs)+4)
	tags := make([]string, 0, len(vs))
	for i, v := range vs {
		tag := "proxy"
		if multi {
			tag = fmt.Sprintf("node-%d", i+1)
		}
		tags = append(tags, tag)
		ip := ""
		if i < len(hostIPs) {
			ip = hostIPs[i]
		}
		outbounds = append(outbounds, xrayOutbound(v, ip, tag))
	}
	outbounds = append(outbounds,
		map[string]any{"protocol": "freedom", "tag": "direct"},
		// dns-out — «чёрный ход» внутрь DNS-модуля ядра для правила выше.
		// Не первый outbound: default-маршрут должен остаться за proxy.
		map[string]any{"protocol": "dns", "tag": "dns-out", "settings": map[string]any{}},
		map[string]any{"protocol": "blackhole", "tag": "block"},
		map[string]any{"protocol": "blackhole", "tag": "api"})
	exp["outbounds"] = outbounds

	// Авто-режим: Xray сам измеряет задержку каждого узла и направляет новые
	// соединения на самый быстрый живой. При падении узла observatory
	// исключает его из balancer'а, поэтому переключение происходит без
	// перезапуска sing-box и без пересоздания TUN.
	if multi {
		if probeIntervalSec <= 0 {
			probeIntervalSec = 10
		}
		exp["observatory"] = map[string]any{
			"subjectSelector":   tags,
			"probeUrl":          "https://www.gstatic.com/generate_204",
			"probeInterval":     fmt.Sprintf("%ds", probeIntervalSec),
			"enableConcurrency": true,
		}
		rules := buildRules()
		rules = append(rules, map[string]any{
			"type": "field", "network": "tcp,udp", "balancerTag": "auto",
		})
		exp["routing"] = map[string]any{
			"domainStrategy": strategy,
			"balancers": []any{map[string]any{
				"tag":         "auto",
				"selector":    tags,
				"fallbackTag": tags[0],
				"strategy":    map[string]any{"type": "leastPing"},
			}},
			"rules": rules,
		}
	}

	if mode == ModeProxy {
		sniff := map[string]any{
			"enabled":      true,
			"destOverride": []string{"http", "tls", "quic"},
		}
		exp["inbounds"] = []any{
			map[string]any{
				"tag": "http", "protocol": "http", "listen": "127.0.0.1", "port": ProxyPort,
				"settings": map[string]any{}, "sniffing": sniff,
			},
			map[string]any{
				"tag": "socks", "protocol": "socks", "listen": "127.0.0.1", "port": SocksPort,
				"settings": map[string]any{"auth": "noauth", "udp": true}, "sniffing": sniff,
			},
			map[string]any{
				"tag": "api", "protocol": "dokodemo-door", "listen": "127.0.0.1",
				"port": StatsPort, "settings": map[string]any{"address": "127.0.0.1"},
			},
		}
	} else {
		// Поля TUN появились в ядре только с 26.6.1: в старом 26.3.27 набор
		// ограничивался name/MTU/userLevel, остальное молча игнорировалось —
		// адаптер создавался пустым (без адреса, маршрута и DNS), и трафик
		// системы в него не попадал. Отсюда «Туннель поднят, интернета нет».
		settings := map[string]any{
			"name":    "JBVPN",
			"desc":    "JB VPN",
			"mtu":     1500,
			"gateway": []string{"172.19.0.1/30"},
			"dns":     []string{"1.1.1.1", "77.88.8.8"},
		}
		// leakProtect — автопрокладка маршрутов по умолчанию в адаптер.
		// На машинах с другим VPN/TAP этот шаг иногда конфликтует: тогда
		// вызывающий код повторяет запуск без него (маршрут ставит сам).
		if leakProtect {
			settings["autoSystemRoutingTable"] = []string{"0.0.0.0/0"}
		}
		// В режиме TUN тоже держим локальный SOCKS: через него проверяется,
		// что трафик реально уходит через туннель, а не «интернет и так
		// работает». Без такого входа проверка в TUN ходила напрямую мимо
		// ядра и объявляла туннель поднятым, даже когда адаптер не встал.
		// Сниффер на TUN: в этом режиме адрес назначения всегда «голый» IP,
		// домен восстанавливается из TLS/HTTP/QUIC. Без него правила по
		// доменам (РФ direct, реклама в блок) на TUN не работают вообще.
		sniffTun := map[string]any{
			"enabled":      true,
			"destOverride": []string{"tls", "http", "quic"},
		}
		exp["inbounds"] = []any{
			map[string]any{"tag": "tun", "protocol": "tun", "port": 0, "settings": settings, "sniffing": sniffTun},
			map[string]any{
				"tag": "socks", "protocol": "socks", "listen": "127.0.0.1",
				"port": SocksPort, "settings": map[string]any{"auth": "noauth", "udp": false},
			},
			map[string]any{
				"tag": "api", "protocol": "dokodemo-door", "listen": "127.0.0.1",
				"port": StatsPort, "settings": map[string]any{"address": "127.0.0.1"},
			},
		}
	}

	return json.MarshalIndent(exp, "", "  ")
}

// xrayOutbound собирает один VLESS-outbound (Reality или WS+TLS).
func xrayOutbound(v *VLESS, hostIP, tag string) map[string]any {
	stream := map[string]any{
		"network":  v.Network,
		"security": v.Security,
	}
	if v.Network == "ws" {
		ws := map[string]any{"path": v.WSPath}
		if v.WSHost != "" {
			ws["headers"] = map[string]any{"Host": v.WSHost}
		}
		stream["wsSettings"] = ws
		if v.Security == "tls" {
			stream["tlsSettings"] = map[string]any{
				"serverName":    v.SNI,
				"fingerprint":   v.FP,
				"allowInsecure": false,
			}
		}
	}
	if v.Security == "reality" {
		stream["realitySettings"] = map[string]any{
			"serverName":  v.SNI,
			"fingerprint": v.FP,
			"publicKey":   v.PBK,
			"shortId":     v.SID,
			"spiderX":     v.SPX,
		}
	}

	user := map[string]any{"id": v.UUID, "encryption": "none"}
	if v.Flow != "" {
		user["flow"] = v.Flow
	}
	server := hostIP
	if server == "" {
		server = v.Host
	}
	return map[string]any{
		"protocol": "vless",
		"tag":      tag,
		"settings": map[string]any{
			"vnext": []any{
				map[string]any{
					"address": server,
					"port":    v.Port,
					"users":   []any{user},
				},
			},
		},
		"streamSettings": stream,
	}
}

// ResolveHost превращает домен узла в IP (TUN поднимается после, поэтому
// резолв системным DNS безопасен и не зацикливается).
// resolveCache хранит недавние ответы DNS: при переподключении и переборе
// транспортов один и тот же узел не резолвится заново.
var resolveCache = struct {
	sync.Mutex
	m map[string]resolveEntry
}{m: map[string]resolveEntry{}}

type resolveEntry struct {
	ip  string
	at  time.Time
	ttl time.Duration
}

func ResolveHost(host string) string {
	if ip := net.ParseIP(host); ip != nil {
		return host
	}
	resolveCache.Lock()
	e, ok := resolveCache.m[host]
	resolveCache.Unlock()
	if ok && time.Since(e.at) < e.ttl {
		return e.ip
	}
	// Ограничиваем ожидание: зависший системный DNS не должен задерживать
	// подключение на десятки секунд.
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	out := ""
	if err == nil {
		for _, a := range addrs {
			if ip4 := a.IP.To4(); ip4 != nil {
				out = ip4.String()
				break
			}
		}
		if out == "" && len(addrs) > 0 {
			out = addrs[0].IP.String()
		}
	}
	// Ошибку тоже кэшируем ненадолго, чтобы не долбить DNS на каждой попытке.
	ttl := 5 * time.Minute
	if out == "" {
		ttl = 30 * time.Second
	}
	resolveCache.Lock()
	resolveCache.m[host] = resolveEntry{ip: out, at: time.Now(), ttl: ttl}
	resolveCache.Unlock()
	return out
}
