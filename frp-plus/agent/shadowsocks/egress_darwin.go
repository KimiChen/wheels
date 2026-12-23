package shadowsocks

import (
	"net"

	"golang.org/x/sys/unix"
)

// The number of a device can change while the program runs, its name does not.
func bindToDevice(fd int, v6 bool, device string) error {
	i, err := net.InterfaceByName(device)
	if err != nil {
		return err
	}
	if v6 {
		return unix.SetsockoptInt(fd, unix.IPPROTO_IPV6, unix.IPV6_BOUND_IF, i.Index)
	}
	return unix.SetsockoptInt(fd, unix.IPPROTO_IP, unix.IP_BOUND_IF, i.Index)
}
