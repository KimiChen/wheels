package shared

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func testAddress(ip string) AddressObservation {
	at := time.Now().UTC().Format(time.RFC3339Nano)
	return AddressObservation{State: "fresh", Address: &ip, LastSuccessAt: &at, LastAttemptAt: &at, Source: "https"}
}

func TestPublicAddressRanges(t *testing.T) {
	for _, ip := range []string{"8.8.8.8", "1.1.1.1", "2606:4700:4700::1111", "::ffff:8.8.8.8"} {
		if !IsPublicAddress(ip) {
			t.Errorf("public address rejected: %s", ip)
		}
	}
	for _, ip := range []string{"", "1.2.3", "10.0.0.1", "100.64.0.1", "127.0.0.1", "169.254.1.1", "172.16.1.1", "192.0.0.8", "192.88.99.1", "192.168.0.1", "192.0.2.1", "198.51.100.1", "203.0.113.1", "198.18.0.1", "224.0.0.1", "255.255.255.255", "::1", "fe80::1", "fd00::1", "2001:db8::1", "2001::1", "2001:2::1", "2001:10::1", "2001:20::1", "2002::1", "3fff::1", "2606:4700::1111%eth0"} {
		if IsPublicAddress(ip) {
			t.Errorf("non-public address accepted: %s", ip)
		}
	}
}

func TestNetworkFrameStrictContract(t *testing.T) {
	v4, v6 := testAddress("8.8.8.8"), testAddress("2606:4700:4700::1111")
	r := NetworkReport{Meta: Meta{Schema: 1, SessionID: "network-session", Sequence: 2, CollectedAt: time.Now().UTC().Format(time.RFC3339Nano)}, Snapshot: NetworkSnapshot{IPv4: v4, IPv6: v6, RefreshSeconds: 1800}}
	if err := r.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*NetworkReport){
		func(r *NetworkReport) { r.Sequence = 1 },
		func(r *NetworkReport) { r.Snapshot.RefreshSeconds = 1 },
		func(r *NetworkReport) { ip := "10.0.0.1"; r.Snapshot.IPv4.Address = &ip },
		func(r *NetworkReport) { r.Snapshot.IPv6 = r.Snapshot.IPv4 },
		func(r *NetworkReport) { r.Snapshot.IPv4.State = "warming_up" },
		func(r *NetworkReport) { r.Snapshot.IPv4.LastSuccessAt = nil },
		func(r *NetworkReport) { r.Snapshot.IPv4.Error = "raw-secret-error" },
		func(r *NetworkReport) { ip := "::ffff:8.8.8.8"; r.Snapshot.IPv6.Address = &ip },
	} {
		bad := r
		change(&bad)
		if bad.Validate() == nil {
			t.Fatal("invalid address evidence accepted")
		}
	}
	data, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": "network.addresses", "params": r})
	f, err := DecodeFrame(data)
	if err != nil || f.Network == nil {
		t.Fatalf("decode: %v", err)
	}
	for _, bad := range []string{
		strings.Replace(string(data), `"snapshot":{`, `"snapshot":{"secret":"value",`, 1),
		strings.Replace(string(data), `"refresh_seconds":1800`, `"refresh_seconds":1800,"refresh_seconds":1800`, 1),
		strings.Replace(string(data), `"source":"https"`, `"source":"https","extra":null`, 1),
	} {
		if _, err := DecodeFrame([]byte(bad)); err == nil {
			t.Fatal("unknown or duplicate nested field accepted")
		}
	}
	stale := v4
	stale.State = "stale"
	stale.Error = "timeout"
	r.Snapshot.IPv4 = stale
	r.Snapshot.IPv6 = AddressObservation{State: "disabled"}
	if err := r.Validate(); err != nil {
		t.Fatal("stale/disabled observation rejected", err)
	}
}

func TestPublicIPStartupOptions(t *testing.T) {
	c := &PublicIPConfig{Enabled: true}
	if err := c.Complete(); err != nil || c.IntervalSeconds != 1800 || c.TimeoutSeconds != 5 || c.RoundTimeoutSeconds != 10 {
		t.Fatal("invalid defaults", err)
	}
	for _, raw := range []string{"http://example.invalid/ip", "https://user:secret@example.invalid/ip", "https://example.invalid/ip?token=secret", "https://example.invalid/ip?", "https://example.invalid/ip#fragment", "https://127.0.0.1/ip", "https://example.invalid:0/ip", "https://example.invalid:65536/ip", "https://example.invalid:/ip"} {
		bad := *c
		bad.Endpoints = []string{raw}
		if bad.Validate() == nil {
			t.Fatal("invalid endpoint accepted")
		}
	}
	c.Endpoints = []string{"https://example.invalid/ip"}
	if c.Validate() != nil {
		t.Fatal("valid HTTPS endpoint rejected")
	}
	for _, bad := range [][]string{{"127.0.0.1"}, {"127.0.0.2/24"}, {"127.0.0.1/32", "127.0.0.1/32"}} {
		if ValidateTrustedProxies(bad) == nil {
			t.Fatal("invalid trusted proxy CIDR accepted")
		}
	}
	if ValidateTrustedProxies([]string{"127.0.0.1/32", "::1/128"}) != nil {
		t.Fatal("valid trusted proxy CIDRs rejected")
	}
}
