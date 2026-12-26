package ui

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestStyleNonceMatchesPolicyAndChangesPerResponse(t *testing.T) {
	previous := ""
	for range 2 {
		w := httptest.NewRecorder()
		SetSecurityPolicy(w)
		Serve(w, httptest.NewRequest("GET", "/dashboard", nil), "dashboard")
		policy := w.Header().Get("Content-Security-Policy")
		_, rest, ok := strings.Cut(policy, "'nonce-")
		if !ok {
			t.Fatal("missing style nonce")
		}
		nonce, _, _ := strings.Cut(rest, "'")
		if nonce == "" || nonce == previous {
			t.Fatal("nonce absent or reused")
		}
		if !strings.Contains(w.Body.String(), `<meta name="csp-nonce" content="`+nonce+`">`) {
			t.Fatal("meta does not match policy")
		}
		if !strings.Contains(policy, "script-src 'self';") || strings.Contains(policy, "style-src 'self' 'unsafe-inline'") {
			t.Fatal("policy weakened", policy)
		}
		previous = nonce
	}
}

func TestConsoleRequestBoundary(t *testing.T) {
	const origin = "https://admin.example.test"
	for _, method := range []string{"GET", "HEAD", "POST", "PUT", "PATCH", "DELETE"} {
		t.Run(method, func(t *testing.T) {
			newRequest := func() *http.Request {
				r := httptest.NewRequest(method, origin+"/api/activity?geolocation=enabled", nil)
				r.Header.Set("Sec-Fetch-Site", "same-origin")
				r.Header.Set("Content-Type", "application/json")
				r.Header.Set("Origin", origin)
				r.Header.Set("X-TS-Egress", "1")
				return r
			}
			if !ValidConsoleRequest(newRequest(), origin) {
				t.Fatal("same-origin request failed")
			}
			for _, site := range []string{"same-site", "cross-site"} {
				r := newRequest()
				r.Header.Set("Sec-Fetch-Site", site)
				if ValidConsoleRequest(r, origin) {
					t.Fatal("unexpected access", site)
				}
			}
			r := newRequest()
			r.Header.Set("Origin", "https://other.example.test")
			if ValidConsoleRequest(r, origin) {
				t.Fatal("foreign origin accepted")
			}
			read := method == "GET" || method == "HEAD"
			r = newRequest()
			r.Header = http.Header{}
			if ValidConsoleRequest(r, origin) != read {
				t.Fatal("unexpected result without browser headers")
			}
			for _, key := range []string{"Origin", "Sec-Fetch-Site", "X-TS-Egress", "Content-Type"} {
				if read && (key == "X-TS-Egress" || key == "Content-Type") {
					continue
				}
				r := newRequest()
				r.Header.Add(key, r.Header.Get(key))
				if ValidConsoleRequest(r, origin) {
					t.Fatal("ambiguous header accepted", key)
				}
			}
		})
	}
	page := httptest.NewRequest("GET", origin+"/settings", nil)
	page.Header.Set("Sec-Fetch-Site", "cross-site")
	if !ValidConsoleRequest(page, origin) {
		t.Fatal("navigation to UI blocked")
	}
}
