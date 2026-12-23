package shadowsocks

import (
	"context"
	"net"
	"strconv"
	"strings"
	"syscall"
)

// egress chooses where the traffic of a tunnel leaves this machine. The zero
// value leaves the choice to the system.
type egress struct {
	device  string
	version int // 4, 6, or 0 for both
}

func (e egress) network(base string) string {
	if e.version == 0 {
		return base
	}
	return base + strconv.Itoa(e.version)
}

// control ties a socket to the device before it is used. If that fails there is
// no socket: traffic must not leave from an address nobody chose.
func (e egress) control(network, _ string, c syscall.RawConn) error {
	if e.device == "" {
		return nil
	}
	var bound error
	if err := c.Control(func(fd uintptr) { bound = bindToDevice(int(fd), strings.HasSuffix(network, "6"), e.device) }); err != nil {
		return err
	}
	return bound
}

func (e egress) dial(ctx context.Context, target string) (net.Conn, error) {
	return (&net.Dialer{Timeout: dialTimeout, Control: e.control}).DialContext(ctx, e.network("tcp"), target)
}

func (e egress) listen() (*net.UDPConn, error) {
	conn, err := (&net.ListenConfig{Control: e.control}).ListenPacket(context.Background(), e.network("udp"), "")
	if err != nil {
		return nil, err
	}
	return conn.(*net.UDPConn), nil
}
