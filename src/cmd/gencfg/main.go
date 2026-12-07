package main

import (
	"fmt"
	"os"

	"jbvpn/win/internal/core"
)

func main() {
	link := os.Args[1]
	mode := core.ModeTun
	if len(os.Args) > 2 {
		mode = os.Args[2]
	}
	v, err := core.ParseVLESS(link)
	if err != nil {
		fmt.Fprintln(os.Stderr, "parse:", err)
		os.Exit(1)
	}
	ip := core.ResolveHost(v.Host)
	b, err := core.BuildXray(v, mode, ip)
	if err != nil {
		fmt.Fprintln(os.Stderr, "build:", err)
		os.Exit(1)
	}
	os.Stdout.Write(b)
}
