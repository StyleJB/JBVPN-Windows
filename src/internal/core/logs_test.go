package core

import "testing"

func TestLogNoise(t *testing.T) {
	noise := []string{
		"2026/10/22 10:59:43.147979 [Info] proxy/tun: processing connection from 127.0.0.1:57760",
		"2026/10/22 10:59:43.148644 [Info] tun: accepted udp:169.254.255.255:137 [tun -> direct]",
		"2026/10/22 10:59:43.149021 [Info] app/dispatcher: taking detour [direct] for [udp:169.254.255.255:138]",
		"2026/10/22 10:59:43.150271 [Info] transport/internet/udp: connection opened to 169.254.255.255:137 with local addr 0.0.0.0:0",
		"2026/10/22 10:59:43.151001 [Debug] app/proxyman/inbound: connection accepted",
	}
	for _, l := range noise {
		if !LogNoise(l) {
			t.Errorf("не распознан шум: %s", l)
		}
	}
	keep := []string{
		"2026/10/22 10:59:43.147979 [Warning] core: Xray 26.3.27 started",
		"2026/10/22 11:30:45.000001 [Error] app/proxyman/inbound: failed to listen udp 0.0.0.0:0: bind: system lacked sufficient buffer space or because a queue was full",
		"2026/10/22 11:30:45.000002 === JB VPN 1.6.3: старт (arch=amd64)",
	}
	for _, l := range keep {
		if LogNoise(l) {
			t.Errorf("потеряна важная строка: %s", l)
		}
	}
}

func TestLookFailure(t *testing.T) {
	bad := []string{
		"Failed to start: main: failed to create server > Success.",
		"[Error] failed to listen udp 0.0.0.0:10808: bind: ...",
		"[Error] listen udp 0.0.0.0:0: bind: An operation on a socket could not be performed because the system lacked sufficient buffer space or because a queue was full. 10055",
		"[Error] failed to load config: unexpected EOF",
	}
	for _, l := range bad {
		if !LookFailure(l) {
			t.Errorf("не распознана ошибка: %s", l)
		}
	}
	if LookFailure("Xray 26.3.27 started") {
		t.Error("ложное срабатывание на нормальной строке")
	}
}
