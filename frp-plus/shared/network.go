package shared

import (
	"errors"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const NetworkCapability = "network.addresses.v1"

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
		u, err := url.Parse(raw)
		if err != nil || len(raw) > 2048 || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Opaque != "" || strings.ContainsAny(raw, "\x00\r\n\t ") || seen[raw] {
			return errors.New("public IP endpoint must be a distinct HTTPS URL without credentials or query")
		}
		if ip, err := netip.ParseAddr(u.Hostname()); err == nil && !IsPublicAddress(ip.String()) {
			return errors.New("public IP endpoint must use a public address")
		}
		if port := u.Port(); port != "" {
			n, err := strconv.Atoi(port)
			if err != nil || n < 1 || n > 65535 {
				return errors.New("public IP endpoint has an invalid port")
			}
		}
		if strings.HasSuffix(u.Host, ":") {
			return errors.New("public IP endpoint has an empty port")
		}
		seen[raw] = true
	}
	return nil
}

// AddressObservation has its own stale/last-known contract. Existing Field
// values remain null for non-ok quality; Facts continues to describe NICs.
type AddressObservation struct {
	State         string  `json:"state"`
	Address       *string `json:"address"`
	LastSuccessAt *string `json:"last_success_at"`
	LastAttemptAt *string `json:"last_attempt_at"`
	Error         string  `json:"error"`
	Source        string  `json:"source"`
}

type NetworkSnapshot struct {
	IPv4           AddressObservation `json:"ipv4"`
	IPv6           AddressObservation `json:"ipv6"`
	RefreshSeconds uint32             `json:"refresh_seconds"`
}

type NetworkReport struct {
	Meta
	Snapshot NetworkSnapshot `json:"snapshot"`
}

func (r NetworkReport) Validate() error {
	if err := r.Meta.Validate(); err != nil {
		return err
	}
	if r.Sequence < 2 {
		return errors.New("address report must follow hello")
	}
	return r.Snapshot.Validate()
}

func (s NetworkSnapshot) Validate() error {
	if s.RefreshSeconds < 30 || s.RefreshSeconds > 86400 {
		return errors.New("invalid address refresh interval")
	}
	if err := s.IPv4.validate(false); err != nil {
		return err
	}
	return s.IPv6.validate(true)
}

func (a AddressObservation) validate(v6 bool) error {
	if a.Source != "" && a.Source != "https" {
		return errors.New("invalid address source")
	}
	switch a.Error {
	case "", "timeout", "request_failed", "http_status", "response_too_large", "invalid_response", "invalid_address", "address_family_mismatch":
	default:
		return errors.New("invalid address error")
	}
	var success, attempt time.Time
	for _, item := range []struct {
		value  *string
		parsed *time.Time
	}{{a.LastSuccessAt, &success}, {a.LastAttemptAt, &attempt}} {
		if item.value != nil {
			t, err := time.Parse(time.RFC3339Nano, *item.value)
			if err != nil || t.IsZero() || len(*item.value) > 64 {
				return errors.New("invalid address observation time")
			}
			*item.parsed = t
		}
	}
	switch a.State {
	case "fresh", "stale":
		if a.Address == nil || success.IsZero() || attempt.IsZero() || a.Source != "https" {
			return errors.New("address requires success evidence")
		}
		ip, err := netip.ParseAddr(*a.Address)
		if err != nil || ip.Zone() != "" || ip.Is4In6() || ip.Is6() != v6 || ip.String() != *a.Address || !IsPublicAddress(*a.Address) {
			return errors.New("invalid public address")
		}
		if a.State == "fresh" && a.Error != "" {
			return errors.New("fresh address cannot have an error")
		}
	case "unavailable":
		if a.Address != nil || a.LastSuccessAt != nil || a.Error == "" {
			return errors.New("invalid unavailable address")
		}
	case "disabled", "warming_up":
		if a.Address != nil || a.LastSuccessAt != nil || a.Error != "" {
			return errors.New("invalid initial address")
		}
	default:
		return errors.New("invalid address state")
	}
	return nil
}

var nonPublicPrefixes = func() []netip.Prefix {
	var out []netip.Prefix
	for _, raw := range strings.Fields("0.0.0.0/8 10.0.0.0/8 100.64.0.0/10 127.0.0.0/8 169.254.0.0/16 172.16.0.0/12 192.0.0.0/24 192.0.2.0/24 192.88.99.0/24 192.168.0.0/16 198.18.0.0/15 198.51.100.0/24 203.0.113.0/24 224.0.0.0/4 240.0.0.0/4 2001::/32 2001:2::/48 2001:10::/28 2001:20::/28 2001:db8::/32 2002::/16 3fff::/20") {
		out = append(out, netip.MustParsePrefix(raw))
	}
	return out
}()

// IsPublicAddress rejects local/special-purpose addresses for exit discovery.
// It is independent of NIC address ranking and proves no inbound reachability.
func IsPublicAddress(raw string) bool {
	ip, err := netip.ParseAddr(raw)
	if err != nil || ip.Zone() != "" {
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

func ValidateTrustedProxies(cidrs []string) error {
	if len(cidrs) > 32 {
		return errors.New("too many trusted proxies")
	}
	seen := map[string]bool{}
	for _, raw := range cidrs {
		p, err := netip.ParsePrefix(raw)
		if err != nil || p.Addr().Is4In6() || p.Masked().String() != raw || seen[raw] {
			return errors.New("trusted proxies require distinct canonical CIDRs")
		}
		seen[raw] = true
	}
	return nil
}
