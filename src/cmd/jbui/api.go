//go:build windows

package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// Тот же control-plane, что у основного клиента, Android и кабинета.
// Порядок: основной .ru, затем независимые .online и art.jbvpn.ru.
const apiBase = "https://jbvpn.ru/app/v1"

var apiBases = []string{
	apiBase,
	"https://jbvpn.online/app/v1",
	"https://art.jbvpn.ru/app/v1",
}

type Account struct {
	ID    string `json:"id"`
	Email string `json:"email"`
}

type Subscription struct {
	Status    string `json:"status"`
	ExpiresAt int64  `json:"expires_at"`
	DaysLeft  int    `json:"days_left"`
}

func (s *Subscription) Active() bool {
	return s != nil && s.Status == "active" && s.ExpiresAt > time.Now().Unix()
}

type Server struct {
	ID       string  `json:"id"`
	Name     string  `json:"name"`
	Host     string  `json:"host"`
	Port     int     `json:"port"`
	Protocol string  `json:"protocol"`
	Kind     string  `json:"kind"`
	Enabled  bool    `json:"enabled"`
	Online   bool    `json:"online"`
	Clients  int     `json:"clients"`
	Primary  bool    `json:"primary"`
	Vless    *string `json:"vless"`
	VlessWS  *string `json:"vless_ws"`
	// ExitIP — публичный адрес узла (кабинет отдаёт его в exit_ip). Нужен,
	// чтобы проверять выход трафика по настоящему адресу, а не по DNS.
	ExitIP string `json:"exit_ip"`
	// Здоровье узла от сервера (vpncore/app_api.py): задержка и потери с billing.
	// Degraded = узел отвечает, но канал плохой (высокая задержка/потери);
	// авто-режим обходит такие узлы, пока есть живые.
	LatencyMS int     `json:"latency_ms"`
	LossPct   float64 `json:"loss_pct"`
	Degraded  bool    `json:"degraded"`
}

type AppConfig struct {
	Account      *Account      `json:"account"`
	Subscription *Subscription `json:"subscription"`
	Servers      []Server      `json:"servers"`
	HasKey       bool          `json:"has_key"`
}

// ActiveTunnel — серверная сессия устройства (Redis lease).
type ActiveTunnel struct {
	DeviceID string `json:"device_id"`
	Node     string `json:"node"`
	App      string `json:"app"`
	IP       string `json:"ip"`
	TS       int64  `json:"ts"`
	TTL      int    `json:"ttl"`
}

// DeviceSlot — слот устройства в аккаунте.
type DeviceSlot struct {
	ID           int           `json:"id"`
	Slot         int           `json:"slot"`
	Label        string        `json:"label"`
	Kind         string        `json:"kind"`
	Code         string        `json:"code"`
	Node         string        `json:"node"`
	Status       string        `json:"status"`
	Main         bool          `json:"main"`
	Issued       bool          `json:"issued"`
	LastIssuedAt int64         `json:"last_issued_at"`
	ActiveTunnel *ActiveTunnel `json:"active_tunnel"`
	Current      bool          `json:"current"`
}

// DevicesInfo — слоты аккаунта вместе с лимитом тарифа.
type DevicesInfo struct {
	Limit   int          `json:"limit"`
	Used    int          `json:"used"`
	Total   int          `json:"total"`
	Devices []DeviceSlot `json:"devices"`
}

type apiError struct {
	Code   string
	Detail string
}

func (e *apiError) Error() string {
	if e.Detail != "" {
		return e.Detail
	}
	switch e.Code {
	case "unauthorized", "session_expired":
		return "Сессия истекла — войдите заново"
	case "no_key":
		return "Ключ не выдан. Получите его в личном кабинете"
	case "bad_credentials":
		return "Неверная почта или пароль"
	case "email_not_verified":
		return "Почта не подтверждена — введите код из письма"
	case "email_taken":
		return "Такая почта уже зарегистрирована — войдите или сбросьте пароль"
	case "weak_password":
		return "Пароль слишком короткий — нужно не меньше 8 символов"
	case "bad_email":
		return "Проверьте адрес почты"
	case "rate_limited":
		return "Слишком часто — подождите минуту и попробуйте снова"
	case "bad_code":
		return "Код не подошёл — проверьте письмо"
	case "code_expired":
		return "Код устарел — запросите новый"
	case "no_code":
		return "Код не запрашивался — нажмите «Отправить код»"
	case "too_many_attempts":
		return "Слишком много попыток — запросите новый код"
	case "not_found":
		return "Аккаунт с такой почтой не найден"
	case "mail_not_configured":
		return "Отправка писем временно недоступна — войдите по паролю или через Telegram"
	default:
		return "Ошибка сервера (" + e.Code + ")"
	}
}

type API struct {
	token string
	fp    string
	http  *http.Client
}

func NewAPI() *API {
	return &API{fp: deviceFP(), http: &http.Client{Timeout: 25 * time.Second}}
}

func (a *API) WithToken(t string) *API {
	a.token = t
	return a
}

func (a *API) call(method, path string, auth bool) (map[string]json.RawMessage, error) {
	return a.do(method, path, nil, auth)
}

func (a *API) do(method, path string, body any, auth bool) (map[string]json.RawMessage, error) {
	var bodyBytes []byte
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		bodyBytes = raw
	}

	var resp *http.Response
	var lastErr error
	for _, base := range apiBases {
		var rdr io.Reader
		if bodyBytes != nil {
			rdr = strings.NewReader(string(bodyBytes))
		}
		req, err := http.NewRequest(method, base+path, rdr)
		if err != nil {
			return nil, err
		}
		req.Header.Set("User-Agent", "JBVpn-Windows/"+appVersion)
		req.Header.Set("Accept", "application/json")
		if a.fp != "" {
			// Без этого /config отдавал ключ первого слота аккаунта, и Windows
			// с Android подключались одним UUID. Заголовок выбирает ключ этого ПК.
			req.Header.Set("X-JB-Device-FP", a.fp)
		}
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if auth && a.token != "" {
			req.Header.Set("Authorization", "Bearer "+a.token)
		}
		resp, err = a.http.Do(req)
		if err != nil {
			lastErr = err
			resp = nil
			continue
		}
		if resp.StatusCode >= 500 {
			code := resp.StatusCode
			resp.Body.Close()
			resp = nil
			lastErr = fmt.Errorf("HTTP %d", code)
			continue
		}
		break
	}
	if resp == nil {
		return nil, fmt.Errorf("нет связи с сервером (%v)", lastErr)
	}
	defer resp.Body.Close()

	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var env map[string]json.RawMessage
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &env); err != nil {
			return nil, fmt.Errorf("некорректный ответ сервера (HTTP %d)", resp.StatusCode)
		}
	}
	if env == nil {
		env = map[string]json.RawMessage{}
	}
	var ok bool
	if v, has := env["ok"]; has {
		_ = json.Unmarshal(v, &ok)
	}
	if !ok || resp.StatusCode >= 400 {
		e := &apiError{Code: "server_error"}
		if v, has := env["error"]; has {
			_ = json.Unmarshal(v, &e.Code)
		}
		if v, has := env["detail"]; has {
			_ = json.Unmarshal(v, &e.Detail)
		}
		return nil, e
	}
	return env, nil
}

func decodeInto[T any](env map[string]json.RawMessage, key string, dst *T) {
	if v, has := env[key]; has && len(v) > 0 && string(v) != "null" {
		_ = json.Unmarshal(v, dst)
	}
}

// DeviceAuto закрепляет этот ПК за отдельным слотом тарифа. Без него
// /config с отпечатком мог не найти устройство и отдать первый ключ аккаунта.
func (a *API) DeviceAuto() (map[string]json.RawMessage, error) {
	return a.do("POST", "/device/auto", map[string]any{
		"fp":     a.fp,
		"kind":   "app",
		"client": sessionApp,
		"brand":  "Windows",
		"model":  "PC",
		"os":     "Windows",
	}, true)
}

// SendReport отправляет диагностику в поддержку через наш API. Работает без
// Telegram: отчёт сохраняется на сервере и уходит в чат поддержки.
func (a *API) SendReport(body map[string]any) (int, error) {
	env, err := a.do("POST", "/report", body, true)
	if err != nil {
		return 0, err
	}
	var id int
	decodeInto(env, "report_id", &id)
	return id, nil
}

// Devices — слоты аккаунта и их активные туннели.
func (a *API) Devices() (*DevicesInfo, error) {
	env, err := a.call("GET", "/devices", true)
	if err != nil {
		return nil, err
	}
	info := &DevicesInfo{}
	decodeInto(env, "limit", &info.Limit)
	decodeInto(env, "used", &info.Used)
	decodeInto(env, "total", &info.Total)
	decodeInto(env, "devices", &info.Devices)
	return info, nil
}

// EvictDevice завершает VPN-сессию конкретного слота.
func (a *API) EvictDevice(code string) error {
	_, err := a.do("POST", "/session/evict",
		map[string]any{"device_code": strings.TrimSpace(code)}, true)
	return err
}

func (a *API) Config() (*AppConfig, error) {
	env, err := a.call("GET", "/config", true)
	if err != nil {
		return nil, err
	}
	var cfg AppConfig
	decodeInto(env, "account", &cfg.Account)
	decodeInto(env, "subscription", &cfg.Subscription)
	decodeInto(env, "servers", &cfg.Servers)
	decodeInto(env, "has_key", &cfg.HasKey)
	return &cfg, nil
}

// ---------- сессии «1 ключ = 1 приложение» ----------

func (a *API) sessionArgs(uuid, hwid, app, node, proto string) map[string]any {
	return map[string]any{
		"uuid":  strings.TrimSpace(uuid),
		"hwid":  strings.TrimSpace(hwid),
		"fp":    a.fp,
		"app":   app,
		"node":  node,
		"proto": proto,
	}
}

func (a *API) SessionClaim(uuid, hwid, app, node, proto string) (busy, enforced bool, err error) {
	env, err := a.do("POST", "/session/claim", a.sessionArgs(uuid, hwid, app, node, proto), true)
	if err != nil {
		return false, false, err
	}
	decodeInto(env, "busy", &busy)
	decodeInto(env, "enforce", &enforced)
	return busy, enforced, nil
}

func (a *API) SessionHeartbeat(uuid, hwid, app, node, proto string) (busy, enforced bool, err error) {
	env, err := a.do("POST", "/session/heartbeat", a.sessionArgs(uuid, hwid, app, node, proto), true)
	if err != nil {
		return false, false, err
	}
	decodeInto(env, "busy", &busy)
	decodeInto(env, "enforce", &enforced)
	return busy, enforced, nil
}

func (a *API) SessionRelease(uuid, hwid, app string) error {
	_, err := a.do("POST", "/session/release", map[string]any{
		"uuid": strings.TrimSpace(uuid), "hwid": strings.TrimSpace(hwid), "app": app,
	}, true)
	return err
}

// ---------- вход в личный кабинет ----------

// Login меняет почту и пароль на токен сессии (тот же аккаунт, что на сайте
// и в Telegram-боте).
func (a *API) Login(email, password string) (string, string, error) {
	env, err := a.do("POST", "/login", map[string]any{
		"email": strings.TrimSpace(email), "password": password,
	}, false)
	if err != nil {
		return "", "", err
	}
	return tokenFrom(env)
}

// VerifyEmail подтверждает почту кодом из письма и сразу отдаёт токен.
func (a *API) VerifyEmail(email, code string) (string, string, error) {
	env, err := a.do("POST", "/verify", map[string]any{
		"email": strings.TrimSpace(email), "code": strings.TrimSpace(code),
	}, false)
	if err != nil {
		return "", "", err
	}
	return tokenFrom(env)
}

// Register создаёт аккаунт. needVerify — нужно подтвердить почту кодом.
func (a *API) Register(email, password string) (bool, error) {
	env, err := a.do("POST", "/register", map[string]any{
		"email": strings.TrimSpace(email), "password": password,
	}, false)
	if err != nil {
		return false, err
	}
	var need bool
	decodeInto(env, "need_verify", &need)
	// Почта не требуется (SMTP выключен) — токен пришёл сразу.
	if t, e, err := tokenFrom(env); err == nil && t != "" {
		_ = SaveSession(t, e)
		return false, nil
	}
	return need, nil
}

// ResendCode просит новый код подтверждения почты.
func (a *API) ResendCode(email string) error {
	_, err := a.do("POST", "/verify/resend", map[string]any{"email": strings.TrimSpace(email)}, false)
	return err
}

// ResetRequest просит письмо со ссылкой на смену пароля.
// Код в письме не используется: сервер присылает ссылку /cabinet.html?reset=…,
// пароль задаётся в браузере — так одинаково работает и в клиенте, и на сайте.
func (a *API) ResetRequest(email string) error {
	_, err := a.do("POST", "/password/forgot", map[string]any{"email": strings.TrimSpace(email)}, false)
	return err
}

// tokenFrom достаёт token и email из ответа /login, /verify, /register.
func tokenFrom(env map[string]json.RawMessage) (string, string, error) {
	var token, email string
	decodeInto(env, "token", &token)
	var acc Account
	decodeInto(env, "account", &acc)
	email = acc.Email
	if token == "" {
		return "", "", &apiError{Code: "server_error", Detail: "сервер не вернул сессию"}
	}
	return token, email, nil
}
