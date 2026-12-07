package main

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"
)

// Проверка «настоящего» TUN.
//
// Запрос через локальный SOCKS доказывает только, что ядро живо и узел
// отвечает. Он ничего не говорит о том, попадает ли в туннель трафик самой
// системы: если ядро создало адаптер без адреса, без маршрута по умолчанию
// и без DNS, SOCKS-проверка всё равно зелёная, а браузер и все программы
// сидят без интернета. Именно так выглядел баг 1.6.6 на ядре 26.3.27, где
// поля gateway/dns/autoSystemRoutingTable ещё не поддерживались.
//
// Поэтому в режиме VPN дополнительно проверяем три вещи:
//  1. адаптеру JBVPN выдан адрес шлюза 172.19.0.1;
//  2. в таблице маршрутов есть маршрут по умолчанию через этот шлюз;
//  3. прямой (без прокси) запрос из системы действительно проходит.
func tunSystemPath() error {
	if err := tunAdapterAddress(); err != nil {
		return err
	}
	if err := tunDefaultRoute(); err != nil {
		return err
	}
	if err := directRequest(); err != nil {
		return fmt.Errorf("трафик системы не проходит (%v)", err)
	}
	return nil
}

// tunAdapterAddress — есть ли у адаптера адрес из нашей подсети.
func tunAdapterAddress() error {
	out, err := runHiddenOut("netsh", "interface", "ipv4", "show", "addresses", "name=JBVPN")
	text := out
	if err != nil && !strings.Contains(text, "172.19.0.1") {
		return fmt.Errorf("адаптер JBVPN не найден")
	}
	if !strings.Contains(text, "172.19.0.1") {
		return fmt.Errorf("адаптер JBVPN без адреса 172.19.0.1 — трафик в него не пойдёт")
	}
	return nil
}

// tunDefaultRoute — уходит ли 0.0.0.0/0 через шлюз туннеля. Вывод route
// локализован, но строки маршрутов состоят из адресов, поэтому проверка
// по IP работает на любой локали Windows.
//
// Важно: маршрут в TUN бывает двух видов. Если шлюз прописан явно, в третьей
// колонке стоит 172.19.0.1. Но ядро (и Windows при auto_route) чаще ставит
// маршрут «на интерфейс»: третья колонка — On-link, а адрес интерфейса
// 172.19.0.1 стоит в четвёртой. Раньше проверялась только первая форма,
// поэтому живой туннель считался ненастроенным, поверх него добавлялся
// второй маршрут — и трафик начинал петлять.
func tunDefaultRoute() error {
	lines, err := defaultRouteLines()
	if err != nil {
		return err
	}
	for _, f := range lines {
		if f[2] == tunGateway || (len(f) > 3 && f[3] == tunGateway) {
			return nil
		}
	}
	return fmt.Errorf("маршрут по умолчанию не переведён в туннель")
}

// defaultRouteLines отдаёт разобранные строки маршрутов по умолчанию.
func defaultRouteLines() ([][]string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	out, err := runHiddenOutCtx(ctx, "route", "print", "-4")
	if err != nil && len(out) == 0 {
		return nil, fmt.Errorf("не удалось прочитать таблицу маршрутов: %v", err)
	}
	var res [][]string
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.Fields(line)
		if len(f) >= 3 && f[0] == "0.0.0.0" && f[1] == "0.0.0.0" {
			res = append(res, f)
		}
	}
	return res, nil
}

// defaultRoutesText — компактная выжимка для журнала: какие маршруты по
// умолчанию сейчас в системе и через что они идут.
func defaultRoutesText() string {
	lines, err := defaultRouteLines()
	if err != nil {
		return err.Error()
	}
	if len(lines) == 0 {
		return "маршрутов по умолчанию нет"
	}
	parts := make([]string, 0, len(lines))
	for _, f := range lines {
		gw := f[2]
		iface := ""
		if len(f) > 3 {
			iface = f[3]
		}
		parts = append(parts, fmt.Sprintf("%s→%s", gw, iface))
	}
	return strings.Join(parts, ", ")
}

// directRequest — запрос мимо прокси: так система и приложения ходят в сеть
// при включённом TUN.
func directRequest() error {
	tr := &http.Transport{
		Proxy:               nil,
		DialContext:         (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
		TLSHandshakeTimeout: 5 * time.Second,
	}
	c := &http.Client{Transport: tr, Timeout: 7 * time.Second}
	var last error
	for _, u := range []string{"https://cp.cloudflare.com/generate_204", "https://ya.ru/"} {
		resp, err := c.Get(u)
		if err != nil {
			last = err
			continue
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if resp.StatusCode > 0 && resp.StatusCode < 400 {
			return nil
		}
		last = fmt.Errorf("%s: код %d", u, resp.StatusCode)
	}
	if last == nil {
		last = fmt.Errorf("нет ответа")
	}
	return last
}
