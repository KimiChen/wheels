package shadowsocks

import "golang.org/x/sys/unix"

// Since Linux 5.7 this takes no privilege.
func bindToDevice(fd int, _ bool, device string) error {
	return unix.BindToDevice(fd, device)
}
