package main

import (
	"net/netip"
	"testing"
	"time"

	"tailscale.com/ipn/ipnstate"
	"tailscale.com/tailcfg"
	"ts-egress/internal/setup"
)

func enrolledStore(t *testing.T) *setup.Store {
	t.Helper()
	return enrolledStoreAt(t, t.TempDir())
}

func enrolledStoreAt(t *testing.T, dir string) *setup.Store {
	t.Helper()
	s, err := setup.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Claim("a long test password"); err != nil {
		t.Fatal(err)
	}
	v := s.Get()
	v.Connect = true
	if err = s.Update(v); err != nil {
		t.Fatal(err)
	}
	if err = s.BindTailnet("original"); err != nil {
		t.Fatal(err)
	}
	s, err = setup.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestEnrollmentBoundary(t *testing.T) {
	rt := runtime{store: enrolledStore(t)}
	st := &ipnstate.Status{Self: &ipnstate.PeerStatus{}, BackendState: "Running", CurrentTailnet: &ipnstate.TailnetStatus{StableID: "original"}}
	if !rt.trusted(st) {
		t.Fatal("binding lost on restart")
	}
	for _, id := range []string{"", "other"} {
		if rt.store.BindTailnet(id) == nil {
			t.Fatal("changed binding")
		}
		st.CurrentTailnet.StableID = tailcfg.StableTailnetID(id)
		if rt.trusted(st) {
			t.Fatal("accepted different network")
		}
	}
	st.CurrentTailnet.StableID = "original"
	st.BackendState = "NeedsLogin"
	if rt.trusted(st) {
		t.Fatal("accepted stale status")
	}
	st.BackendState = "Running"
	past := time.Now().Add(-time.Hour)
	st.Self.KeyExpiry = &past
	if rt.trusted(st) {
		t.Fatal("accepted expired key")
	}
}

func TestDashboardMembership(t *testing.T) {
	profile := &tailcfg.UserProfile{ID: 7, LoginName: "admin@example.com"}
	member := tailcfg.Node{User: 7, Name: "device.mine.ts.net."}
	for _, settings := range []setup.Settings{{OpenAccess: true}, {Admins: []string{profile.LoginName}}} {
		check := func(n tailcfg.Node, ok bool) {
			t.Helper()
			login, err := adminLogin(settings, "mine.ts.net", &n, profile)
			if (err == nil) != ok || (login != "") != ok {
				t.Fatalf("unexpected admission for %q: %q, %v", n.Name, login, err)
			}
		}
		check(member, true)
		for _, modify := range []func(*tailcfg.Node){
			func(n *tailcfg.Node) { n.Name = "device.other.ts.net." },
			func(n *tailcfg.Node) { n.Name = "device.notmine.ts.net." },
			func(n *tailcfg.Node) { n.Tags = []string{"tag:backend"} },
			func(n *tailcfg.Node) { n.Expired = true },
			func(n *tailcfg.Node) { n.User = 8 },
			func(n *tailcfg.Node) { n.Sharer = 7 },
			func(n *tailcfg.Node) { n.Hostinfo = (&tailcfg.Hostinfo{ShareeNode: true}).View() },
		} {
			n := member
			modify(&n)
			check(n, false)
		}
	}
}
func TestPeerMembership(t *testing.T) {
	p := &ipnstate.PeerStatus{ID: "device1", InNetworkMap: true, DNSName: "backend.mine.ts.net.", TailscaleIPs: []netip.Addr{netip.MustParseAddr("100.70.1.1")}}
	if !eligiblePeer(p, "mine.ts.net") || eligiblePeer(p, "other.ts.net") {
		t.Fatal("incorrect membership")
	}
	p.Expired = true
	if eligiblePeer(p, "mine.ts.net") {
		t.Fatal("expired peer")
	}
	for _, addr := range []string{"100.100.100.100", "fd7a:115c:a1e0::53", "192.168.1.2", "127.0.0.1", "::1"} {
		if peerIP(netip.MustParseAddr(addr)) {
			t.Fatal(addr)
		}
	}
}
