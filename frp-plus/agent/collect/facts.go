package collect

import (
	"math"
	"strings"

	"github.com/fatedier/frp/extension/frpmonitor/shared"
)

func (c *Collector) Facts() shared.Facts {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := unsupported[string]()
	f := shared.Facts{Hostname: s, OS: s, Kernel: s, Arch: s, Virt: s, CPUName: s, CPUCores: unsupported[uint32](), AgentVersion: good(c.config.Version)}
	if !c.deps.supported {
		return f
	}
	if c.deps.mac != nil {
		c.macFacts(&f)
		return f
	}
	f.Hostname = textField(c.deps.read("/proc/sys/kernel/hostname"))
	f.Kernel = textField(c.deps.read("/proc/sys/kernel/osrelease"))
	arch := c.deps.arch
	switch arch {
	case "amd64":
		arch = "x86_64"
	case "arm64":
		arch = "aarch64"
	}
	f.Arch = textField(arch, nil)
	f.OS = unavailable[string]()
	if text, err := c.deps.read("/etc/os-release"); err == nil {
		for _, line := range strings.Split(text, "\n") {
			if value, ok := strings.CutPrefix(line, "PRETTY_NAME="); ok {
				f.OS = textField(strings.Trim(value, "\"'"), nil)
				break
			}
		}
	}
	cpu, err := c.deps.read("/proc/cpuinfo")
	f.CPUName, f.CPUCores = cpuFacts(cpu, err)
	f.Virt = c.virtualization(cpu, err)
	return f
}
func cpuFacts(text string, err error) (shared.Field[string], shared.Field[uint32]) {
	name := unavailable[string]()
	cores := unavailable[uint32]()
	if err != nil {
		return name, cores
	}
	var count uint64
	for _, line := range strings.Split(text, "\n") {
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		if key == "processor" {
			count++
		}
		if name.Value == nil {
			switch key {
			case "model name", "Model", "cpu model", "Hardware":
				name = textField(value, nil)
			}
		}
	}
	if count > 0 && count <= math.MaxUint32 {
		cores = good(uint32(count))
	}
	return name, cores
}
func (c *Collector) virtualization(cpu string, cpuErr error) shared.Field[string] {
	for _, item := range []struct{ path, name string }{{"/proc/vz", "openvz"}, {"/proc/xen", "xen"}, {"/.dockerenv", "docker"}, {"/run/.containerenv", "container"}} {
		if exists, _ := c.deps.exists(item.path); exists {
			return good(item.name)
		}
	}
	for _, path := range []string{"/run/systemd/container", "/sys/hypervisor/type"} {
		if text, err := c.deps.read(path); err == nil && validText(strings.TrimSpace(text)) {
			return good(strings.ToLower(strings.TrimSpace(text)))
		}
	}
	for _, path := range []string{"/sys/class/dmi/id/product_name", "/sys/class/dmi/id/sys_vendor"} {
		text, err := c.deps.read(path)
		if err != nil {
			continue
		}
		text = strings.ToLower(text)
		for _, name := range []string{"kvm", "vmware", "virtualbox", "qemu", "hyper-v", "xen", "bochs", "amazon", "google"} {
			if strings.Contains(text, name) {
				return good(name)
			}
		}
	}
	if cpuErr != nil {
		return unavailable[string]()
	}
	if strings.Contains(cpu, "hypervisor") {
		return good("vm")
	}
	// "none" means no indicator detected, not a guarantee of bare metal.
	return good("none")
}
