// Package wsorigin holds WebSocket CheckOrigin policies that block cross-site WebSocket hijacking.
package wsorigin

import (
	"net/http"
	"net/url"
	"strings"
)

// SameHost allows requests without an Origin header (non-browser clients) and browser
// requests whose Origin host matches the Host or X-Forwarded-Host the browser used.
// Page scripts cannot set either header, so neither can be forged cross-site.
func SameHost(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	if strings.EqualFold(u.Host, r.Host) {
		return true
	}
	forwarded, _, _ := strings.Cut(r.Header.Get("X-Forwarded-Host"), ",")
	forwarded = strings.TrimSpace(forwarded)
	return forwarded != "" && strings.EqualFold(u.Host, forwarded)
}

// NoBrowser rejects every request that carries an Origin header, for endpoints only servers dial.
func NoBrowser(r *http.Request) bool {
	return r.Header.Get("Origin") == ""
}
