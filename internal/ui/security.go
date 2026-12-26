package ui

import (
	"crypto/rand"
	"encoding/base64"
	"net/http"
	"strings"
)

// React Aria reads csp-nonce when inserting its interaction/overlay styles.
// Keep scripts self-hosted and permit only nonce-bearing inline style elements.
func SetSecurityPolicy(w http.ResponseWriter) {
	var random [24]byte
	if _, err := rand.Read(random[:]); err != nil {
		panic(err)
	}
	nonce := base64.StdEncoding.EncodeToString(random[:])
	w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self' 'nonce-"+nonce+"'; style-src-attr 'unsafe-inline'; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
}

// ValidConsoleRequest applies the same browser boundary to both management
// listeners. An activity GET can trigger opted-in country lookups, so reject
// cross-origin API reads as well as all ambiguous or unmarked writes.
func ValidConsoleRequest(r *http.Request, origin string) bool {
	read := r.Method == http.MethodGet || r.Method == http.MethodHead
	if read && !strings.HasPrefix(r.URL.Path, "/api/") {
		return true // allow normal navigation to the UI
	}
	if origin == "" {
		return false
	}
	if site := r.Header.Values("Sec-Fetch-Site"); len(site) > 0 && (len(site) != 1 || site[0] != "same-origin" && site[0] != "none") {
		return false
	}
	origins := r.Header.Values("Origin")
	if read && len(origins) == 0 {
		return true
	}
	if len(origins) != 1 || origins[0] != origin {
		return false
	}
	if read {
		return true
	}
	types, markers := r.Header.Values("Content-Type"), r.Header.Values("X-TS-Egress")
	return len(types) == 1 && types[0] == "application/json" && len(markers) == 1 && markers[0] == "1"
}
