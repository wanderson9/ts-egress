package gateway

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestPinnedTransportsDoNotShareConnections(t *testing.T) {
	servers := map[string]string{}
	for _, id := range []string{"device-one", "device-two"} {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, id) }))
		defer s.Close()
		servers[id] = s.Listener.Addr().String()
	}
	g := New(nil)
	defer g.CloseIdleConnections()
	g.DialPeer = func(ctx context.Context, id, network, address string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, servers[id])
	}
	var routes []Route
	for _, id := range []string{"device-one", "device-two", ""} {
		routes = append(routes, Route{Domain: "app" + id + ".test", Upstream: "http://same-name", PeerID: id, Enabled: true})
	}
	g.Replace(routes)
	for _, route := range routes {
		w := httptest.NewRecorder()
		g.ServeHTTP(w, httptest.NewRequest("GET", "http://"+route.Domain+"/", nil))
		if route.PeerID == "" {
			if w.Code != 404 {
				t.Fatal("unbound legacy route connected", w.Code)
			}
		} else if w.Body.String() != route.PeerID {
			t.Fatal("wrong backend", w.Body.String())
		}
	}
}

func TestPinnedTLSProbesUseSameVerifiedHTTP2Transport(t *testing.T) {
	up := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor != 2 || r.Host != "public.test" {
			t.Errorf("unexpected protocol or host: %s %s", r.Proto, r.Host)
		}
		io.WriteString(w, "test")
	}))
	up.EnableHTTP2 = true
	up.StartTLS()
	defer up.Close()
	g := New(nil)
	defer g.CloseIdleConnections()
	g.Health = NewHealth(t.TempDir())
	g.transport.TLSClientConfig = up.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
	var dials atomic.Int32
	g.DialPeer = func(ctx context.Context, id, network, addr string) (net.Conn, error) {
		if id != "original" || addr != up.Listener.Addr().String() {
			t.Errorf("unpinned connection %s %s", id, addr)
		}
		dials.Add(1)
		return (&net.Dialer{}).DialContext(ctx, network, addr)
	}
	route := Route{Domain: "public.test", Upstream: up.URL, Enabled: true, PeerID: "original"}
	g.Replace([]Route{route})
	g.checkBackends(t.Context(), &http.Client{})
	w := httptest.NewRecorder()
	g.ServeHTTP(w, httptest.NewRequest("GET", "http://public.test/", nil))
	if w.Code != 200 || w.Body.String() != "test" || dials.Load() != 1 {
		t.Fatalf("pinned HTTP/2 reuse failed: code %d, dial count %d", w.Code, dials.Load())
	}
}

func TestHealthDoesNotFollowRecycledPeer(t *testing.T) {
	h := NewHealth(t.TempDir())
	old := Route{Domain: "app.test", Upstream: "http://backend", PeerID: "old", Enabled: true}
	h.Reconcile([]Route{old})
	h.responseForRoute(old, "original error")
	next := old
	next.PeerID = "new"
	routes := []Route{next}
	h.Reconcile(routes)
	h.responseForRoute(old, "late error")
	if health := h.Snapshot(routes)[next.Domain]; health.LastError != "" || !health.LastResponse.IsZero() {
		t.Fatal("received error for replaced peer", health)
	}
	h.services[next.Domain] = ServiceHealth{Backend: BackendHealth{State: "Online", Checked: time.Now()}}
	h.SetPeers(nil)
	if health := h.Snapshot(routes)[next.Domain]; health.Host.State != "Unknown" || health.Backend.State != "Stale" {
		t.Fatal("network map unavailable", health)
	}
	h.SetPeers(map[string]PeerHealth{})
	if health := h.Snapshot(routes)[next.Domain]; health.Host.State != "Not found" || health.Backend.State != "Unknown" {
		t.Fatal("last peer removed", health)
	}
	h.SetPeers(map[string]PeerHealth{"backend": {State: "Online", ID: "old"}})
	if health := h.Snapshot(routes)[next.Domain]; health.Host.State != "Device changed" || health.Backend.State != "Unknown" {
		t.Fatal("device replaced", health)
	}
}

func TestDisableCancelsRunningProbe(t *testing.T) {
	g := New(nil)
	g.Health = NewHealth(t.TempDir())
	route := Route{Domain: "app.test", Upstream: "http://backend", Enabled: true}
	g.Replace([]Route{route})
	started, done := make(chan struct{}), make(chan struct{})
	client := &http.Client{Transport: probeRoundTrip(func(r *http.Request) (*http.Response, error) {
		close(started)
		<-r.Context().Done()
		return nil, r.Context().Err()
	})}
	go func() { g.checkBackends(t.Context(), client); close(done) }()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("probe did not start")
	}
	route.Enabled = false
	g.Replace([]Route{route})
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("disabled service still being probed")
	}
}
