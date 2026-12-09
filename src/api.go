package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

// Базовые адреса control-plane. Тот же backend, что у Android-приложения и кабинета.
// Порядок: основной .ru, затем независимые .online и art.jbvpn.ru — если один
// домен или его IP недоступен, клиент пробует следующий.
const apiBase = "https://jbvpn.ru/app/v1"

var apiBases = []string{
	apiBase,
	"https://jbvpn.online/app/v1",
	"https://art.jbvpn.ru/app/v1",
}

type APIError struct {
	Code   string
	Detail string
	// URL — ссылка на кабинет (assign_url), которую сервер отдаёт вместе с
	// ошибкой: например, когда все файлы тарифа заняты и программе нужно
	// назначить один из них.
	URL string
}

func (e *APIError) Error() string {
	if e.Detail != "" {
		return e.Detail
	}
	return e.Code
}

// Human — текст ошибки для пользователя.
func (e *APIError) Human() string {
	switch e.Code {
	case "bad_credentials":
		return "Неверный email или пароль"
	case "bad_email":
		return "Некорректный email"
	case "weak_password":
		return "Слишком простой пароль (минимум 6 символов)"
	case "email_taken":
		return "Такой email уже зарегистрирован"
	case "unauthorized":
		return "Сессия истекла — войдите заново"
	case "no_key":
		return "Ключ не выдан. Получите его в личном кабинете"
	case "not_found":
		return "Сервер не найден"
	default:
		if e.Detail != "" {
			return e.Detail
		}
		return "Ошибка сервера (" + e.Code + ")"
	}
}

type Account struct {
	ID    string `json:"id"`
	Email string `json:"email"`
}

type Subscription struct {
	Status    string `json:"status"`
	ExpiresAt int64  `json:"expires_at"`
	DaysLeft  int    `json:"days_left"`
	Devices   int    `json:"devices"`
}

func (s *Subscription) Active() bool {
	if s == nil {
		return false
	}
	return s.Status == "active" && s.ExpiresAt > time.Now().Unix()
}

type Key struct {
	Server     string  `json:"server"`
	ServerName string  `json:"server_name"`
	UUID       string  `json:"uuid"`
	Email      string  `json:"email"`
	Vless      *string `json:"vless"`
	// VlessWS — резервный транспорт VLESS+WS+TLS (через TLS-фасад, порт 443).
	// Может отсутствовать: тогда используется только Reality.
	VlessWS *string `json:"vless_ws"`
}

type Server struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Host     string `json:"host"`
	Port     int    `json:"port"`
	Protocol string `json:"protocol"`
	Enabled  bool   `json:"enabled"`
	// Ниже — служебные поля узла. Они приходят вместе со списком серверов и
	// нужны Smart Node: жив ли узел, сколько на нём клиентов, какой у него
	// внешний адрес (по нему проверяем, что трафик вышел именно через него).
	Kind      string `json:"kind"`
	ExitIP    string `json:"exit_ip"`
	Online    bool   `json:"online"`
	Clients   int    `json:"clients"`
	LatencyMS int    `json:"latency_ms"`
	Primary   bool   `json:"primary"`
	// Vless/VlessWS — ссылка узла для этого аккаунта: сервер отдаёт её сразу,
	// поэтому смена узла не требует перевыпуска ключа.
	Vless   *string `json:"vless"`
	VlessWS *string `json:"vless_ws"`
}

type AppConfig struct {
	Account      *Account      `json:"account"`
	Subscription *Subscription `json:"subscription"`
	Key          *Key          `json:"key"`
	Servers      []Server      `json:"servers"`
	HasKey       bool          `json:"has_key"`
}

// Device — устройство (слот тарифа) в личном кабинете.
type Device struct {
	ID    int    `json:"id"`
	Slot  int    `json:"slot"`
	Label string `json:"label"`
	Code  string `json:"code"`
	Kind  string `json:"kind"`
	// Main — это устройство основное в аккаунте (одно на аккаунт).
	Main bool `json:"main"`
}

// DeviceList — слоты тарифа: лимит, занято и сами устройства.
type DeviceList struct {
	Limit int      `json:"limit"`
	Used  int      `json:"used"`
	List  []Device `json:"devices"`
}

// UnmarshalJSON принимает обе формы, которые отдаёт сервер: объект
// {limit, used, devices:[...]} (ответ /device/auto) и голый массив устройств
// (ответ /devices и /devices/primary, где сервер разворачивает ответ наружу).
// Без этого список из /devices/primary приходил пустым, и строка под логином
// теряла «занято N из M» сразу после назначения основного устройства.
func (d *DeviceList) UnmarshalJSON(b []byte) error {
	var arr []Device
	if err := json.Unmarshal(b, &arr); err == nil {
		d.List = arr
		d.Used = len(arr)
		return nil
	}
	type plain DeviceList
	var p plain
	if err := json.Unmarshal(b, &p); err != nil {
		return err
	}
	*d = DeviceList(p)
	return nil
}

// DeviceReg — ответ /device/auto: устройство занимает слот автоматически.
type DeviceReg struct {
	Device  *Device    `json:"device"`
	Code    string     `json:"code"`
	Slot    int        `json:"slot"`
	Created bool       `json:"created"`
	Key     *Key       `json:"key"`
	Devices DeviceList `json:"devices"`
}

type API struct {
	Token string
	// FP — отпечаток устройства. Уходит в каждом запросе, чтобы сервер отдавал
	// ключ именно этого слота и учитывал устройство в личном кабинете.
	FP   string
	http *http.Client
}

func NewAPI() *API {
	return &API{http: &http.Client{Timeout: 25 * time.Second}}
}

func (a *API) call(method, path string, body any, auth bool) (map[string]json.RawMessage, error) {
	var bodyBytes []byte
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		bodyBytes = b
	}

	var resp *http.Response
	var lastErr error
	for _, base := range apiBases {
		var rdr io.Reader
		if bodyBytes != nil {
			rdr = bytes.NewReader(bodyBytes)
		}
		req, err := http.NewRequest(method, base+path, rdr)
		if err != nil {
			return nil, err
		}
		req.Header.Set("User-Agent", "JBVpn-Windows/"+appVersion)
		req.Header.Set("Accept", "application/json")
		if body != nil {
			req.Header.Set("Content-Type", "application/json; charset=utf-8")
		}
		if auth && a.Token != "" {
			req.Header.Set("Authorization", "Bearer "+a.Token)
		}
		if a.FP != "" {
			req.Header.Set("X-JB-Device-FP", a.FP)
		}

		resp, err = a.http.Do(req)
		if err != nil {
			// Причину пишем в текст ошибки: по одному «нет связи с сервером»
			// невозможно понять, это нет DNS, отвалился TLS или трафик уводит
			// оставшийся адаптер JBVPN (ровно этот случай был в 1.9.11).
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
		code := "server_error"
		var c string
		if v, has := env["error"]; has {
			if json.Unmarshal(v, &c) == nil && c != "" {
				code = c
			}
		}
		detail := ""
		if v, has := env["detail"]; has {
			_ = json.Unmarshal(v, &detail)
		}
		link := ""
		if v, has := env["assign_url"]; has {
			_ = json.Unmarshal(v, &link)
		}
		return nil, &APIError{Code: code, Detail: detail, URL: link}
	}
	return env, nil
}

func decode[T any](env map[string]json.RawMessage, key string, dst *T) {
	if v, has := env[key]; has && len(v) > 0 && string(v) != "null" {
		_ = json.Unmarshal(v, dst)
	}
}

func (a *API) Login(email, password string) (*Account, error) {
	env, err := a.call("POST", "/login", map[string]string{"email": email, "password": password}, false)
	if err != nil {
		return nil, err
	}
	var token string
	decode(env, "token", &token)
	if token == "" {
		return nil, errors.New("сервер не выдал токен")
	}
	a.Token = token
	var acc Account
	decode(env, "account", &acc)
	return &acc, nil
}

func (a *API) Register(email, password, ref string) (*Account, error) {
	env, err := a.call("POST", "/register", map[string]string{"email": email, "password": password, "ref": ref}, false)
	if err != nil {
		return nil, err
	}
	var token string
	decode(env, "token", &token)
	if token == "" {
		return nil, errors.New("сервер не выдал токен")
	}
	a.Token = token
	var acc Account
	decode(env, "account", &acc)
	return &acc, nil
}

func (a *API) Logout() {
	if a.Token == "" {
		return
	}
	_, _ = a.call("POST", "/logout", map[string]string{}, true)
	a.Token = ""
}

func (a *API) Config() (*AppConfig, error) {
	env, err := a.call("GET", "/config", nil, true)
	if err != nil {
		return nil, err
	}
	var cfg AppConfig
	decode(env, "account", &cfg.Account)
	decode(env, "subscription", &cfg.Subscription)
	decode(env, "key", &cfg.Key)
	decode(env, "servers", &cfg.Servers)
	decode(env, "has_key", &cfg.HasKey)
	if cfg.Key != nil && cfg.Key.Vless != nil && strings.TrimSpace(*cfg.Key.Vless) == "" {
		cfg.Key.Vless = nil
	}
	return &cfg, nil
}

func (a *API) Rotate() (*Key, error) {
	env, err := a.call("POST", "/rotate", map[string]string{}, true)
	if err != nil {
		return nil, err
	}
	var k Key
	decode(env, "key", &k)
	if k.UUID == "" && k.Vless == nil {
		return nil, errors.New("ключ не получен")
	}
	return &k, nil
}

// SetNode — переключить аккаунт на другой узел. Клиент на узлах уже создан,
// поэтому меняется только ссылка: ключ и слоты остаются прежними.
func (a *API) SetNode(server string) (*AppConfig, error) {
	env, err := a.call("POST", "/node", map[string]string{"server": server}, true)
	if err != nil {
		return nil, err
	}
	var cfg AppConfig
	decode(env, "servers", &cfg.Servers)
	decode(env, "key", &cfg.Key)
	if cfg.Key == nil {
		// Часть ответов кладёт ссылку в корень, а не в key: собираем ключ сами.
		var k Key
		decode(env, "server", &k.Server)
		decode(env, "uuid", &k.UUID)
		decode(env, "vless", &k.Vless)
		if k.UUID != "" || k.Vless != nil {
			cfg.Key = &k
		}
	}
	return &cfg, nil
}

// SetPrimary — сделать это устройство основным (переназначение — тот же вызов).
// Сервер сам снимает отметку с прежнего основного: в аккаунте всегда одно.
func (a *API) SetPrimary(id int) (*DeviceList, error) {
	env, err := a.call("POST", "/devices/primary", map[string]int{"id": id}, true)
	if err != nil {
		return nil, err
	}
	var dl DeviceList
	decode(env, "devices", &dl)
	// Сервер отдаёт лимит и «занято» рядом с массивом, а не внутри него.
	decode(env, "limit", &dl.Limit)
	decode(env, "used", &dl.Used)
	if dl.Used <= 0 && len(dl.List) > 0 {
		dl.Used = len(dl.List)
	}
	return &dl, nil
}

// DeviceAuto — автоучёт устройства: при входе программа занимает слот тарифа.
// Повторный запуск с этого же ПК слот не тратит, только отмечает «онлайн».
func (a *API) DeviceAuto() (*DeviceReg, error) {
	host, _ := os.Hostname()
	body := map[string]string{
		"fp":       a.FP,
		"platform": "windows",
		"client":   "jbvpn-win",
		"name":     host,
		"brand":    "Windows",
		"model":    host,
		"os":       winName(),
	}
	env, err := a.call("POST", "/device/auto", body, true)
	if err != nil {
		return nil, err
	}
	var reg DeviceReg
	decode(env, "device", &reg.Device)
	decode(env, "code", &reg.Code)
	decode(env, "slot", &reg.Slot)
	decode(env, "created", &reg.Created)
	decode(env, "key", &reg.Key)
	decode(env, "devices", &reg.Devices)
	return &reg, nil
}

func (a *API) Report(version, message string) {
	if a.Token == "" {
		return
	}
	_, _ = a.call("POST", "/report", map[string]string{"version": version, "os": "windows", "message": message}, true)
}
