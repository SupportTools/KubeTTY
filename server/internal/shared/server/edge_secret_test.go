package server

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestEdgeSecretMiddleware(t *testing.T) {
	const secret = "s3cret-from-cloudflare"

	tests := []struct {
		name       string
		configured string
		sent       []string
		wantCFIP   string
	}{
		{name: "matching secret keeps CF-Connecting-IP", configured: secret, sent: []string{secret}, wantCFIP: "198.51.100.23"},
		{name: "missing secret drops CF-Connecting-IP", configured: secret, wantCFIP: ""},
		{name: "wrong secret drops CF-Connecting-IP", configured: secret, sent: []string{"guess"}, wantCFIP: ""},
		{name: "secret prefix drops CF-Connecting-IP", configured: secret, sent: []string{secret[:5]}, wantCFIP: ""},
		{name: "second copy does not help a wrong first one", configured: secret, sent: []string{"guess", secret}, wantCFIP: ""},
		{name: "unset secret keeps CF-Connecting-IP", configured: "", wantCFIP: "198.51.100.23"},
		{name: "unset secret still strips a sent secret", configured: "", sent: []string{secret}, wantCFIP: "198.51.100.23"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var seen *http.Request
			next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { seen = r })

			r := httptest.NewRequest(http.MethodGet, "/api/healthz", nil)
			r.Header.Set("CF-Connecting-IP", "198.51.100.23")
			for _, v := range tt.sent {
				r.Header.Add(EdgeSecretHeader, v)
			}

			EdgeSecretMiddleware(tt.configured)(next).ServeHTTP(httptest.NewRecorder(), r)

			if seen == nil {
				t.Fatal("next handler was not called")
			}
			if got := seen.Header.Get("CF-Connecting-IP"); got != tt.wantCFIP {
				t.Errorf("CF-Connecting-IP = %q, want %q", got, tt.wantCFIP)
			}
			if got := seen.Header.Values(EdgeSecretHeader); len(got) != 0 {
				t.Errorf("edge secret header reached the handler: %d value(s)", len(got))
			}
		})
	}
}
