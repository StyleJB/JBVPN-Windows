package main

import (
	"fmt"
	"os"

	"jbvpn/win/internal/core"
)

func main() {
	link := os.Args[1]
	out := os.Args[2]
	v, err := core.ParseVLESS(link)
	if err != nil {
		fmt.Println("parse:", err)
		os.Exit(1)
	}
	ip := core.ResolveHost(v.Host)
	xcfg, err := core.BuildXray(v, core.ModeProxy, ip)
	if err != nil {
		fmt.Println("xray:", err)
		os.Exit(1)
	}
	os.WriteFile(out+"/xray.json", xcfg, 0o644)
	sb, err := core.BuildSingBoxChainedStack(core.ModeProxy, &core.SplitConfig{}, "system", "", "")
	if err != nil {
		fmt.Println("sb:", err)
		os.Exit(1)
	}
	os.WriteFile(out+"/sb.json", sb, 0o644)
	fmt.Println("ok", v.Host, ip, v.Port, v.SNI, v.Flow)
}
