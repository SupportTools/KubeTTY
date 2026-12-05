package auth

import (
	"context"
	"errors"
	"net/http"

	"github.com/google/uuid"

	"github.com/supporttools/KubeTTY/server/internal/auth"
	"github.com/supporttools/KubeTTY/server/internal/shared/util"

	log "github.com/sirupsen/logrus"
)

// DeviceTokenRouteAllowed lists the routes an access token with a did claim may call.
func DeviceTokenRouteAllowed(r *http.Request) bool {
	switch r.URL.Path {
	case "/api/ssh/cert", "/api/ssh/ca", "/ssh", "/mcp", "/api/projects", "/api/version", "/api/device/refresh":
		return true
	}
	return false
}

// ScopeDeviceTokens wraps the whole mux. An access token minted from a device
// token passes only DeviceTokenRouteAllowed, and only while its device is
// active. flow is nil while device login is off, which refuses such tokens.
func ScopeDeviceTokens(mgr *auth.Manager, flow *auth.DeviceFlow) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		if mgr == nil {
			return next
		}
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			did, subject, ok := mgr.AccessTokenDevice(AccessTokenFromRequest(r))
			if !ok || did == "" {
				next.ServeHTTP(w, r)
				return
			}
			if !DeviceTokenRouteAllowed(r) {
				log.WithFields(log.Fields{"path": r.URL.Path, "device_id": did}).Warn("auth/device: device token used on a route outside its scope")
				_ = util.WriteJSON(w, http.StatusForbidden, map[string]any{"error": "device tokens can't use this route"})
				return
			}
			if err := checkDevice(r.Context(), flow, did, subject); err != nil {
				writeDeviceCheckError(w, err, did)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

func checkDevice(ctx context.Context, flow *auth.DeviceFlow, did, subject string) error {
	deviceID, err1 := uuid.Parse(did)
	userID, err2 := uuid.Parse(subject)
	if err1 != nil || err2 != nil {
		return auth.ErrTokenMalformed
	}
	if flow == nil {
		return auth.ErrTokenRevoked
	}
	return flow.CheckDevice(ctx, deviceID, userID)
}

func writeDeviceCheckError(w http.ResponseWriter, err error, did string) {
	w.Header().Set("WWW-Authenticate", `Bearer realm="kubetty"`)
	switch {
	case errors.Is(err, auth.ErrTokenRevoked):
		_ = util.WriteJSON(w, http.StatusUnauthorized, map[string]any{"error": "device revoked"})
	case errors.Is(err, auth.ErrTokenExpired):
		_ = util.WriteJSON(w, http.StatusUnauthorized, map[string]any{"error": "device expired"})
	case errors.Is(err, auth.ErrTokenMalformed):
		_ = util.WriteJSON(w, http.StatusUnauthorized, map[string]any{"error": "token malformed"})
	default:
		w.Header().Del("WWW-Authenticate")
		log.WithError(err).WithField("device_id", did).Error("auth/device: device check failed")
		_ = util.WriteJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "device check unavailable, try again"})
	}
}
