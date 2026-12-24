package collect

import (
	"encoding/binary"
	"math"
	"strings"
	"time"

	"github.com/fatedier/frp/extension/frpmonitor/shared"
)

// macCalls are the kernel interfaces read on macOS. They return raw answers in
// the layout of the system headers, so the parsing in this file is tested on
// any platform. Every Mac is little-endian.
type macCalls struct {
	sysctl func(name string, args ...int) ([]byte, error)
	// host returns the first words of a host_statistics64 answer.
	host   func(flavor, words int) ([]uint32, error)
	mounts func() ([]macMount, error)
	// sinceBoot includes the time the machine slept, as /proc/uptime does.
	sinceBoot func() (time.Duration, error)
}
type macMount struct {
	source, point, kind string
	local, readOnly     bool
}

const (
	macCPULoad  = 3 // HOST_CPU_LOAD_INFO, 4 words
	macVMInfo64 = 4 // HOST_VM_INFO64, 38 words in its oldest version with a compressor

	macSocketHeader = 24  // struct xinpgen
	macTCPState     = 292 // struct xtcpcb64: t_state
	macLocalPort    = 18  // struct xinpcb64: inp_lport
	macProcess      = 648 // struct kinfo_proc

	macInterface     = 180     // struct ifmibdata
	macInterfaceType = 52      // ifmd_data.ifi_type
	macReceived      = 52 + 64 // ifmd_data.ifi_ibytes
	macSent          = 52 + 72 // ifmd_data.ifi_obytes
	macEthernet      = 6       // IFT_ETHER, which includes Wi-Fi
)

func (c *Collector) macText(name string) (string, error) {
	data, err := c.deps.mac.sysctl(name)
	return strings.TrimRight(string(data), "\x00"), err
}
func (c *Collector) macNumber(name string) (uint64, error) {
	data, err := c.deps.mac.sysctl(name)
	switch {
	case err != nil:
		return 0, err
	case len(data) == 4:
		return uint64(binary.LittleEndian.Uint32(data)), nil
	case len(data) == 8:
		return binary.LittleEndian.Uint64(data), nil
	}
	return 0, errMalformed
}

func (c *Collector) macFacts(f *shared.Facts) {
	f.Hostname = textField(c.macText("kern.hostname"))
	f.Kernel = textField(c.macText("kern.osrelease"))
	f.CPUName = textField(c.macText("machdep.cpu.brand_string"))
	// As uname -m prints it, like the Linux names.
	arch := c.deps.arch
	if arch == "amd64" {
		arch = "x86_64"
	}
	f.Arch = textField(arch, nil)
	f.OS = unavailable[string]()
	if version, err := c.macText("kern.osproductversion"); err == nil && validText(version) {
		f.OS = good("macOS " + version)
	}
	f.CPUCores = unavailable[uint32]()
	if cores, err := c.macNumber("hw.logicalcpu"); err == nil && cores > 0 && cores <= math.MaxUint32 {
		f.CPUCores = good(uint32(cores))
	}
	f.Virt = unavailable[string]()
	if guest, err := c.macNumber("kern.hv_vmm_present"); err == nil {
		f.Virt = good("none")
		if guest != 0 {
			f.Virt = good("vm")
		}
	}
}

func (c *Collector) macMetrics(m *shared.Metrics) {
	mac := c.deps.mac
	m.CPU = c.macCPU()
	m.MemTotal, m.MemUsed = c.macMemory()
	mounts, err := mac.mounts()
	m.DiskTotal, m.DiskUsed = unavailable[uint64](), unavailable[uint64]()
	if err == nil {
		m.DiskTotal, m.DiskUsed = c.diskTotals(macVolumes(mounts))
	}
	m.Load = macLoad(mac.sysctl("vm.loadavg"))
	m.Uptime = unavailable[uint64]()
	if up, err := mac.sinceBoot(); err == nil && up >= 0 {
		m.Uptime = good(uint64(up / time.Second))
	}
	// Linux counts neither closed TCP sockets nor UDP sockets without a port.
	list, err := mac.sysctl("net.inet.tcp.pcblist64")
	m.TCP = macSockets(list, err, macTCPState+4, func(socket []byte) bool {
		return binary.LittleEndian.Uint32(socket[macTCPState:]) != 0
	})
	list, err = mac.sysctl("net.inet.udp.pcblist64")
	m.UDP = macSockets(list, err, macLocalPort+2, func(socket []byte) bool {
		return binary.BigEndian.Uint16(socket[macLocalPort:]) != 0
	})
	m.Procs = unavailable[uint64]()
	if list, err := mac.sysctl("kern.proc.all"); err == nil && len(list) > 0 && len(list)%macProcess == 0 {
		m.Procs = good(uint64(len(list) / macProcess))
	}
	values, err := c.macNetwork()
	var boot string
	if err == nil {
		boot, err = c.macText("kern.bootsessionuuid")
	}
	c.networkTotals(m, values, boot, err)
}

// The four tick counters are 32 bits wide and wrap after some weeks. The sums
// then go backwards, which costs one sample without a value.
func (c *Collector) macCPU() shared.Field[float64] {
	ticks, err := c.deps.mac.host(macCPULoad, 4)
	if err != nil {
		return unavailable[float64]()
	}
	user, system, idle, nice := uint64(ticks[0]), uint64(ticks[1]), uint64(ticks[2]), uint64(ticks[3])
	return c.cpuBusy(cpuReading{total: user + system + idle + nice, idle: idle})
}

// Used memory is what Activity Monitor calls so: application memory, wired
// memory and the compressor. Like MemTotal - MemAvailable on Linux it leaves out
// what the kernel can drop without swapping, the file cache and purgeable pages.
func (c *Collector) macMemory() (shared.Field[uint64], shared.Field[uint64]) {
	bad := unavailable[uint64]()
	total, err := c.macNumber("hw.memsize")
	if err != nil || total == 0 {
		return bad, bad
	}
	page, err := c.macNumber("hw.pagesize")
	if err != nil {
		return good(total), bad
	}
	vm, err := c.deps.mac.host(macVMInfo64, 38)
	if err != nil {
		return good(total), bad
	}
	wired, purgeable, compressor, anonymous := uint64(vm[3]), uint64(vm[22]), uint64(vm[32]), uint64(vm[35])
	used := satMul(satSub(anonymous, purgeable)+wired+compressor, page)
	if used > total {
		return good(total), bad
	}
	return good(total), good(used)
}

func macLoad(data []byte, err error) shared.Field[[]float64] {
	// struct loadavg: three 32-bit fixed-point numbers, padding, a 64-bit scale.
	if err != nil || len(data) != 24 {
		return unavailable[[]float64]()
	}
	scale := binary.LittleEndian.Uint64(data[16:])
	if scale == 0 {
		return unavailable[[]float64]()
	}
	load := make([]float64, 3)
	for i := range load {
		load[i] = float64(binary.LittleEndian.Uint32(data[4*i:])) / float64(scale)
	}
	return good(load)
}

// macVolumes picks one mount point for each disk to count.
func macVolumes(mounts []macMount) []string {
	points := make([]string, 0)
	seen := map[string]bool{}
	for _, mount := range mounts {
		disk, isDisk := strings.CutPrefix(mount.source, "/dev/disk")
		if !isDisk || !mount.local {
			continue
		}
		// The volumes in this directory share the disk of "/", or hold firmware
		// and recovery data that macOS mounts and unmounts as it needs them.
		if strings.HasPrefix(mount.point, "/System/Volumes/") {
			continue
		}
		// Read-only volumes are disk images, whose files already count where they
		// are stored. The system volume is read-only too.
		if mount.readOnly && mount.point != "/" {
			continue
		}
		if mount.kind == "apfs" {
			// disk3s1s1 is a volume of disk3. Each volume of such a container
			// reports the size and the free space of the whole container.
			disk, _, _ = strings.Cut(disk, "s")
		}
		if !seen[disk] {
			seen[disk] = true
			points = append(points, mount.point)
		}
	}
	return points
}

// macSockets counts the entries of a socket list that are in use. The list has a
// header, entries that start with their length, and the header again.
//
// Depending on which program started this one, macOS answers with an empty list
// instead of an error. The connection to the monitor and the system's own UDP
// listeners are always there, so an empty list is an unknown number, not zero.
func macSockets(list []byte, err error, needed int, inUse func(socket []byte) bool) shared.Field[uint64] {
	if err != nil || len(list) <= 2*macSocketHeader {
		return unavailable[uint64]()
	}
	var count uint64
	for list = list[macSocketHeader:]; len(list) > macSocketHeader; {
		size := binary.LittleEndian.Uint32(list)
		if uint64(size) < uint64(needed) || uint64(size) > uint64(len(list)) {
			return unavailable[uint64]()
		}
		if inUse(list[:size]) {
			count++
		}
		list = list[size:]
	}
	return good(count)
}

// macNetwork reads the counters from the interface MIB (net/if_mib.h). The
// routing socket interface that is used more often gives programs without an
// Apple entitlement only the lower 32 bits, rounded to 1 KiB.
func (c *Collector) macNetwork() (map[string]counters, error) {
	// IFMIB_IFALLDATA, all interfaces, IFDATA_GENERAL.
	data, err := c.deps.mac.sysctl("net.link.generic", 3, 0, 1)
	if err != nil {
		return nil, err
	}
	if len(data) == 0 || len(data)%macInterface != 0 || len(data) > maxInterfaces*macInterface {
		return nil, errMalformed
	}
	out := map[string]counters{}
	for ; len(data) > 0; data = data[macInterface:] {
		name, _, _ := strings.Cut(string(data[:16]), "\x00")
		if !shared.ValidInterface(name) {
			return nil, errMalformed
		}
		if c.macCounts(name, data[macInterfaceType]) {
			out[name] = counters{binary.LittleEndian.Uint64(data[macReceived:]), binary.LittleEndian.Uint64(data[macSent:])}
		}
	}
	return out, nil
}

// macOS names every network port en and a number: Ethernet, Wi-Fi, USB and
// Thunderbolt adapters. Tunnels, bridges, VLANs, bonds, virtual machine
// networks and the AirDrop interfaces have other names and carry the same
// traffic a second time, or none that leaves the machine.
func (c *Collector) macCounts(name string, kind byte) bool {
	if counted, settled := chosen(c.filter, name); settled {
		return counted
	}
	number, isPort := strings.CutPrefix(name, "en")
	return isPort && number != "" && strings.Trim(number, "0123456789") == "" && kind == macEthernet
}
