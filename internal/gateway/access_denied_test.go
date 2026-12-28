package gateway

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestAdminAccessDenialMarker(t *testing.T) {
	g := New(nil)
	defer g.CloseIdleConnections()
	h := g.Admin("", "gateway.test", func(context.Context, string) (string, error) {
		return "", errors.New("unrecognized administrator")
	})
	for _, tc := range []struct{ name, host, origin, marker string }{
		{"identity rejected", "gateway.test", "https://gateway.test", "denied"},
		{"incorrect host", "wrong.test", "https://gateway.test", ""},
		{"origin rejected", "gateway.test", "https://other.test", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "https://"+tc.host+"/api/status", nil)
			r.Header.Set("Origin", tc.origin)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != http.StatusForbidden || w.Header().Get("X-TS-Egress-Access") != tc.marker {
				t.Fatalf("unexpected status %d or marker %q", w.Code, w.Header().Get("X-TS-Egress-Access"))
			}
		})
	}
}
