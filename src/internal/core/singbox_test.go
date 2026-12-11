package core

import (
	"encoding/json"
	"strings"
	"testing"
)

// DNS в sing-box не должен уходить открытым UDP к публичным резолверам:
// в РФ такой трафик режется, и любое имя перестаёт резолвиться, хотя
// туннель работает. Разрешён только DoH через туннель (detour proxy).
func TestSingBoxDNSIsDoHThroughProxy(t *testing.T) {
	sp := &SplitConfig{Enabled: true, Mode: "include", Exes: []string{`C:\x\app.exe`}}
	data, err := BuildSingBoxChained(ModeTun, sp)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	var cfg struct {
		DNS struct {
			Servers []struct {
				Type   string `json:"type"`
				Tag    string `json:"tag"`
				Detour string `json:"detour"`
			} `json:"servers"`
			Final string `json:"final"`
		} `json:"dns"`
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		t.Fatalf("json: %v", err)
	}
	if len(cfg.DNS.Servers) == 0 {
		t.Fatal("нет DNS-серверов")
	}
	for _, s := range cfg.DNS.Servers {
		if s.Type != "https" {
			t.Errorf("сервер %q с типом %q: открытый DNS больше не используется", s.Tag, s.Type)
		}
		if s.Detour != "proxy" {
			t.Errorf("сервер %q идёт мимо туннеля (detour=%q)", s.Tag, s.Detour)
		}
	}
	if cfg.DNS.Final == "" {
		t.Error("не задан final DNS-сервер")
	}
	if strings.Contains(string(data), `"type": "udp"`) {
		t.Error("в конфиге остался UDP-резолвер")
	}
}

// Адрес узла в sing-box-конфиге не должен требовать DNS: иначе резолв узла
// идёт через DoH, а DoH — через узел, и получается замкнутый круг.
func TestSingBoxOutboundUsesIP(t *testing.T) {
	v := &VLESS{Host: "nl.jbvpn.ru", Port: 443, UUID: "x", SNI: "www.microsoft.com", Network: "tcp"}
	data, err := BuildSingBox(v, ModeTun, "179.254.95.117", &SplitConfig{})
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	var cfg struct {
		Outbounds []map[string]any `json:"outbounds"`
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		t.Fatalf("json: %v", err)
	}
	if got, _ := cfg.Outbounds[0]["server"].(string); got != "179.254.95.117" {
		t.Fatalf("сервер = %q, ожидался IP", got)
	}
}

// Имя адаптера должно попадать в конфиг TUN: клиент подменяет его, когда
// остаток прошлой сессии занял JBVPN, и Wintun падает с ERROR_ALREADY_EXISTS.
func TestSingBoxTunInterfaceNameIsConfigurable(t *testing.T) {
	prev := TunInterfaceName()
	defer SetTunInterfaceName(prev)

	SetTunInterfaceName("JBVPN4")
	for _, mode := range []string{ModeTun} {
		data, err := BuildSingBoxChainedStack(mode, &SplitConfig{}, "gvisor", "", "")
		if err != nil {
			t.Fatalf("build %s: %v", mode, err)
		}
		var cfg struct {
			Inbounds []struct {
				Type          string `json:"type"`
				InterfaceName string `json:"interface_name"`
			} `json:"inbounds"`
		}
		if err := json.Unmarshal(data, &cfg); err != nil {
			t.Fatalf("json: %v", err)
		}
		found := false
		for _, in := range cfg.Inbounds {
			if in.Type == "tun" {
				found = true
				if in.InterfaceName != "JBVPN4" {
					t.Errorf("режим %s: имя адаптера %q, ожидалось JBVPN4", mode, in.InterfaceName)
				}
			}
		}
		if !found {
			t.Errorf("режим %s: в конфиге нет TUN-входящего", mode)
		}
	}

	SetTunInterfaceName("  ")
	if TunInterfaceName() != "JBVPN4" {
		t.Errorf("пустое имя не должно сбрасывать выбор, получено %q", TunInterfaceName())
	}
}
