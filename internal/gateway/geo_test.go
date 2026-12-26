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

func TestDisableCountriesCancelsOutstandingLookup(t *testing.T) {
	started, canceled := make(chan struct{}), make(chan struct{})
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
		close(canceled)
	}))
	defer provider.Close()
	g := NewGeo(t.TempDir())
	defer g.Close()
	g.endpoint = provider.URL + "/"
	if err := g.SetEnabled(true); err != nil {
		t.Fatal(err)
	}
	g.Countries([]ClientActivity{{IP: "8.8.8.8"}})
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("lookup did not start")
	}
	if err := g.SetEnabled(false); err != nil {
		t.Fatal(err)
	}
	select {
	case <-canceled:
	case <-time.After(time.Second):
		t.Fatal("lookup not canceled")
	}
	if err := g.SetEnabled(true); err != nil {
		t.Fatal(err)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.cache) != 0 || len(g.pending) != 0 || len(g.quota.Attempts) != 1 {
		t.Fatal("lookup data retained or quota reset")
	}
}
