package setup

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"ts-egress/internal/gateway"
)

func TestPublicHTTPSChangesRequireReviewedRoutes(t *testing.T) {
	s, store, _ := fixture(t)
	g := testGateway()
	defer g.CloseIdleConnections()
	if err := store.Claim("a long test password"); err != nil {
		t.Fatal(err)
	}
	const host = "gateway.example.ts.net"
	const actor = "owner@example.test"
	h := g.AdminWithSetup("", host, "https://"+host, func(context.Context, string) (string, error) {
		return actor, nil
	}, s.Tailnet())
	save := func(v Settings, review string) int {
		payload, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest(http.MethodPut, "https://"+host+"/api/setup/settings", bytes.NewReader(payload))
		r.Header.Set("Origin", "https://"+host)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-TS-Egress", "1")
		r.Header.Set("If-Match", strconv.FormatUint(store.Revision(), 10))
		r.Header.Set("X-Confirm-Admin-Change", "1")
		if review != "" {
			r.Header.Set("X-Confirm-Public-HTTPS-Revision", review)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	v := store.Get()
	v.Email = actor
	v.Admins = []string{actor}
	if code := save(v, ""); code != http.StatusNoContent {
		t.Fatalf("unrelated edit failed with %d", code)
	}
	for _, accept := range []bool{true, false} {
		v.AcceptTerms = accept
		stale := strconv.FormatUint(g.Revision(), 10)
		g.Replace([]gateway.Route{{Domain: "site.example.test", Upstream: "http://backend", Enabled: accept}})
		original := store.Revision()
		for _, review := range []string{"", "invalid", stale} {
			if code := save(v, review); code != http.StatusConflict || store.Revision() != original || store.Get().AcceptTerms == accept {
				t.Fatalf("accept=%t review=%q code=%d, expected conflict without a change", accept, review, code)
			}
		}
		if code := save(v, strconv.FormatUint(g.Revision(), 10)); code != http.StatusNoContent || store.Get().AcceptTerms != accept {
			t.Fatalf("accept=%t current review failed with %d", accept, code)
		}
	}
}
