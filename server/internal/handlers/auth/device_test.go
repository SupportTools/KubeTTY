package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/supporttools/KubeTTY/server/internal/auth"
)

type deviceTestEnv struct {
	h      *DeviceHandlers
	store  *auth.MockDeviceStore
	users  *auth.MockStore
	user   *auth.User
	clock  time.Time
	cliIP  string
	webIP  string
	approv *User
	mgr    *auth.Manager
}

func newDeviceTestEnv(t *testing.T) *deviceTestEnv {
	t.Helper()
	env := &deviceTestEnv{
		store: auth.NewMockDeviceStore(),
		users: auth.NewMockStore(),
		clock: time.Date(2026, 12, 5, 10, 0, 30, 0, time.UTC),
		cliIP: "203.0.113.7",
		webIP: "203.0.113.7",
	}
	env.user = &auth.User{ID: uuid.New(), Username: "alice", GitHubLogin: "alice", IsActive: true}
	env.users.AddUser(env.user)
	env.approv = &User{ID: env.user.ID, Username: "alice", GitHubLogin: "alice", Role: auth.RoleAdmin}
	cfg := auth.DefaultDeviceFlowConfig()
	cfg.Now = func() time.Time { return env.clock }
	mgr, err := auth.NewManager(env.users, "test-secret-key-that-is-at-least-32-bytes-long", "kubetty-test", 15*time.Minute, time.Hour)
	require.NoError(t, err)
	allow, err := ParseCLIAllowlist("admins")
	require.NoError(t, err)
	env.mgr = mgr
	env.h = &DeviceHandlers{Flow: auth.NewDeviceFlow(env.store, cfg), Users: env.users, Manager: mgr, Allow: allow}
	return env
}

func (e *deviceTestEnv) do(t *testing.T, handler http.HandlerFunc, ip string, user *User, body any) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	raw, err := json.Marshal(body)
	require.NoError(t, err)
	req := httptest.NewRequest(http.MethodPost, "/api/device/x", bytes.NewReader(raw))
	req.Host = "kubetty.example.com"
	req.Header.Set("CF-Connecting-IP", ip)
	req.Header.Set("X-Forwarded-Proto", "https")
	if user != nil {
		req = req.WithContext(ContextWithUser(req.Context(), user))
	}
	rec := httptest.NewRecorder()
	handler(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec, out
}

func (e *deviceTestEnv) start(t *testing.T) (deviceCode, userCode string) {
	t.Helper()
	rec, body := e.do(t, e.h.Code, e.cliIP, nil, map[string]string{"client_name": "matts-mac", "client_os": "darwin/arm64", "client_version": "1.0.0"})
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	return body["device_code"].(string), body["user_code"].(string)
}

func (e *deviceTestEnv) poll(t *testing.T, deviceCode string) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	e.clock = e.clock.Add(5 * time.Second)
	return e.do(t, e.h.Token, e.cliIP, nil, map[string]string{"device_code": deviceCode})
}

func TestDeviceCode_Response(t *testing.T) {
	env := newDeviceTestEnv(t)
	rec, body := env.do(t, env.h.Code, env.cliIP, nil, map[string]string{
		"client_name":    strings.Repeat("h", 100),
		"client_os":      "linux/amd64",
		"client_version": "1.2.3",
	})
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
	require.NotEmpty(t, body["device_code"])
	require.Regexp(t, `^[BCDFGHJKLMNPQRSTVWXZ]{4}-[BCDFGHJKLMNPQRSTVWXZ]{4}$`, body["user_code"])
	require.Equal(t, "https://kubetty.example.com/device", body["verification_uri"])
	require.EqualValues(t, 600, body["expires_in"])
	require.EqualValues(t, 5, body["interval"])

	c, err := env.h.Flow.Lookup(t.Context(), body["user_code"].(string))
	require.NoError(t, err)
	require.Len(t, c.ClientName, 64, "client-reported fields are clipped")
	require.Equal(t, env.cliIP, c.ClientIP, "the client IP comes from CF-Connecting-IP")
}

func TestDeviceCode_EleventhStartFromOneIPGets429(t *testing.T) {
	env := newDeviceTestEnv(t)
	for i := range 10 {
		rec, _ := env.do(t, env.h.Code, env.cliIP, nil, nil)
		require.Equal(t, http.StatusOK, rec.Code, "start %d", i+1)
	}
	rec, body := env.do(t, env.h.Code, env.cliIP, nil, nil)
	require.Equal(t, http.StatusTooManyRequests, rec.Code)
	require.Equal(t, "30", rec.Header().Get("Retry-After"))
	require.Equal(t, "rate_limited", body["error"])

	rec, _ = env.do(t, env.h.Code, "198.51.100.1", nil, nil)
	require.Equal(t, http.StatusOK, rec.Code, "another address is not limited")
}

func TestDeviceCode_StoreDown(t *testing.T) {
	env := newDeviceTestEnv(t)
	env.store.Err = errors.New("db down")
	rec, body := env.do(t, env.h.Code, env.cliIP, nil, nil)
	require.Equal(t, http.StatusServiceUnavailable, rec.Code)
	require.Equal(t, "temporarily_unavailable", body["error"])
}

func TestDeviceToken_ApproveFlow(t *testing.T) {
	env := newDeviceTestEnv(t)
	deviceCode, userCode := env.start(t)

	rec, body := env.poll(t, deviceCode)
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Equal(t, "authorization_pending", body["error"])

	rec, body = env.do(t, env.h.Token, env.cliIP, nil, map[string]string{"device_code": deviceCode})
	require.Equal(t, "slow_down", body["error"], "a poll in the same second is too fast")

	rec, body = env.do(t, env.h.Approve, env.webIP, env.approv, map[string]string{"user_code": strings.ToLower(userCode), "device_name": "  work laptop  "})
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, "approved", body["status"])
	require.Equal(t, "work laptop", body["device_name"])

	rec, body = env.poll(t, deviceCode)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
	require.True(t, strings.HasPrefix(body["device_token"].(string), "kdt_"))
	require.Equal(t, "work laptop", body["device_name"])
	require.NotEmpty(t, body["device_id"])
	require.NotEmpty(t, body["expires_at"])
	user := body["user"].(map[string]any)
	require.Equal(t, env.user.ID.String(), user["id"])
	require.Equal(t, "alice", user["username"])
	require.Equal(t, "alice", user["github_login"])
	claims, err := env.mgr.ValidateAccessToken(body["access_token"].(string))
	require.NoError(t, err)
	require.Equal(t, body["device_id"], claims.DeviceID, "the access token carries the did claim")
	require.NotEmpty(t, body["access_expires_at"])

	rec, body = env.poll(t, deviceCode)
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Equal(t, "expired_token", body["error"], "a code works once")
}

func TestDeviceToken_Deny(t *testing.T) {
	env := newDeviceTestEnv(t)
	deviceCode, userCode := env.start(t)

	rec, body := env.do(t, env.h.Deny, env.webIP, env.approv, map[string]string{"user_code": userCode})
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "denied", body["status"])

	_, body = env.poll(t, deviceCode)
	require.Equal(t, "access_denied", body["error"])

	rec, body = env.do(t, env.h.Approve, env.webIP, env.approv, map[string]string{"user_code": userCode, "device_name": "x"})
	require.Equal(t, http.StatusGone, rec.Code)
	require.Equal(t, "code_expired", body["error"])
}

func TestDeviceToken_Errors(t *testing.T) {
	env := newDeviceTestEnv(t)

	rec, body := env.do(t, env.h.Token, env.cliIP, nil, map[string]string{})
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Equal(t, "invalid_request", body["error"])

	rec, body = env.do(t, env.h.Token, env.cliIP, nil, map[string]string{"device_code": "nope"})
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Equal(t, "invalid_grant", body["error"])

	req := httptest.NewRequest(http.MethodPost, "/api/device/token", strings.NewReader("{not json"))
	rec = httptest.NewRecorder()
	env.h.Token(rec, req)
	require.Equal(t, http.StatusBadRequest, rec.Code)

	deviceCode, _ := env.start(t)
	env.clock = env.clock.Add(10 * time.Minute)
	_, body = env.poll(t, deviceCode)
	require.Equal(t, "expired_token", body["error"], "a code fails after 10 min")
}

func TestDeviceLookup(t *testing.T) {
	env := newDeviceTestEnv(t)
	_, userCode := env.start(t)

	rec, body := env.do(t, env.h.Lookup, env.webIP, env.approv, map[string]string{"user_code": strings.ReplaceAll(userCode, "-", "")})
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, userCode, body["user_code"])
	require.Equal(t, "matts-mac", body["client_name"])
	require.Equal(t, "darwin/arm64", body["client_os"])
	require.Equal(t, "1.0.0", body["client_version"])
	require.Equal(t, env.cliIP, body["client_ip"])
	require.Equal(t, true, body["same_network"])
	require.NotEmpty(t, body["requested_at"])
	require.NotEmpty(t, body["expires_at"])

	_, body = env.do(t, env.h.Lookup, "198.51.100.1", env.approv, map[string]string{"user_code": userCode})
	require.Equal(t, false, body["same_network"])

	rec, body = env.do(t, env.h.Lookup, env.webIP, env.approv, map[string]string{"user_code": "BCDF-BCDF"})
	require.Equal(t, http.StatusNotFound, rec.Code)
	require.Equal(t, "code_invalid", body["error"])

	env.clock = env.clock.Add(10 * time.Minute)
	rec, body = env.do(t, env.h.Lookup, env.webIP, env.approv, map[string]string{"user_code": userCode})
	require.Equal(t, http.StatusGone, rec.Code)
	require.Equal(t, "code_expired", body["error"])
}

func TestDeviceApprove_Validation(t *testing.T) {
	env := newDeviceTestEnv(t)
	_, userCode := env.start(t)

	for _, name := range []string{"", "   ", strings.Repeat("n", 41)} {
		rec, body := env.do(t, env.h.Approve, env.webIP, env.approv, map[string]string{"user_code": userCode, "device_name": name})
		require.Equal(t, http.StatusBadRequest, rec.Code, "name %q", name)
		require.Equal(t, "invalid_device_name", body["error"])
	}
	rec, _ := env.do(t, env.h.Approve, env.webIP, nil, map[string]string{"user_code": userCode, "device_name": "x"})
	require.Equal(t, http.StatusUnauthorized, rec.Code)

	rec, body := env.do(t, env.h.Approve, env.webIP, env.approv, map[string]string{"user_code": userCode, "device_name": strings.Repeat("ü", 40)})
	require.Equal(t, http.StatusOK, rec.Code, "40 characters is allowed")
	require.Equal(t, "approved", body["status"])
}

func TestParseCLIAllowlist(t *testing.T) {
	a, err := ParseCLIAllowlist("")
	require.NoError(t, err)
	require.False(t, a.Enabled(), "empty means off")

	a, err = ParseCLIAllowlist(" Admins , Alice,kubetty-smoke ,")
	require.NoError(t, err)
	require.True(t, a.Enabled())

	for _, bad := range []string{"bad name", "a/b", strings.Repeat("x", 65)} {
		_, err := ParseCLIAllowlist(bad)
		require.Error(t, err, bad)
	}
}

func TestCLIAllowlist_Allows(t *testing.T) {
	restricted := map[string]string{"kubetty-smoke": "test-project"}
	admin := &User{Username: "root-gh1", GitHubLogin: "root", Role: auth.RoleAdmin}
	member := &User{Username: "alice", GitHubLogin: "alice", Role: auth.RoleUser}
	smoke := &User{Username: "kubetty-smoke", Role: auth.RoleAdmin}
	breakglass := &User{Username: "breakglass", Role: auth.RoleAdmin}
	impostor := &User{Username: "kubetty-smoke-gh9", GitHubLogin: "someone", Role: auth.RoleUser}

	admins, _ := ParseCLIAllowlist("admins")
	require.True(t, admins.Allows(admin, restricted))
	require.True(t, admins.Allows(breakglass, restricted))
	require.False(t, admins.Allows(member, restricted))
	require.False(t, admins.Allows(smoke, restricted), "a restricted local user is not an admin even with an admin JWT role")
	require.False(t, admins.Allows(nil, restricted))

	named, _ := ParseCLIAllowlist("ALICE,kubetty-smoke")
	require.True(t, named.Allows(member, restricted), "names match case-insensitively")
	require.True(t, named.Allows(smoke, restricted))
	require.False(t, named.Allows(admin, restricted), "admins need the admins entry")
	require.False(t, named.Allows(impostor, restricted), "GitHub users match by login, not username")

	ghByName := &User{Username: "kubetty-smoke", GitHubLogin: "other", Role: auth.RoleUser}
	require.False(t, named.Allows(ghByName, restricted), "a GitHub account can't use a local name")
}

func TestRequireCLIAccess(t *testing.T) {
	allow, _ := ParseCLIAllowlist("alice")
	mw := RequireCLIAccess(allow, nil)

	rec, seen := serveWithUser(mw, httptest.NewRequest(http.MethodPost, "/api/device/lookup", nil), &User{Username: "alice", GitHubLogin: "alice"})
	require.Equal(t, http.StatusOK, rec.Code)
	require.NotNil(t, seen)

	rec, seen = serveWithUser(mw, httptest.NewRequest(http.MethodPost, "/api/device/lookup", nil), &User{Username: "bob", GitHubLogin: "bob", Role: auth.RoleAdmin})
	require.Equal(t, http.StatusNotFound, rec.Code)
	require.Nil(t, seen)

	rec, _ = serveWithUser(mw, httptest.NewRequest(http.MethodPost, "/api/device/lookup", nil), nil)
	require.Equal(t, http.StatusNotFound, rec.Code)
}

func (e *deviceTestEnv) login(t *testing.T) (deviceToken, deviceID string) {
	t.Helper()
	deviceCode, userCode := e.start(t)
	rec, _ := e.do(t, e.h.Approve, e.webIP, e.approv, map[string]string{"user_code": userCode, "device_name": "laptop"})
	require.Equal(t, http.StatusOK, rec.Code)
	rec, body := e.poll(t, deviceCode)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	return body["device_token"].(string), body["device_id"].(string)
}

func TestDeviceRefresh(t *testing.T) {
	env := newDeviceTestEnv(t)
	deviceToken, deviceID := env.login(t)

	rec, body := env.do(t, env.h.Refresh, env.cliIP, nil, map[string]string{"device_token": deviceToken})
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
	require.Equal(t, deviceID, body["device_id"])
	require.Equal(t, "laptop", body["device_name"])
	claims, err := env.mgr.ValidateAccessToken(body["access_token"].(string))
	require.NoError(t, err)
	require.Equal(t, deviceID, claims.DeviceID)
	require.Equal(t, auth.RoleAdmin, claims.Role)

	rec, body = env.do(t, env.h.Refresh, env.cliIP, nil, map[string]string{"device_token": "kdt_" + uuid.NewString() + ".c2VjcmV0"})
	require.Equal(t, http.StatusUnauthorized, rec.Code)
	require.Equal(t, "invalid_token", body["error"])

	env.h.Allow, _ = ParseCLIAllowlist("someone-else")
	rec, body = env.do(t, env.h.Refresh, env.cliIP, nil, map[string]string{"device_token": deviceToken})
	require.Equal(t, http.StatusNotFound, rec.Code, "a user taken off the allowlist gets no new access token")
	require.Equal(t, "not found", body["error"])
	env.h.Allow, _ = ParseCLIAllowlist("admins")

	env.mgr.SetAdmission(func(context.Context, *auth.User) (string, error) { return "", auth.ErrNotAdmitted })
	rec, body = env.do(t, env.h.Refresh, env.cliIP, nil, map[string]string{"device_token": deviceToken})
	require.Equal(t, http.StatusUnauthorized, rec.Code)
	require.Equal(t, "account_not_allowed", body["error"])
	env.mgr.SetAdmission(nil)

	rec, _ = env.do(t, env.h.RevokeDevice, env.webIP, env.approv, nil)
	require.Equal(t, http.StatusNotFound, rec.Code, "no id in the path")
	require.NoError(t, env.h.Flow.RevokeDevice(t.Context(), env.user.ID, uuid.MustParse(deviceID)))
	rec, body = env.do(t, env.h.Refresh, env.cliIP, nil, map[string]string{"device_token": deviceToken})
	require.Equal(t, http.StatusUnauthorized, rec.Code)
	require.Equal(t, "device_revoked", body["error"])

	deviceToken2, _ := env.login(t)
	env.clock = env.clock.Add(30 * 24 * time.Hour)
	rec, body = env.do(t, env.h.Refresh, env.cliIP, nil, map[string]string{"device_token": deviceToken2})
	require.Equal(t, http.StatusUnauthorized, rec.Code)
	require.Equal(t, "device_expired", body["error"])
}

func TestDeviceListAndRevoke(t *testing.T) {
	env := newDeviceTestEnv(t)
	_, first := env.login(t)
	env.clock = env.clock.Add(time.Minute)
	_, second := env.login(t)

	revoke := func(user *User, id string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodDelete, "/api/device/tokens/"+id, nil)
		req.SetPathValue("id", id)
		if user != nil {
			req = req.WithContext(ContextWithUser(req.Context(), user))
		}
		rec := httptest.NewRecorder()
		env.h.RevokeDevice(rec, req)
		return rec
	}
	other := &User{ID: uuid.New(), Username: "mallory"}
	require.Equal(t, http.StatusNotFound, revoke(other, first).Code, "another user can't revoke it")
	require.Equal(t, http.StatusNotFound, revoke(env.approv, "not-a-uuid").Code)
	require.Equal(t, http.StatusUnauthorized, revoke(nil, first).Code)
	require.Equal(t, http.StatusOK, revoke(env.approv, first).Code)
	require.Equal(t, http.StatusOK, revoke(env.approv, first).Code, "revoke is idempotent")

	req := httptest.NewRequest(http.MethodGet, "/api/device/tokens", nil)
	req = req.WithContext(ContextWithUser(req.Context(), env.approv))
	rec := httptest.NewRecorder()
	env.h.ListDevices(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
	var body struct {
		Devices []map[string]any `json:"devices"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	require.Len(t, body.Devices, 2)
	require.Equal(t, second, body.Devices[0]["id"], "newest first")
	require.Equal(t, "active", body.Devices[0]["status"])
	require.Equal(t, first, body.Devices[1]["id"])
	require.Equal(t, "revoked", body.Devices[1]["status"])
	require.NotNil(t, body.Devices[1]["revoked_at"])
	require.Equal(t, "laptop", body.Devices[0]["name"])

	env.clock = env.clock.Add(31 * 24 * time.Hour)
	rec = httptest.NewRecorder()
	env.h.ListDevices(rec, req)
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	require.Equal(t, "expired", body.Devices[0]["status"])
}

func TestScopeDeviceTokens(t *testing.T) {
	env := newDeviceTestEnv(t)
	deviceToken, deviceID := env.login(t)
	_, body := env.do(t, env.h.Refresh, env.cliIP, nil, map[string]string{"device_token": deviceToken})
	didToken := body["access_token"].(string)
	pair, err := env.mgr.IssueTokenPair(t.Context(), env.user, auth.TokenMetadata{})
	require.NoError(t, err)

	reached := false
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { reached = true })
	call := func(flow *auth.DeviceFlow, method, path, token string, cookie bool) *httptest.ResponseRecorder {
		reached = false
		req := httptest.NewRequest(method, path, nil)
		if cookie {
			req.AddCookie(&http.Cookie{Name: AccessTokenCookieName, Value: token})
		} else if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		ScopeDeviceTokens(env.mgr, flow)(next).ServeHTTP(rec, req)
		return rec
	}

	for _, path := range []string{"/api/ssh/cert", "/api/ssh/ca", "/ssh", "/mcp", "/api/projects", "/api/version", "/api/device/refresh"} {
		call(env.h.Flow, http.MethodGet, path, didToken, false)
		require.True(t, reached, path)
	}
	for _, path := range []string{"/api/admin/projects", "/api/tabs", "/ws", "/api/auth/me", "/api/auth/refresh", "/api/device/tokens", "/api/projects/x", "/"} {
		rec := call(env.h.Flow, http.MethodGet, path, didToken, false)
		require.Equal(t, http.StatusForbidden, rec.Code, path)
		require.False(t, reached, path)
	}
	rec := call(env.h.Flow, http.MethodGet, "/api/admin/projects", didToken, true)
	require.Equal(t, http.StatusForbidden, rec.Code, "a did token in the cookie gets the same scope")

	call(env.h.Flow, http.MethodGet, "/api/admin/projects", pair.AccessToken, false)
	require.True(t, reached, "browser tokens are untouched")
	call(env.h.Flow, http.MethodGet, "/api/admin/projects", "garbage", false)
	require.True(t, reached, "invalid tokens are left to RequireAuth")
	call(env.h.Flow, http.MethodGet, "/api/admin/projects", "", false)
	require.True(t, reached)

	rec = call(nil, http.MethodGet, "/api/projects", didToken, false)
	require.Equal(t, http.StatusUnauthorized, rec.Code, "with device login off, did tokens are refused")

	require.NoError(t, env.h.Flow.RevokeDevice(t.Context(), env.user.ID, uuid.MustParse(deviceID)))
	rec = call(env.h.Flow, http.MethodGet, "/api/ssh/cert", didToken, false)
	require.Equal(t, http.StatusUnauthorized, rec.Code, "an issued access token stops working when its device is revoked")
	require.False(t, reached)

	env.store.Err = errors.New("db down")
	rec = call(env.h.Flow, http.MethodGet, "/api/ssh/cert", didToken, false)
	require.Equal(t, http.StatusServiceUnavailable, rec.Code, "a failed check refuses")
	require.False(t, reached)
}

func TestAuthRefresh_RefusesDeviceTokens(t *testing.T) {
	env := newDeviceTestEnv(t)
	deviceToken, _ := env.login(t)
	h := NewAuthRefreshHandler(newTestConfig(), env.mgr)

	for _, req := range []*http.Request{
		httptest.NewRequest(http.MethodPost, "/api/auth/refresh", strings.NewReader(`{"refreshToken":"`+deviceToken+`"}`)),
		func() *http.Request {
			r := httptest.NewRequest(http.MethodPost, "/api/auth/refresh", nil)
			r.AddCookie(&http.Cookie{Name: RefreshTokenCookieName, Value: deviceToken})
			return r
		}(),
	} {
		rec := httptest.NewRecorder()
		h(rec, req)
		require.Equal(t, http.StatusUnauthorized, rec.Code)
		require.Contains(t, rec.Body.String(), "device tokens can't refresh here")
	}
}
