package wsorigin

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gorilla/websocket"
)

func TestSameHost(t *testing.T) {
	tests := []struct {
		name          string
		host          string
		origin        string
		forwardedHost string
		want          bool
	}{
		{name: "no origin", host: "kubetty.support.tools", want: true},
		{name: "same host", host: "kubetty.support.tools", origin: "https://kubetty.support.tools", want: true},
		{name: "same host different case", host: "kubetty.support.tools", origin: "https://KubeTTY.support.tools", want: true},
		{name: "same host and port", host: "localhost:8080", origin: "http://localhost:8080", want: true},
		{name: "different host", host: "kubetty.support.tools", origin: "https://evil.example", want: false},
		{name: "different port", host: "localhost:8080", origin: "http://localhost:5173", want: false},
		{name: "suffix of host", host: "kubetty.support.tools", origin: "https://kubetty.support.tools.evil.example", want: false},
		{name: "null origin", host: "kubetty.support.tools", origin: "null", want: false},
		{name: "forwarded host matches", host: "gateway.kubetty-gateway-prd.svc:8080", origin: "https://kubetty.support.tools", forwardedHost: "kubetty.support.tools", want: true},
		{name: "first forwarded host matches", host: "gateway:8080", origin: "https://kubetty.support.tools", forwardedHost: "kubetty.support.tools, proxy.internal", want: true},
		{name: "forwarded host differs", host: "gateway:8080", origin: "https://evil.example", forwardedHost: "kubetty.support.tools", want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/ws", nil)
			r.Host = tt.host
			if tt.origin != "" {
				r.Header.Set("Origin", tt.origin)
			}
			if tt.forwardedHost != "" {
				r.Header.Set("X-Forwarded-Host", tt.forwardedHost)
			}
			if got := SameHost(r); got != tt.want {
				t.Errorf("SameHost() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestNoBrowser(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/ws", nil)
	if !NoBrowser(r) {
		t.Error("request without Origin was rejected")
	}
	r.Header.Set("Origin", "http://"+r.Host)
	if NoBrowser(r) {
		t.Error("request with a same-host Origin was accepted")
	}
}

func TestUpgradeStatus(t *testing.T) {
	tests := []struct {
		name   string
		check  func(*http.Request) bool
		origin func(serverURL string) string
		want   int
	}{
		{name: "same host no origin", check: SameHost, want: http.StatusSwitchingProtocols},
		{name: "same host matching origin", check: SameHost, origin: func(u string) string { return u }, want: http.StatusSwitchingProtocols},
		{name: "same host foreign origin", check: SameHost, origin: func(string) string { return "https://evil.example" }, want: http.StatusForbidden},
		{name: "no browser no origin", check: NoBrowser, want: http.StatusSwitchingProtocols},
		{name: "no browser matching origin", check: NoBrowser, origin: func(u string) string { return u }, want: http.StatusForbidden},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			upgrader := websocket.Upgrader{CheckOrigin: tt.check}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				conn, err := upgrader.Upgrade(w, r, nil)
				if err == nil {
					conn.Close()
				}
			}))
			defer srv.Close()

			header := http.Header{}
			if tt.origin != nil {
				header.Set("Origin", tt.origin(srv.URL))
			}
			conn, resp, _ := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http"), header)
			if conn != nil {
				conn.Close()
			}
			if resp == nil {
				t.Fatal("no handshake response")
			}
			if resp.StatusCode != tt.want {
				t.Errorf("status = %d, want %d", resp.StatusCode, tt.want)
			}
		})
	}
}
