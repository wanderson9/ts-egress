package main

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"tailscale.com/client/local"
	"tailscale.com/ipn/ipnstate"
	"tailscale.com/net/tsaddr"
	"tailscale.com/tailcfg"
	"ts-egress/internal/setup"
)

func expired(peer *ipnstate.PeerStatus) bool {
	return peer == nil || peer.Expired || peer.KeyExpiry != nil && !peer.KeyExpiry.IsZero() && !time.Now().Before(*peer.KeyExpiry)
}

func running(st *ipnstate.Status) bool {
	return st != nil && st.BackendState == "Running" && st.CurrentTailnet != nil && !expired(st.Self)
}

func (rt *runtime) trusted(st *ipnstate.Status) bool {
	return running(st) && st.CurrentTailnet.StableID != "" && string(st.CurrentTailnet.StableID) == rt.store.Get().TailnetID
}

// Keep a mismatched node available for local sign-in, without authorizing it
// to serve the private dashboard or use the configured backends.
func (rt *runtime) wrongTailnet(st *ipnstate.Status) bool {
	if st == nil || st.CurrentTailnet == nil || st.CurrentTailnet.StableID == "" {
		return false
	}
	want := rt.store.Get().TailnetID
	return want != "" && string(st.CurrentTailnet.StableID) != want
}

// Only direct members of our MagicDNS namespace are eligible. Shared nodes
// can be reachable without belonging to the gateway's tailnet.
func localName(name, suffix string) bool {
	_, domain, ok := strings.Cut(strings.TrimSuffix(name, "."), ".")
	return ok && suffix != "" && strings.EqualFold(domain, strings.TrimSuffix(suffix, "."))
}

func eligiblePeer(p *ipnstate.PeerStatus, suffix string) bool {
	return !expired(p) && p.ID != "" && p.InNetworkMap && !p.ShareeNode && p.AltSharerUserID == 0 && localName(p.DNSName, suffix) && len(p.TailscaleIPs) > 0
}

func peerIP(ip netip.Addr) bool {
	return ip.Zone() == "" && tsaddr.IsTailscaleIP(ip) && ip != tsaddr.TailscaleServiceIP() && ip != tsaddr.TailscaleServiceIPv6() && !tsaddr.TailscaleViaRange().Contains(ip)
}

func (rt *runtime) adminHost(ctx context.Context, lc *local.Client) (string, string) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	st, err := lc.StatusWithoutPeers(ctx)
	if err != nil || !rt.trusted(st) || !st.CurrentTailnet.MagicDNSEnabled || len(st.CertDomains) == 0 {
		return "", ""
	}
	d := st.CertDomains[0]
	return d, "https://" + d
}

// Recheck the peer in the current network map as well as looking up the
// socket's owner. Do not accept a stale WhoIs response across reauthorization.
func (rt *runtime) identifyAdmin(ctx context.Context, lc *local.Client, addr string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	src, err := netip.ParseAddrPort(addr)
	if err != nil || !peerIP(src.Addr()) {
		return "", errors.New("expected a Tailscale peer")
	}
	who, err := lc.WhoIs(ctx, addr)
	if err != nil || who == nil || who.Node == nil {
		return "", errors.New("cannot verify Tailscale user")
	}
	st, err := lc.Status(ctx)
	if err != nil || !rt.trusted(st) {
		return "", errors.New("unverified tailnet")
	}
	p := st.Peer[who.Node.Key]
	suffix := st.CurrentTailnet.MagicDNSSuffix
	if !eligiblePeer(p, suffix) || p.ID != who.Node.StableID || p.UserID != who.Node.User ||
		!slices.Contains(p.TailscaleIPs, src.Addr()) || (p.Tags != nil && p.Tags.Len() > 0) {
		return "", errors.New("unverified Tailscale device")
	}
	login, err := adminLogin(rt.store.Get(), suffix, who.Node, who.UserProfile)
	if err != nil {
		return "", err
	}
	return login, rt.store.AuthorizeAdmin(login, int64(who.UserProfile.ID))
}

func adminLogin(settings setup.Settings, suffix string, node *tailcfg.Node, profile *tailcfg.UserProfile) (string, error) {
	if node == nil || profile == nil || node.User == 0 || node.User != profile.ID || node.IsTagged() || node.Expired ||
		(!node.KeyExpiry.IsZero() && !time.Now().Before(node.KeyExpiry)) || node.Sharer != 0 ||
		(node.Hostinfo.Valid() && node.Hostinfo.ShareeNode()) || !localName(node.Name, suffix) || !settings.Admits(profile.LoginName) {
		return "", errors.New("authorized tailnet user required")
	}
	return profile.LoginName, nil
}

// track established sockets as well as idle transports. HTTP/2 and WebSocket
// connections can otherwise outlive the network identity they were opened on.
type peerConn struct {
	net.Conn
	rt           *runtime
	id, host, ip string
	once         sync.Once
}

func peerNameMatches(host, name string) bool {
	full := strings.TrimSuffix(name, ".")
	short, _, _ := strings.Cut(full, ".")
	return host != "" && (strings.EqualFold(host, full) || strings.EqualFold(host, short))
}

// Literal-IP routes depend on the address and device identity alone. DNS
// routes additionally require the original configured name to remain valid.
func matchesDestination(host, ip, name string) bool {
	return host == ip || peerNameMatches(host, name)
}

func (c *peerConn) Close() error {
	var err error
	c.once.Do(func() {
		c.rt.mu.Lock()
		delete(c.rt.conns, c)
		c.rt.mu.Unlock()
		err = c.Conn.Close()
	})
	return err
}

func (rt *runtime) retireConnections(peers []setup.Peer) {
	valid := map[string]setup.Peer{}
	for _, p := range peers {
		for _, ip := range p.IPs {
			valid[ip] = p
		}
	}
	rt.mu.Lock()
	if peers == nil {
		rt.epoch++
	}
	var obsolete []*peerConn
	for c := range rt.conns {
		if p, ok := valid[c.ip]; !ok || p.ID != c.id || !matchesDestination(c.host, c.ip, p.Name) {
			obsolete = append(obsolete, c)
		}
	}
	rt.mu.Unlock()
	for _, c := range obsolete {
		c.Close()
	}
}

// Verify the socket is sourced from tsnet and the destination still belongs
// to the selected device after Dial, before sending HTTP or TLS bytes.
func (rt *runtime) track(conn net.Conn, st *ipnstate.Status, epoch uint64, id, host string, dst netip.AddrPort) (net.Conn, error) {
	local, ok := conn.LocalAddr().(*net.TCPAddr)
	remote, remoteOK := conn.RemoteAddr().(*net.TCPAddr)
	_, hostSocket := conn.(*net.TCPConn)
	if hostSocket || !ok || !remoteOK || remote.AddrPort().Addr().Unmap() != dst.Addr() || remote.AddrPort().Port() != dst.Port() ||
		!rt.trusted(st) || !slices.Contains(st.TailscaleIPs, local.AddrPort().Addr().Unmap()) {
		conn.Close()
		return nil, errors.New("cannot verify Tailscale connection")
	}
	ip := dst.Addr().String()
	for _, p := range st.Peer {
		if !eligiblePeer(p, st.CurrentTailnet.MagicDNSSuffix) || string(p.ID) != id ||
			!slices.Contains(p.TailscaleIPs, dst.Addr()) || !matchesDestination(host, ip, p.DNSName) {
			continue
		}
		rt.mu.Lock()
		if epoch != rt.epoch || rt.loggingOut {
			rt.mu.Unlock()
			break
		}
		c := &peerConn{Conn: conn, rt: rt, id: id, host: host, ip: ip}
		if rt.conns == nil {
			rt.conns = map[*peerConn]bool{}
		}
		rt.conns[c] = true
		rt.mu.Unlock()
		return c, nil
	}
	conn.Close()
	return nil, errors.New("the Tailscale device changed during connection")
}
