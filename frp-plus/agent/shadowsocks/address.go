package shadowsocks

import (
	"encoding/binary"
	"net"
	"net/netip"
	"strconv"
)

// parseAddress splits a SOCKS5 address from the front of b.
func parseAddress(b []byte) (target string, rest []byte, ok bool) {
	if len(b) < 2 {
		return "", nil, false
	}
	var host string
	switch kind, name := b[0], int(b[1]); {
	case kind == 1 && len(b) >= 1+4+2:
		host, rest = netip.AddrFrom4([4]byte(b[1:5])).String(), b[5:]
	case kind == 3 && name > 0 && len(b) >= 2+name+2:
		host, rest = string(b[2:2+name]), b[2+name:]
	case kind == 4 && len(b) >= 1+16+2:
		host, rest = netip.AddrFrom16([16]byte(b[1:17])).Unmap().String(), b[17:]
	default:
		return "", nil, false
	}
	return net.JoinHostPort(host, strconv.Itoa(int(binary.BigEndian.Uint16(rest)))), rest[2:], true
}

func appendAddress(b []byte, a netip.AddrPort) []byte {
	// A socket for both families gives IPv4 peers as mapped IPv6 addresses.
	ip := a.Addr().Unmap()
	kind := byte(4)
	if ip.Is4() {
		kind = 1
	}
	return binary.BigEndian.AppendUint16(append(append(b, kind), ip.AsSlice()...), a.Port())
}
