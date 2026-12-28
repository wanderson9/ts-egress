package main

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"tailscale.com/client/local"
	"tailscale.com/ipn/ipnstate"
	"tailscale.com/tailcfg"
	"tailscale.com/types/views"
)

// Exercise the runtime using a local status API. No real node is enrolled.
type enrollmentFixture struct {
	status atomic.Pointer[ipnstate.Status]
	logins atomic.Int32
	polled chan struct{}
	node   *readyNode
}

func fakeEnrollment(t *testing.T, st *ipnstate.Status) *enrollmentFixture {
	t.Helper()
	f := &enrollmentFixture{polled: make(chan struct{}, 1)}
	f.status.Store(st)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/localapi/v0/login-interactive" {
			f.logins.Add(1)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		json.NewEncoder(w).Encode(f.status.Load())
		select {
		case f.polled <- struct{}{}:
		default:
		}
	}))
	t.Cleanup(api.Close)
	lc := &local.Client{Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, api.Listener.Addr().String())
	}}
	f.node = &readyNode{failingNode{new(atomic.Int32), new(atomic.Int32)}, lc}
	return f
}

func enrolledStatus(network tailcfg.StableTailnetID) *ipnstate.Status {
	return &ipnstate.Status{
		BackendState: "Running", Self: &ipnstate.PeerStatus{UserID: 7},
		User:           map[tailcfg.UserID]tailcfg.UserProfile{7: {LoginName: "me@example.com"}},
		CertDomains:    []string{"egress.example.ts.net"},
		CurrentTailnet: &ipnstate.TailnetStatus{StableID: network, MagicDNSEnabled: true, MagicDNSSuffix: "example.ts.net"},
	}
}

func TestApprovalAndNetworkRecoveryStatus(t *testing.T) {
	f := fakeEnrollment(t, &ipnstate.Status{BackendState: "NeedsMachineAuth", AuthURL: "https://example.test/stale"})
	rt := &runtime{ts: f.node, store: enrolledStore(t), admin: &http.Server{}}
	if _, err := rt.store.AdoptOwner("me@example.com", 7); err != nil {
		t.Fatal(err)
	}
	if err := rt.store.Seal(); err != nil {
		t.Fatal(err)
	}
	if st := rt.Status(t.Context()); st.State != "needs-approval" || st.AdminURL != "" || st.AuthURL != "" {
		t.Fatalf("device awaiting approval: %+v", st)
	}
	f.status.Store(enrolledStatus("original"))
	if st := rt.Status(t.Context()); st.State != "connected" || st.AdminURL == "" {
		t.Fatalf("approved device: %+v", st)
	}
	if err := rt.Reauthenticate(t.Context()); err == nil {
		t.Fatal("accepted reauthentication for a valid connected node")
	}
	f.status.Store(enrolledStatus("other"))
	if st := rt.Status(t.Context()); st.State != "wrong-tailnet" || st.Error == "" || st.AdminURL != "" || len(st.Peers) > 0 {
		t.Fatalf("wrong network: %+v", st)
	}
	if err := rt.Reauthenticate(t.Context()); err != nil || f.logins.Load() != 1 {
		t.Fatalf("original network reauthentication unavailable: %v", err)
	}
	if v := rt.store.Get(); v.TailnetID != "original" || !v.TailnetOnly {
		t.Fatal("wrong-network recovery changed binding or unsealed console")
	}
}

func TestStartupWaitsForTrustedNetworkAndAdministrator(t *testing.T) {
	for _, which := range []string{"wrong network", "tagged node", "sealed without admin"} {
		t.Run(which, func(t *testing.T) {
			st := enrolledStatus("original")
			store := enrolledStore(t)
			switch which {
			case "wrong network":
				st = enrolledStatus("other")
			case "tagged node":
				tags := views.SliceOf([]string{"tag:gateway"})
				st.Self.Tags = &tags
			case "sealed without admin":
				if err := store.Seal(); err != nil {
					t.Fatal(err)
				}
			}
			f := fakeEnrollment(t, st)
			rt := &runtime{ctx: t.Context(), store: store, newNode: func() tailnetNode { return f.node }}
			rt.Connect()
			rt.mu.RLock()
			done := rt.done
			rt.mu.RUnlock()
			defer func() {
				rt.Disconnect()
				select {
				case <-done:
				case <-time.After(5 * time.Second):
					t.Error("connect did not stop")
				}
			}()
			select {
			case <-f.polled:
			case <-time.After(5 * time.Second):
				t.Fatal("startup did not request enrollment status")
			}
			got := rt.Status(t.Context())
			if got.AdminURL != "" || got.AdminRecoveryRequired != (which != "wrong network") {
				t.Fatalf("improper dashboard handoff: %+v", got)
			}
			if which == "wrong network" && got.State != "wrong-tailnet" {
				t.Fatalf("wrong network not reported: %+v", got)
			}
			if v := store.Get(); v.TailnetID != "original" || v.TailnetOnly != (which == "sealed without admin") || len(v.Admins) != 0 || v.OpenAccess {
				t.Fatal("unexpected enrollment or administrator change")
			}
			if which == "tagged node" {
				v := store.Get()
				v.Admins = []string{"admin@example.com"}
				if err := store.Update(v); err != nil {
					t.Fatal(err)
				}
				if rt.Status(t.Context()).AdminRecoveryRequired {
					t.Fatal("administrator selection did not resolve recovery state")
				}
				select {
				case <-done:
					// The fake node's listener always fails, proving setup can
					// now progress without an extra enrollment or restart.
					if st := rt.Status(t.Context()); st.Error != "injected listener failure" {
						t.Fatalf("unexpected listener status: %+v", st)
					}
				case <-time.After(8 * time.Second):
					t.Fatal("gateway did not resume after setting administrator")
				}
			}
		})
	}
}

func TestCustomSetupPort(t *testing.T) {
	for ip, want := range map[string]string{
		"127.0.0.1": "http://127.0.0.1:8888",
		"::1":       "http://[::1]:8888",
		"0.0.0.0":   "http://localhost:8888",
	} {
		if got := setupURL(&net.TCPAddr{IP: net.ParseIP(ip), Port: 8888}); got != want {
			t.Errorf("setup URL for %s: got %q, want %q", ip, got, want)
		}
	}
}
