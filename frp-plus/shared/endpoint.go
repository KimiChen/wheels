package shared

import (
	"errors"
	"net"
	"strings"
	"unicode"
)

const (
	CapabilitiesHeader = "X-Frp-Plus-Capabilities"
	MaxDetailEndpoints = 32
)

// An observed listener is not necessarily a publicly reachable endpoint.
// Subdomain carries an unresolved native subDomain without inventing its DNS
// suffix. Host is empty in that case. Path excludes query strings and fragments.
type FRPEndpoint struct {
	Kind      string  `json:"kind"`
	Source    string  `json:"source"`
	Host      string  `json:"host"`
	Port      *uint16 `json:"port"`
	Path      string  `json:"path"`
	Subdomain *string `json:"subdomain"`
}

func (e FRPEndpoint) Validate() error {
	if !detailEnum(e.Kind, "tcp", "udp", "http", "https", "tcpmux", "visitor") || !detailEnum(e.Source, "configured", "observed", "unknown") || !detailHost(e.Host, true) || (e.Port != nil && *e.Port == 0 && e.Source == "observed") {
		return errors.New("invalid FRP endpoint")
	}
	if !detailText(e.Path, 1024, true) || (e.Path != "" && (!strings.HasPrefix(e.Path, "/") || strings.ContainsAny(e.Path, "?#"))) {
		return errors.New("invalid FRP endpoint path")
	}
	if e.Subdomain != nil && (!detailHost(*e.Subdomain, false) || strings.ContainsAny(*e.Subdomain, ".:*[]") || e.Host != "" || e.Source != "configured") {
		return errors.New("invalid unresolved FRP subdomain")
	}
	if e.Kind == "visitor" && (e.Host != "" || e.Port != nil || e.Path != "" || e.Subdomain != nil) {
		return errors.New("private FRP endpoint must not invent a public listener")
	}
	if e.Path != "" && e.Kind != "http" {
		return errors.New("FRP path is only valid for HTTP routing")
	}
	if e.Subdomain != nil && !detailEnum(e.Kind, "http", "https", "tcpmux") {
		return errors.New("FRP subdomain requires virtual hosting")
	}
	return nil
}

func detailEnum(value string, allowed ...string) bool {
	for _, candidate := range allowed {
		if value == candidate {
			return true
		}
	}
	return false
}

func detailText(value string, max int, empty bool) bool {
	if !bounded(value, max, empty) {
		return false
	}
	for _, r := range value {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

func detailHost(host string, empty bool) bool {
	if !detailText(host, 253, empty) || strings.ContainsAny(host, " /\\@?#%") {
		return false
	}
	for _, r := range host {
		if unicode.IsSpace(r) {
			return false
		}
	}
	return !strings.ContainsAny(host, ":[]") || net.ParseIP(host) != nil
}
