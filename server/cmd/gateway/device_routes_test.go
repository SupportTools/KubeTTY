package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/supporttools/KubeTTY/server/internal/auth"
)

func tokenFor(t *testing.T, srv *server, username, githubLogin string) string {
	t.Helper()
	pair, err := srv.authMgr.IssueTokenPair(context.Background(), &auth.User{ID: uuid.New(), Username: username, GitHubLogin: githubLogin, IsActive: true}, auth.TokenMetadata{})
	require.NoError(t, err)
	return pair.AccessToken
}

func devicePost(path, token, body string) *http.Request {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	return req
}

func errorOf(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var body map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body), rec.Body.String())
	s, _ := body["error"].(string)
	return s
}

func TestDeviceRoutes_OffByDefault(t *testing.T) {
	env := newTestServer(t, testServerOpts{authLocal: true})
	h := env.srv.routes(nil)
	admin := tokenFor(t, env.srv, "root", "")

	for _, req := range []*http.Request{
		devicePost("/api/device/code", "", `{}`),
		devicePost("/api/device/token", "", `{"device_code":"x"}`),
		devicePost("/api/device/lookup", admin, `{"user_code":"BCDF-GHJK"}`),
		devicePost("/api/device/approve", admin, `{}`),
		httptest.NewRequest(http.MethodGet, "/api/device/anything", nil),
	} {
		rec := serve(h, req)
		assert.Equal(t, http.StatusNotFound, rec.Code, req.URL.Path)
		assert.Equal(t, "not found", errorOf(t, rec), "JSON 404, not the SPA index")
	}
}

func TestDeviceRoutes_PublicCLIRoutes(t *testing.T) {
	env := newTestServer(t, testServerOpts{authLocal: true, cliAllow: "admins"})
	h := env.srv.routes(nil)

	rec := serve(h, devicePost("/api/device/code", "", `{"client_name":"laptop"}`))
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	rec = serve(h, devicePost("/api/device/token", "", `{"device_code":"unknown"}`))
	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Equal(t, "invalid_grant", errorOf(t, rec))

	rec = serve(h, httptest.NewRequest(http.MethodGet, "/api/device/code", nil))
	assert.Equal(t, http.StatusNotFound, rec.Code)
}

func TestDeviceRoutes_EleventhCodeFromOneIPGets429(t *testing.T) {
	env := newTestServer(t, testServerOpts{authLocal: true, cliAllow: "admins"})
	h := env.srv.routes(nil)
	start := func(ip string) *httptest.ResponseRecorder {
		req := devicePost("/api/device/code", "", `{}`)
		req.Header.Set("CF-Connecting-IP", ip)
		req.Header.Set("X-Forwarded-For", uuid.NewString())
		return serve(h, req)
	}
	codes := map[int]int{}
	for range 11 {
		codes[start("203.0.113.7").Code]++
	}
	assert.Equal(t, map[int]int{http.StatusOK: 10, http.StatusTooManyRequests: 1}, codes, "X-Forwarded-For can't dodge the limit")
	assert.Equal(t, http.StatusOK, start("198.51.100.1").Code)
}

func TestDeviceRoutes_AllowlistBeforeRestrictUsers(t *testing.T) {
	restricted := map[string]string{"kubetty-smoke": "test-project"}
	lookup := `{"user_code":"BCDF-GHJK"}`

	t.Run("admins entry", func(t *testing.T) {
		env := newTestServer(t, testServerOpts{authLocal: true, cliAllow: "admins", restricted: restricted})
		env.srv.authMgr.SetAdmission(func(_ context.Context, u *auth.User) (string, error) {
			if u.Username == "member" {
				return auth.RoleUser, nil
			}
			return auth.RoleAdmin, nil
		})
		h := env.srv.routes(nil)

		rec := serve(h, devicePost("/api/device/lookup", "", lookup))
		assert.Equal(t, http.StatusUnauthorized, rec.Code, "sign-in comes first")

		rec = serve(h, devicePost("/api/device/lookup", tokenFor(t, env.srv, "root", ""), lookup))
		assert.Equal(t, http.StatusNotFound, rec.Code)
		assert.Equal(t, "code_invalid", errorOf(t, rec), "an admin reaches the handler")

		rec = serve(h, devicePost("/api/device/lookup", tokenFor(t, env.srv, "member", "member"), lookup))
		assert.Equal(t, http.StatusNotFound, rec.Code)
		assert.Equal(t, "not found", errorOf(t, rec), "a non-admin gets the plain 404")

		rec = serve(h, devicePost("/api/device/lookup", tokenFor(t, env.srv, "kubetty-smoke", ""), lookup))
		assert.Equal(t, http.StatusNotFound, rec.Code, "a restricted user outside the allowlist gets 404, not RestrictUsers' 403")
		assert.Equal(t, "not found", errorOf(t, rec))
	})

	t.Run("smoke user listed", func(t *testing.T) {
		env := newTestServer(t, testServerOpts{authLocal: true, cliAllow: "admins,kubetty-smoke", restricted: restricted})
		h := env.srv.routes(nil)

		rec := serve(h, devicePost("/api/device/lookup", tokenFor(t, env.srv, "kubetty-smoke", ""), lookup))
		assert.Equal(t, http.StatusForbidden, rec.Code, "past the allowlist, RestrictUsers decides; its route list gets the device routes in T3")
	})
}
