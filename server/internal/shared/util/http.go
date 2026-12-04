// Package util provides common HTTP utility functions for KubeTTY server components.
//
// This package offers standardized helpers for JSON response writing, client IP extraction
// from Cloudflare's CF-Connecting-IP header, and WebSocket scheme detection based on TLS configuration.
//
// Key features:
//   - Safe JSON encoding with atomic header/body writes
//   - Client IP from CF-Connecting-IP, else RemoteAddr
//   - Automatic ws/wss scheme selection based on TLS
//
// These utilities are shared across gateway, project, and handler packages to ensure
// consistent HTTP request/response handling throughout the KubeTTY application.
package util

import (
	"bytes"
	"encoding/json"
	"net"
	"net/http"
	"strings"
)

// WriteJSON writes a JSON response with the specified status code.
// It encodes the payload to a buffer first, then sets headers and writes
// the response body. This ensures headers are only sent if encoding succeeds.
// Returns any encoding error encountered.
func WriteJSON(w http.ResponseWriter, status int, payload any) error {
	// Encode to buffer first to ensure encoding succeeds
	var buf bytes.Buffer
	if err := json.NewEncoder(&buf).Encode(payload); err != nil {
		// Encoding failed - don't send any headers
		return err
	}

	// Encoding succeeded - now set headers and write response
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if !bodyAllowedForStatus(status) {
		// RFC 9110: 1xx, 204 and 304 responses carry no body. net/http
		// rejects a Write for them with http.ErrBodyNotAllowed (and, since
		// Go 1.26, so does httptest.ResponseRecorder), so skip the body.
		return nil
	}
	_, err := w.Write(buf.Bytes())
	return err
}

// bodyAllowedForStatus reports whether a response with the given status
// may include a body, mirroring net/http's internal rule.
func bodyAllowedForStatus(status int) bool {
	switch {
	case status >= 100 && status <= 199:
		return false
	case status == http.StatusNoContent:
		return false
	case status == http.StatusNotModified:
		return false
	}
	return true
}

// ClientIPFromRequest returns CF-Connecting-IP when set, else the RemoteAddr host; it ignores the client-controlled X-Forwarded-For.
func ClientIPFromRequest(r *http.Request) string {
	if r == nil {
		return ""
	}
	if ip := strings.TrimSpace(r.Header.Get("CF-Connecting-IP")); ip != "" {
		return ip
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err == nil {
		return host
	}
	return r.RemoteAddr
}

// WebSocketScheme determines the appropriate WebSocket scheme (ws or wss)
// based on the request's TLS configuration and X-Forwarded-Proto header.
func WebSocketScheme(r *http.Request) string {
	if r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
		return "wss"
	}
	return "ws"
}
