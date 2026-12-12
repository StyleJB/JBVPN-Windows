package core

import (
	"encoding/json"
	"testing"
)

func testLinks(t *testing.T) []*VLESS {
	t.Helper()
	raw := []string{
		"vless://11111111-1111-1111-1111-111111111111@s1.example.com:443?encryption=none&security=reality&sni=www.microsoft.com&fp=chrome&pbk=abc&sid=01&type=tcp&flow=xtls-rprx-vision#s1",
		"vless://11111111-1111-1111-1111-111111111111@s2.example.com:8443?encryption=none&security=reality&sni=www.alza.cz&fp=chrome&pbk=def&sid=02&type=tcp&flow=xtls-rprx-vision#s2",
		"vless://11111111-1111-1111-1111-111111111111@wss.example.com:443?encryption=none&security=tls&sni=wss.example.com&fp=chrome&type=ws&host=wss.example.com&path=%2Fws#s3",
		"vless://11111111-1111-1111-1111-111111111111@wss4.example.com:443?encryption=none&security=tls&sni=wss4.example.com&fp=chrome&type=ws&host=wss4.example.com&path=%2Fws#s4",
	}
	out := make([]*VLESS, 0, len(raw))
	for _, link := range raw {
		v, err := ParseVLESS(link)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, v)
	}
	return out
}

func TestBuildXrayMultiHasBalancer(t *testing.T) {
	cfg, err := BuildXrayMulti(testLinks(t), ModeProxy, []string{"1.1.1.1", "2.2.2.2", "3.3.3.3", "4.4.4.4"}, 7)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(cfg, &doc); err != nil {
		t.Fatal(err)
	}
	obs, ok := doc["observatory"].(map[string]any)
	if !ok {
		t.Fatal("нет observatory")
	}
	if obs["probeInterval"] != "7s" {
		t.Fatalf("probeInterval=%v", obs["probeInterval"])
	}
	routing := doc["routing"].(map[string]any)
	bals := routing["balancers"].([]any)
	bal := bals[0].(map[string]any)
	if bal["tag"] != "auto" {
		t.Fatalf("balancer tag=%v", bal["tag"])
	}
	if bal["fallbackTag"] != "node-1" {
		t.Fatalf("fallbackTag=%v", bal["fallbackTag"])
	}
	strategy := bal["strategy"].(map[string]any)
	if strategy["type"] != "leastPing" {
		t.Fatalf("strategy=%v", strategy["type"])
	}
	outbounds := doc["outbounds"].([]any)
	nodeCount := 0
	for _, o := range outbounds {
		tag, _ := o.(map[string]any)["tag"].(string)
		if len(tag) >= 5 && tag[:5] == "node-" {
			nodeCount++
		}
	}
	if nodeCount != 4 {
		t.Fatalf("node outbounds=%d", nodeCount)
	}
	rules := routing["rules"].([]any)
	last := rules[len(rules)-1].(map[string]any)
	if last["balancerTag"] != "auto" {
		t.Fatalf("последнее правило не направлено в balancer: %v", last)
	}
}

func TestBuildSingBoxMultiExcludesAllNodes(t *testing.T) {
	ips := []string{"1.1.1.1", "2.2.2.2", "3.3.3.3", "4.4.4.4"}
	hosts := []string{"s1.example.com", "s2.example.com", "wss.example.com", "wss4.example.com"}
	cfg, err := BuildSingBoxChainedStackMulti(ModeTun, &SplitConfig{}, "system", ips, hosts)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(cfg, &doc); err != nil {
		t.Fatal(err)
	}
	var tun map[string]any
	for _, in := range doc["inbounds"].([]any) {
		m := in.(map[string]any)
		if m["type"] == "tun" {
			tun = m
			break
		}
	}
	if tun == nil {
		t.Fatal("нет TUN inbound")
	}
	excl, _ := tun["route_exclude_address"].([]any)
	if len(excl) != len(ips) {
		t.Fatalf("route_exclude_address=%v", excl)
	}
}
