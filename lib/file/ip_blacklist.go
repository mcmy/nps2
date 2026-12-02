package file

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"sync/atomic"
)

// IPBlacklist stores rules in the existing JSON array format and gives
// concurrent readers an immutable, compiled snapshot.
type IPBlacklist struct {
	snapshot atomic.Pointer[ipBlacklistSnapshot]
}

type ipBlacklistSnapshot struct {
	rules    []string
	exact    map[netip.Addr]struct{}
	prefixes []netip.Prefix
	err      error
}

func compileIPBlacklist(text string) *ipBlacklistSnapshot {
	lines := strings.Split(text, "\n")
	snapshot := &ipBlacklistSnapshot{}
	seen := make(map[string]struct{}, len(lines))
	var invalid []error
	for i, line := range lines {
		rule := strings.TrimSpace(line)
		if rule == "" {
			continue
		}
		if _, exists := seen[rule]; exists {
			continue
		}
		seen[rule] = struct{}{}
		snapshot.rules = append(snapshot.rules, rule)

		if ip, err := netip.ParseAddr(rule); err == nil && ip.Zone() == "" {
			if snapshot.exact == nil {
				snapshot.exact = make(map[netip.Addr]struct{})
			}
			snapshot.exact[ip.Unmap()] = struct{}{}
		} else if prefix, err := netip.ParsePrefix(rule); err == nil {
			if prefix.Addr().Is4In6() && prefix.Bits() >= 96 {
				prefix = netip.PrefixFrom(prefix.Addr().Unmap(), prefix.Bits()-96)
			}
			snapshot.prefixes = append(snapshot.prefixes, prefix.Masked())
		} else {
			invalid = append(invalid, fmt.Errorf("blacklist line %d must be an IP address or CIDR", i+1))
		}
	}
	snapshot.err = errors.Join(invalid...)
	return snapshot
}

func (b *IPBlacklist) Set(text string) error {
	next := compileIPBlacklist(text)
	if next.err != nil {
		return next.err
	}
	b.snapshot.Store(next)
	return nil
}

func (b *IPBlacklist) Text(separator string) string {
	if current := b.snapshot.Load(); current != nil {
		return strings.Join(current.rules, separator)
	}
	return ""
}

func (b *IPBlacklist) Contains(ip netip.Addr) bool {
	current := b.snapshot.Load()
	if current == nil || !ip.IsValid() {
		return false
	}
	ip = ip.WithZone("").Unmap()
	if _, found := current.exact[ip]; found {
		return true
	}
	for _, prefix := range current.prefixes {
		if prefix.Contains(ip) {
			return true
		}
	}
	return false
}

func (b *IPBlacklist) validationError() error {
	if current := b.snapshot.Load(); current != nil {
		return current.err
	}
	return nil
}

func (b *IPBlacklist) MarshalJSON() ([]byte, error) {
	if current := b.snapshot.Load(); current != nil {
		return json.Marshal(current.rules)
	}
	return []byte("null"), nil
}

func (b *IPBlacklist) UnmarshalJSON(data []byte) error {
	var lines []string
	if err := json.Unmarshal(data, &lines); err != nil {
		return err
	}
	// Keep valid entries from old files containing an invalid rule, and leave
	// the invalid rule visible for correction in the management UI.
	b.snapshot.Store(compileIPBlacklist(strings.Join(lines, "\n")))
	return nil
}
