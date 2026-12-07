package main

import (
	"fmt"
	"os"

	"jbvpn/win/internal/core"
)

func main() {
	b, err := os.ReadFile(os.Args[1])
	if err != nil { panic(err) }
	v, err := core.ParseVLESS(string(b))
	if err != nil { fmt.Fprintln(os.Stderr, "parse:", err); os.Exit(1) }
	out, err := core.BuildXray(v, core.ModeProxy, core.ResolveHost(v.Host))
	if err != nil { fmt.Fprintln(os.Stderr, "build:", err); os.Exit(1) }
	os.Stdout.Write(out)
}
