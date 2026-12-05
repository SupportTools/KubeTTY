package cliapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
)

func TestParseServer(t *testing.T) {
	for raw, want := range map[string]string{
		"https://kubetty.example.com/":       "https://kubetty.example.com",
		" https://kubetty.example.com?x=1 ":  "https://kubetty.example.com",
		"http://127.0.0.1:8080":              "http://127.0.0.1:8080",
		"http://localhost:8080":              "http://localhost:8080",
		"http://[::1]:8080":                  "http://[::1]:8080",
		"https://kubetty.example.com/prefix": "https://kubetty.example.com/prefix",
	} {
		u, err := ParseServer(raw)
		require.NoError(t, err, raw)
		require.Equal(t, want, u.String(), raw)
	}
	for _, raw := range []string{"http://kubetty.example.com", "ftp://x", "kubetty.example.com", "", "https://"} {
		_, err := ParseServer(raw)
		require.Error(t, err, raw)
	}
}

func newTestClient(t *testing.T, h http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	u, err := url.Parse(srv.URL)
	require.NoError(t, err)
	return New(u, "kubetty/test")
}

func TestErrorsDecodeBothBodyShapes(t *testing.T) {
	for _, tc := range []struct {
		name    string
		status  int
		header  map[string]string
		body    string
		want    Error
		wantMsg string
	}{
		{"shared errors", 404, nil, `{"status":404,"error":"not_found","message":"project not found"}`, Error{Status: 404, Code: "not_found", Message: "project not found"}, "project not found (HTTP 404)"},
		{"auth middleware", 401, nil, `{"error":"authentication required"}`, Error{Status: 401, Code: "authentication required"}, "authentication required (HTTP 401)"},
		{"device api", 429, map[string]string{"Retry-After": "30"}, `{"error":"rate_limited","error_description":"too many requests"}`, Error{Status: 429, Code: "rate_limited", Message: "too many requests", RetryAfter: 30 * time.Second}, "too many requests (HTTP 429)"},
		{"plain text", 502, nil, "Bad Gateway", Error{Status: 502, Message: "Bad Gateway"}, "Bad Gateway (HTTP 502)"},
		{"empty", 500, nil, "", Error{Status: 500}, "Internal Server Error (HTTP 500)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
				for k, v := range tc.header {
					w.Header().Set(k, v)
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			})

			_, err := c.Projects(context.Background(), "tok")

			var apiErr *Error
			require.ErrorAs(t, err, &apiErr)
			require.Equal(t, tc.want, *apiErr)
			require.EqualError(t, err, tc.wantMsg)
			require.Equal(t, tc.status, StatusOf(err))
		})
	}
}

func TestRequestsCarryTokenAndUserAgent(t *testing.T) {
	var got *http.Request
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		got = r
		_, _ = w.Write([]byte(`{"project":"alpha","host_keys":["ssh-ed25519 AAAA"]}`))
	})

	resp, err := c.HostKeys(context.Background(), "access-1", "alpha")

	require.NoError(t, err)
	require.Equal(t, []string{"ssh-ed25519 AAAA"}, resp.HostKeys)
	require.Equal(t, PathSSHCA, got.URL.Path)
	require.Equal(t, "alpha", got.URL.Query().Get("project"))
	require.Equal(t, "Bearer access-1", got.Header.Get("Authorization"))
	require.Equal(t, "kubetty/test", got.UserAgent())
}

func TestDeviceEndpointsSendNoBearer(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		require.Empty(t, r.Header.Get("Authorization"))
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"authorization_pending"}`))
	})

	_, err := c.PollDeviceToken(context.Background(), "dc")

	require.True(t, HasCode(err, CodeAuthorizationPending))
	require.False(t, HasCode(err, CodeSlowDown))
}

func TestDialSSH(t *testing.T) {
	upgrader := websocket.Upgrader{}
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("project") == "busy" {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":"draining","message":"gateway draining"}`))
			return
		}
		require.Equal(t, "Bearer access-1", r.Header.Get("Authorization"))
		require.Equal(t, "kubetty/test", r.UserAgent())
		require.Equal(t, ClientSSH, r.URL.Query().Get("client"))
		ws, err := upgrader.Upgrade(w, r, nil)
		require.NoError(t, err)
		_ = ws.WriteMessage(websocket.BinaryMessage, []byte("SSH-2.0-x\r\n"))
		_ = ws.Close()
	})

	conn, err := c.DialSSH(context.Background(), "access-1", "alpha", ClientSSH)
	require.NoError(t, err)
	_, msg, err := conn.ReadMessage()
	require.NoError(t, err)
	require.Equal(t, "SSH-2.0-x\r\n", string(msg))
	_ = conn.Close()

	_, err = c.DialSSH(context.Background(), "access-1", "busy", ClientSSH)
	require.True(t, HasCode(err, CodeDraining))
	require.Equal(t, http.StatusServiceUnavailable, StatusOf(err))
}
