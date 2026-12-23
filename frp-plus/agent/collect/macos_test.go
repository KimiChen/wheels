package collect

import (
	"encoding/binary"
	"math"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/fatedier/frp/extension/frpmonitor/shared"
)

// fakeMac answers the kernel calls of macOS with samples made up for the tests,
// in the binary layout of the system headers.
type fakeMac struct {
	values map[string][]byte
	ticks  []uint32
	pages  []uint32
	mounts []macMount
	disks  map[string]diskStat
	up     time.Duration
	now    time.Time
}

func words(values ...uint32) []byte {
	var out []byte
	for _, value := range values {
		out = binary.LittleEndian.AppendUint32(out, value)
	}
	return out
}
func wide(value uint64) []byte { return binary.LittleEndian.AppendUint64(nil, value) }

type macPort struct {
	name   string
	kind   byte
	rx, tx uint64
}

func macPorts(ports ...macPort) []byte {
	var out []byte
	for _, port := range ports {
		entry := make([]byte, macInterface)
		copy(entry, port.name)
		entry[macInterfaceType] = port.kind
		binary.LittleEndian.PutUint64(entry[macReceived:], port.rx)
		binary.LittleEndian.PutUint64(entry[macSent:], port.tx)
		out = append(out, entry...)
	}
	return out
}
func macSocketList(size int, fill func(entry []byte, value uint16), values ...uint16) []byte {
	mark := make([]byte, macSocketHeader)
	binary.LittleEndian.PutUint32(mark, macSocketHeader)
	out := append([]byte{}, mark...)
	for _, value := range values {
		entry := make([]byte, size)
		binary.LittleEndian.PutUint32(entry, uint32(size))
		fill(entry, value)
		out = append(out, entry...)
	}
	return append(out, mark...)
}
func tcpState(entry []byte, state uint16) {
	binary.LittleEndian.PutUint32(entry[macTCPState:], uint32(state))
}
func udpPort(entry []byte, port uint16) { binary.BigEndian.PutUint16(entry[macLocalPort:], port) }

func newFakeMac() *fakeMac {
	pages := make([]uint32, 38)
	pages[3], pages[22], pages[32], pages[35] = 20, 5, 10, 45
	return &fakeMac{
		values: map[string][]byte{
			"kern.hostname": []byte("test-mac\x00"), "kern.osrelease": []byte("24.6.0\x00"),
			"kern.osproductversion": []byte("15.6\x00"), "machdep.cpu.brand_string": []byte("Apple Test\x00"),
			"hw.logicalcpu": words(8), "kern.hv_vmm_present": words(0),
			"hw.memsize": wide(100 * 16384), "hw.pagesize": wide(16384),
			"vm.loadavg":             append(words(2048, 1024, 512, 0), wide(2048)...),
			"net.inet.tcp.pcblist64": macSocketList(472, tcpState, 0, 1, 4, 10, 0),
			"net.inet.udp.pcblist64": macSocketList(260, udpPort, 0, 53, 0x0100),
			"kern.proc.all":          make([]byte, 3*macProcess),
			"net.link.generic":       macPorts(macPort{"en0", macEthernet, 5 << 32, 7 << 32}),
			"kern.bootsessionuuid":   []byte("TEST-BOOT\x00"),
		},
		ticks: []uint32{100, 50, 700, 0}, pages: pages,
		mounts: []macMount{{source: "/dev/disk3s1s1", point: "/", kind: "apfs", local: true, readOnly: true}},
		disks:  map[string]diskStat{"/": {Blocks: 1000, Bfree: 400, Bsize: 4096}},
		up:     90 * time.Second, now: time.Unix(1000, 0),
	}
}
func (f *fakeMac) collector(t *testing.T, iface string) *Collector {
	t.Helper()
	c, err := newCollector(Config{Iface: iface, Version: "test"}, dependencies{
		statvfs: func(path string) (diskStat, error) {
			disk, ok := f.disks[path]
			if !ok {
				return diskStat{}, os.ErrNotExist
			}
			return disk, nil
		},
		now: func() time.Time { return f.now }, supported: true, arch: "arm64",
		mac: &macCalls{
			sysctl: func(name string, _ ...int) ([]byte, error) {
				value, ok := f.values[name]
				if !ok {
					return nil, os.ErrNotExist
				}
				return value, nil
			},
			host: func(flavor, count int) ([]uint32, error) {
				answer := map[int][]uint32{macCPULoad: f.ticks, macVMInfo64: f.pages}[flavor]
				if len(answer) != count {
					return nil, os.ErrInvalid
				}
				return answer, nil
			},
			mounts: func() ([]macMount, error) {
				if f.mounts == nil {
					return nil, os.ErrPermission
				}
				return f.mounts, nil
			},
			sinceBoot: func() (time.Duration, error) { return f.up, nil },
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestMacFacts(t *testing.T) {
	fake := newFakeMac()
	f := fake.collector(t, "").Facts()
	if err := f.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, field := range []struct {
		got  shared.Field[string]
		want string
	}{
		{f.Hostname, "test-mac"}, {f.OS, "macOS 15.6"}, {f.Kernel, "24.6.0"}, {f.Arch, "arm64"},
		{f.CPUName, "Apple Test"}, {f.Virt, "none"},
	} {
		expectValue(t, field.got, field.want)
	}
	expectValue(t, f.CPUCores, uint32(8))
	fake.values["kern.hv_vmm_present"] = words(1)
	expectValue(t, fake.collector(t, "").Facts().Virt, "vm")
	fake.values = nil
	f = fake.collector(t, "").Facts()
	if err := f.Validate(); err != nil {
		t.Fatal(err)
	}
	if f.Hostname.Value != nil || f.OS.Value != nil || f.CPUCores.Value != nil || f.Virt.Value != nil {
		t.Fatalf("missing facts were fabricated: %+v", f)
	}
}

func TestMacMetrics(t *testing.T) {
	fake := newFakeMac()
	c := fake.collector(t, "")
	first := c.Metrics()
	if err := first.Validate(); err != nil {
		t.Fatal(err)
	}
	if first.CPU.Quality != shared.QualityWarmingUp || first.NetRX.Quality != shared.QualityWarmingUp {
		t.Fatalf("first rates must be unknown: %+v", first)
	}
	expectValue(t, first.MemTotal, uint64(100*16384))
	expectValue(t, first.MemUsed, uint64((45-5+20+10)*16384))
	expectValue(t, first.DiskTotal, uint64(1000*4096))
	expectValue(t, first.DiskUsed, uint64(600*4096))
	expectValue(t, first.Uptime, uint64(90))
	// Closed TCP sockets and UDP sockets without a port are not in use.
	expectValue(t, first.TCP, uint64(3))
	expectValue(t, first.UDP, uint64(2))
	expectValue(t, first.Procs, uint64(3))
	expectValue(t, first.NetRXTotal, uint64(5<<32))
	expectValue(t, first.NetTXTotal, uint64(7<<32))
	if load := first.Load.Value; load == nil || (*load)[0] != 1 || (*load)[1] != 0.5 || (*load)[2] != 0.25 {
		t.Fatalf("load = %+v", first.Load)
	}
	fake.now = fake.now.Add(2 * time.Second)
	fake.ticks = []uint32{150, 100, 750, 50}
	fake.values["net.link.generic"] = macPorts(macPort{"en0", macEthernet, 5<<32 + 200, 7<<32 + 400})
	second := c.Metrics()
	expectValue(t, second.CPU, float64(75))
	expectValue(t, second.NetRX, uint64(100))
	expectValue(t, second.NetTX, uint64(200))
	expectValue(t, second.BootID, *first.BootID.Value)
}

func TestMacTickCounterWrapCostsOneSample(t *testing.T) {
	fake := newFakeMac()
	fake.ticks = []uint32{100, 50, math.MaxUint32 - 10, 0}
	c := fake.collector(t, "")
	c.Metrics()
	fake.ticks = []uint32{150, 100, 89, 0}
	if wrapped := c.Metrics().CPU; wrapped.Quality != shared.QualityWarmingUp {
		t.Fatalf("wrapped counter gave %+v", wrapped)
	}
	fake.ticks = []uint32{200, 150, 189, 0}
	expectValue(t, c.Metrics().CPU, float64(50))
}

func TestMacNetworkBaselines(t *testing.T) {
	fake := newFakeMac()
	c := fake.collector(t, "")
	sample := func(ports ...macPort) shared.Metrics {
		t.Helper()
		fake.now = fake.now.Add(time.Second)
		fake.values["net.link.generic"] = macPorts(ports...)
		return c.Metrics()
	}
	port := func(name string, bytes uint64) macPort { return macPort{name, macEthernet, bytes, bytes} }
	first, second := sample(port("en0", 1000), port("en1", 1000)), sample(port("en0", 1100), port("en1", 1200))
	expectValue(t, second.NetRX, uint64(300))
	expectValue(t, second.BootID, *first.BootID.Value)
	// An adapter that leaves, returns or restarts its counters begins a new baseline.
	for _, ports := range [][]macPort{
		{port("en0", 1200)},
		{port("en0", 1300), port("en1", 1300)},
		{port("en0", 5), port("en1", 9000)},
	} {
		if m := sample(ports...); *m.BootID.Value == *second.BootID.Value && len(ports) == 1 || m.NetRX.Quality != shared.QualityWarmingUp {
			t.Fatalf("changed interfaces kept the baseline: %+v", m)
		}
	}
	before := sample(port("en0", 105), port("en1", 9100))
	expectValue(t, before.NetRX, uint64(200))
	fake.values["kern.bootsessionuuid"] = []byte("NEXT-BOOT\x00")
	if m := sample(port("en0", 205), port("en1", 9200)); *m.BootID.Value == *before.BootID.Value || m.NetRX.Quality != shared.QualityWarmingUp {
		t.Fatalf("a restart kept the baseline: %+v", m)
	}
	// Totals are worthless without the boot they belong to.
	delete(fake.values, "kern.bootsessionuuid")
	if m := sample(port("en0", 305), port("en1", 9300)); m.NetRXTotal.Value != nil || m.Validate() != nil {
		t.Fatalf("total without a boot ID: %+v", m)
	}
}

func TestMacInterfaceSelection(t *testing.T) {
	fake := newFakeMac()
	fake.values["net.link.generic"] = macPorts(
		macPort{"lo0", 24, 1, 1}, macPort{"en0", macEthernet, 10, 1}, macPort{"en12", macEthernet, 100, 1},
		macPort{"bridge0", 209, 1000, 1}, macPort{"utun3", 1, 10000, 1}, macPort{"awdl0", macEthernet, 100000, 1},
		macPort{"ap1", macEthernet, 1000000, 1}, macPort{"vlan0", 135, 10000000, 1}, macPort{"anpi0", macEthernet, 100000000, 1})
	for iface, want := range map[string]uint64{"": 110, "-en0": 100, "utun3": 10000, "en0,bridge0,-en0": 1000, "en9": 0} {
		expectValue(t, fake.collector(t, iface).Metrics().NetRXTotal, want)
	}
}

func TestMacVolumes(t *testing.T) {
	local := func(source, point, kind string) macMount {
		return macMount{source: source, point: point, kind: kind, local: true}
	}
	readOnly := func(m macMount) macMount { m.readOnly = true; return m }
	got := macVolumes([]macMount{
		readOnly(local("/dev/disk3s1s1", "/", "apfs")),
		local("devfs", "/dev", "devfs"),
		local("/dev/disk3s5", "/System/Volumes/Data", "apfs"),
		local("/dev/disk1s1", "/System/Volumes/iSCPreboot", "apfs"),
		{source: "map auto_home", point: "/System/Volumes/Data/home", kind: "autofs"},
		local("/dev/disk3s7", "/Volumes/Same disk", "apfs"),
		local("/dev/disk5s1", "/Volumes/Backup", "apfs"),
		local("/dev/disk5s2", "/Volumes/Backup 2", "apfs"),
		local("/dev/disk6s1", "/Volumes/CARD", "exfat"),
		local("/dev/disk6s2", "/Volumes/CARD 2", "msdos"),
		readOnly(local("/dev/disk7s1", "/Volumes/Installer", "hfs")),
		{source: "//guest@server.example.invalid/share", point: "/Volumes/share", kind: "smbfs"},
	})
	if want := "/|/Volumes/Backup|/Volumes/CARD|/Volumes/CARD 2"; strings.Join(got, "|") != want {
		t.Fatalf("volumes = %v", got)
	}
}

func TestMacInvalidReadingsAreUnknown(t *testing.T) {
	fake := newFakeMac()
	fake.values, fake.ticks, fake.pages, fake.mounts, fake.up = map[string][]byte{}, nil, nil, nil, -time.Second
	m := fake.collector(t, "").Metrics()
	if err := m.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, quality := range map[string]shared.Quality{
		"cpu": m.CPU.Quality, "load": m.Load.Quality, "mem_total": m.MemTotal.Quality, "mem_used": m.MemUsed.Quality,
		"disk_total": m.DiskTotal.Quality, "disk_used": m.DiskUsed.Quality, "net_rx": m.NetRX.Quality,
		"net_rx_total": m.NetRXTotal.Quality, "boot_id": m.BootID.Quality, "uptime": m.Uptime.Quality,
		"tcp": m.TCP.Quality, "udp": m.UDP.Quality, "procs": m.Procs.Quality,
	} {
		if quality != shared.QualityUnavailable {
			t.Errorf("%s = %s", name, quality)
		}
	}
	// The empty list macOS gives a program it withholds the sockets from.
	fake = newFakeMac()
	fake.values["net.inet.tcp.pcblist64"], fake.values["net.inet.udp.pcblist64"] = macSocketList(472, tcpState), macSocketList(260, udpPort)
	if m := fake.collector(t, "").Metrics(); m.TCP.Quality != shared.QualityUnavailable || m.UDP.Quality != shared.QualityUnavailable {
		t.Fatalf("withheld sockets became a number: %+v %+v", m.TCP, m.UDP)
	}
	for name, value := range map[string][]byte{
		"vm.loadavg": make([]byte, 24), "net.inet.tcp.pcblist64": append(make([]byte, macSocketHeader), words(400, 0, 0, 0, 0, 0, 0)...),
		"kern.proc.all": make([]byte, macProcess+1), "net.link.generic": make([]byte, macInterface-1), "hw.memsize": wide(16384),
	} {
		fake := newFakeMac()
		fake.values[name] = value
		m := fake.collector(t, "").Metrics()
		if err := m.Validate(); err != nil {
			t.Fatal(name, err)
		}
		missing := map[string]bool{"vm.loadavg": m.Load.Value == nil, "net.inet.tcp.pcblist64": m.TCP.Value == nil,
			"kern.proc.all": m.Procs.Value == nil, "net.link.generic": m.NetRXTotal.Value == nil, "hw.memsize": m.MemUsed.Value == nil}
		if !missing[name] {
			t.Errorf("malformed %s was accepted: %+v", name, m)
		}
	}
}
