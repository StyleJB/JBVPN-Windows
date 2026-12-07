package main

import (
	"crypto/sha256"
	"encoding/hex"
	"net"
	"os"
	"strings"

	"golang.org/x/sys/windows/registry"
)

// deviceFingerprint — стабильный отпечаток этого ПК.
//
// Основной источник — MachineGuid из реестра: он не меняется при переустановке
// программы, обновлении и смене IP. Резервный вариант — имя компьютера и MAC
// первого физического адаптера (на случай, если ключ реестра недоступен).
// Отпечаток не содержит персональных данных в открытом виде: только хеш.
func deviceFingerprint() string {
	raw := ""
	if k, err := registry.OpenKey(registry.LOCAL_MACHINE,
		`SOFTWARE\Microsoft\Cryptography`,
		registry.QUERY_VALUE|registry.WOW64_64KEY); err == nil {
		if v, _, err := k.GetStringValue("MachineGuid"); err == nil {
			raw = strings.TrimSpace(v)
		}
		k.Close()
	}
	if raw == "" {
		host, _ := os.Hostname()
		mac := ""
		if ifs, err := net.Interfaces(); err == nil {
			for _, i := range ifs {
				if i.Flags&net.FlagLoopback != 0 || len(i.HardwareAddr) < 6 {
					continue
				}
				mac = i.HardwareAddr.String()
				break
			}
		}
		raw = host + "|" + mac
	}
	sum := sha256.Sum256([]byte("jbvpn-win|" + raw))
	return "win-" + hex.EncodeToString(sum[:16])
}
