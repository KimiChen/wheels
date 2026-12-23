//go:build !linux && !darwin

package collect

import "errors"

const nativeSupported = false

var nativeMac *macCalls

func nativeStatvfs(string) (diskStat, error) {
	return diskStat{}, errors.New("collection is unsupported on this platform")
}
