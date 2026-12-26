package main

import (
	"errors"
	"net/netip"
	"strings"
	"time"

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

// Only direct members of our MagicDNS namespace are eligible. Shared nodes
// can be reachable without belonging to the gateway's tailnet.
func localName(name, suffix string) bool {
	_, domain, ok := strings.Cut(strings.TrimSuffix(name, "."), ".")
	return ok && suffix != "" && strings.EqualFold(domain, strings.TrimSuffix(suffix, "."))
}

func eligiblePeer(p *ipnstate.PeerStatus, suffix string) bool {
	return !expired(p) && p.InNetworkMap && !p.ShareeNode && p.AltSharerUserID == 0 && localName(p.DNSName, suffix) && len(p.TailscaleIPs) > 0
}

func peerIP(ip netip.Addr) bool {
	return ip.Zone() == "" && tsaddr.IsTailscaleIP(ip) && ip != tsaddr.TailscaleServiceIP() && ip != tsaddr.TailscaleServiceIPv6() && !tsaddr.TailscaleViaRange().Contains(ip)
}

func adminLogin(settings setup.Settings, suffix string, node *tailcfg.Node, profile *tailcfg.UserProfile) (string, error) {
	if node == nil || profile == nil || node.User == 0 || node.User != profile.ID || node.IsTagged() || node.Expired ||
		(!node.KeyExpiry.IsZero() && !time.Now().Before(node.KeyExpiry)) || node.Sharer != 0 ||
		(node.Hostinfo.Valid() && node.Hostinfo.ShareeNode()) || !localName(node.Name, suffix) || !settings.Admits(profile.LoginName) {
		return "", errors.New("authorized tailnet user required")
	}
	return profile.LoginName, nil
}
