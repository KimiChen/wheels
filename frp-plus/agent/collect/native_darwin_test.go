//go:build darwin

package collect

import (
	"math"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The tools run a moment after the sample on a machine in use, so each value
// has a tolerance: absolute, or a share of what the tool reports.
func TestMacReadingsMatchTheSystemTools(t *testing.T) {
	run := func(name string, arguments ...string) string {
		t.Helper()
		out, err := exec.Command(name, arguments...).Output()
		if err != nil {
			t.Fatal(name, err)
		}
		return string(out)
	}
	number := func(text string) float64 {
		t.Helper()
		value, err := strconv.ParseFloat(strings.TrimSpace(text), 64)
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	near := func(name string, got *uint64, want, tolerance float64) {
		t.Helper()
		if got == nil {
			t.Errorf("%s is missing, the system reports %.0f", name, want)
			return
		}
		t.Logf("%-12s collected %d, system %.0f", name, *got, want)
		if math.Abs(float64(*got)-want) > tolerance {
			t.Errorf("%s = %d, the system reports %.0f", name, *got, want)
		}
	}
	c, err := New(Config{Version: "test"})
	if err != nil {
		t.Fatal(err)
	}
	f := c.Facts()
	expectValue(t, f.Hostname, strings.TrimSpace(run("uname", "-n")))
	expectValue(t, f.Kernel, strings.TrimSpace(run("uname", "-r")))
	expectValue(t, f.Arch, strings.TrimSpace(run("uname", "-m")))
	expectValue(t, f.OS, "macOS "+strings.TrimSpace(run("sw_vers", "-productVersion")))
	expectValue(t, f.CPUCores, uint32(number(run("sysctl", "-n", "hw.logicalcpu"))))

	c.Metrics()
	time.Sleep(time.Second)
	m := c.Metrics()
	if m.CPU.Value == nil || m.NetRX.Value == nil || m.Load.Value == nil {
		t.Fatalf("second sample is incomplete: %+v", m)
	}
	t.Logf("cpu %.1f%%, load %v, rates %d/%d B/s", *m.CPU.Value, *m.Load.Value, *m.NetRX.Value, *m.NetTX.Value)

	near("mem_total", m.MemTotal.Value, number(run("sysctl", "-n", "hw.memsize")), 0)
	pages := map[string]float64{}
	vm := run("vm_stat")
	for _, line := range regexp.MustCompile(`(?m)^(.+?):\s+(\d+)\.$`).FindAllStringSubmatch(vm, -1) {
		pages[line[1]] = number(line[2])
	}
	size := number(regexp.MustCompile(`page size of (\d+) bytes`).FindStringSubmatch(vm)[1])
	near("mem_used", m.MemUsed.Value, size*(pages["Anonymous pages"]-pages["Pages purgeable"]+pages["Pages wired down"]+pages["Pages occupied by compressor"]), 0.05*float64(*m.MemTotal.Value))

	disk := strings.Fields(strings.Split(run("df", "-k", "/"), "\n")[1])
	if len(macVolumes(must(nativeMounts()))) == 1 {
		near("disk_total", m.DiskTotal.Value, 1024*number(disk[1]), 0)
		near("disk_used", m.DiskUsed.Value, 1024*(number(disk[1])-number(disk[3])), 1<<30)
	}
	load := strings.Fields(strings.Trim(strings.TrimSpace(run("sysctl", "-n", "vm.loadavg")), "{}"))
	if math.Abs((*m.Load.Value)[2]-number(load[2])) > 0.5 {
		t.Errorf("load = %v, the system reports %v", *m.Load.Value, load)
	}
	boot := regexp.MustCompile(`sec = (\d+)`).FindStringSubmatch(run("sysctl", "-n", "kern.boottime"))[1]
	near("uptime", m.Uptime.Value, float64(time.Now().Unix())-number(boot), 60)
	near("procs", m.Procs.Value, float64(strings.Count(run("ps", "-axo", "pid="), "\n")), 30)

	var received, sent float64
	for _, line := range strings.Split(run("netstat", "-ibn"), "\n") {
		if row := strings.Fields(line); len(row) >= 10 && strings.HasPrefix(row[0], "en") && strings.HasPrefix(row[2], "<Link") {
			received, sent = received+number(row[len(row)-5]), sent+number(row[len(row)-2])
		}
	}
	near("net_rx_total", m.NetRXTotal.Value, received, 64<<20)
	near("net_tx_total", m.NetTXTotal.Value, sent, 64<<20)
	// The number of sockets cannot be compared here: netstat gets an empty list
	// when an unsigned program such as this test starts it (see macSockets).
	t.Logf("tcp %s, udp %s", m.TCP.Quality, m.UDP.Quality)
}

func must[T any](value T, err error) T {
	if err != nil {
		panic(err)
	}
	return value
}
