package tunnels

import (
	"errors"
	"io"
	"net"
	"strings"
	"sync"
	"testing"

	"github.com/fatedier/frp/extension/frpmonitor/shared"
)

func fresh(t *testing.T) {
	t.Helper()
	active.Store(nil)
	t.Cleanup(func() { active.Store(nil) })
}

func TestCountingIsOffUntilEnabled(t *testing.T) {
	fresh(t)
	a, b := net.Pipe()
	defer b.Close()
	counter := Of("web", "tcp")
	counted, finish := counter.Stream(a)
	if counted != io.ReadWriteCloser(a) {
		t.Fatal("a connection is wrapped although nothing counts")
	}
	finish()
	counter.Received(1)
	counter.Sent(1)
	if list, omitted := Report([]Proxy{{Name: "web", Type: "tcp", Phase: "running"}}); omitted != 0 || len(list) != 1 || list[0].Connections != nil || list[0].State != shared.TunnelRunning {
		t.Fatal(list, omitted)
	}
}

func TestStreamCountsPayloadAndEndsOnce(t *testing.T) {
	fresh(t)
	Enable()
	a, b := net.Pipe()
	counted, finish := Of("web", "tcp").Stream(a)
	read := func() shared.Tunnel {
		list, _ := Report([]Proxy{{Name: "web", Type: "tcp", Phase: "running"}})
		return list[0]
	}
	go func() { _, _ = b.Write([]byte("12345")); _, _ = io.ReadFull(b, make([]byte, 3)); b.Close() }()
	if _, err := io.ReadFull(counted, make([]byte, 5)); err != nil {
		t.Fatal(err)
	}
	if _, err := counted.Write([]byte("abc")); err != nil {
		t.Fatal(err)
	}
	if v := read(); v.RXBytes != 5 || v.TXBytes != 3 || *v.Connections != 1 {
		t.Fatal(v)
	}
	if _, err := counted.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Fatal(err)
	}
	// frpc closes a connection from both copy directions and then returns.
	counted.Close()
	counted.Close()
	finish()
	if v := read(); v.RXBytes != 5 || v.TXBytes != 3 || *v.Connections != 0 {
		t.Fatal(v)
	}
}

func TestReportStatesOrderAndLimits(t *testing.T) {
	fresh(t)
	Enable()
	Of("b", "udp").Received(7)
	list, omitted := Report([]Proxy{
		{Name: "f", Type: "tcp"}, {Name: "e", Type: "tcp", Phase: "check failed"}, {Name: "d", Type: "tcp", Phase: "wait start"},
		{Name: "c", Type: "tcp", Phase: "start error", Error: "port\nused " + strings.Repeat("长", 300)},
		{Name: "b", Type: "udp", Phase: "running", RemoteAddr: ":53"}, {Name: "a\tb", Type: "tcp", Phase: "running"}, {Name: strings.Repeat("n", 257), Type: "tcp"},
	})
	if omitted != 2 || len(list) != 5 {
		t.Fatal(omitted, list)
	}
	for i, want := range []string{shared.TunnelRunning, shared.TunnelFailed, shared.TunnelStarting, shared.TunnelUnhealthy, shared.TunnelStopped} {
		if list[i].State != want || list[i].Name != string(rune('b'+i)) {
			t.Fatal(i, list[i])
		}
	}
	// Datagrams of many visitors share one connection, which says nothing.
	if list[0].Connections != nil || list[0].RXBytes != 7 || list[0].RemoteAddr != ":53" {
		t.Fatal(list[0])
	}
	if !strings.HasPrefix(list[1].Error, "port used ") || len(list[1].Error) > shared.MaxTunnelText || !strings.HasSuffix(list[1].Error, "长") {
		t.Fatalf("%q", list[1].Error)
	}
	if err := (shared.FRPStatus{Omitted: omitted, Tunnels: list}).Validate(); err != nil {
		t.Fatal("a report the monitor refuses:", err)
	}
	many := make([]Proxy, shared.MaxTunnels+3)
	for i := range many {
		many[i] = Proxy{Name: strings.Repeat("x", i/200+1) + string(rune('!'+i%90)) + string(rune('!'+i/90)), Type: "tcp"}
	}
	if list, omitted = Report(many); len(list) != shared.MaxTunnels || omitted != 3 {
		t.Fatal(len(list), omitted)
	}
}

func TestCountersOutliveTheirProxyOnlyWhileInUse(t *testing.T) {
	fresh(t)
	Enable()
	a, b := net.Pipe()
	defer b.Close()
	counted, _ := Of("web", "tcp").Stream(a)
	Of("web", "tcp").Received(10)
	// A reload can remove and add a proxy while an old connection goes on.
	Report(nil)
	Of("web", "tcp").Received(5)
	if list, _ := Report([]Proxy{{Name: "web", Type: "tcp"}}); list[0].RXBytes != 15 || *list[0].Connections != 1 {
		t.Fatal(list)
	}
	counted.Close()
	Report(nil)
	if n := len(active.Load().counters); n != 0 {
		t.Fatal("counters of removed tunnels stay:", n)
	}
}

func TestConcurrentUse(t *testing.T) {
	fresh(t)
	Enable()
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 200 {
				a, b := net.Pipe()
				counted, finish := Of("web", "tcp").Stream(a)
				Of("web", "tcp").Received(1)
				Report([]Proxy{{Name: "web", Type: "tcp"}})
				counted.Close()
				finish()
				b.Close()
			}
		})
	}
	wg.Wait()
	if list, _ := Report([]Proxy{{Name: "web", Type: "tcp"}}); list[0].RXBytes != 1600 || *list[0].Connections != 0 {
		t.Fatal(list)
	}
}
