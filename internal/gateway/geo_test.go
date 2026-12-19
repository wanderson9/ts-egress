package gateway

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestGeoLookupCapsRetryAfter(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "999999999")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer srv.Close()

	g := NewGeo(t.TempDir())
	defer g.Close()
	g.endpoint = srv.URL + "/"

	before := time.Now()
	g.lookup(context.Background(), "203.0.113.10")
	after := time.Now()

	g.mu.Lock()
	blockedUntil := g.quota.BlockedUntil
	g.mu.Unlock()

	if blockedUntil.Before(before.Add(maxGeoRetryAfter - time.Minute)) {
		t.Fatalf("blockedUntil too short: %v", blockedUntil)
	}
	if blockedUntil.After(after.Add(maxGeoRetryAfter + time.Second)) {
		t.Fatalf("blockedUntil exceeded cap (%v): %v", maxGeoRetryAfter, blockedUntil)
	}
}
