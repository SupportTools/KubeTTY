package main

import (
	"net/http"
	"net/http/httptest"
	"testing"

	log "github.com/sirupsen/logrus"
	logtest "github.com/sirupsen/logrus/hooks/test"
	"github.com/stretchr/testify/assert"

	sharedserver "github.com/supporttools/KubeTTY/server/internal/shared/server"
)

func TestRoutes_EdgeSecretGuardsClientIP(t *testing.T) {
	const secret = "edge-secret-for-test"
	const remote = "10.57.53.70:41000"

	hook := logtest.NewGlobal()
	defer hook.Reset()
	level := log.GetLevel()
	log.SetLevel(log.DebugLevel)
	defer log.SetLevel(level)

	tests := []struct {
		name       string
		configured string
		sent       string
		want       string
	}{
		{name: "matching secret uses CF-Connecting-IP", configured: secret, sent: secret, want: "198.51.100.23"},
		{name: "missing secret falls back to RemoteAddr", configured: secret, want: "10.57.53.70"},
		{name: "wrong secret falls back to RemoteAddr", configured: secret, sent: "forged", want: "10.57.53.70"},
		{name: "unset secret keeps CF-Connecting-IP", configured: "", want: "198.51.100.23"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env := newTestServer(t, testServerOpts{})
			env.srv.cfg.EdgeSecret = tt.configured
			h := env.srv.routes(nil)

			req := httptest.NewRequest(http.MethodGet, "/api/healthz", nil)
			req.RemoteAddr = remote
			req.Header.Set("CF-Connecting-IP", "198.51.100.23")
			if tt.sent != "" {
				req.Header.Set(sharedserver.EdgeSecretHeader, tt.sent)
			}
			hook.Reset()
			rec := serve(h, req)
			assert.Equal(t, http.StatusOK, rec.Code)

			var got any
			for _, e := range hook.AllEntries() {
				if e.Message == "Request received" && e.Data["remote"] == remote {
					got = e.Data["client_ip"]
				}
			}
			assert.Equal(t, tt.want, got)
		})
	}
}
