package gateway

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"testing/synctest"
)

type socketQueue struct {
	net.Listener
	pending []*queuedSocket
}

type queuedSocket struct {
	net.Conn
	addr   string
	closed bool
}

func (c *queuedSocket) RemoteAddr() net.Addr {
	return &net.TCPAddr{IP: net.ParseIP(c.addr), Port: 443}
}
func (c *queuedSocket) Close() error { c.closed = true; return nil }

func (q *socketQueue) Accept() (net.Conn, error) {
	if len(q.pending) == 0 {
		return nil, net.ErrClosed
	}
	c := q.pending[0]
	q.pending = q.pending[1:]
	return c, nil
}

func TestPublicTCPAdmissionBeforeHeaders(t *testing.T) {
	q := &socketQueue{}
	ln := LimitPublicTCP(q, 2, 1)
	samePrefix := &queuedSocket{addr: "2001:db8::2"}
	overLimit := &queuedSocket{addr: "203.0.113.2"}
	q.pending = []*queuedSocket{{addr: "2001:db8::1"}, samePrefix, {addr: "192.0.2.1"}, overLimit}
	accept := func() net.Conn {
		t.Helper()
		c, err := ln.Accept()
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	first, second := accept(), accept()
	if !samePrefix.closed || second.RemoteAddr().String() != "192.0.2.1:443" {
		t.Fatal("one IPv6 /64 could consume other sources' slots")
	}
	if _, err := ln.Accept(); err != net.ErrClosed || !overLimit.closed {
		t.Fatalf("full listener did not reject excess sockets or propagate shutdown: %v", err)
	}
	first.Close()
	first.Close()
	q.pending = []*queuedSocket{{addr: "2001:db8::3"}, {addr: "203.0.113.3"}}
	next := accept()
	if _, err := ln.Accept(); err != net.ErrClosed {
		t.Fatal("double close released another connection's slot")
	}
	second.Close()
	next.Close()
	if a := ln.(*publicListener).gate; len(a.clients) != 0 || len(a.slots) != 0 {
		t.Fatal("client accounting leaked after close")
	}
}

func TestPublicTCPKeepsHTTP2ConnectionsUsable(t *testing.T) {
	s := httptest.NewUnstartedServer(ok())
	ln := LimitPublicTCP(s.Listener, 1, 1)
	s.Listener = ln
	s.EnableHTTP2 = true
	s.StartTLS()
	defer s.Close()
	for range 2 {
		resp, err := s.Client().Get(s.URL)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.ProtoMajor != 2 || resp.StatusCode != http.StatusOK {
			t.Fatalf("unexpected response over bounded listener: %s %d", resp.Proto, resp.StatusCode)
		}
	}
	s.Close()
	if len(ln.(*publicListener).gate.slots) != 0 {
		t.Fatal("TLS connection retained its slot after shutdown")
	}
}

func TestServiceLimitIncludesPendingAuthentication(t *testing.T) {
	for _, change := range []string{"disable", "block"} {
		t.Run(change, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				g := New(nil)
				route := Route{Domain: "auth.example.com", Upstream: "http://backend", Enabled: true, BasicAuthUser: "alice", BasicAuthPassword: "verifier"}
				g.Replace([]Route{route})
				state := g.live.Load().state[route.Domain]
				state.inflight.Store(maxRouteRequests - 1)
				for range cap(g.authSlots) {
					g.authSlots <- struct{}{}
				}
				req := authTestRequest("192.0.2.1:3333", "alice", authTestPassword)
				w := httptest.NewRecorder()
				go g.ServeHTTP(w, req)
				synctest.Wait()
				if got := state.inflight.Load(); got != maxRouteRequests {
					t.Errorf("pending request count = %d", got)
				}
				rejected := httptest.NewRecorder()
				g.ServeHTTP(rejected, authTestRequest("192.0.2.2:3333", "", ""))
				if rejected.Code != http.StatusServiceUnavailable {
					t.Errorf("full route still processed authentication: %d", rejected.Code)
				}
				// Simulate a parallel verifier completing while policy changes.
				g.auth.remember(g.auth.fingerprint(route.Domain, "alice", authTestPassword, route.BasicAuthPassword))
				want := http.StatusServiceUnavailable
				if change == "disable" {
					g.Replace(nil)
				} else {
					g.Blocks = &Blocks{entries: map[netip.Prefix]bool{netip.MustParsePrefix("192.0.2.1/32"): true}, lengths: []int{32}}
					want = http.StatusForbidden
				}
				<-g.authSlots
				synctest.Wait()
				if w.Code != want || g.Requests.Load() != 0 || state.inflight.Load() != maxRouteRequests-1 {
					t.Fatalf("post-authentication policy or slot release failed: status %d, in-flight %d", w.Code, state.inflight.Load())
				}
			})
		})
	}
}

func TestResponseBoundsAndStandardHealthStatus(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/large" {
			w.Header().Set("X-Large", strings.Repeat("a", 70<<10))
			w.WriteHeader(http.StatusOK)
			return
		}
		conn, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		io.WriteString(conn, "HTTP/1.1 503 Backend-specific message\r\nContent-Length: 0\r\n\r\n")
	}))
	defer up.Close()
	g := New((&net.Dialer{}).DialContext)
	defer g.CloseIdleConnections()
	g.Health = NewHealth(t.TempDir())
	route := Route{Domain: "public.example.com", Upstream: up.URL, Enabled: true}
	g.Replace([]Route{route})
	serve := func(path string) int {
		w := httptest.NewRecorder()
		g.ServeHTTP(w, httptest.NewRequest("GET", "http://"+route.Domain+path, nil))
		return w.Code
	}
	if got := serve("/"); got != http.StatusServiceUnavailable {
		t.Fatalf("upstream status changed: %d", got)
	}
	g.checkBackends(t.Context(), &http.Client{Transport: g.transport})
	service := g.Health.Snapshot(g.Routes())[route.Domain]
	if service.LastError != "503 Service Unavailable" || service.Backend.Detail != service.LastError {
		t.Fatalf("unexpected backend status: %+v", service)
	}
	if got := serve("/large"); got != http.StatusBadGateway {
		t.Fatalf("oversized response forwarded: %d", got)
	}
	g.Health.responseForRoute(route, strings.Repeat("x", 65536))
	if len(g.Health.Snapshot(g.Routes())[route.Domain].LastError) > 512 {
		t.Fatal("unbounded error retained in service health")
	}
}
