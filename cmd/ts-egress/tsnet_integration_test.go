//go:build ts_omit_logtail

package main

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"tailscale.com/derp/derpserver"
	"tailscale.com/ipn/ipnstate"
	"tailscale.com/net/netns"
	"tailscale.com/net/stun/stuntest"
	"tailscale.com/tailcfg"
	"tailscale.com/tsnet"
	"tailscale.com/tstest/integration/testcontrol"
	"tailscale.com/types/key"
	"tailscale.com/types/logger"
	"ts-egress/internal/setup"
)

type loopbackSTUN struct{}

func (loopbackSTUN) ListenPacket(ctx context.Context, network, _ string) (net.PacketConn, error) {
	return (&net.ListenConfig{}).ListenPacket(ctx, network, "127.0.0.1:0")
}

// Use two real userspace nodes and a local control server. Never consult
// enrollment credentials, the user's daemon, or the public control plane.
func TestLocalTailnet(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping loopback tailnet")
	}
	for _, k := range []string{"TS_AUTHKEY", "TS_AUTH_KEY", "TS_CLIENT_SECRET", "TS_CLIENT_ID", "TS_ID_TOKEN", "TS_AUDIENCE", "TS_CONTROL_URL"} {
		t.Setenv(k, "")
	}
	netns.SetEnabled(false)
	t.Cleanup(func() { netns.SetEnabled(true) })
	relay := derpserver.New(key.NewNode(), logger.Discard)
	t.Cleanup(func() { relay.Close() })
	server := httptest.NewTLSServer(derpserver.Handler(relay))
	t.Cleanup(server.Close)
	addr := server.Listener.Addr().(*net.TCPAddr)
	stun, stopSTUN := stuntest.ServeWithPacketListener(t, loopbackSTUN{})
	t.Cleanup(stopSTUN)
	control := &testcontrol.Server{
		DERPMap: &tailcfg.DERPMap{Regions: map[tailcfg.DERPRegionID]*tailcfg.DERPRegion{
			1: {RegionID: 1, RegionCode: "local", Nodes: []*tailcfg.DERPNode{{
				Name: "local-1", RegionID: 1, HostName: addr.IP.String(), IPv4: addr.IP.String(), IPv6: "none",
				STUNPort: stun.Port, STUNTestIP: stun.IP.String(), DERPPort: addr.Port, InsecureForTests: true,
			}}},
		}},
		DNSConfig:      &tailcfg.DNSConfig{Proxied: true},
		MagicDNSDomain: "example.ts.net",
		Logf:           logger.Discard,
	}
	control.HTTPTestServer = httptest.NewUnstartedServer(control)
	control.HTTPTestServer.Start()
	t.Cleanup(control.HTTPTestServer.Close)

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	start := func(name, dir string) (*tsnet.Server, *ipnstate.Status) {
		t.Helper()
		s := &tsnet.Server{
			ControlURL: control.HTTPTestServer.URL, Hostname: name,
			Dir: dir, UserLogf: logger.Discard,
		}
		t.Cleanup(func() { s.Close() })
		st, err := s.Up(ctx)
		if err != nil {
			t.Fatal(err)
		}
		n := control.Node(st.Self.PublicKey)
		n.StableTailnetID = "original"
		control.UpdateNode(n)
		return s, st
	}
	app, backend := start("backend", t.TempDir())
	ln, err := app.Listen("tcp", ":8080")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "service response") })}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })

	dir := t.TempDir()
	enrolledStoreAt(t, dir)
	nodeDir := filepath.Join(dir, "tailscale")
	first, before := start("gateway", nodeDir)
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(nodeDir, "tailscaled.state"))
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("expected private node state: %v, %v", info, err)
	}
	// Reopen the same on-disk node after the application's startup checks.
	lock, err := setup.LockState(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { lock.Close() })
	store, err := setup.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	node, after := start("gateway", nodeDir)
	if before.Self.ID == "" || before.Self.ID != after.Self.ID || control.NumNodes() != 2 {
		t.Fatal("restart registered a different gateway")
	}
	rt := &runtime{ctx: ctx, ts: node, store: store}
	t.Cleanup(func() { rt.retireConnections(nil) })
	lc, err := node.LocalClient()
	if err != nil {
		t.Fatal(err)
	}
	waitFor := func(check func() bool) {
		t.Helper()
		for !check() {
			select {
			case <-ctx.Done():
				t.Fatal("timed out waiting for local network map")
			case <-time.After(50 * time.Millisecond):
			}
		}
	}
	waitFor(func() bool {
		st := rt.Status(ctx)
		return st.State == "connected" && len(st.Peers) == 1 && st.Peers[0].ID == string(backend.Self.ID)
	})
	if host, origin := rt.adminHost(ctx, lc); host != "gateway.example.ts.net" || origin != "https://"+host {
		t.Fatalf("wrong host %q, %q", host, origin)
	}
	src := net.JoinHostPort(backend.TailscaleIPs[0].String(), "1234")
	if _, err := rt.identifyAdmin(ctx, lc, src); err == nil {
		t.Fatal("unlisted member admitted")
	}
	login := ownerLogin(backend)
	settings := rt.store.Get()
	settings.Admins = []string{login}
	if err := rt.store.Update(settings); err != nil {
		t.Fatal(err)
	}
	if got, err := rt.identifyAdmin(ctx, lc, src); err != nil || got != login {
		t.Fatalf("authorized member rejected: %q, %v", got, err)
	}
	// A tagged service can receive traffic, but has no human login.
	peer := control.Node(backend.Self.PublicKey)
	peer.Tags = []string{"tag:app"}
	control.UpdateNode(peer)
	waitFor(func() bool {
		st, err := lc.Status(ctx)
		return err == nil && st.Peer[peer.Key] != nil && st.Peer[peer.Key].Tags != nil
	})
	if _, err := rt.identifyAdmin(ctx, lc, src); err == nil {
		t.Fatal("tagged node retained dashboard access")
	}
	id := string(backend.Self.ID)
	tr := &http.Transport{DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
		return rt.dialPeer(ctx, id, network, addr)
	}}
	defer tr.CloseIdleConnections()
	req, _ := http.NewRequestWithContext(ctx, "GET", "http://backend:8080/", nil)
	res, err := tr.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if body, err := io.ReadAll(res.Body); err != nil || string(body) != "service response" {
		t.Fatalf("bad response: %q, %v", body, err)
	}
	// Simulate a device transferred to an external network with the same
	// address. Both service routing and the named login must lose access.
	peer = control.Node(backend.Self.PublicKey)
	peer.Tags = nil
	peer.Name = "backend.external.ts.net."
	control.UpdateNode(peer)
	waitFor(func() bool {
		st := rt.Status(ctx)
		return st.State == "connected" && len(st.Peers) == 0
	})
	if _, err := rt.identifyAdmin(ctx, lc, src); err == nil {
		t.Fatal("shared-in device retained dashboard access")
	}
	rt.retireConnections(rt.Status(ctx).Peers)
	if resp, err := tr.RoundTrip(req.Clone(ctx)); err == nil {
		resp.Body.Close()
		t.Fatal("service connection reused after device became ineligible")
	}
	if c, err := rt.dialPeer(ctx, id, "tcp", net.JoinHostPort(backend.TailscaleIPs[0].String(), "8080")); err == nil {
		c.Close()
		t.Fatal("shared-in device retained service access")
	}
}
