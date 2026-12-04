package server

import (
	"crypto/subtle"
	"net/http"
)

// EdgeSecretHeader carries the secret that a Cloudflare request header rule adds to every request for the KubeTTY hosts.
const EdgeSecretHeader = "X-Kubetty-Edge-Secret"

// EdgeSecretMiddleware drops CF-Connecting-IP from requests that lack the edge secret, so only
// Cloudflare can set the client IP. An empty secret keeps CF-Connecting-IP on every request.
// The edge secret header never reaches next.
func EdgeSecretMiddleware(secret string) func(http.Handler) http.Handler {
	want := []byte(secret)
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			got := []byte(r.Header.Get(EdgeSecretHeader))
			r.Header.Del(EdgeSecretHeader)
			if len(want) > 0 && subtle.ConstantTimeCompare(got, want) != 1 {
				r.Header.Del("CF-Connecting-IP")
			}
			next.ServeHTTP(w, r)
		})
	}
}
