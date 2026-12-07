package core

import "strings"

// LogNoise сообщает, что строка журнала ядра — рутинный шум (каждое
// соединение, каждый UDP-пакет). При включённом туннеле таких строк десятки
// тысяч в минуту: app.log раздувался до 90 МБ, а система упиралась в
// нехватку буферов сокетов (WSAENOBUFS). Предупреждения и ошибки шумом не
// считаются — они остаются в журнале.
func LogNoise(line string) bool {
	if strings.Contains(line, "[Warning]") || strings.Contains(line, "[Error]") {
		return false
	}
	if strings.Contains(line, "[Info]") || strings.Contains(line, "[Debug]") {
		return true
	}
	for _, m := range []string{
		// sing-box пишет уровень в квадратных скобках: [1234] INFO ...
		"] INFO ", "] DEBUG ", "] TRACE ",
		"[tun -> ", "accepted udp:", "accepted tcp:",
		"proxy/tun: processing", "taking detour", "connection opened to",
		// Wintun на исправном запуске тоже пишет «open interface take too
		// much time» — это предупреждение, а не ошибка, и пугало людей.
		"open interface take too much time",
	} {
		if strings.Contains(line, m) {
			return true
		}
	}
	return false
}

// LookFailure — признаки того, что ядро не поднимется: отказ слушать порт,
// отказ создать TUN, ошибка конфигурации, нехватка буферов сокетов.
func LookFailure(line string) bool {
	for _, m := range []string{
		"Failed to start", "failed to listen", "failed to create server",
		"failed to load config", "Failed to register rings",
		"insufficient buffer space", "WSAENOBUFS", "10055",
		// sing-box (режим раздельного туннелирования): фатальные строки
		// начинаются с уровня FATAL/ERROR и «start service».
		"FATAL[", "ERROR[", "start service:", "create service:",
		"initialize inbound", "initialize outbound", "decode config",
	} {
		if strings.Contains(line, m) {
			return true
		}
	}
	return false
}
