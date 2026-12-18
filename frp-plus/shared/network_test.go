package shared

import (
	"encoding/json"
	"net/netip"
	"strings"
	"testing"
)

func TestPublicAddressRanges(t *testing.T) {
	public := func(raw string) bool {
		ip, err := netip.ParseAddr(raw)
		return err == nil && IsPublicAddr(ip)
	}
	for _, ip := range []string{"8.8.8.8", "1.1.1.1", "2606:4700:4700::1111", "::ffff:8.8.8.8"} {
		if !public(ip) {
			t.Errorf("public address rejected: %s", ip)
		}
	}
	for _, ip := range []string{"10.0.0.1", "100.64.0.1", "127.0.0.1", "169.254.1.1", "172.16.1.1", "192.0.0.8", "192.88.99.1", "192.168.0.1", "192.0.2.1", "198.51.100.1", "203.0.113.1", "198.18.0.1", "224.0.0.1", "255.255.255.255", "::1", "fe80::1", "fd00::1", "2001:db8::1", "2001::1", "2001:2::1", "2001:10::1", "2001:20::1", "2002::1", "3fff::1", "2606:4700::1111%eth0"} {
		if public(ip) {
			t.Errorf("non-public address accepted: %s", ip)
		}
	}
}

func TestNetworkFrameStrictContract(t *testing.T) {
	r := NetworkSnapshot{IPv4: "8.8.8.8", IPv6: "2606:4700:4700::1111"}
	for _, valid := range []NetworkSnapshot{r, {IPv4: "8.8.8.8"}, {IPv6: "2606:4700:4700::1111"}, {}} {
		if err := valid.Validate(); err != nil {
			t.Fatal(err)
		}
	}
	for _, bad := range []NetworkSnapshot{
		{IPv4: "10.0.0.1"},
		{IPv4: "not-an-address"},
		{IPv4: "2606:4700:4700::1111"},
		{IPv6: "8.8.8.8"},
		{IPv6: "::ffff:8.8.8.8"},
		{IPv6: "2606:4700:4700:0::1111"},
		{IPv6: "2606:4700:4700::1111%eth0"},
		{IPv6: "fd00::1"},
	} {
		if bad.Validate() == nil {
			t.Fatalf("invalid egress accepted: %+v", bad)
		}
	}
	data, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": "network.addresses", "params": r})
	f, err := DecodeFrame(data)
	if err != nil || f.Network == nil || *f.Network != r {
		t.Fatalf("decode: %v", err)
	}
	for _, bad := range []string{
		strings.Replace(string(data), `"params":{`, `"params":{"secret":"value",`, 1),
		strings.Replace(string(data), `"ipv4":"8.8.8.8"`, `"ipv4":{"address":"8.8.8.8"}`, 1),
	} {
		if _, err := DecodeFrame([]byte(bad)); err == nil {
			t.Fatal("frame outside the contract accepted")
		}
	}
}

func TestPublicIPStartupOptions(t *testing.T) {
	c := &PublicIPConfig{Enabled: true}
	if (*PublicIPConfig)(nil).Validate() != nil || c.Validate() != nil {
		t.Fatal("an absent or bare section was rejected")
	}
	many := PublicIPConfig{Enabled: true}
	for i := 0; i < 9; i++ {
		many.Endpoints = append(many.Endpoints, "https://example.invalid/ip/"+string(rune('a'+i)))
	}
	if many.Validate() == nil {
		t.Fatal("more than eight endpoints accepted")
	}
	many.Endpoints = many.Endpoints[:8]
	if many.Validate() != nil {
		t.Fatal("eight endpoints rejected")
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
}
