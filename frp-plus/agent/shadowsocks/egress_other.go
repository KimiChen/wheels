//go:build !linux && !darwin

package shadowsocks

import "errors"

func bindToDevice(int, bool, string) error {
	return errors.New("choosing an interface is not supported on this system")
}
