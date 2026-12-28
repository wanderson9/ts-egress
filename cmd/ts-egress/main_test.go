package main

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"tailscale.com/client/local"
	"tailscale.com/ipn/ipnstate"
	"tailscale.com/tailcfg"
	"tailscale.com/types/views"
	"ts-egress/internal/gateway"
	"ts-egress/internal/setup"
)

type failingNode struct{ starts, closes *atomic.Int32 }

func TestStatusFailureIsNotConnected(t *testing.T) {
	rt := &runtime{ts: &failingNode{}, status: setup.Status{State: "connected"}}
	st := rt.Status(context.Background())
	if st.State != "unknown" || st.Error == "" {
		t.Fatalf("stale connectivity: %+v", st)
	}
	lc := &local.Client{Dial: func(context.Context, string, string) (net.Conn, error) { return nil, errors.New("status unavailable") }}
	rt.ts = &readyNode{client: lc}
	st = rt.Status(context.Background())
	if st.State != "unknown" || st.Error == "" {
		t.Fatalf("stale connectivity: %+v", st)
	}
}

func (n *failingNode) Start() error                                 { n.starts.Add(1); return errors.New("injected start failure") }
func (n *failingNode) Close() error                                 { n.closes.Add(1); return nil }
func (*failingNode) LocalClient() (*local.Client, error)            { return nil, errors.New("unused") }
func (*failingNode) Up(context.Context) (*ipnstate.Status, error)   { return nil, errors.New("unused") }
func (*failingNode) ListenTLS(string, string) (net.Listener, error) { return nil, errors.New("unused") }
func (*failingNode) Dial(context.Context, string, string) (net.Conn, error) {
	return nil, errors.New("unused")
}

type readyNode struct {
	failingNode
	client *local.Client
}

func (n *readyNode) Start() error                                 { n.starts.Add(1); return nil }
func (n *readyNode) LocalClient() (*local.Client, error)          { return n.client, nil }
func (n *readyNode) Up(context.Context) (*ipnstate.Status, error) { return &ipnstate.Status{}, nil }
func (n *readyNode) ListenTLS(string, string) (net.Listener, error) {
	return nil, errors.New("injected listener failure")
}

func TestListenerFailureAfterUpCanRetry(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(&ipnstate.Status{BackendState: "Running", CertDomains: []string{"egress.ts.net"}, CurrentTailnet: &ipnstate.TailnetStatus{StableID: "original", MagicDNSEnabled: true}, Self: &ipnstate.PeerStatus{}})
	}))
	defer api.Close()
	lc := &local.Client{Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, api.Listener.Addr().String())
	}}
	store := enrolledStore(t)
	if _, err := store.AdoptOwner("me@example.com", 7); err != nil {
		t.Fatal(err)
	}
	var starts, closes atomic.Int32
	rt := &runtime{ctx: context.Background(), store: store, newNode: func() tailnetNode { return &readyNode{failingNode{&starts, &closes}, lc} }}
	for range 2 {
		rt.Connect()
		rt.mu.RLock()
		done := rt.done
		rt.mu.RUnlock()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Fatal("listener failure did not unwind")
		}
		if status := rt.Status(context.Background()); status.State != "error" || status.Error != "injected listener failure" {
			t.Fatalf("status: %+v", status)
		}
	}
	if starts.Load() != 2 || closes.Load() != 2 {
		t.Fatalf("starts/closes %d/%d", starts.Load(), closes.Load())
	}
}

func TestLogoutKeepsNodeForReauthentication(t *testing.T) {
	var logouts, logins atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/localapi/v0/logout":
			logouts.Add(1)
			w.WriteHeader(http.StatusNoContent)
		case "/localapi/v0/login-interactive":
			logins.Add(1)
			w.WriteHeader(http.StatusNoContent)
		default:
			json.NewEncoder(w).Encode(&ipnstate.Status{BackendState: "NeedsLogin"})
		}
	}))
	defer api.Close()
	lc := &local.Client{Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, api.Listener.Addr().String())
	}}
	var starts, closes atomic.Int32
	node := &readyNode{failingNode{&starts, &closes}, lc}
	rt := &runtime{ctx: context.Background(), ts: node, gateway: gateway.New((&net.Dialer{}).DialContext)}
	if err := rt.Logout(context.Background()); err != nil {
		t.Fatal(err)
	}
	if rt.ts != node || closes.Load() != 0 || logouts.Load() != 1 {
		t.Fatal("logout tore down node before recovery")
	}
	if err := rt.Reauthenticate(context.Background()); err != nil {
		t.Fatal(err)
	}
	if logins.Load() != 2 {
		t.Fatalf("interactive login calls %d", logins.Load())
	}
}

func TestConnectFailureCleansNodeAndCanRetry(t *testing.T) {
	store, err := setup.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var starts, closes atomic.Int32
	rt := &runtime{ctx: context.Background(), store: store, stateDir: t.TempDir(), newNode: func() tailnetNode { return &failingNode{&starts, &closes} }}
	for attempt := 0; attempt < 2; attempt++ {
		rt.Connect()
		rt.mu.RLock()
		done := rt.done
		rt.mu.RUnlock()
		<-done
		rt.mu.RLock()
		node, state := rt.ts, rt.status.State
		rt.mu.RUnlock()
		if node != nil {
			t.Fatal("failed node retained")
		}
		if state != "error" {
			t.Fatalf("state = %q", state)
		}
	}
	if starts.Load() != 2 || closes.Load() != 2 {
		t.Fatalf("start/close counts = %d/%d", starts.Load(), closes.Load())
	}
}

func TestConnectShutdownCancelsAttemptAndClosesNode(t *testing.T) {
	store, err := setup.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	started := make(chan struct{})
	upStarted := make(chan struct{})
	var starts, closes atomic.Int32
	rt := &runtime{ctx: ctx, store: store, stateDir: t.TempDir(), newNode: func() tailnetNode {
		return &cancelNode{failingNode: failingNode{&starts, &closes}, started: started, upStarted: upStarted}
	}}
	rt.Connect()
	<-started
	select {
	case <-upStarted:
	case <-time.After(time.Second):
		t.Fatal("startup never reached Up")
	}
	cancel()
	rt.mu.RLock()
	done := rt.done
	rt.mu.RUnlock()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("runtime shutdown did not finish")
	}
	if closes.Load() != 1 || rt.ts != nil {
		t.Fatalf("shutdown leaked node: closes=%d node=%v", closes.Load(), rt.ts)
	}
}

type cancelNode struct {
	failingNode
	started   chan struct{}
	upStarted chan struct{}
}

func (n *cancelNode) LocalClient() (*local.Client, error) { return &local.Client{}, nil }

func (n *cancelNode) Start() error { n.starts.Add(1); close(n.started); return nil }
func (n *cancelNode) Up(ctx context.Context) (*ipnstate.Status, error) {
	close(n.upStarted)
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestConnectCoalescesConcurrentAttempts(t *testing.T) {
	store, err := setup.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	release := make(chan struct{})
	var starts, closes atomic.Int32
	rt := &runtime{ctx: context.Background(), store: store, stateDir: t.TempDir(), newNode: func() tailnetNode {
		return &blockingNode{failingNode: failingNode{&starts, &closes}, started: started, release: release}
	}}
	rt.Connect()
	<-started
	for range 10 {
		rt.Connect()
	}
	if starts.Load() != 1 {
		t.Fatalf("concurrent Connect started %d nodes", starts.Load())
	}
	close(release)
	rt.mu.RLock()
	done := rt.done
	rt.mu.RUnlock()
	<-done
	if closes.Load() != 1 {
		t.Fatalf("close count = %d", closes.Load())
	}
}

type blockingNode struct {
	failingNode
	started chan struct{}
	release chan struct{}
}

func (n *blockingNode) Start() error {
	n.starts.Add(1)
	close(n.started)
	<-n.release
	return errors.New("injected start failure")
}

func TestOwnerLogin(t *testing.T) {
	const id = tailcfg.UserID(7)
	users := map[tailcfg.UserID]tailcfg.UserProfile{id: {LoginName: "me@example.com"}}
	tags := views.SliceOf([]string{"tag:ts-egress"})
	for _, tc := range []struct {
		name string
		st   *ipnstate.Status
		want string
	}{
		{"user node", &ipnstate.Status{Self: &ipnstate.PeerStatus{UserID: id}, User: users}, "me@example.com"},
		{"tagged node", &ipnstate.Status{Self: &ipnstate.PeerStatus{UserID: id, Tags: &tags}, User: users}, ""},
		{"no self", &ipnstate.Status{User: users}, ""},
		{"unknown user", &ipnstate.Status{Self: &ipnstate.PeerStatus{UserID: 8}, User: users}, ""},
		{"nil", nil, ""},
	} {
		if got := ownerLogin(tc.st); got != tc.want {
			t.Errorf("%s: %q", tc.name, got)
		}
	}
}

func TestConnectAdoptsAuthorizingAccountBeforeDashboard(t *testing.T) {
	const id = tailcfg.UserID(7)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(&ipnstate.Status{BackendState: "Running", CertDomains: []string{"egress.ts.net"}, CurrentTailnet: &ipnstate.TailnetStatus{StableID: "original", MagicDNSEnabled: true}, Self: &ipnstate.PeerStatus{UserID: id}, User: map[tailcfg.UserID]tailcfg.UserProfile{id: {LoginName: "me@example.com"}}})
	}))
	defer api.Close()
	lc := &local.Client{Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, api.Listener.Addr().String())
	}}
	for _, tc := range []struct {
		name   string
		admins []string
		open   bool
		want   string
	}{
		{"nobody chosen", nil, false, "me@example.com"},
		{"existing allowlist", []string{"other@example.com"}, false, "other@example.com"},
		{"explicit open access", nil, true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store, err := setup.Open(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if err := store.Claim("a long test password"); err != nil {
				t.Fatal(err)
			}
			v := store.Get()
			v.Admins, v.OpenAccess, v.Connect = tc.admins, tc.open, true
			if err := store.Update(v); err != nil {
				t.Fatal(err)
			}
			var starts, closes atomic.Int32
			rt := &runtime{ctx: context.Background(), store: store, newNode: func() tailnetNode { return &readyNode{failingNode{&starts, &closes}, lc} }}
			rt.Connect()
			rt.mu.RLock()
			done := rt.done
			rt.mu.RUnlock()
			select {
			case <-done: // The injected listener failure ends the attempt after adoption.
			case <-time.After(5 * time.Second):
				t.Fatal("connect did not finish")
			}
			got := store.Get()
			if tc.want == "" {
				if len(got.Admins) != 0 || !got.OpenAccess {
					t.Fatalf("explicit open access changed: %+v", got)
				}
				return
			}
			if len(got.Admins) != 1 || got.Admins[0] != tc.want || got.OpenAccess {
				t.Fatalf("admins: %+v", got)
			}
		})
	}
}

func TestLogoutAndReLoginRefreshesAdminHost(t *testing.T) {
	var state atomic.Value
	state.Store(&ipnstate.Status{
		BackendState: "Running", Self: &ipnstate.PeerStatus{},
		CertDomains:    []string{"old.tail.ts.net"},
		CurrentTailnet: &ipnstate.TailnetStatus{StableID: "original", MagicDNSEnabled: true},
	})
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/localapi/v0/logout":
			state.Store(&ipnstate.Status{BackendState: "NeedsLogin"})
			w.WriteHeader(http.StatusNoContent)
		case "/localapi/v0/login-interactive":
			w.WriteHeader(http.StatusNoContent)
		default:
			json.NewEncoder(w).Encode(state.Load())
		}
	}))
	defer api.Close()
	lc := &local.Client{Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, api.Listener.Addr().String())
	}}
	var starts, closes atomic.Int32
	g := gateway.New((&net.Dialer{}).DialContext)
	var err error
	g.Blocks, err = gateway.OpenBlocks(t.TempDir() + "/blocked-ips.json")
	if err != nil {
		t.Fatal(err)
	}
	rt := &runtime{
		ctx: context.Background(), store: enrolledStore(t),
		ts:      &readyNode{failingNode{&starts, &closes}, lc},
		gateway: g,
		admin:   &http.Server{},
		status:  setup.Status{State: "connected", AdminURL: "https://old.tail.ts.net"},
	}
	if _, err := rt.store.AdoptOwner("admin@example.com", 7); err != nil {
		t.Fatal(err)
	}
	currentHost := func() (string, string) { return rt.adminHost(t.Context(), lc) }
	h := g.AdminWithHost("unused", currentHost, func(context.Context, string) (string, error) { return "admin@example.com", nil }, nil)
	if err := rt.Logout(context.Background()); err != nil {
		t.Fatal(err)
	}
	if host, origin := currentHost(); host != "" || origin != "" {
		t.Fatal("host still accepted after logout")
	}
	if st := rt.Status(context.Background()); st.AdminURL != "" {
		t.Fatalf("stale AdminURL after logout: %q", st.AdminURL)
	}
	state.Store(&ipnstate.Status{
		BackendState: "Running", Self: &ipnstate.PeerStatus{},
		CertDomains:    []string{"new.tail.ts.net"},
		CurrentTailnet: &ipnstate.TailnetStatus{StableID: "original", MagicDNSEnabled: true},
	})
	if host, _ := currentHost(); host != "new.tail.ts.net" {
		t.Fatal("host not updated until status poll")
	}
	if st := rt.Status(context.Background()); st.AdminURL != "https://new.tail.ts.net" {
		t.Fatalf("AdminURL not refreshed: %q", st.AdminURL)
	}
	list := httptest.NewRecorder()
	h.ServeHTTP(list, httptest.NewRequest("GET", "https://new.tail.ts.net/api/blocks", nil))
	if list.Code != http.StatusOK || list.Header().Get("ETag") == "" {
		t.Fatalf("block list unavailable: %d %s", list.Code, list.Body.String())
	}
	for _, tc := range []struct {
		host, origin string
		want         int
	}{
		{"old.tail.ts.net", "https://old.tail.ts.net", http.StatusForbidden},
		{"new.tail.ts.net", "https://old.tail.ts.net", http.StatusForbidden},
		{"new.tail.ts.net", "https://new.tail.ts.net", http.StatusNoContent},
	} {
		r := httptest.NewRequest(http.MethodPut, "https://"+tc.host+"/api/blocks", strings.NewReader(`{"ip":"203.0.113.10","blocked":true}`))
		r.Header.Set("If-Match", list.Header().Get("ETag"))
		r.Header.Set("Origin", tc.origin)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-TS-Egress", "1")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != tc.want {
			t.Fatalf("host=%s origin=%s: got %d, want %d (%s)", tc.host, tc.origin, w.Code, tc.want, w.Body.String())
		}
	}
}
