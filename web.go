package main

import (
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	routeros "github.com/go-routeros/routeros/v3"
	"github.com/knadh/koanf/v2"
)

//go:embed web/index.html web/app.css web/app.js
var webAssets embed.FS

type webSettings struct {
	Address  string `json:"address"`
	Username string `json:"username"`
	Gateway  string `json:"gateway"`
}

func (s webSettings) ready() bool {
	return s.Address != "" && s.Username != "" && s.Gateway != ""
}

type webState struct {
	webSettings
	Revision int64 `json:"revision"`
}

type webApp struct {
	mu         sync.RWMutex
	state      webState
	config     *koanf.Koanf
	configFile string
	password   string // Explicit command-line override for the current login.
}

func serveWeb(k *koanf.Koanf, cfg *Config) error {
	configFile, err := getConfigFile()
	if err != nil {
		return err
	}
	app := &webApp{
		state: webState{
			webSettings: webSettings{Address: cfg.Address, Username: cfg.Username, Gateway: cfg.Gateway},
			Revision:    time.Now().UnixMilli(),
		},
		config:     k,
		configFile: configFile,
		password:   cfg.Password,
	}
	listener, err := net.Listen("tcp4", net.JoinHostPort("127.0.0.1", strconv.FormatUint(uint64(cfg.WebPort), 10)))
	if err != nil {
		return err
	}
	host := listener.Addr().String()
	server := &http.Server{
		Handler:           app.handler(host),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      90 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	fmt.Printf("Web UI: http://%s/\n", host)
	return server.Serve(listener)
}

func (a *webApp) handler(host string) http.Handler {
	mux := http.NewServeMux()
	assets, _ := fs.Sub(webAssets, "web")
	files := http.FileServer(http.FS(assets))
	mux.Handle("GET /{$}", files)
	mux.Handle("GET /app.css", files)
	mux.Handle("GET /app.js", files)
	mux.HandleFunc("GET /favicon.ico", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /api/settings", a.getSettings)
	mux.HandleFunc("POST /api/settings", a.checkSettings(true))
	mux.HandleFunc("POST /api/settings/check", a.checkSettings(false))
	mux.HandleFunc("GET /api/routes", a.getRoutes)
	mux.HandleFunc("POST /api/routes/preview", previewWebRoutes)
	mux.HandleFunc("POST /api/routes/apply", a.changeRoutes(false))
	mux.HandleFunc("POST /api/routes/remove", a.changeRoutes(true))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		if r.Host != host {
			webError(w, http.StatusForbidden, "Откройте локальный адрес из терминала.")
			return
		}
		if r.Method == http.MethodPost && r.Header.Get("Origin") != "http://"+host {
			webError(w, http.StatusForbidden, "Запрос должен идти из открытой панели маршрутов.")
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func readWebJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		webError(w, http.StatusUnsupportedMediaType, "Ожидается запрос в формате JSON.")
		return false
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dst); err != nil || !errors.Is(decoder.Decode(new(json.RawMessage)), io.EOF) {
		webError(w, http.StatusBadRequest, "Некорректный запрос.")
		return false
	}
	return true
}

func writeWebJSON(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(data)
}

func webError(w http.ResponseWriter, status int, message string) {
	writeWebJSON(w, status, map[string]string{"error": message})
}

func (a *webApp) snapshot() (webState, string) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.state, a.password
}

func (a *webApp) getSettings(w http.ResponseWriter, _ *http.Request) {
	state, _ := a.snapshot()
	writeWebJSON(w, http.StatusOK, state)
}

func (a *webApp) checkSettings(save bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var input struct {
			webState
			Password string `json:"password"`
		}
		if !readWebJSON(w, r, &input) {
			return
		}
		input.Address = strings.TrimSpace(input.Address)
		input.Username = strings.TrimSpace(input.Username)
		input.Gateway = strings.TrimSpace(input.Gateway)
		if input.Address == "" || input.Username == "" || (save && input.Gateway == "") {
			webError(w, http.StatusBadRequest, "Укажите адрес MikroTik, пользователя и шлюз для сохранения.")
			return
		}

		a.mu.Lock()
		defer a.mu.Unlock()
		if input.Revision != a.state.Revision {
			webError(w, http.StatusConflict, "Настройки изменились. Обновите страницу и повторите действие.")
			return
		}
		password := input.Password
		if password == "" && input.Address == a.state.Address && input.Username == a.state.Username {
			password = a.password
		}
		password, err := routerPassword(input.webSettings, password)
		if err != nil {
			webError(w, http.StatusBadRequest, err.Error())
			return
		}
		client, err := connectToRouter(input.Address, input.Username, password)
		if err != nil {
			webError(w, http.StatusBadGateway, "Не удалось подключиться к MikroTik. "+err.Error())
			return
		}
		defer client.Close()
		if !save {
			writeGatewayOptions(w, client)
			return
		}
		if err := a.saveSettings(input.webSettings, password); err != nil {
			webError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeWebJSON(w, http.StatusOK, a.state)
	}
}

func writeGatewayOptions(w http.ResponseWriter, client *routeros.Client) {
	reply, err := client.Run("/interface/print", "=.proplist=name")
	if err != nil {
		webError(w, http.StatusBadGateway, "Подключение установлено, но не удалось прочитать список интерфейсов. "+err.Error())
		return
	}
	names := make([]string, 0, len(reply.Re))
	for _, item := range reply.Re {
		if name := item.Map["name"]; name != "" {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	writeWebJSON(w, http.StatusOK, struct {
		Gateways []string `json:"gateways"`
	}{Gateways: slices.Compact(names)})
}

func routerPassword(settings webSettings, password string) (string, error) {
	if password != "" {
		return password, nil
	}
	password, err := getCreds(settings.Address, settings.Username)
	if err != nil {
		return "", fmt.Errorf("Не удалось прочитать пароль из системной связки ключей. %w", err)
	}
	if password == "" {
		return "", errors.New("Введите пароль MikroTik в настройках.")
	}
	return password, nil
}

func (a *webApp) saveSettings(settings webSettings, password string) error {
	k := a.config.Copy()
	if err := errors.Join(k.Set("address", settings.Address), k.Set("username", settings.Username), k.Set("gateway", settings.Gateway)); err != nil {
		return err
	}
	if err := saveCreds(settings.Address, settings.Username, password); err != nil {
		return fmt.Errorf("Не удалось сохранить пароль в системной связке ключей. %w", err)
	}
	if err := saveConfigFile(k, a.configFile); err != nil {
		return fmt.Errorf("Пароль сохранён, но обновить файл настроек не удалось. %w", err)
	}
	a.config = k
	a.password = ""
	a.state.webSettings = settings
	a.state.Revision++
	return nil
}

func openWebRouter(state webState, override string) (*routeros.Client, error) {
	if !state.ready() {
		return nil, errors.New("Укажите адрес MikroTik, пользователя и шлюз в настройках.")
	}
	password, err := routerPassword(state.webSettings, override)
	if err != nil {
		return nil, err
	}
	return connectToRouter(state.Address, state.Username, password)
}
