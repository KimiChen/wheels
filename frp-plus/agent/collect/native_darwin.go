//go:build darwin

package collect

import (
	"fmt"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

const nativeSupported = true

var nativeMac = &macCalls{sysctl: unix.SysctlRaw, host: hostStatistics, mounts: nativeMounts, sinceBoot: nativeSinceBoot}

func nativeStatvfs(path string) (diskStat, error) {
	var stat unix.Statfs_t
	if err := unix.Statfs(path, &stat); err != nil {
		return diskStat{}, err
	}
	return diskStat{Blocks: stat.Blocks, Bfree: stat.Bfree, Bsize: uint64(stat.Bsize)}, nil
}

func nativeMounts() ([]macMount, error) {
	// MNT_NOWAIT lists the mounts without asking their file systems, so an
	// unreachable network volume cannot block. The entries leave room for
	// volumes mounted between the two calls.
	count, err := unix.Getfsstat(nil, unix.MNT_NOWAIT)
	if err != nil {
		return nil, err
	}
	stats := make([]unix.Statfs_t, count+16)
	if count, err = unix.Getfsstat(stats, unix.MNT_NOWAIT); err != nil {
		return nil, err
	}
	mounts := make([]macMount, 0, count)
	for _, stat := range stats[:count] {
		mounts = append(mounts, macMount{
			source: unix.ByteSliceToString(stat.Mntfromname[:]), point: unix.ByteSliceToString(stat.Mntonname[:]),
			kind:  unix.ByteSliceToString(stat.Fstypename[:]),
			local: stat.Flags&unix.MNT_LOCAL != 0, readOnly: stat.Flags&unix.MNT_RDONLY != 0,
		})
	}
	return mounts, nil
}

func nativeSinceBoot() (time.Duration, error) {
	// On macOS this clock starts at boot and keeps running during sleep.
	var now unix.Timespec
	err := unix.ClockGettime(unix.CLOCK_MONOTONIC, &now)
	return time.Duration(now.Nano()), err
}

// CPU ticks and page counts are only available from host_statistics64, which
// golang.org/x/sys/unix does not wrap. It is called through libSystem the way
// that package makes its calls (see native_darwin.s), so the program still
// builds without cgo, on any system.

//go:cgo_import_dynamic libc_mach_host_self mach_host_self "/usr/lib/libSystem.B.dylib"
//go:cgo_import_dynamic libc_host_statistics64 host_statistics64 "/usr/lib/libSystem.B.dylib"

var (
	libc_mach_host_self_trampoline_addr    uintptr
	libc_host_statistics64_trampoline_addr uintptr
)

//go:linkname syscall_syscall6 syscall.syscall6
func syscall_syscall6(fn, a1, a2, a3, a4, a5, a6 uintptr) (r1, r2 uintptr, err syscall.Errno)

// Each call of mach_host_self takes another reference to the port, so the
// process asks once.
var machHost = sync.OnceValue(func() uintptr {
	port, _, _ := syscall_syscall6(libc_mach_host_self_trampoline_addr, 0, 0, 0, 0, 0, 0)
	return port
})

func hostStatistics(flavor, words int) ([]uint32, error) {
	info, count := make([]uint32, words), uint32(words)
	result, _, _ := syscall_syscall6(libc_host_statistics64_trampoline_addr, machHost(), uintptr(flavor),
		uintptr(unsafe.Pointer(&info[0])), uintptr(unsafe.Pointer(&count)), 0, 0)
	if uint32(result) != 0 || int(count) != words {
		return nil, fmt.Errorf("host_statistics64 failed: %d", uint32(result))
	}
	return info, nil
}
