package main

import (
	"fmt"
	"os"
	"strings"

	"jbvpn/win/internal/core"
)

// Тестовый драйвер: печатает конфиг sing-box в stdout (для sing-box check).
//
//	sbcheck <vless-ссылка> [tun|proxy] [exclude|include] [chain]
func main() {
	chain := false
	args := []string{}
	for _, a := range os.Args[1:] {
		if a == "chain" {
			chain = true
			continue
		}
		args = append(args, a)
	}
	mode := "tun"
	if len(args) > 1 {
		mode = args[1]
	}
	smode := "exclude"
	enabled := false
	if len(args) > 2 {
		smode = args[2]
		enabled = true
	}
	exes := []string{`C:\Program Files\qBittorrent\qbittorrent.exe`}
	if v := os.Getenv("SB_EXES"); v != "" {
		exes = strings.Split(v, ",")
	}
	sp := &core.SplitConfig{Enabled: enabled, Mode: smode,
		Exes:       exes,
		BlockIPv6:  os.Getenv("SB_V6") == "1",
		KillSwitch: os.Getenv("SB_KS") == "1"}

	var (
		b   []byte
		err error
	)
	stack := os.Getenv("SB_STACK")
	if stack == "" {
		stack = "system"
	}
	if chain {
		b, err = core.BuildSingBoxChainedStack(mode, sp, stack, "", "")
	} else {
		v, e := core.ParseVLESS(args[0])
		if e != nil {
			fmt.Println("parse:", e)
			os.Exit(1)
		}
		b, err = core.BuildSingBox(v, mode, "", sp)
	}
	if err != nil {
		fmt.Println("build:", err)
		os.Exit(1)
	}
	os.MkdirAll("/tmp/sbcheck", 0o755)
	os.WriteFile("/tmp/sbcheck/out.json", b, 0o644)
	os.Stdout.Write(b)
}
