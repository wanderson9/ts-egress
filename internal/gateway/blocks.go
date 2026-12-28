package gateway

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"

	"ts-egress/internal/statefile"
)

// The broadest accepted ranges, which keep a typo from blocking most of the internet.
const (
	minBlockBitsIPv4 = 8
	minBlockBitsIPv6 = 32
)

// Blocks applies to public proxy requests only, never management or ACME.
// Entries are single addresses or CIDR ranges, stored as prefixes.
type Blocks struct {
	revision uint64
	writer   statefile.Writer
	mu       sync.RWMutex
	path     string
	entries  map[netip.Prefix]bool
	lengths  []int
}

// ErrInvalidBlock indicates a client validation or block-list capacity error.
var ErrInvalidBlock = errors.New("invalid block")
var errBlocksChanged = errors.New("IP blocks changed. Review the current list and try again.")

func parseBlock(value string) (netip.Prefix, error) {
	if strings.Contains(value, "/") {
		prefix, err := netip.ParsePrefix(value)
		if err != nil || prefix.Addr().Is4In6() {
			return netip.Prefix{}, fmt.Errorf("%w: invalid client IP or range", ErrInvalidBlock)
		}
		if (prefix.Addr().Is4() && prefix.Bits() < minBlockBitsIPv4) || (prefix.Addr().Is6() && prefix.Bits() < minBlockBitsIPv6) {
			return netip.Prefix{}, fmt.Errorf("%w: block range is too broad; use at least /8 for IPv4 or /32 for IPv6", ErrInvalidBlock)
		}
		return prefix.Masked(), nil
	}
	ip, err := netip.ParseAddr(value)
	if err != nil || ip.Zone() != "" {
		return netip.Prefix{}, fmt.Errorf("%w: invalid client IP or range", ErrInvalidBlock)
	}
	ip = ip.Unmap()
	return netip.PrefixFrom(ip, ip.BitLen()), nil
}

func prefixLengths(entries map[netip.Prefix]bool) []int {
	lengths := []int{}
	for prefix := range entries {
		if !slices.Contains(lengths, prefix.Bits()) {
			lengths = append(lengths, prefix.Bits())
		}
	}
	return lengths
}

func OpenBlocks(path string) (*Blocks, error) {
	b := &Blocks{path: path, entries: map[netip.Prefix]bool{}, revision: NewRevision()}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return b, nil
	}
	if err != nil {
		return nil, err
	}
	var values []string
	if err := json.Unmarshal(data, &values); err != nil {
		return nil, err
	}
	for _, value := range values {
		prefix, err := parseBlock(value)
		if err != nil {
			return nil, errors.New("invalid blocked IP")
		}
		b.entries[prefix] = true
	}
	b.lengths = prefixLengths(b.entries)
	return b, nil
}
func (b *Blocks) Contains(ip netip.Addr) bool {
	if b == nil {
		return false
	}
	ip = ip.Unmap().WithZone("")
	b.mu.RLock()
	defer b.mu.RUnlock()
	for _, bits := range b.lengths {
		if prefix, err := ip.Prefix(bits); err == nil && b.entries[prefix] {
			return true
		}
	}
	return false
}
func (b *Blocks) List() []string {
	ips, _, _ := b.snapshot()
	return ips
}
func (b *Blocks) snapshot() ([]string, uint64, bool) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return blockList(b.entries), b.revision, b.writer.Uncertain()
}

func blockLabel(prefix netip.Prefix) string {
	if prefix.IsSingleIP() {
		return prefix.Addr().String()
	}
	return prefix.String()
}

// blockList writes single addresses without a suffix, the form the UI matches
// against client IPs and the form earlier releases stored.
func blockList(entries map[netip.Prefix]bool) []string {
	out := make([]string, 0, len(entries))
	for prefix := range entries {
		out = append(out, blockLabel(prefix))
	}
	sort.Strings(out)
	return out
}
func (b *Blocks) Set(value string, blocked bool) error {
	prefix, err := parseBlock(value)
	if err != nil {
		return err
	}
	return b.set(prefix, blocked, nil)
}

func (b *Blocks) set(prefix netip.Prefix, blocked bool, revision *uint64) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if revision != nil && *revision != b.revision {
		return errBlocksChanged
	}
	if b.entries[prefix] == blocked && !b.writer.Uncertain() {
		return nil
	}
	if blocked && !b.entries[prefix] && len(b.entries) >= 10000 {
		return fmt.Errorf("%w: maximum 10000 blocked IPs", ErrInvalidBlock)
	}
	next := make(map[netip.Prefix]bool, len(b.entries)+1)
	for k, v := range b.entries {
		next[k] = v
	}
	if blocked {
		next[prefix] = true
	} else {
		delete(next, prefix)
	}
	return b.persist(next)
}

// Retry only the state the operator reviewed, including an empty list.
func (b *Blocks) retrySave(revision uint64) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if revision != b.revision {
		return errBlocksChanged
	}
	if !b.writer.Uncertain() {
		return nil
	}
	return b.persist(b.entries)
}

func (b *Blocks) persist(next map[netip.Prefix]bool) error {
	data, err := json.Marshal(blockList(next))
	if err != nil {
		return err
	}
	err = b.writer.Replace(b.path, data)
	if statefile.Applied(err) {
		b.entries = next
		b.lengths = prefixLengths(next)
		b.revision++
	}
	return err
}

// activityBlocks reports only the controls relevant to the displayed IPs.
// A range may still block a client after its individual entry is removed.
func (b *Blocks) activityBlocks(clients []ClientActivity) ([]string, map[string]string, uint64, bool) {
	exact, ranges := []string{}, map[string]string{}
	if b == nil {
		return exact, ranges, 0, false
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	for _, client := range clients {
		ip, err := netip.ParseAddr(client.IP)
		if err != nil {
			continue
		}
		ip = ip.Unmap()
		best := -1
		for _, bits := range b.lengths {
			if bits <= best {
				continue
			}
			prefix, err := ip.Prefix(bits)
			if err != nil || !b.entries[prefix] {
				continue
			}
			if prefix.IsSingleIP() {
				exact = append(exact, client.IP)
				continue
			}
			best = bits
			ranges[client.IP] = prefix.String()
		}
	}
	return exact, ranges, b.revision, b.writer.Uncertain()
}
