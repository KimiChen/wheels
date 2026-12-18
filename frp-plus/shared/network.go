package shared

import (
	"errors"
	"net/netip"
	"strings"
)

// PublicIPConfig is an explicit local startup option. Nil and disabled configs
// perform no outbound discovery. Queries do not reuse monitor credentials/CA.
type PublicIPConfig struct {
	Enabled             bool     `json:"enabled,omitempty"`
	IntervalSeconds     int      `json:"intervalSeconds,omitempty"`
	TimeoutSeconds      int      `json:"timeoutSeconds,omitempty"`
	RoundTimeoutSeconds int      `json:"roundTimeoutSeconds,omitempty"`
	Endpoints           []string `json:"endpoints,omitempty"`
}

func (c *PublicIPConfig) Complete() error {
	if c == nil {
		return nil
	}
	if c.IntervalSeconds == 0 {
		c.IntervalSeconds = 1800
	}
	if c.TimeoutSeconds == 0 {
		c.TimeoutSeconds = 5
	}
	if c.RoundTimeoutSeconds == 0 {
		c.RoundTimeoutSeconds = 10
	}
	return c.Validate()
}

func (c *PublicIPConfig) Validate() error {
	if c == nil {
		return nil
	}
	if c.IntervalSeconds < 30 || c.IntervalSeconds > 86400 || c.TimeoutSeconds < 1 || c.TimeoutSeconds > 30 || c.RoundTimeoutSeconds < 1 || c.RoundTimeoutSeconds > 60 || c.TimeoutSeconds > c.RoundTimeoutSeconds || len(c.Endpoints) > 8 {
		return errors.New("invalid public IP discovery limits")
	}
	seen := map[string]bool{}
	for _, raw := range c.Endpoints {
		u, ok := PlainURL(raw)
		if !ok || len(raw) > 2048 || u.Scheme != "https" || strings.HasSuffix(u.Host, ":") || strings.ContainsAny(raw, "\x00\r\n\t ") || seen[raw] {
			return errors.New("public IP endpoint must be a distinct HTTPS URL without credentials or query")
		}
		if ip, err := netip.ParseAddr(u.Hostname()); err == nil && !IsPublicAddr(ip) {
			return errors.New("public IP endpoint must use a public address")
		}
		seen[raw] = true
	}
	return nil
}

// NetworkSnapshot is the public egress an agent found for each address family.
// An empty value means the family has no known egress.
type NetworkSnapshot struct {
	IPv4 string `json:"ipv4,omitempty"`
	IPv6 string `json:"ipv6,omitempty"`
}

func (s NetworkSnapshot) Validate() error {
	for _, item := range []struct {
		address string
		v6      bool
	}{{s.IPv4, false}, {s.IPv6, true}} {
		if item.address == "" {
			continue
		}
		ip, err := netip.ParseAddr(item.address)
		if err != nil || ip.Is4In6() || ip.Is6() != item.v6 || ip.String() != item.address || !IsPublicAddr(ip) {
			return errors.New("invalid public address")
		}
	}
	return nil
}

var nonPublicPrefixes = func() []netip.Prefix {
	var out []netip.Prefix
	for _, raw := range strings.Fields("0.0.0.0/8 10.0.0.0/8 100.64.0.0/10 127.0.0.0/8 169.254.0.0/16 172.16.0.0/12 192.0.0.0/24 192.0.2.0/24 192.88.99.0/24 192.168.0.0/16 198.18.0.0/15 198.51.100.0/24 203.0.113.0/24 224.0.0.0/4 240.0.0.0/4 2001::/23 2001:db8::/32 2002::/16 3fff::/20") {
		out = append(out, netip.MustParsePrefix(raw))
	}
	return out
}()

// IsPublicAddr is the one definition of a public address: exit discovery
// applies it to its endpoints and to the addresses it reports. It rejects
// local and special-purpose ranges and proves no inbound reachability.
func IsPublicAddr(ip netip.Addr) bool {
	if ip.Zone() != "" {
		return false
	}
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() {
		return false
	}
	if ip.Is6() && !netip.MustParsePrefix("2000::/3").Contains(ip) {
		return false
	}
	for _, prefix := range nonPublicPrefixes {
		if prefix.Contains(ip) {
			return false
		}
	}
	return true
}
