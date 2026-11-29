package main

import (
	"context"
	"errors"
	"flag"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	koanf "github.com/knadh/koanf/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zalando/go-keyring"
)

func TestAddRouteRejectsInvalidDestination(t *testing.T) {
	for _, address := range []string{"0.0.0.0", "::", "2001:db8::1", "224.0.0.1", "255.255.255.255", "127.0.0.1", "169.254.1.1", "invalid"} {
		t.Run(address, func(t *testing.T) {
			if err := addRoute(nil, net.ParseIP(address), "api.sprig.com", "wg-awg-proxy-1", true); err == nil {
				t.Fatalf("accepted invalid route destination %s", address)
			}
		})
	}
}

func TestResolveDomain(t *testing.T) {
	tests := []struct {
		name      string
		system    []net.IP
		public    []net.IP
		publicErr error
		want      []string
	}{
		{name: "blocked system with valid public DNS", system: []net.IP{net.IPv4zero, net.IPv6zero}, public: []net.IP{net.ParseIP("50.19.89.137"), net.ParseIP("3.228.185.195")}, want: []string{"50.19.89.137", "3.228.185.195"}},
		{name: "all blocked", system: []net.IP{net.IPv4zero}, public: []net.IP{net.IPv4zero, net.IPv6zero}},
		{name: "blocked system and public timeout", system: []net.IP{net.IPv4zero}, publicErr: context.DeadlineExceeded},
		{name: "empty answers"},
		{name: "IPv6 only", public: []net.IP{net.ParseIP("2001:db8::1")}},
		{name: "deduplicate and filter mixed answers", system: []net.IP{net.ParseIP("50.19.89.137")}, public: []net.IP{net.IPv4zero, net.ParseIP("50.19.89.137"), nil, net.ParseIP("127.0.0.1")}, want: []string{"50.19.89.137"}},
		{name: "private domain", system: []net.IP{net.ParseIP("192.168.20.12")}, publicErr: errors.New("NXDOMAIN"), want: []string{"192.168.20.12"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ips, err := resolveDomainUsing("api.sprig.com", func(_ context.Context, server, domain string) ([]net.IP, error) {
				if domain != "api.sprig.com" {
					t.Errorf("unexpected domain %s", domain)
				}
				if server == "system" {
					return tt.system, nil
				}
				return tt.public, tt.publicErr
			})
			if len(tt.want) == 0 {
				if err == nil {
					t.Fatal("expected resolution error for unusable DNS answers")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, ip := range ips {
				got = append(got, ip.String())
			}
			assert.ElementsMatch(t, tt.want, got)
		})
	}
}

func TestUpdateRoutesRejectsInvalidReplacementBeforeRouterAccess(t *testing.T) {
	for _, ips := range [][]net.IP{nil, {}, {net.IPv4zero}, {net.IPv6zero}, {net.ParseIP("50.19.89.137"), net.IPv4zero}} {
		// A nil client ensures validation happens before any RouterOS operation.
		if err := updateRoutes(nil, "api.sprig.com", ips, "wg-awg-proxy-1", false); err == nil {
			t.Errorf("accepted invalid replacement %v", ips)
		}
	}
	if err := updateRoutes(nil, "api.sprig.com", []net.IP{net.ParseIP("50.19.89.137")}, "", false); err == nil {
		t.Fatal("accepted empty gateway")
	}
}

func TestUpdateRoutesWithNoExistingRoutes(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)

	// All words in this exchange fit in RouterOS's one-byte length encoding.
	sentence := func(words ...string) string {
		var wire strings.Builder
		for _, word := range words {
			wire.WriteByte(byte(len(word)))
			wire.WriteString(word)
		}
		wire.WriteByte(0)
		return wire.String()
	}
	serverDone := make(chan struct{})
	go func() {
		defer close(serverDone)
		conn, err := listener.Accept()
		if !assert.NoError(t, err) {
			return
		}
		defer conn.Close()
		if !assert.NoError(t, conn.SetDeadline(time.Now().Add(5*time.Second))) {
			return
		}
		for _, exchange := range []struct{ request, reply string }{
			{sentence("/login", "=name=test", "=password=test"), sentence("!done")},
			{sentence("/ip/route/print", "?comment=example.com"), sentence("!empty") + sentence("!done")},
			{sentence("/ip/route/add", "=dst-address=192.0.2.1/32", "=gateway=wg-test", "=comment=example.com"), sentence("!done", "=ret=*1")},
			{sentence("/ip/route/print"), sentence("!re", "=.id=*1", "=dst-address=192.0.2.1/32", "=gateway=wg-test", "=comment=example.com") + sentence("!done")},
		} {
			request := make([]byte, len(exchange.request))
			if _, err := io.ReadFull(conn, request); !assert.NoError(t, err) {
				return
			}
			if !assert.Equal(t, exchange.request, string(request)) {
				return
			}
			if _, err := io.WriteString(conn, exchange.reply); !assert.NoError(t, err) {
				return
			}
		}
	}()
	t.Cleanup(func() {
		listener.Close()
		<-serverDone
	})

	client, err := connectToRouter(listener.Addr().String(), "test", "test")
	require.NoError(t, err)
	t.Cleanup(func() { client.Close() })
	require.NoError(t, updateRoutes(client, "example.com", []net.IP{net.ParseIP("192.0.2.1")}, "wg-test", false))
	routes, err := fetchRoutes(client)
	require.NoError(t, err)
	assert.Equal(t, []RouteInfo{{RouteID: "*1", DstAddress: "192.0.2.1/32", Gateway: "wg-test", Comment: "example.com"}}, routes)
}

func TestAddRouteAcceptsIPv4(t *testing.T) {
	for _, address := range []string{"50.19.89.137", "192.168.20.12"} {
		if err := addRoute(nil, net.ParseIP(address), "api.sprig.com", "wg-awg-proxy-1", true); err != nil {
			t.Fatal(err)
		}
	}
}

// TestSanitizeDomain tests the sanitizeDomain function for various cases.
func TestSanitizeDomain(t *testing.T) {
	tests := []struct {
		name   string
		domain string
		want   string
	}{
		{
			name:   "ContainsEqual",
			domain: "example.com?key=value",
			want:   "example.com?key\\=value",
		},
		{
			name:   "NoSpecialChars",
			domain: "example.com",
			want:   "example.com",
		},
		{
			name:   "MultipleEquals",
			domain: "example.com?one=1&two=2",
			want:   "example.com?one\\=1&two\\=2",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := sanitizeDomain(tt.domain); got != tt.want {
				t.Errorf("sanitizeDomain(%q) = %q, want %q", tt.domain, got, tt.want)
			}
		})
	}
}

func TestSaveAndGetCreds(t *testing.T) {
	service := "TestService"
	user := "TestUser"
	password := "TestPassword"

	// Detect whether keyring works in this environment by attempting to set a credential
	if err := keyring.Set(service, user, password); err != nil {
		t.Skipf("keyring not available in this environment: %v", err)
	}

	retrievedPassword, err := keyring.Get(service, user)
	if err != nil {
		t.Skipf("keyring not available in this environment: %v", err)
	}

	// Verify the retrieved credentials match what was saved.
	if retrievedPassword != password {
		t.Fatalf("Retrieved password does not match saved password. Got %q, want %q", retrievedPassword, password)
	}

	// Cleanup: Remove the test credentials from the keyring to avoid pollution.
	_ = keyring.Delete(service, user)
}

func TestParseFlags(t *testing.T) {
	originalArgs, originalFlags := os.Args, flag.CommandLine
	t.Cleanup(func() {
		os.Args, flag.CommandLine = originalArgs, originalFlags
	})

	tests := []struct {
		name          string
		args          []string
		savedPassword string
		wantLookup    bool
		wantPassword  string
		wantError     string
	}{
		{
			name:       "Missing required flags",
			args:       []string{"--username=testuser"},
			wantLookup: true,
			wantError:  "Missing required parameters: domain, address, password, gateway\n",
		},
		{
			name:         "Valid credentials",
			args:         []string{"--address=127.0.0.1", "--username=testuser", "--password=testpass", "--gateway=1.1.1.1", "--domain=google.com"},
			wantPassword: "testpass",
		},
		{
			name:          "Saved credentials",
			args:          []string{"--address=127.0.0.1", "--username=testuser", "--gateway=1.1.1.1", "--domain=google.com"},
			savedPassword: "savedpass",
			wantLookup:    true,
			wantPassword:  "savedpass",
		},
		{
			name: "Short version flag",
			args: []string{"-v"},
		},
		{
			name:      "Empty username",
			args:      []string{"--address=127.0.0.1", "--username=", "--password=testpass", "--gateway=1.1.1.1", "--domain=google.com"},
			wantError: "Missing required parameters: username\n",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			flag.CommandLine = flag.NewFlagSet("", flag.PanicOnError)
			os.Args = append([]string{"cmd"}, tc.args...)

			lookupCalled := false
			cfg, err := parseFlags(koanf.New("."), func(_, _ string) (string, error) {
				lookupCalled = true
				return tc.savedPassword, nil
			})
			assert.Equal(t, tc.wantLookup, lookupCalled, "credential lookup")
			if tc.wantError != "" {
				assert.EqualError(t, err, tc.wantError)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.wantPassword, cfg.Password)
		})
	}
}

func TestGetConfigFile(t *testing.T) {
	expectedConfigDirSuffix := filepath.Join("go-mikrotik-block", "config.yaml")

	configFile, err := getConfigFile()
	if err != nil {
		t.Fatalf("getConfigFile() returned an error: %v", err)
	}

	if !strings.HasSuffix(configFile, expectedConfigDirSuffix) {
		t.Errorf("getConfigFile() = %v, want suffix %v", configFile, expectedConfigDirSuffix)
	}
}
