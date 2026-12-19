package core

import (
	"encoding/json"
	"fmt"
	"net"
	"strings"
)

// tunIfaceName — имя виртуального адаптера Wintun. Обычно JBVPN, но клиент
// может выбрать другое: если в системе остался «призрачный» адаптер с тем же
// именем (удалённое или отключённое устройство, которое netsh уже не видит),
// Wintun на попытке создать JBVPN падает с ERROR_ALREADY_EXISTS — «Не удаётся
// создать файл, если он уже существует». Переименование обходит эту ловушку
// без правки реестра.
var tunIfaceName = "JBVPN"

// SetTunInterfaceName задаёт имя адаптера для последующих сборок конфига.
func SetTunInterfaceName(name string) {
	if n := strings.TrimSpace(name); n != "" {
		tunIfaceName = n
	}
}

// TunInterfaceName — имя адаптера, которое сейчас попадёт в конфиг.
func TunInterfaceName() string { return tunIfaceName }

// SplitConfig — раздельное туннелирование по приложениям.
//
// Xray-core не умеет правила по процессу, поэтому для этой функции клиент
// запускает второе ядро — sing-box: он матчит соединение на процесс через
// таблицы сокетов Windows и умеет отправлять выбранные приложения мимо
// туннеля (или наоборот — только их в туннель).
type SplitConfig struct {
	Enabled bool `json:"enabled"`
	// Mode: "exclude" — перечисленные приложения идут напрямую, остальные в VPN;
	// "include" — в VPN идут только перечисленные.
	Mode string `json:"mode"`
	// Exes — полные пути к exe.
	Exes []string `json:"exes"`
	// BlockIPv6 — не выпускать IPv6 мимо туннеля.
	BlockIPv6 bool `json:"block_ipv6"`
	// KillSwitch — при обрыве туннеля блокировать трафик (strict_route).
	KillSwitch bool `json:"kill_switch"`
	// LanAccess — пускать трафик к локальной сети (принтеры, NAS). Выключено —
	// приватные диапазоны блокируются, чтобы они не утекали в туннель.
	LanAccess bool `json:"lan_access"`
	// BypassRu — российские сайты идут напрямую, мимо узла.
	BypassRu bool `json:"bypass_ru"`
}

// privateCIDRs — диапазоны локальной сети (RFC1918 + link-local).
var privateCIDRs = []string{
	"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16",
	"169.254.0.0/16", "127.0.0.0/8", "::1/128", "fc00::/7", "fe80::/10",
}

// Normalize приводит настройки к валидному виду.
func (s *SplitConfig) Normalize() {
	if s.Mode != "include" && s.Mode != "exclude" {
		s.Mode = "exclude"
	}
	seen := make(map[string]bool, len(s.Exes))
	out := s.Exes[:0]
	for _, p := range s.Exes {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		key := strings.ToLower(p)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, p)
	}
	s.Exes = out
}

// Names возвращает имена exe (для правила process_name — на случай, когда
// полный путь не совпал: программа запущена из другой папки).
func (s *SplitConfig) names() []string {
	res := make([]string, 0, len(s.Exes))
	for _, p := range s.Exes {
		i := strings.LastIndexAny(p, `\/`)
		if i >= 0 && i+1 < len(p) {
			res = append(res, p[i+1:])
		}
	}
	return res
}

// BuildSingBox собирает конфиг sing-box: VLESS/Reality (+WS) и TUN/прокси
// с правилами по процессам.
func BuildSingBox(v *VLESS, mode, hostIP string, sp *SplitConfig) ([]byte, error) {
	if v == nil {
		return nil, fmt.Errorf("нет параметров сервера")
	}
	if sp == nil {
		sp = &SplitConfig{}
	}
	sp.Normalize()

	// --- исходящее соединение -------------------------------------------
	tls := map[string]any{
		"enabled":     true,
		"server_name": v.SNI,
		"utls": map[string]any{
			"enabled":     true,
			"fingerprint": fpOr(v.FP, "chrome"),
		},
	}
	if v.Security == "reality" {
		tls["reality"] = map[string]any{
			"enabled":    true,
			"public_key": v.PBK,
			"short_id":   v.SID,
		}
	}
	// Адрес узла: если он уже разрешён (hostIP), подставляем IP — иначе
	// исходящий зависит от DNS-модуля, а DNS-модуль (DoH) идёт через этот же
	// исходящий: получается замкнутый круг.
	server := v.Host
	if hostIP != "" && isIP(hostIP) {
		server = hostIP
	}
	out := map[string]any{
		"type":        "vless",
		"tag":         "proxy",
		"server":      server,
		"server_port": v.Port,
		"uuid":        v.UUID,
		"tls":         tls,
	}
	if v.Flow != "" && v.Network == "tcp" {
		out["flow"] = v.Flow
	}
	switch v.Network {
	case "ws":
		out["transport"] = map[string]any{
			"type": "ws",
			"path": wsPathOr(v.WSPath),
			"headers": map[string]any{
				"Host": wsHostOr(v.WSHost, v.SNI),
			},
		}
	case "httpupgrade":
		out["transport"] = map[string]any{
			"type": "httpupgrade",
			"path": wsPathOr(v.WSPath),
			"host": wsHostOr(v.WSHost, v.SNI),
		}
	}
	// Если хост — имя, sing-box разрешит его сам (через DNS-модуль или
	// системный резолвер), IP-адрес подставляем как есть.
	// Резолвер для имени узла — наш DNS-модуль (а не системный, который в РФ
	// может быть подменён).
	out["domain_resolver"] = "remote"

	// --- DNS -------------------------------------------------------------
	dns := buildSingBoxDNS(sp.BlockIPv6)

	// --- правила маршрута -------------------------------------------------
	// Сниффинг включаем правилом-действием (в sing-box 1.13 поля inbound
	// sniff/domain_strategy убраны): по SNI/HTTP-хосту становится видно, куда
	// идёт соединение, а значит работают доменные правила маршрута.
	rules := []any{map[string]any{"action": "sniff"}}
	// Служебное: локальные сети и сам узел — напрямую, иначе после
	// auto_route трафик к серверу уйдёт в собственный туннель.
	rules = append(rules, map[string]any{
		"ip_cidr":  []string{"127.0.0.0/8", "10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "169.254.0.0/16"},
		"outbound": "direct",
	})
	if hostIP != "" {
		rules = append(rules, map[string]any{"ip_cidr": []string{hostIP + "/32"}, "outbound": "direct"})
	}
	if v.Host != "" && v.Host != hostIP && !isIP(v.Host) {
		rules = append(rules, map[string]any{"domain": []string{v.Host}, "outbound": "direct"})
	}
	// Ядра обязаны ходить мимо правил: соединение самого Xray с узлом иначе
	// попадёт в TUN, вернётся в socks этого же Xray — и получится петля.
	rules = append(rules, map[string]any{
		"process_name": []string{"xray.exe", "xray7.exe", "sing-box.exe"},
		"outbound":     "direct",
	})
	if sp.Enabled && len(sp.Exes) > 0 {
		target := "direct"
		if sp.Mode == "include" {
			target = "proxy"
		}
		rules = append(rules, map[string]any{"process_path": sp.Exes, "outbound": target})
		rules = append(rules, map[string]any{"process_name": sp.names(), "outbound": target})
	}
	if sp.BypassRu {
		rules = append(rules, map[string]any{
			"domain_suffix": []string{".ru", ".su", ".рф", ".moscow", ".mos.ru"},
			"outbound":      "direct",
		})
	}
	// Перехват DNS — ДО reject частных сетей (см. комментарий в цепочном
	// конфиге: адрес адаптера 172.19.0.1 лежит внутри 172.16.0.0/12).
	rules = append(rules, map[string]any{"protocol": "dns", "action": "hijack-dns"})
	if !sp.LanAccess {
		rules = append(rules, map[string]any{"ip_cidr": privateCIDRs, "action": "reject"})
	}
	// Реклама и трекеры.
	rules = append(rules, map[string]any{
		"domain_keyword": []string{"doubleclick", "googlesyndication", "adservice"},
		"action":         "reject",
	})

	finalOut := "proxy"
	if sp.Enabled && sp.Mode == "include" {
		finalOut = "direct"
	}

	// --- входящие ---------------------------------------------------------
	var inbounds []any
	if mode == ModeProxy {
		inbounds = append(inbounds, map[string]any{
			"type":        "mixed",
			"tag":         "mixed-in",
			"listen":      "127.0.0.1",
			"listen_port": ProxyPort,
		})
	} else {
		tun := map[string]any{
			"type":           "tun",
			"tag":            "tun-in",
			"interface_name": tunIfaceName,
			"address":        []string{TunGateway + "/30"},
			"mtu":            1500,
			"auto_route":     true,
			"strict_route":   sp.KillSwitch,
			"stack":          "system",
		}
		if hostIP != "" && isIP(hostIP) {
			// IP узла исключаем из маршрутов TUN: иначе соединение Xray
			// к серверу уходит в собственный туннель и возвращается в его
			// же socks — туннель поднят, а трафика нет.
			tun["route_exclude_address"] = []string{hostIP + "/32"}
		}
		if !sp.BlockIPv6 {
			tun["address"] = []string{TunGateway + "/30", "fdfe:dcba:9876::1/126"}
		}
		inbounds = append(inbounds, tun)
		// Локальный mixed-порт (только петля): по нему клиент понимает, что
		// ядро поднялось, и им же могут пользоваться приложения, которые
		// умеют socks/http — независимо от режима TUN.
		inbounds = append(inbounds, map[string]any{
			"type":        "mixed",
			"tag":         "mixed-in",
			"listen":      "127.0.0.1",
			"listen_port": SocksPort,
		})
	}

	cfg := map[string]any{
		"log":      map[string]any{"level": "warn", "timestamp": true},
		"dns":      dns,
		"inbounds": inbounds,
		"outbounds": []any{
			out,
			map[string]any{"type": "direct", "tag": "direct"},
			map[string]any{"type": "block", "tag": "block"},
		},
		"route": map[string]any{
			"rules":                   rules,
			"final":                   finalOut,
			"auto_detect_interface":   true,
			"default_domain_resolver": map[string]any{"server": "remote"},
		},
		// Статистика для счётчика скорости: локальный HTTP-интерфейс, наружу
		// не выходит (слушает 127.0.0.1, доступ по секрету).
		"experimental": map[string]any{
			"clash_api": map[string]any{
				"external_controller": fmt.Sprintf("127.0.0.1:%d", ClashPort),
				"secret":              "jbvpn",
			},
		},
	}
	return json.MarshalIndent(cfg, "", "  ")
}

// SBMixedPort — локальный порт sing-box (mixed). Отдельный от Xray, чтобы
// ядра не конфликтовали: по нему клиент понимает, что sing-box поднялся.
const SBMixedPort = 10819

// BuildSingBoxChained собирает конфиг sing-box, который НЕ несёт транспорт
// сам: исходящий трафик он отдаёт локальному Xray (SOCKS 127.0.0.1:SocksPort).
//
// Почему так: транспорт (VLESS+Reality/WS, XTLS-Vision) отлажен в Xray и
// работает на всех наших узлах, а исполняемые файлы REALITY в sing-box на
// текущих узлах не проходят проверку. Разделение ролей надёжнее: Xray —
// транспорт, sing-box — перехват TUN и правила по процессам.
func BuildSingBoxChained(mode string, sp *SplitConfig) ([]byte, error) {
	return BuildSingBoxChainedStack(mode, sp, "system", "", "")
}

// BuildSingBoxChainedStack — то же, но с выбором стека TUN:
//
//	system — сетевой стек ядра Windows: меньше памяти, но чужие драйверы
//	         (антивирусы, VPN-фильтры) иногда ломают разбор пакетов;
//	gvisor — пользовательский стек: чуть дороже по CPU, зато стабильнее и
//	         быстрее на 1.12+ (рекомендация разработчика sing-box).
//
// Клиент сначала пробует system и, если ядро упало/не подняло адаптер,
// сам перезапускается на gvisor.
func BuildSingBoxChainedStack(mode string, sp *SplitConfig, stack, hostIP, host string) ([]byte, error) {
	var ips, hosts []string
	if hostIP != "" {
		ips = []string{hostIP}
	}
	if host != "" {
		hosts = []string{host}
	}
	return BuildSingBoxChainedStackMulti(mode, sp, stack, ips, hosts)
}

// BuildSingBoxChainedStackMulti — как BuildSingBoxChainedStack, но исключает из
// TUN сразу все IP узлов авто-режима: иначе соединение Xray к любому из них
// может уйти в собственный туннель и вернуться в его же socks.
func BuildSingBoxChainedStackMulti(mode string, sp *SplitConfig, stack string, hostIPs, hosts []string) ([]byte, error) {
	if sp == nil {
		sp = &SplitConfig{}
	}
	sp.Normalize()

	proxy := map[string]any{
		"type":        "socks",
		"tag":         "proxy",
		"server":      "127.0.0.1",
		"server_port": SocksPort,
		"version":     "5",
		// Требование sing-box 1.14: у исходящего должен быть задан резолвер,
		// даже если адрес — 127.0.0.1. Берём локальный (nl.jbvpn.ru — имя
		// транспорта, его резолвит уже Xray).
		"domain_resolver": "remote",
	}

	dns := buildSingBoxDNS(sp.BlockIPv6)

	rules := []any{map[string]any{"action": "sniff"}}
	// Локальный порт «Теста соединения» и замера скорости всегда идёт через
	// VPN-узел — до правил разделения приложений и обхода российских сайтов.
	// Иначе в режиме «только выбранные» (или для .ru-адресов) замер уходил бы
	// напрямую через провайдера и показывал чужой IP/скорость домашнего канала.
	rules = append(rules, map[string]any{
		"inbound":  []string{"test-in"},
		"outbound": "proxy",
	})
	// Ядра обязаны ходить мимо правил разделения: соединение самого Xray с
	// узлом иначе попадёт в TUN, вернётся в socks этого же Xray — петля.
	rules = append(rules, map[string]any{
		"process_name": []string{"xray.exe", "xray7.exe", "sing-box.exe"},
		"outbound":     "direct",
	})
	// Трафик к самим узлам обязан идти напрямую. В TUN пакет приходит из
	// адаптера, а не из локального сокета, поэтому process_name уже не
	// срабатывает: без этого правила соединение xray→узел уходит в proxy,
	// возвращается в его же socks — и туннель «поднят», а трафика нет.
	seenIP := map[string]bool{}
	for _, ip := range hostIPs {
		ip = strings.TrimSpace(ip)
		if ip == "" || seenIP[ip] {
			continue
		}
		seenIP[ip] = true
		rules = append(rules, map[string]any{
			"ip_cidr":  []string{ip + "/32"},
			"outbound": "direct",
		})
	}
	seenHost := map[string]bool{}
	for _, h := range hosts {
		h = strings.TrimSpace(h)
		if h == "" || isIP(h) || seenHost[h] {
			continue
		}
		seenHost[h] = true
		rules = append(rules, map[string]any{
			"domain":   []string{h},
			"outbound": "direct",
		})
	}
	if sp.BlockIPv6 {
		// Не выпускаем IPv6 наружу: иначе часть соединений уходит мимо
		// туннеля и «разделение» перестаёт быть предсказуемым.
		rules = append(rules, map[string]any{"ip_version": 6, "action": "reject"})
	}
	if sp.Enabled && len(sp.Exes) > 0 {
		target := "direct"
		if sp.Mode == "include" {
			target = "proxy"
		}
		rules = append(rules, map[string]any{"process_path": sp.Exes, "outbound": target})
		rules = append(rules, map[string]any{"process_name": sp.names(), "outbound": target})
		// DNS исключённых приложений резолвим системно, а не через узел:
		// иначе видно, какие имена они спрашивают.
		rules = append(rules, map[string]any{
			"protocol": "dns", "process_name": sp.names(),
			"action": "route", "outbound": "direct",
		})
	}
	if sp.BypassRu {
		// Российские сайты — напрямую, мимо узла: быстрее и не тратит канал.
		rules = append(rules, map[string]any{
			"domain_suffix": []string{".ru", ".su", ".рф", ".moscow", ".mos.ru"},
			"outbound":      "direct",
		})
	}
	// Перехват DNS обязан стоять ДО reject частных сетей: Windows шлёт запросы
	// на адрес самого адаптера (172.19.0.1), а он попадает в 172.16.0.0/12.
	// Пока правило reject было выше, все DNS-запросы в TUN-режиме отбивались:
	// туннель «поднят», а интернета нет (в Mixed спасал системный прокси).
	rules = append(rules, map[string]any{"protocol": "dns", "action": "hijack-dns"})
	if !sp.LanAccess {
		// «Доступ к локальной сети» выключен: к принтерам и NAS не ходим.
		rules = append(rules, map[string]any{"ip_cidr": privateCIDRs, "action": "reject"})
	}
	// Реклама и трекеры.
	rules = append(rules, map[string]any{
		"domain_keyword": []string{"doubleclick", "googlesyndication", "adservice"},
		"action":         "reject",
	})

	finalOut := "proxy"
	if sp.Enabled && sp.Mode == "include" {
		finalOut = "direct"
	}

	var inbounds []any
	// test-in — отдельный локальный mixed-порт для «Теста соединения» и
	// замера скорости. Он маршрутизируется в proxy первым правилом, поэтому
	// измерения всегда идут через VPN-узел, независимо от раздельного туннеля.
	testIn := map[string]any{
		"type": "mixed", "tag": "test-in",
		"listen": "127.0.0.1", "listen_port": SBTestPort,
	}
	if mode == ModeProxy {
		inbounds = append(inbounds, map[string]any{
			"type": "mixed", "tag": "mixed-in",
			"listen": "127.0.0.1", "listen_port": SBMixedPort,
		}, testIn)
	} else {
		tun := map[string]any{
			"type":           "tun",
			"tag":            "tun-in",
			"interface_name": tunIfaceName,
			"address":        []string{TunGateway + "/30"},
			"mtu":            1500,
			"auto_route":     true,
			"strict_route":   sp.KillSwitch,
			"stack":          stack,
		}
		excl := make([]string, 0, len(hostIPs))
		seenExcl := map[string]bool{}
		for _, ip := range hostIPs {
			ip = strings.TrimSpace(ip)
			if ip == "" || !isIP(ip) || seenExcl[ip] {
				continue
			}
			seenExcl[ip] = true
			excl = append(excl, ip+"/32")
		}
		if len(excl) > 0 {
			// См. BuildSingBox: исключаем IP узлов из маршрутов TUN, иначе
			// Xray→узел заворачивается в собственный туннель.
			tun["route_exclude_address"] = excl
		}
		if !sp.BlockIPv6 {
			tun["address"] = []string{TunGateway + "/30", "fdfe:dcba:9876::1/126"}
		}
		inbounds = append(inbounds, tun, map[string]any{
			"type": "mixed", "tag": "mixed-in",
			"listen": "127.0.0.1", "listen_port": SBMixedPort,
		}, testIn)
	}

	cfg := map[string]any{
		"log":      map[string]any{"level": "warn", "timestamp": true},
		"dns":      dns,
		"inbounds": inbounds,
		"outbounds": []any{
			proxy,
			map[string]any{"type": "direct", "tag": "direct"},
		},
		"route": map[string]any{
			"rules":                   rules,
			"final":                   finalOut,
			"auto_detect_interface":   true,
			"default_domain_resolver": map[string]any{"server": "remote"},
		},
		"experimental": map[string]any{
			"clash_api": map[string]any{
				"external_controller": fmt.Sprintf("127.0.0.1:%d", ClashPort),
				"secret":              "jbvpn",
			},
		},
	}
	return json.MarshalIndent(cfg, "", "  ")
}

// ClashPort — локальный API статистики sing-box (только 127.0.0.1).
const ClashPort = 19090

// SBTestPort — локальный порт sing-box для «Теста соединения»/замера скорости.
// Трафик с него всегда уходит в proxy-узел, минуя раздельный туннель и обход RU.
const SBTestPort = 10821

func fpOr(v, def string) string {
	if strings.TrimSpace(v) == "" {
		return def
	}
	return v
}

func wsPathOr(p string) string {
	if strings.TrimSpace(p) == "" {
		return "/"
	}
	return p
}

func wsHostOr(h, def string) string {
	if strings.TrimSpace(h) == "" {
		return def
	}
	return h
}

// TunGateway — адрес шлюза виртуального адаптера (тот же, что у Xray-режима).
const TunGateway = "172.19.0.1"

// buildDNS собирает DNS-модуль sing-box.
//
// Раньше здесь стояли обычные UDP-резолверы 77.88.8.8 и 1.1.1.1. В России
// открытый udp/53 до них режется и подменяется провайдером: в журнале 1.9.8
// sing-box пачками писал «dns: exchange failed … context deadline exceeded»
// по любому имени, а следом «lookup …: context deadline exceeded» уже у
// прямого исходящего. Снаружи это выглядело как мёртвый туннель, хотя сам
// туннель был поднят: без DNS не работала даже проверка связи.
//
// Теперь резолвим по DoH через сам туннель (detour proxy): TCP/443 до узла
// уже открыт, ответы идут в шифрованном виде, и DNS не зависит ни от
// провайдерского резолвера, ни от таблицы маршрутов на машине.
// dohRootCAs — явные корневые сертификаты DoH-резолверов (Cloudflare, Google,
// Quad9, Яндекс). Сертификат cloudflare-dns.com с 16.12.2026 выпущен
// SSL.com TLS Issuing ECC CA R2, который цепочкой восходит к SSL.com TLS ECC
// Root CA 2022. На старых/необновлённых Windows этого корня нет в хранилище,
// и Go/sing-box отвергает DoH с «x509: certificate signed by unknown authority»:
// без DNS перестаёт работать интернет во всех режимах (TUN/Прокси/Mixed).
// Передаём корни в tls.certificate: проверка TLS остаётся полной (имя, срок,
// подпись), но не зависит от системного хранилища сертификатов.
var dohRootCAs = []string{
	`-----BEGIN CERTIFICATE-----
MIICOjCCAcCgAwIBAgIQFAP1q/s3ixdAW+JDsqXRxDAKBggqhkjOPQQDAzBOMQsw
CQYDVQQGEwJVUzEYMBYGA1UECgwPU1NMIENvcnBvcmF0aW9uMSUwIwYDVQQDDBxT
U0wuY29tIFRMUyBFQ0MgUm9vdCBDQSAyMDIyMB4XDTIyMDgyNTE2MzM0OFoXDTQ2
MDgxOTE2MzM0N1owTjELMAkGA1UEBhMCVVMxGDAWBgNVBAoMD1NTTCBDb3Jwb3Jh
dGlvbjElMCMGA1UEAwwcU1NMLmNvbSBUTFMgRUNDIFJvb3QgQ0EgMjAyMjB2MBAG
ByqGSM49AgEGBSuBBAAiA2IABEUpNXP6wrgjzhR9qLFNoFs27iosU8NgCTWyJGYm
acCzldZdkkAZDsalE3D07xJRKF3nzL35PIXBz5SQySvOkkJYWWf9lCcQZIxPBLFN
SeR7T5v15wj4A4j3p8OSSxlUgaNjMGEwDwYDVR0TAQH/BAUwAwEB/zAfBgNVHSME
GDAWgBSJjy+j6CugFFR781a4Jl9nOAuc0DAdBgNVHQ4EFgQUiY8vo+groBRUe/NW
uCZfZzgLnNAwDgYDVR0PAQH/BAQDAgGGMAoGCCqGSM49BAMDA2gAMGUCMFXjIlbp
15IkWE8elDIPDAI2wv2sdDJO4fscgIijzPvX6yv/N33w7deedWo1dlJF4AIxAMeN
b0Igj762TVntd00pxCAgRWSGOlDGxK0tk/UYfXLtqc/ErFc2KAhl3zx5Zn6g6g==
-----END CERTIFICATE-----`,
	`-----BEGIN CERTIFICATE-----
MIIDdTCCAl2gAwIBAgILBAAAAAABFUtaw5QwDQYJKoZIhvcNAQEFBQAwVzELMAkG
A1UEBhMCQkUxGTAXBgNVBAoTEEdsb2JhbFNpZ24gbnYtc2ExEDAOBgNVBAsTB1Jv
b3QgQ0ExGzAZBgNVBAMTEkdsb2JhbFNpZ24gUm9vdCBDQTAeFw05ODA5MDExMjAw
MDBaFw0yODAxMjgxMjAwMDBaMFcxCzAJBgNVBAYTAkJFMRkwFwYDVQQKExBHbG9i
YWxTaWduIG52LXNhMRAwDgYDVQQLEwdSb290IENBMRswGQYDVQQDExJHbG9iYWxT
aWduIFJvb3QgQ0EwggEiMA0GCSqGSIb3DQEBAQUAA4IBDwAwggEKAoIBAQDaDuaZ
jc6j40+Kfvvxi4Mla+pIH/EqsLmVEQS98GPR4mdmzxzdzxtIK+6NiY6arymAZavp
xy0Sy6scTHAHoT0KMM0VjU/43dSMUBUc71DuxC73/OlS8pF94G3VNTCOXkNz8kHp
1Wrjsok6Vjk4bwY8iGlbKk3Fp1S4bInMm/k8yuX9ifUSPJJ4ltbcdG6TRGHRjcdG
snUOhugZitVtbNV4FpWi6cgKOOvyJBNPc1STE4U6G7weNLWLBYy5d4ux2x8gkasJ
U26Qzns3dLlwR5EiUWMWea6xrkEmCMgZK9FGqkjWZCrXgzT/LCrBbBlDSgeF59N8
9iFo7+ryUp9/k5DPAgMBAAGjQjBAMA4GA1UdDwEB/wQEAwIBBjAPBgNVHRMBAf8E
BTADAQH/MB0GA1UdDgQWBBRge2YaRQ2XyolQL30EzTSo//z9SzANBgkqhkiG9w0B
AQUFAAOCAQEA1nPnfE920I2/7LqivjTFKDK1fPxsnCwrvQmeU79rXqoRSLblCKOz
yj1hTdNGCbM+w6DjY1Ub8rrvrTnhQ7k4o+YviiY776BQVvnGCv04zcQLcFGUl5gE
38NflNUVyRRBnMRddWQVDf9VMOyGj/8N7yy5Y0b2qvzfvGn9LhJIZJrglfCm7ymP
AbEVtQwdpf5pLGkkeB6zpxxxYu7KyJesF12KwvhHhm4qxFYxldBniYUr+WymXUad
DKqC5JlR3XC321Y9YeRq4VzW9v493kHMB65jUr9TU/Qr6cf9tveCX4XSQRjbgbME
HMUfpIBvFSDJ3gyICh3WZlXi/EjJKSZp4A==
-----END CERTIFICATE-----`,
	`-----BEGIN CERTIFICATE-----
MIICPzCCAcWgAwIBAgIQBVVWvPJepDU1w6QP1atFcjAKBggqhkjOPQQDAzBhMQsw
CQYDVQQGEwJVUzEVMBMGA1UEChMMRGlnaUNlcnQgSW5jMRkwFwYDVQQLExB3d3cu
ZGlnaWNlcnQuY29tMSAwHgYDVQQDExdEaWdpQ2VydCBHbG9iYWwgUm9vdCBHMzAe
Fw0xMzA4MDExMjAwMDBaFw0zODAxMTUxMjAwMDBaMGExCzAJBgNVBAYTAlVTMRUw
EwYDVQQKEwxEaWdpQ2VydCBJbmMxGTAXBgNVBAsTEHd3dy5kaWdpY2VydC5jb20x
IDAeBgNVBAMTF0RpZ2lDZXJ0IEdsb2JhbCBSb290IEczMHYwEAYHKoZIzj0CAQYF
K4EEACIDYgAE3afZu4q4C/sLfyHS8L6+c/MzXRq8NOrexpu80JX28MzQC7phW1FG
fp4tn+6OYwwX7Adw9c+ELkCDnOg/QW07rdOkFFk2eJ0DQ+4QE2xy3q6Ip6FrtUPO
Z9wj/wMco+I+o0IwQDAPBgNVHRMBAf8EBTADAQH/MA4GA1UdDwEB/wQEAwIBhjAd
BgNVHQ4EFgQUs9tIpPmhxdiuNkHMEWNpYim8S8YwCgYIKoZIzj0EAwMDaAAwZQIx
AK288mw/EkrRLTnDCgmXc/SINoyIJ7vmiI1Qhadj+Z4y3maTD/HMsQmP3Wyr+mt/
oAIwOWZbwmSNuJ5Q3KjVSaLtx9zRSX8XAbjIho9OjIgrqJqpisXRAL34VOKa5Vt8
sycX
-----END CERTIFICATE-----`,
	`-----BEGIN CERTIFICATE-----
MIIDXzCCAkegAwIBAgILBAAAAAABIVhTCKIwDQYJKoZIhvcNAQELBQAwTDEgMB4G
A1UECxMXR2xvYmFsU2lnbiBSb290IENBIC0gUjMxEzARBgNVBAoTCkdsb2JhbFNp
Z24xEzARBgNVBAMTCkdsb2JhbFNpZ24wHhcNMDkwMzE4MTAwMDAwWhcNMjkwMzE4
MTAwMDAwWjBMMSAwHgYDVQQLExdHbG9iYWxTaWduIFJvb3QgQ0EgLSBSMzETMBEG
A1UEChMKR2xvYmFsU2lnbjETMBEGA1UEAxMKR2xvYmFsU2lnbjCCASIwDQYJKoZI
hvcNAQEBBQADggEPADCCAQoCggEBAMwldpB5BngiFvXAg7aEyiie/QV2EcWtiHL8
RgJDx7KKnQRfJMsuS+FggkbhUqsMgUdwbN1k0ev1LKMPgj0MK66X17YUhhB5uzsT
gHeMCOFJ0mpiLx9e+pZo34knlTifBtc+ycsmWQ1z3rDI6SYOgxXG71uL0gRgykmm
KPZpO/bLyCiR5Z2KYVc3rHQU3HTgOu5yLy6c+9C7v/U9AOEGM+iCK65TpjoWc4zd
QQ4gOsC0p6Hpsk+QLjJg6VfLuQSSaGjlOCZgdbKfd/+RFO+uIEn8rUAVSNECMWEZ
XriX7613t2Saer9fwRPvm2L7DWzgVGkWqQPabumDk3F2xmmFghcCAwEAAaNCMEAw
DgYDVR0PAQH/BAQDAgEGMA8GA1UdEwEB/wQFMAMBAf8wHQYDVR0OBBYEFI/wS3+o
LkUkrk1Q+mOai97i3Ru8MA0GCSqGSIb3DQEBCwUAA4IBAQBLQNvAUKr+yAzv95ZU
RUm7lgAJQayzE4aGKAczymvmdLm6AC2upArT9fHxD4q/c2dKg8dEe3jgr25sbwMp
jjM5RcOO5LlXbKr8EpbsU8Yt5CRsuZRj+9xTaGdWPoO4zzUhw8lo/s7awlOqzJCK
6fBdRoyV3XpYKBovHd7NADdBj+1EbddTKJd+82cEHhXXipa0095MJ6RMG3NzdvQX
mcIfeg7jLQitChws/zyrVQ4PkX4268NXSb7hLi18YIvDQVETI53O9zJrlAGomecs
Mx86OyXShkDOOyyGeMlhLxS67ttVb9+E7gUJTb0o2HLO02JQZR7rkpeDMdmztcpH
WD9f
-----END CERTIFICATE-----`,
}

func buildSingBoxDNS(blockIPv6 bool) map[string]any {
	strategy := "prefer_ipv4"
	if blockIPv6 {
		strategy = "ipv4_only"
	}
	return map[string]any{
		"servers": []any{
			map[string]any{
				"type":        "https",
				"tag":         "remote",
				"server":      "1.1.1.1",
				"server_port": 443,
				"path":        "/dns-query",
				"tls": map[string]any{
					"enabled":     true,
					"server_name": "cloudflare-dns.com",
					"certificate": dohRootCAs,
				},
				"detour": "proxy",
			},
		},
		"final":    "remote",
		"strategy": strategy,
	}
}

func isIP(s string) bool {
	return net.ParseIP(s) != nil
}
