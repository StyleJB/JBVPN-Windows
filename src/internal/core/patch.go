package core

import (
	"encoding/json"
	"fmt"
	"strings"
)

// DNSOption — выбор резолвера в настройках. Все варианты — DoH: он едет
// внутри туннеля (detour proxy), поэтому открытый udp/53 к провайдеру не
// уходит и подмена ответов не работает.
type DNSOption struct {
	Key   string
	Label string
	IP    string
	Host  string
}

// DNSOptions — список для интерфейса (ключ хранится в настройках).
var DNSOptions = []DNSOption{
	{Key: "cloudflare", Label: "Cloudflare (DoH)", IP: "1.1.1.1", Host: "cloudflare-dns.com"},
	{Key: "google", Label: "Google (DoH)", IP: "8.8.8.8", Host: "dns.google"},
	{Key: "quad9", Label: "Quad9 (DoH)", IP: "9.9.9.9", Host: "dns.quad9.net"},
	{Key: "yandex", Label: "Яндекс (DoH)", IP: "77.88.8.8", Host: "common.dot.dns.yandex.net"},
}

// DNSLabel возвращает подпись выбранного резолвера; неизвестный ключ — как есть.
func DNSLabel(key string) string {
	for _, o := range DNSOptions {
		if o.Key == key {
			return o.Label
		}
	}
	if key == "" {
		return "Авто"
	}
	return key
}

// PatchConfig правит уже собранный конфиг sing-box: MTU туннеля и адрес DoH.
//
// Зачем пост-обработка, а не параметры сборки: конфиг собирают три разные
// функции (прямой, цепочный, xray), и держать настройки в каждой — значит
// рано или поздно разъехаться. Один патч по готовому JSON — одна точка правды.
func PatchConfig(raw []byte, mtu int, dnsKey string) ([]byte, error) {
	var cfg map[string]any
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return nil, fmt.Errorf("конфиг ядра не разобран: %w", err)
	}

	if mtu > 0 {
		// Разумный диапазон: ниже 1280 ломается IPv6 и часть сайтов,
		// выше 1500 — уже фрагментация на стороне провайдера.
		if mtu < 1280 {
			mtu = 1280
		}
		if mtu > 1500 {
			mtu = 1500
		}
		if inbounds, ok := cfg["inbounds"].([]any); ok {
			for _, ib := range inbounds {
				if m, ok := ib.(map[string]any); ok && m["type"] == "tun" {
					m["mtu"] = mtu
				}
			}
		}
	}

	if key := strings.TrimSpace(dnsKey); key != "" && key != "auto" {
		var opt *DNSOption
		for i := range DNSOptions {
			if DNSOptions[i].Key == key {
				opt = &DNSOptions[i]
				break
			}
		}
		if opt != nil {
			if dns, ok := cfg["dns"].(map[string]any); ok {
				if servers, ok := dns["servers"].([]any); ok {
					for _, s := range servers {
						m, ok := s.(map[string]any)
						if !ok {
							continue
						}
						// Правим только DoH-сервер (type=https): UDP-записи
						// в конфиге оставлены намеренно и не трогаются.
						if m["type"] != "https" {
							continue
						}
						m["server"] = opt.IP
						if tls, ok := m["tls"].(map[string]any); ok {
							tls["server_name"] = opt.Host
						}
					}
				}
			}
		}
	}

	return json.MarshalIndent(cfg, "", "  ")
}
