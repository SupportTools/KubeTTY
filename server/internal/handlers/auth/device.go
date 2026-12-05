package auth

import (
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/supporttools/KubeTTY/server/internal/auth"
	"github.com/supporttools/KubeTTY/server/internal/shared/util"

	log "github.com/sirupsen/logrus"
)

const (
	maxDeviceBody       = 4 << 10
	maxClientFieldRunes = 64
	MaxDeviceNameRunes  = 40
)

// DeviceHandlers serves the CLI device login. Code, Token and Refresh are
// public; the rest need a signed-in, allowlisted user.
type DeviceHandlers struct {
	Flow       *auth.DeviceFlow
	Users      auth.Store
	Manager    *auth.Manager
	Allow      CLIAllowlist
	Restricted map[string]string
}

type deviceCodeRequest struct {
	ClientName    string `json:"client_name"`
	ClientOS      string `json:"client_os"`
	ClientVersion string `json:"client_version"`
}

type deviceTokenRequest struct {
	DeviceCode string `json:"device_code"`
}

type deviceRefreshRequest struct {
	DeviceToken string `json:"device_token"`
}

type userCodeRequest struct {
	UserCode   string `json:"user_code"`
	DeviceName string `json:"device_name"`
}

func (h *DeviceHandlers) Code(w http.ResponseWriter, r *http.Request) {
	var req deviceCodeRequest
	if !decodeDeviceBody(w, r, &req) {
		return
	}
	start, err := h.Flow.Start(r.Context(), auth.DeviceClient{
		Name:    clip(req.ClientName, maxClientFieldRunes),
		OS:      clip(req.ClientOS, maxClientFieldRunes),
		Version: clip(req.ClientVersion, maxClientFieldRunes),
		IP:      util.ClientIPFromRequest(r),
	})
	var rl *auth.RateLimitError
	if errors.As(err, &rl) {
		secs := int(math.Ceil(rl.RetryAfter.Seconds()))
		w.Header().Set("Retry-After", strconv.Itoa(secs))
		log.WithField("client_ip", util.ClientIPFromRequest(r)).Warn("auth/device: device code rate limit hit")
		writeOAuthError(w, http.StatusTooManyRequests, "rate_limited", "too many device logins from this address, try again in "+strconv.Itoa(secs)+" s")
		return
	}
	if err != nil {
		log.WithError(err).Error("auth/device: start failed")
		writeOAuthError(w, http.StatusServiceUnavailable, "temporarily_unavailable", "could not start device login, try again")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	_ = util.WriteJSON(w, http.StatusOK, map[string]any{
		"device_code":      start.DeviceCode,
		"user_code":        start.UserCode,
		"verification_uri": verificationURI(r),
		"expires_in":       int(start.ExpiresIn / time.Second),
		"interval":         int(start.Interval / time.Second),
	})
}

func (h *DeviceHandlers) Token(w http.ResponseWriter, r *http.Request) {
	var req deviceTokenRequest
	if !decodeDeviceBody(w, r, &req) {
		return
	}
	if req.DeviceCode == "" {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "device_code is required")
		return
	}
	tok, plain, err := h.Flow.Poll(r.Context(), req.DeviceCode)
	switch {
	case errors.Is(err, auth.ErrAuthorizationPending):
		writeOAuthError(w, http.StatusBadRequest, "authorization_pending", "waiting for approval in the browser")
		return
	case errors.Is(err, auth.ErrSlowDown):
		writeOAuthError(w, http.StatusBadRequest, "slow_down", "polling too fast")
		return
	case errors.Is(err, auth.ErrAccessDenied):
		writeOAuthError(w, http.StatusBadRequest, "access_denied", "the device login was denied")
		return
	case errors.Is(err, auth.ErrDeviceCodeExpired):
		writeOAuthError(w, http.StatusBadRequest, "expired_token", "code expired or already used, run kubetty login again")
		return
	case errors.Is(err, auth.ErrDeviceCodeNotFound):
		writeOAuthError(w, http.StatusBadRequest, "invalid_grant", "unknown device code")
		return
	case err != nil:
		log.WithError(err).Error("auth/device: poll failed")
		writeOAuthError(w, http.StatusServiceUnavailable, "temporarily_unavailable", "try again")
		return
	}

	user := map[string]any{"id": tok.UserID.String()}
	if u, err := h.Users.GetUser(r.Context(), tok.UserID); err == nil {
		user["username"] = u.Username
		user["github_login"] = u.GitHubLogin
	} else {
		log.WithError(err).WithField("user_id", tok.UserID.String()).Warn("auth/device: user lookup for token response failed")
	}
	log.WithFields(log.Fields{
		"device_id":   tok.ID.String(),
		"device_name": tok.Name,
		"user_id":     tok.UserID.String(),
		"client_ip":   util.ClientIPFromRequest(r),
	}).Info("auth/device: device token issued")
	body := map[string]any{
		"device_token": plain,
		"device_id":    tok.ID.String(),
		"device_name":  tok.Name,
		"expires_at":   tok.ExpiresAt,
		"user":         user,
	}
	if access, err := h.Manager.IssueDeviceAccessToken(r.Context(), tok); err == nil {
		body["access_token"] = access.Token
		body["access_expires_at"] = access.ExpiresAt
	} else {
		log.WithError(err).WithField("device_id", tok.ID.String()).Warn("auth/device: no access token with the new device token")
	}
	w.Header().Set("Cache-Control", "no-store")
	_ = util.WriteJSON(w, http.StatusOK, body)
}

// Refresh trades a device token for an access token with its did claim.
func (h *DeviceHandlers) Refresh(w http.ResponseWriter, r *http.Request) {
	var req deviceRefreshRequest
	if !decodeDeviceBody(w, r, &req) {
		return
	}
	tok, err := h.Flow.AuthenticateDevice(r.Context(), strings.TrimSpace(req.DeviceToken))
	switch {
	case errors.Is(err, auth.ErrTokenMalformed):
		writeOAuthError(w, http.StatusUnauthorized, "invalid_token", "unknown device token, run kubetty login")
		return
	case errors.Is(err, auth.ErrTokenRevoked):
		writeOAuthError(w, http.StatusUnauthorized, "device_revoked", "this device was revoked, run kubetty login")
		return
	case errors.Is(err, auth.ErrTokenExpired):
		writeOAuthError(w, http.StatusUnauthorized, "device_expired", "this device login expired, run kubetty login")
		return
	case err != nil:
		log.WithError(err).Error("auth/device: device token check failed")
		writeOAuthError(w, http.StatusServiceUnavailable, "temporarily_unavailable", "try again")
		return
	}

	access, err := h.Manager.IssueDeviceAccessToken(r.Context(), tok)
	switch {
	case errors.Is(err, auth.ErrNotAdmitted), errors.Is(err, auth.ErrInvalidCredentials), errors.Is(err, auth.ErrUserNotFound):
		writeOAuthError(w, http.StatusUnauthorized, "account_not_allowed", "this account may no longer sign in")
		return
	case err != nil:
		log.WithError(err).WithField("device_id", tok.ID.String()).Error("auth/device: access token for device failed")
		writeOAuthError(w, http.StatusServiceUnavailable, "temporarily_unavailable", "try again")
		return
	}
	u := &User{ID: access.User.ID, Username: access.User.Username, GitHubLogin: access.User.GitHubLogin, Role: access.Role}
	if !h.Allow.Allows(u, h.Restricted) {
		log.WithFields(log.Fields{"device_id": tok.ID.String(), "username": u.Username}).Info("auth/device: refresh refused, user left the CLI allowlist")
		WriteNotFound(w)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	_ = util.WriteJSON(w, http.StatusOK, map[string]any{
		"access_token":      access.Token,
		"access_expires_at": access.ExpiresAt,
		"device_id":         tok.ID.String(),
		"device_name":       tok.Name,
		"expires_at":        tok.ExpiresAt,
	})
}

// ListDevices returns the user's devices, newest first, revoked and expired included.
func (h *DeviceHandlers) ListDevices(w http.ResponseWriter, r *http.Request) {
	user := UserFromContext(r.Context())
	if user == nil {
		_ = util.WriteJSON(w, http.StatusUnauthorized, map[string]any{"error": "authentication required"})
		return
	}
	tokens, err := h.Flow.ListDevices(r.Context(), user.ID)
	if err != nil {
		log.WithError(err).Error("auth/device: list devices failed")
		_ = util.WriteJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "unavailable"})
		return
	}
	now := h.Flow.Now()
	devices := make([]map[string]any, 0, len(tokens))
	for _, t := range tokens {
		status := "active"
		switch {
		case t.RevokedAt != nil:
			status = "revoked"
		case !now.Before(t.ExpiresAt):
			status = "expired"
		}
		devices = append(devices, map[string]any{
			"id":             t.ID.String(),
			"name":           t.Name,
			"client_os":      t.ClientOS,
			"client_version": t.ClientVersion,
			"client_ip":      t.ClientIP,
			"created_at":     t.CreatedAt,
			"expires_at":     t.ExpiresAt,
			"last_used_at":   t.LastUsedAt,
			"revoked_at":     t.RevokedAt,
			"status":         status,
		})
	}
	_ = util.WriteJSON(w, http.StatusOK, map[string]any{"devices": devices})
}

// RevokeDevice revokes one of the user's devices; its access tokens stop working at once.
func (h *DeviceHandlers) RevokeDevice(w http.ResponseWriter, r *http.Request) {
	user := UserFromContext(r.Context())
	if user == nil {
		_ = util.WriteJSON(w, http.StatusUnauthorized, map[string]any{"error": "authentication required"})
		return
	}
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		_ = util.WriteJSON(w, http.StatusNotFound, map[string]any{"error": "device_not_found"})
		return
	}
	err = h.Flow.RevokeDevice(r.Context(), user.ID, id)
	if errors.Is(err, auth.ErrDeviceTokenNotFound) {
		_ = util.WriteJSON(w, http.StatusNotFound, map[string]any{"error": "device_not_found"})
		return
	}
	if err != nil {
		log.WithError(err).Error("auth/device: revoke failed")
		_ = util.WriteJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "unavailable"})
		return
	}
	log.WithFields(log.Fields{
		"device_id":  id.String(),
		"user_id":    user.ID.String(),
		"username":   user.Username,
		"browser_ip": util.ClientIPFromRequest(r),
	}).Info("auth/device: device revoked")
	_ = util.WriteJSON(w, http.StatusOK, map[string]any{"status": "revoked"})
}

func (h *DeviceHandlers) Lookup(w http.ResponseWriter, r *http.Request) {
	var req userCodeRequest
	if !decodeDeviceBody(w, r, &req) {
		return
	}
	c, err := h.Flow.Lookup(r.Context(), req.UserCode)
	if writeUserCodeError(w, err) {
		return
	}
	_ = util.WriteJSON(w, http.StatusOK, map[string]any{
		"user_code":      auth.FormatUserCode(c.UserCode),
		"client_name":    c.ClientName,
		"client_os":      c.ClientOS,
		"client_version": c.ClientVersion,
		"client_ip":      c.ClientIP,
		"same_network":   c.ClientIP != "" && c.ClientIP == util.ClientIPFromRequest(r),
		"requested_at":   c.CreatedAt,
		"expires_at":     c.ExpiresAt,
	})
}

func (h *DeviceHandlers) Approve(w http.ResponseWriter, r *http.Request) {
	h.decide(w, r, true)
}

func (h *DeviceHandlers) Deny(w http.ResponseWriter, r *http.Request) {
	h.decide(w, r, false)
}

func (h *DeviceHandlers) decide(w http.ResponseWriter, r *http.Request, approve bool) {
	user := UserFromContext(r.Context())
	if user == nil {
		_ = util.WriteJSON(w, http.StatusUnauthorized, map[string]any{"error": "authentication required"})
		return
	}
	var req userCodeRequest
	if !decodeDeviceBody(w, r, &req) {
		return
	}
	name := strings.TrimSpace(req.DeviceName)
	if approve && (name == "" || utf8.RuneCountInString(name) > MaxDeviceNameRunes) {
		_ = util.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_device_name"})
		return
	}
	c, err := h.Flow.Decide(r.Context(), req.UserCode, user.ID, approve, name)
	if writeUserCodeError(w, err) {
		return
	}
	status, msg := "approved", "auth/device: code approved"
	if !approve {
		status, msg = "denied", "auth/device: code denied"
	}
	log.WithFields(log.Fields{
		"code_id":     c.ID.String(),
		"user_id":     user.ID.String(),
		"username":    user.Username,
		"device_name": c.DeviceName,
		"cli_ip":      c.ClientIP,
		"browser_ip":  util.ClientIPFromRequest(r),
		"client_name": c.ClientName,
		"client_os":   c.ClientOS,
	}).Info(msg)
	body := map[string]any{"status": status}
	if approve {
		body["device_name"] = c.DeviceName
	}
	_ = util.WriteJSON(w, http.StatusOK, body)
}

func writeUserCodeError(w http.ResponseWriter, err error) bool {
	switch {
	case err == nil:
		return false
	case errors.Is(err, auth.ErrDeviceCodeNotFound):
		_ = util.WriteJSON(w, http.StatusNotFound, map[string]any{"error": "code_invalid"})
	case errors.Is(err, auth.ErrDeviceCodeExpired):
		_ = util.WriteJSON(w, http.StatusGone, map[string]any{"error": "code_expired"})
	default:
		log.WithError(err).Error("auth/device: user code request failed")
		_ = util.WriteJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "unavailable"})
	}
	return true
}

func decodeDeviceBody(w http.ResponseWriter, r *http.Request, dst any) bool {
	err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxDeviceBody)).Decode(dst)
	if err != nil && !errors.Is(err, io.EOF) {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "invalid JSON body")
		return false
	}
	return true
}

func writeOAuthError(w http.ResponseWriter, status int, code, description string) {
	_ = util.WriteJSON(w, status, map[string]any{"error": code, "error_description": description})
}

func verificationURI(r *http.Request) string {
	scheme := "http"
	if util.WebSocketScheme(r) == "wss" {
		scheme = "https"
	}
	return scheme + "://" + r.Host + "/device"
}

func clip(s string, max int) string {
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	return string([]rune(s)[:max])
}
