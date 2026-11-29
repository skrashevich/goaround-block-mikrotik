package main

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/knadh/koanf/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zalando/go-keyring"
)

const webTestHost = "127.0.0.1:8765"

func webRequest(app *webApp, method, path, body string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, "http://"+webTestHost+path, strings.NewReader(body))
	request.Header.Set("Origin", "http://"+webTestHost)
	request.Header.Set("Content-Type", "application/json")
	result := httptest.NewRecorder()
	app.handler(webTestHost).ServeHTTP(result, request)
	return result
}

func TestWebRejectsForeignHostAndOrigin(t *testing.T) {
	app := &webApp{}
	for _, test := range []struct{ host, origin string }{
		{"untrusted.example", "http://untrusted.example"},
		{webTestHost, "https://untrusted.example"},
		{webTestHost, ""},
	} {
		request := httptest.NewRequest(http.MethodPost, "http://"+test.host+"/api/routes/remove", strings.NewReader(`{}`))
		request.Header.Set("Origin", test.origin)
		result := httptest.NewRecorder()
		app.handler(webTestHost).ServeHTTP(result, request)
		assert.Equal(t, http.StatusForbidden, result.Code)
	}
}

func TestWebRejectsStaleRouteActions(t *testing.T) {
	app := &webApp{state: webState{Revision: 2}}
	result := webRequest(app, http.MethodPost, "/api/routes/remove", `{"revision":1,"domain":"example.com"}`)
	assert.Equal(t, http.StatusConflict, result.Code)
}

func TestWebConnectionCheckListsGatewayInterfaces(t *testing.T) {
	address := webTestRouter(t,
		webRouterExchange{request: []string{"/login", "=name=test", "=password=temporary"}, replies: [][]string{{"!done"}}},
		webRouterExchange{
			request: []string{"/interface/print", "=.proplist=name"},
			replies: [][]string{{"!re", "=name=wg-test"}, {"!re", "=name=ether1"}, {"!re", "=name=wg-test"}, {"!re"}, {"!done"}},
		})
	app := &webApp{state: webState{Revision: 1}}
	input := `{"revision":1,"address":"` + address + `","username":"test","password":"temporary"}`
	result := webRequest(app, http.MethodPost, "/api/settings/check", input)
	require.Equal(t, http.StatusOK, result.Code, result.Body.String())
	assert.JSONEq(t, `{"gateways":["ether1","wg-test"]}`, result.Body.String())
	state, _ := app.snapshot()
	assert.Equal(t, webState{Revision: 1}, state)
}

func TestWebSettingsSavePasswordOnlyInKeyring(t *testing.T) {
	keyring.MockInit()
	t.Cleanup(keyring.MockInit)
	const secret = "test-password"
	address := webTestRouter(t, webRouterExchange{
		request: []string{"/login", "=name=test", "=password=" + secret},
		replies: [][]string{{"!done"}},
	})
	app := &webApp{
		state:      webState{Revision: 1},
		config:     koanf.New("."),
		configFile: filepath.Join(t.TempDir(), "config.yaml"),
	}
	input, err := json.Marshal(map[string]any{"revision": 1, "address": address, "username": "test", "gateway": "wg-test", "password": secret})
	require.NoError(t, err)
	result := webRequest(app, http.MethodPost, "/api/settings", string(input))
	require.Equal(t, http.StatusOK, result.Code, result.Body.String())
	assert.NotContains(t, result.Body.String(), secret)
	var state webState
	require.NoError(t, json.Unmarshal(result.Body.Bytes(), &state))
	assert.Equal(t, webState{webSettings: webSettings{Address: address, Username: "test", Gateway: "wg-test"}, Revision: 2}, state)
	config, err := os.ReadFile(app.configFile)
	require.NoError(t, err)
	assert.Contains(t, string(config), "gateway: wg-test")
	assert.NotContains(t, string(config), secret)
	stored, err := keyring.Get(address, "test")
	require.NoError(t, err)
	assert.Equal(t, secret, stored)
}

func TestWebRouteUpdateKeepsExistingRoutesUntilAddSucceeds(t *testing.T) {
	for _, failAdd := range []bool{false, true} {
		name := "add then remove stale route"
		if failAdd {
			name = "preserve old routes on add failure"
		}
		t.Run(name, func(t *testing.T) {
			const domain = "example.com"
			exchanges := []webRouterExchange{
				{request: []string{"/login", "=name=test", "=password=test"}, replies: [][]string{{"!done"}}},
				{
					request: []string{"/ip/route/print", "=.proplist=.id,comment,dst-address,gateway,routing-table,routing-mark,dynamic,active,disabled", "?gateway=wg-test", "?>comment=", "?comment=" + domain},
					replies: [][]string{
						{"!re", "=.id=*1", "=comment=" + domain, "=gateway=wg-test", "=dst-address=192.0.2.1/32", "=routing-table=main"},
						{"!re", "=.id=*2", "=comment=" + domain, "=gateway=wg-test", "=dst-address=192.0.2.2/32", "=routing-table=main"},
						{"!re", "=.id=*3", "=comment=" + domain, "=gateway=wg-other", "=dst-address=192.0.2.3/32"},
						{"!re", "=.id=*4", "=comment=" + domain, "=gateway=wg-test", "=dst-address=192.0.2.4/32", "=dynamic=true"},
						{"!re", "=.id=*5", "=comment=" + domain, "=gateway=wg-test", "=dst-address=192.0.2.5/32", "=routing-table=other"},
						{"!re", "=.id=*6", "=comment=" + domain, "=gateway=wg-test", "=dst-address=192.0.2.0/24"},
						{"!done"},
					},
				},
				{request: []string{"/ip/route/add", "=dst-address=192.0.2.10/32", "=gateway=wg-test", "=comment=" + domain}, replies: [][]string{{"!done", "=ret=*7"}}},
			}
			if failAdd {
				exchanges[2].replies = [][]string{{"!trap", "=message=test add denied"}, {"!done"}}
			} else {
				exchanges = append(exchanges, webRouterExchange{request: []string{"/ip/route/remove", "=numbers=*2"}, replies: [][]string{{"!done"}}})
			}
			address := webTestRouter(t, exchanges...)
			app := &webApp{
				state:    webState{webSettings: webSettings{Address: address, Username: "test", Gateway: "wg-test"}, Revision: 1},
				password: "test",
			}
			result := webRequest(app, http.MethodPost, "/api/routes/apply", `{"revision":1,"domain":"example.com","ips":["192.0.2.1","192.0.2.10","192.0.2.10"]}`)
			if failAdd {
				assert.Equal(t, http.StatusBadGateway, result.Code)
				assert.Contains(t, result.Body.String(), "test add denied")
				return
			}
			assert.Equal(t, http.StatusOK, result.Code)
			assert.JSONEq(t, `{"added":1,"removed":1}`, result.Body.String())
		})
	}
}

type webRouterExchange struct {
	request []string
	replies [][]string
}

func webTestRouter(t *testing.T, exchanges ...webRouterExchange) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	done := make(chan struct{})
	t.Cleanup(func() {
		listener.Close()
		<-done
	})
	go func() {
		defer close(done)
		conn, err := listener.Accept()
		if !assert.NoError(t, err) {
			return
		}
		defer conn.Close()
		if !assert.NoError(t, conn.SetDeadline(time.Now().Add(5*time.Second))) {
			return
		}
		for _, exchange := range exchanges {
			want := webTestSentence(exchange.request)
			got := make([]byte, len(want))
			if _, err := io.ReadFull(conn, got); !assert.NoError(t, err) || !assert.Equal(t, want, string(got)) {
				return
			}
			for _, words := range exchange.replies {
				if _, err := io.WriteString(conn, webTestSentence(words)); !assert.NoError(t, err) {
					return
				}
			}
		}
		var extra [1]byte
		_, err = conn.Read(extra[:])
		assert.ErrorIs(t, err, io.EOF, "expected the client to close without another command")
	}()
	return listener.Addr().String()
}

func webTestSentence(words []string) string {
	// Fixtures use RouterOS's single-byte lengths exclusively.
	var data strings.Builder
	for _, word := range words {
		data.WriteByte(byte(len(word)))
		data.WriteString(word)
	}
	data.WriteByte(0)
	return data.String()
}
