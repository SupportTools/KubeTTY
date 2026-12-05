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
	handlers_auth "github.com/supporttools/KubeTTY/server/internal/handlers/auth"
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

func didTokenFor(t *testing.T, env *testEnv) (accessToken string, userID, deviceID uuid.UUID) {
	t.Helper()
	ctx := context.Background()
	user := &auth.User{ID: uuid.New(), Username: "cli-user", IsActive: true}
	env.srv.authStore.(*auth.MockStore).AddUser(user)
	flow := env.srv.deviceFlow
	start, err := flow.Start(ctx, auth.DeviceClient{IP: "203.0.113.7"})
	require.NoError(t, err)
	_, err = flow.Decide(ctx, start.UserCode, user.ID, true, "laptop")
	require.NoError(t, err)
	tok, _, err := flow.Poll(ctx, start.DeviceCode)
	require.NoError(t, err)
	access, err := env.srv.authMgr.IssueDeviceAccessToken(ctx, tok)
	require.NoError(t, err)
	return access.Token, user.ID, tok.ID
}

func requestForPattern(pattern string) *http.Request {
	method, path, ok := strings.Cut(pattern, " ")
	if !ok {
		method, path = http.MethodGet, pattern
	}
	segs := strings.Split(path, "/")
	for i, s := range segs {
		if strings.HasPrefix(s, "{") {
			segs[i] = "x"
		}
	}
	path = strings.Join(segs, "/")
	if strings.HasSuffix(path, "/") && path != "/" {
		path += "x"
	}
	return httptest.NewRequest(method, path, strings.NewReader(`{}`))
}

func TestDeviceRoutes_DeviceTokenScopeOnEveryRoute(t *testing.T) {
	env := newTestServer(t, testServerOpts{authLocal: true, cliAllow: "admins"})
	h, patterns := env.srv.routesWithPatterns(nil)
	didToken, _, _ := didTokenFor(t, env)
	require.Greater(t, len(patterns), 20)

	for _, pattern := range patterns {
		req := requestForPattern(pattern)
		req.Header.Set("Authorization", "Bearer "+didToken)
		rec := serve(h, req)
		if handlers_auth.DeviceTokenRouteAllowed(req) {
			assert.NotEqual(t, http.StatusForbidden, rec.Code, pattern)
			continue
		}
		assert.Equal(t, http.StatusForbidden, rec.Code, pattern)
		assert.Equal(t, "device tokens can't use this route", errorOf(t, rec), pattern)
	}
}

func TestDeviceRoutes_RevokeStopsIssuedAccessToken(t *testing.T) {
	env := newTestServer(t, testServerOpts{authLocal: true, cliAllow: "admins"})
	h := env.srv.routes(nil)
	didToken, userID, deviceID := didTokenFor(t, env)

	projects := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/api/projects", nil)
		req.Header.Set("Authorization", "Bearer "+didToken)
		return serve(h, req)
	}
	require.Equal(t, http.StatusOK, projects().Code)

	admin := tokenFor(t, env.srv, "root", "")
	rec := serve(h, httptest.NewRequest(http.MethodGet, "/api/admin/dashboard/summary", nil))
	require.Equal(t, http.StatusUnauthorized, rec.Code)
	req := httptest.NewRequest(http.MethodGet, "/api/admin/dashboard/summary", nil)
	req.Header.Set("Authorization", "Bearer "+didToken)
	assert.Equal(t, http.StatusForbidden, serve(h, req).Code, "a device token can't use the admin API")
	req = httptest.NewRequest(http.MethodGet, "/api/tabs", nil)
	req.Header.Set("Authorization", "Bearer "+admin)
	assert.Equal(t, http.StatusOK, serve(h, req).Code, "browser tokens keep their authority")

	require.NoError(t, env.srv.deviceFlow.RevokeDevice(context.Background(), userID, deviceID))
	rec = projects()
	assert.Equal(t, http.StatusUnauthorized, rec.Code, "the already-issued access token stops at once")
	assert.Equal(t, "device revoked", errorOf(t, rec))
}

func TestDeviceRoutes_RefreshIsPublic(t *testing.T) {
	env := newTestServer(t, testServerOpts{authLocal: true, cliAllow: "admins"})
	h := env.srv.routes(nil)
	rec := serve(h, devicePost("/api/device/refresh", "", `{"device_token":"kdt_nope"}`))
	assert.Equal(t, http.StatusUnauthorized, rec.Code)
	assert.Equal(t, "invalid_token", errorOf(t, rec))
}
