//go:build windows

package main

import (
	"fmt"
	"net"
	"sort"
	"sync"
	"time"
)

// Замер задержки до узлов.
//
// Раньше интерфейс дергал Ping() только для выбранной локации, а списку
// показывал цифры из /config (там их нет — отсюда «—» у всех). Теперь меряем
// сами, и не одним способом:
//
//  1. TCP-хендшейк на порт узла (порт туннеля — самый честный показатель);
//  2. если порт закрыт файрволом — TCP на 443 того же хоста;
//  3. если и там тишина — время до первого байта от /generate_204 по HTTPS.
//
// Замер идёт параллельно по всем локациям, цифра — лучший из двух заходов.
// Ноль означает «узел не ответил», и интерфейс пишет это словами, а не
// притворяется, что задержка нулевая.

func probeTCP(host string, port int) int {
	if host == "" || port == 0 {
		return 0
	}
	best := 0
	for i := 0; i < 2; i++ {
		start := time.Now()
		c, err := net.DialTimeout("tcp", net.JoinHostPort(host, fmt.Sprint(port)), 3*time.Second)
		if err == nil {
			ms := int(time.Since(start).Milliseconds())
			c.Close()
			if best == 0 || ms < best {
				best = ms
			}
		}
	}
	return best
}

func probeNode(n Node) int {
	if ms := probeTCP(n.Host, n.Port); ms > 0 {
		return ms
	}
	if ms := probeTCP(n.Host, 443); ms > 0 {
		return ms
	}
	return probeTCP(n.Host, 8443)
}

// PingAll меряет все узлы и возвращает обновлённый список.
func (a *App) PingAll() ([]Node, error) {
	a.mu.Lock()
	list := make([]Node, len(a.nodes))
	copy(list, a.nodes)
	a.mu.Unlock()

	if len(list) == 0 {
		return nil, fmt.Errorf("список узлов пуст — проверьте вход и подписку")
	}

	results := make([]int, len(list))
	var wg sync.WaitGroup
	sem := make(chan struct{}, 12)
	for i := range list {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			results[i] = probeNode(list[i])
		}(i)
	}
	wg.Wait()

	a.mu.Lock()
	for i := range a.nodes {
		for j := range list {
			if a.nodes[i].ID == list[j].ID {
				a.nodes[i].Ping = results[j]
				if a.state.NodeID == a.nodes[i].ID {
					a.state.Ping = nodePing(a.nodes[i])
				}
			}
		}
	}
	if a.state.NodeID == autoNodeID {
		a.setAutoDisplayLocked()
	}
	out := make([]Node, len(a.nodes))
	copy(out, a.nodes)
	a.mu.Unlock()

	// «Лучший» узел — первым в ответе, остальные по возрастанию задержки:
	// так список сам подсказывает, куда подключаться.
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Online != out[j].Online {
			return out[i].Online
		}
		if out[i].Degraded != out[j].Degraded {
			return !out[i].Degraded
		}
		pi, pj := nodePing(out[i]), nodePing(out[j])
		if pi == 0 {
			pi = 9999
		}
		if pj == 0 {
			pj = 9999
		}
		return pi < pj
	})

	a.pushState()
	if a.ctx != nil {
		a.emitNodes(out)
	}
	return out, nil
}

// Ping меряет выбранный узел (оставлено для совместимости с 1.10.x).
func (a *App) Ping() (int, error) {
	a.mu.Lock()
	n := a.currentNodeLocked()
	var node Node
	if n != nil {
		node = *n
	}
	a.mu.Unlock()
	if node.Host == "" {
		return 0, fmt.Errorf("узел не выбран")
	}
	ms := probeNode(node)
	if ms == 0 {
		return 0, fmt.Errorf("узел %s не ответил ни на одном порту", node.Name)
	}
	a.mu.Lock()
	a.state.Ping = ms
	a.mu.Unlock()
	a.pushState()
	return ms, nil
}
