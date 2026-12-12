package main

import (
	"strings"
	"testing"
)

func TestRedactDiagHidesInfrastructure(t *testing.T) {
	in := "узел 1.2.3.4:8443\n" +
		"2026-12-12 07:39:56 hasKey=false\n" +
		"vless://11111111-1111-1111-1111-111111111111@host:443?x=1#n\n" +
		"token=abc password=secret id=11111111-1111-1111-1111-111111111111\n" +
		"ipv6 2001:db8::1"
	out := redactDiag(in)
	for _, bad := range []string{
		"1.2.3.4", "11111111-1111", "token=abc", "password=secret", "vless://", "2001:db8",
	} {
		if strings.Contains(out, bad) {
			t.Fatalf("в обезличенном отчёте осталось %q:\n%s", bad, out)
		}
	}
	if !strings.Contains(out, "07:39:56") || !strings.Contains(out, "hasKey=false") {
		t.Fatalf("время/флаг повреждены:\n%s", out)
	}
}

func TestMaskEmail(t *testing.T) {
	if got := maskEmail("user@example.com"); got != "u***@example.com" {
		t.Fatalf("maskEmail=%q", got)
	}
}
