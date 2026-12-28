package main

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
	"time"

	"tailscale.com/client/local"
	"tailscale.com/ipn/ipnstate"
	"tailscale.com/types/key"
	"ts-egress/internal/setup"
)

type testPeerConn struct{ net.Conn }

func (testPeerConn) LocalAddr() net.Addr { return &net.TCPAddr{IP: net.ParseIP("100.100.1.1")} }

func (testPeerConn) RemoteAddr() net.Addr {
	return &net.TCPAddr{IP: net.ParseIP("100.100.1.2"), Port: 8080}
}

type recordingDialNode struct {
	readyNode
	addresses []string
}

func (n *recordingDialNode) Dial(_ context.Context, network, address string) (net.Conn, error) {
	n.addresses = append(n.addresses, network+" "+address)
	a, b := net.Pipe()
	b.Close()
	return testPeerConn{a}, nil
}

// Exercise the production dialer, not the unrestricted dialer used by proxy tests.
func TestDialSecurityBoundary(t *testing.T) {
	status := &ipnstate.Status{TailscaleIPs: []netip.Addr{netip.MustParseAddr("100.100.1.1")}, BackendState: "Running", Self: &ipnstate.PeerStatus{}, CurrentTailnet: &ipnstate.TailnetStatus{StableID: "original", MagicDNSSuffix: "example.ts.net"}, Peer: map[key.NodePublic]*ipnstate.PeerStatus{
		{}: {ID: "device1", InNetworkMap: true, DNSName: "backend.example.ts.net.", TailscaleIPs: []netip.Addr{netip.MustParseAddr("100.100.1.2")}},
	}}
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(status)
	}))
	defer api.Close()
	node := &recordingDialNode{readyNode: readyNode{client: &local.Client{Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, api.Listener.Addr().String())
	}}}}
	rt := &runtime{ts: node, store: enrolledStore(t)}
	for _, host := range []string{"backend", "BACKEND.EXAMPLE.TS.NET", "100.100.1.2"} {
		conn, err := rt.dialPeer(context.Background(), "device1", "tcp", net.JoinHostPort(host, "8080"))
		if err != nil {
			t.Fatalf("known peer %q rejected: %v", host, err)
		}
		conn.Close()
		if got := node.addresses[len(node.addresses)-1]; got != "tcp 100.100.1.2:8080" {
			t.Fatalf("dial was not pinned to peer IP: %s", got)
		}
	}
	before := len(node.addresses)
	for _, id := range []string{"", "previous-device"} {
		if conn, err := rt.dialPeer(context.Background(), id, "tcp", "backend:8080"); err == nil {
			conn.Close()
			t.Fatal("accepted a recycled hostname")
		}
	}
	for _, host := range []string{"127.0.0.1", "169.254.169.254", "10.0.0.1", "100.100.100.100", "100.100.1.3", "evil.example", "backend.evil.example", "::1"} {
		if conn, err := rt.dialPeer(context.Background(), "device1", "tcp", net.JoinHostPort(host, "80")); err == nil {
			conn.Close()
			t.Errorf("non-peer %q accepted", host)
		}
	}
	if len(node.addresses) != before {
		t.Fatal("rejected destination reached tsnet dialer")
	}
}

func TestPeerAddressRejectsAmbiguousShortNames(t *testing.T) {
	mine, shared := "100.100.1.2", "100.100.9.9"
	peers := map[key.NodePublic]*ipnstate.PeerStatus{
		key.NewNode().Public(): {DNSName: "backend.mine.ts.net.", TailscaleIPs: []netip.Addr{netip.MustParseAddr(mine)}},
		key.NewNode().Public(): {DNSName: "backend.shared-in.ts.net.", TailscaleIPs: []netip.Addr{netip.MustParseAddr(shared)}},
		key.NewNode().Public(): {DNSName: "other.mine.ts.net.", TailscaleIPs: []netip.Addr{netip.MustParseAddr("100.100.1.3")}},
	}
	if got, err := peerAddress(peers, "backend"); err == nil {
		t.Fatalf("ambiguous short name resolved to %s", got)
	}
	for host, want := range map[string]string{"backend.mine.ts.net": mine, "BACKEND.SHARED-IN.TS.NET": shared, mine: mine, "other": "100.100.1.3"} {
		for range 20 { // Map iteration order must not change the answer.
			if got, err := peerAddress(peers, host); err != nil || got != want {
				t.Fatalf("%s -> %s, %v", host, got, err)
			}
		}
	}
	if got, err := peerAddress(peers, "missing"); err == nil {
		t.Fatalf("unknown peer resolved to %s", got)
	}
}

func TestPeerAddressRespectsExplicitIPv6(t *testing.T) {
	v4 := "100.100.1.2"
	v6 := "fd7a:115c:a1e0::2"
	peers := map[key.NodePublic]*ipnstate.PeerStatus{
		key.NewNode().Public(): {
			DNSName:      "dual.mine.ts.net.",
			TailscaleIPs: []netip.Addr{netip.MustParseAddr(v4), netip.MustParseAddr(v6)},
		},
	}
	if got, err := peerAddress(peers, v6); err != nil || got != v6 {
		t.Fatalf("explicit IPv6 resolved to %q, %v; want %q", got, err, v6)
	}
	if got, err := peerAddress(peers, v4); err != nil || got != v4 {
		t.Fatalf("explicit IPv4 resolved to %q, %v; want %q", got, err, v4)
	}
}

func TestPeerConnectionRetirement(t *testing.T) {
	rt := &runtime{store: enrolledStore(t)}
	ip := "100.100.1.2"
	st := &ipnstate.Status{BackendState: "Running", Self: &ipnstate.PeerStatus{}, TailscaleIPs: []netip.Addr{netip.MustParseAddr("100.100.1.1")}, CurrentTailnet: &ipnstate.TailnetStatus{StableID: "original", MagicDNSSuffix: "mine.ts.net"}, Peer: map[key.NodePublic]*ipnstate.PeerStatus{
		{}: {ID: "device", InNetworkMap: true, DNSName: "app.mine.ts.net.", TailscaleIPs: []netip.Addr{netip.MustParseAddr(ip)}},
	}}
	dial := func(epoch uint64, ok bool) {
		a, b := net.Pipe()
		t.Cleanup(func() { b.Close() })
		_, err := rt.track(testPeerConn{a}, st, epoch, "device", ip, netip.MustParseAddrPort(ip+":8080"))
		if (err == nil) != ok {
			t.Fatalf("epoch %d: %v", epoch, err)
		}
	}
	dial(0, true)
	for _, addr := range []string{"100.100.1.2:4444", "100.100.1.3:8080"} {
		a, b := net.Pipe()
		t.Cleanup(func() { b.Close() })
		if _, err := rt.track(testPeerConn{a}, st, 0, "device", ip, netip.MustParseAddrPort(addr)); err == nil {
			t.Fatal("unexpected socket endpoint accepted", addr)
		}
	}
	rt.retireConnections([]setup.Peer{{ID: "device", IPs: []string{ip}}})
	if len(rt.conns) != 1 {
		t.Fatal("closed unchanged peer")
	}
	rt.retireConnections([]setup.Peer{{ID: "other", IPs: []string{ip}}})
	if len(rt.conns) != 0 {
		t.Fatal("retained recycled address")
	}
	dial(0, true)
	rt.retireConnections(nil)
	if len(rt.conns) != 0 {
		t.Fatal("logout retained connection")
	}
	dial(0, false)
	st.Peer[key.NodePublic{}].ID = "replacement"
	dial(1, false)
}

func TestPeerRenameRetiresOnlyNamedConnections(t *testing.T) {
	rt := &runtime{store: enrolledStore(t)}
	defer rt.retireConnections(nil)
	const ip = "100.100.1.2"
	peer := &ipnstate.PeerStatus{
		ID: "device", InNetworkMap: true, DNSName: "app.mine.ts.net.",
		TailscaleIPs: []netip.Addr{netip.MustParseAddr(ip)},
	}
	st := &ipnstate.Status{
		BackendState: "Running", Self: &ipnstate.PeerStatus{},
		TailscaleIPs:   []netip.Addr{netip.MustParseAddr("100.100.1.1")},
		CurrentTailnet: &ipnstate.TailnetStatus{StableID: "original", MagicDNSSuffix: "mine.ts.net"},
		Peer:           map[key.NodePublic]*ipnstate.PeerStatus{{}: peer},
	}
	connect := func(host string, want bool) *peerConn {
		t.Helper()
		a, b := net.Pipe()
		t.Cleanup(func() { b.Close() })
		c, err := rt.track(testPeerConn{a}, st, 0, "device", host, netip.MustParseAddrPort(ip+":8080"))
		if (err == nil) != want {
			t.Fatalf("host %q, name %q: %v", host, peer.DNSName, err)
		}
		if !want {
			_ = b.SetReadDeadline(time.Now().Add(time.Second))
			if _, err := b.Read(make([]byte, 1)); err != io.EOF {
				t.Fatalf("rejected socket for %q was left open", host)
			}
			return nil
		}
		return c.(*peerConn)
	}
	connect("app", true)
	connect("APP.MINE.TS.NET", true)
	literal := connect(ip, true)
	rt.retireConnections([]setup.Peer{{ID: "device", Name: "app.mine.ts.net", IPs: []string{ip}}})
	if len(rt.conns) != 3 {
		t.Fatal("unchanged name lost connections")
	}
	peer.DNSName = "renamed.mine.ts.net."
	rt.retireConnections([]setup.Peer{{ID: "device", Name: "renamed.mine.ts.net", IPs: []string{ip}}})
	if len(rt.conns) != 1 || !rt.conns[literal] {
		t.Fatal("rename must close both named connections and preserve the literal IP connection")
	}
	// A name change between resolution and completion of Dial must also fail.
	connect("app", false)
	connect("app.mine.ts.net", false)
	connect("renamed", true)
	connect(ip, true)
}
