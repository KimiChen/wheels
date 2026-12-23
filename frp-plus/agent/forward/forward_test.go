package forward

import (
	"bytes"
	"context"
	"crypto/tls"
	"io"
	"net"
	"net/netip"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/fatedier/frp/extension/frpmonitor/shared"
	"github.com/fatedier/frp/pkg/transport"
)

// Set once: goroutines of a test that is over may still read them.
func init() {
	maxSessions = 2
	retryInterval, checkInterval, checkTimeout = 20*time.Millisecond, 20*time.Millisecond, 200*time.Millisecond
}

// Every hop uses the same port number, so each needs a loopback address of its
// own. macOS has only two that a configuration can name.
var hops = func() [3]string {
	if runtime.GOOS == "darwin" {
		return [3]string{"127.0.0.1", "::1", "fe80::1%lo0"}
	}
	return [3]string{"127.0.0.1", "127.0.0.2", "127.0.0.3"}
}()

func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

func at(host string, port int) string { return net.JoinHostPort(host, strconv.Itoa(port)) }

// hop is one machine of the line.
func hop(t *testing.T, ctx context.Context, listen, target string, number int) *port {
	t.Helper()
	next := &nextHop{host: target}
	ip := netip.MustParseAddr(target)
	next.address.Store(&ip)
	p := &port{number: number, next: next, failures: map[string]string{}}
	p.open(ctx, "tcp", func() error { return p.listenTCP(ctx, at(listen, number)) })
	p.open(ctx, "udp", func() error { return p.listenUDP(ctx, at(listen, number)) })
	return p
}

func echo(t *testing.T, address string) {
	t.Helper()
	l, err := net.Listen("tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() { defer c.Close(); _, _ = io.Copy(c, c) }()
		}
	}()
	datagrams(t, address)
}

// datagrams answers with the sender it sees in front of the content.
func datagrams(t *testing.T, address string) net.PacketConn {
	t.Helper()
	u, err := net.ListenPacket("udp", address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { u.Close() })
	go func() {
		b := make([]byte, 65535)
		for {
			n, from, err := u.ReadFrom(b)
			if err != nil {
				return
			}
			_, _ = u.WriteTo(append([]byte(from.String()+" "), b[:n]...), from)
		}
	}()
	return u
}

func dial(t *testing.T, network, address string) net.Conn {
	t.Helper()
	c, err := net.Dial(network, address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	return c
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for range 500 {
		if ok() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal(what)
}

// ask sends one datagram and returns the sender the far end saw.
func ask(t *testing.T, c net.Conn, content string) string {
	t.Helper()
	if _, err := c.Write([]byte(content)); err != nil {
		t.Fatal(err)
	}
	b := make([]byte, packetSize)
	n, err := c.Read(b)
	if err != nil {
		t.Fatal(err)
	}
	source, got, _ := strings.Cut(string(b[:n]), " ")
	if got != content {
		t.Fatalf("%d bytes came back as %d", len(content), len(got))
	}
	return source
}

func TestTwoHopsCarryBothProtocols(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	number := freePort(t)
	echo(t, at(hops[2], number))
	second := hop(t, ctx, hops[1], hops[2], number)
	first := hop(t, ctx, hops[0], hops[1], number)
	if first.failure() != "" || second.failure() != "" {
		t.Fatal(first.failure(), second.failure())
	}

	c := dial(t, "tcp", at(hops[0], number))
	data := bytes.Repeat([]byte("0123456789"), 100000)
	go func() { _, _ = c.Write(data) }()
	got := make([]byte, len(data))
	if _, err := io.ReadFull(c, got); err != nil || !bytes.Equal(got, data) {
		t.Fatal("payload mismatch", err)
	}
	for _, p := range []*port{first, second} {
		// Counted while the connection is open.
		if rx, tx, open := p.counter.Read(); rx != uint64(len(data)) || tx != uint64(len(data)) || open != 1 {
			t.Fatal(rx, tx, open)
		}
	}
	c.Close()
	eventually(t, "the connection stays open", func() bool {
		_, _, a := first.counter.Read()
		_, _, b := second.counter.Read()
		return a == 0 && b == 0
	})

	before, _, _ := first.counter.Read()
	a, b := dial(t, "udp", at(hops[0], number)), dial(t, "udp", at(hops[0], number))
	source := ask(t, a, "x")
	if ask(t, b, "y") == source {
		t.Fatal("two visitors share a session")
	}
	if ask(t, a, strings.Repeat("z", 4096)) != source {
		t.Fatal("a visitor lost its session")
	}
	if rx, _, open := first.counter.Read(); rx-before != 4098 || open != 0 {
		t.Fatal(rx-before, open)
	}

	// The end of the program closes the ports.
	cancel()
	eventually(t, "the port stays open", func() bool {
		l, err := net.Listen("tcp", at(hops[0], number))
		if err != nil {
			return false
		}
		l.Close()
		return true
	})
}

func TestNextHopIsAwayForAWhile(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	number := freePort(t)
	hop(t, ctx, hops[0], hops[1], number)
	c := dial(t, "tcp", at(hops[0], number))
	if n, err := c.Read(make([]byte, 1)); n != 0 || err == nil {
		t.Fatal("a connection that leads nowhere stays open")
	}
	u := dial(t, "udp", at(hops[0], number))
	// The system tells that nobody listens there. The visitor can go on.
	for range 3 {
		_, _ = u.Write([]byte("lost"))
		time.Sleep(20 * time.Millisecond)
	}
	echo(t, at(hops[1], number))
	ask(t, u, "back")
}

func TestTakenPortIsReportedAndOpenedLater(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	taken, free := freePort(t), freePort(t)
	l, err := net.Listen("tcp", at(hops[0], taken))
	if err != nil {
		t.Fatal(err)
	}
	Start(ctx, []shared.ForwardConfig{{Listen: hops[0], Target: hops[1], Ports: []int{max(taken, free), min(taken, free)}}})
	list, checks := Report()
	if len(checks) != 0 || len(list) != 2 || list[0].Port != min(taken, free) || list[0].Target != hops[1] {
		t.Fatal(list)
	}
	if err := (shared.FRPStatus{Forwards: list}).Validate(); err != nil {
		t.Fatal("a report the monitor refuses:", err)
	}
	for _, f := range list {
		if (f.Error != "") != (f.Port == taken) || strings.Contains(f.Error, "udp") {
			t.Fatal(f)
		}
	}
	l.Close()
	eventually(t, "the port was not tried again", func() bool { list, _ := Report(); return list[0].Error+list[1].Error == "" })
	if c, err := net.Dial("tcp", at(hops[0], taken)); err != nil {
		t.Fatal(err)
	} else {
		c.Close()
	}
}

func TestVisitorsOfOnePortAreLimited(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	number := freePort(t)
	echo(t, at(hops[1], number))
	hop(t, ctx, hops[0], hops[1], number)
	a, b, c := dial(t, "udp", at(hops[0], number)), dial(t, "udp", at(hops[0], number)), dial(t, "udp", at(hops[0], number))
	ask(t, a, "a")
	ask(t, b, "b")
	_, _ = c.Write([]byte("c"))
	_ = c.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
	if _, err := c.Read(make([]byte, 100)); err == nil {
		t.Fatal("a third visitor got through")
	}
	ask(t, a, "still there")
}

// The end of the line answers like an frps: with TLS and a certificate of its
// own making.
func frps(t *testing.T, address string) net.Listener {
	t.Helper()
	config, err := transport.NewServerTLSConfig("", "", "")
	if err != nil {
		t.Fatal(err)
	}
	l, err := tls.Listen("tcp", address, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() { defer c.Close(); _, _ = c.Read(make([]byte, 1)) }()
		}
	}()
	return l
}

func TestCheckReachesTheEndOfTheLine(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	control, public := freePort(t), freePort(t)
	hop(t, ctx, hops[1], hops[2], control)
	Start(ctx, []shared.ForwardConfig{{Listen: hops[0], Target: hops[1], Ports: []int{public}, Check: control}})
	result := func() shared.LineCheck {
		_, checks := Report()
		if len(checks) != 1 || checks[0].Target != hops[1] || checks[0].Port != control {
			t.Fatal(checks)
		}
		if err := (shared.FRPStatus{Checks: checks}).Validate(); err != nil {
			t.Fatal("a report the monitor refuses:", err)
		}
		return checks[0]
	}
	// The next hop accepts connections, but there is nothing behind it.
	eventually(t, "no result", func() bool { return result().SinceMS != 0 })
	down := result()
	if down.Error == "" {
		t.Fatal("a line without its frps is up")
	}
	end := frps(t, at(hops[2], control))
	eventually(t, "the line stays down", func() bool { return result().Error == "" })
	up := result()
	if up.SinceMS < down.SinceMS || up.LatencyMS < 0 || up.LatencyMS > 200 {
		t.Fatal(down, up)
	}
	time.Sleep(5 * checkInterval)
	if result().SinceMS != up.SinceMS {
		t.Fatal("every check starts the time anew")
	}
	end.Close()
	eventually(t, "the line stays up", func() bool { return result().Error != "" })
	// Something that accepts and says nothing is no frps either.
	silent, err := net.Listen("tcp", at(hops[2], control))
	if err != nil {
		t.Fatal(err)
	}
	defer silent.Close()
	time.Sleep(2 * checkTimeout)
	if v := result(); !strings.Contains(v.Error, "no answer from the frps") {
		t.Fatal(v)
	}
}

// The name of the next hop is still being looked up when the program starts.
// That is no outage of the line, and must not be reported as one.
func TestLineToANameStartsWithoutAnOutage(t *testing.T) {
	control := freePort(t)
	frps(t, at("127.0.0.1", control))
	Start(t.Context(), []shared.ForwardConfig{{Listen: hops[0], Target: "localhost", Ports: []int{freePort(t)}, Check: control}})
	var first shared.LineCheck
	for first.SinceMS == 0 {
		_, checks := Report()
		first = checks[0]
	}
	if first.Error != "" {
		t.Fatal(first.Error)
	}
}

func TestLastKnownAddressSurvivesAFailedLookup(t *testing.T) {
	h := &nextHop{host: "localhost"}
	if _, err := h.dial("udp", 9); err == nil {
		t.Fatal("dialled before the name was known")
	}
	if err := h.lookup(t.Context()); err != nil {
		t.Fatal(err)
	}
	known := h.address.Load()
	if !known.IsLoopback() || !known.Is4() {
		t.Fatal(known)
	}
	h.host = "missing.invalid"
	if err := h.lookup(t.Context()); err == nil || h.address.Load() != known {
		t.Fatal(err, h.address.Load())
	}
}
