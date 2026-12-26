//go:build ts_omit_logtail

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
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
	"ts-egress/internal/gateway"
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
	relayServer := httptest.NewTLSServer(derpserver.Handler(relay))
	t.Cleanup(relayServer.Close)
	addr := relayServer.Listener.Addr().(*net.TCPAddr)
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
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != "app.example.com" || r.Header.Get("Authorization") != "" || r.Header.Get("Tailscale-User-Login") != "" {
			t.Error("backend received an unexpected host or client credentials")
		}
		io.WriteString(w, "service response")
	})}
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
	// Use the actual remote socket address for WhoIs. The test control server
	// cannot issue HTTPS certificates, so serve HTTP inside this test tailnet.
	dashboard, err := node.Listen("tcp", ":443")
	if err != nil {
		t.Fatal(err)
	}
	rt.gateway = gateway.New(nil)
	rt.gateway.DialPeer = rt.dialPeer
	t.Cleanup(rt.gateway.CloseIdleConnections)
	rt.setup = setup.New(store, rt)
	rt.admin = server(rt.gateway.AdminWithHost(filepath.Join(dir, "routes.json"),
		func() (string, string) { return rt.adminHost(ctx, lc) },
		func(ctx context.Context, addr string) (string, error) { return rt.identifyAdmin(ctx, lc, addr) },
		rt.setup.Tailnet()))
	go rt.admin.Serve(dashboard)
	t.Cleanup(func() { rt.admin.Close() })
	client := &http.Transport{DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
		return app.Dial(ctx, network, net.JoinHostPort(after.TailscaleIPs[0].String(), "443"))
	}}
	defer client.CloseIdleConnections()
	checkAdmin := func(want int, actor string) {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, "GET", "http://gateway.example.ts.net/api/setup/status", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Tailscale-User-Login", "spoofed@example.com")
		resp, err := client.RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != want {
			t.Fatalf("dashboard returned %d, want %d (%v)", resp.StatusCode, want, err)
		}
		if want == http.StatusOK {
			var result struct {
				Identity string       `json:"identity"`
				Tailnet  setup.Status `json:"tailnet"`
			}
			if json.Unmarshal(data, &result) != nil || result.Identity != actor || result.Tailnet.AuthURL != "" ||
				result.Tailnet.AdminURL != "https://gateway.example.ts.net" {
				t.Fatal("incorrect dashboard identity or status")
			}
		}
	}
	checkAdmin(http.StatusForbidden, "")
	login := ownerLogin(backend)
	settings := rt.store.Get()
	settings.Admins = []string{login}
	if err := rt.store.Update(settings); err != nil {
		t.Fatal(err)
	}
	checkAdmin(http.StatusOK, login)
	id := string(backend.Self.ID)
	checkPublic := publishTestService(t, ctx, rt.gateway, client, id)
	// A tagged service can receive traffic, but has no human login.
	peer := control.Node(backend.Self.PublicKey)
	peer.Tags = []string{"tag:app"}
	control.UpdateNode(peer)
	waitFor(func() bool {
		st, err := lc.Status(ctx)
		return err == nil && st.Peer[peer.Key] != nil && st.Peer[peer.Key].Tags != nil
	})
	checkAdmin(http.StatusForbidden, "")
	checkPublic(false, http.StatusUnauthorized)
	checkPublic(true, http.StatusOK)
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
	checkAdmin(http.StatusForbidden, "")
	rt.retireConnections(rt.Status(ctx).Peers)
	checkPublic(true, http.StatusBadGateway)
	if c, err := rt.dialPeer(ctx, id, "tcp", net.JoinHostPort(backend.TailscaleIPs[0].String(), "8080")); err == nil {
		c.Close()
		t.Fatal("shared-in device retained service access")
	}
}

// Migrate a legacy service through the authorized dashboard. The public client
// has no Tailscale access and trusts only the local httptest TLS certificate.
func publishTestService(t *testing.T, ctx context.Context, g *gateway.Gateway, dashboard http.RoundTripper, id string) func(bool, int) {
	t.Helper()
	route := gateway.Route{Domain: "app.example.com", Upstream: "http://backend:8080", Enabled: true}
	g.Replace([]gateway.Route{route})
	public := httptest.NewTLSServer(gateway.IdleTimeout(gateway.NewAdmission(512).Middleware(g)))
	t.Cleanup(public.Close)
	client := public.Client()
	client.Transport.(*http.Transport).TLSClientConfig.ServerName = route.Domain
	checkPublic := func(auth bool, want int) {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, "GET", public.URL+"/api/setup/status", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Host = route.Domain
		req.Header.Set("Tailscale-User-Login", "spoofed@example.com")
		if auth {
			req.SetBasicAuth(route.BasicAuthUser, route.BasicAuthPassword)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != want || (want == http.StatusOK && string(body) != "service response") {
			t.Fatalf("public service returned %d, want %d (%v)", resp.StatusCode, want, err)
		}
	}
	checkPublic(false, http.StatusNotFound)
	route.PeerID, route.BasicAuthUser, route.BasicAuthPassword = id, "visitor", "local test password"
	payload, err := json.Marshal([]gateway.Route{route})
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(ctx, "PUT", "http://gateway.example.ts.net/api/routes", bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Origin", "https://gateway.example.ts.net")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-TS-Egress", "1")
	req.Header.Set("If-Match", strconv.FormatUint(g.Revision(), 10))
	resp, err := dashboard.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("saving the selected device returned %d", resp.StatusCode)
	}
	return checkPublic
}
