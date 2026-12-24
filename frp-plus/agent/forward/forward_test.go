package forward

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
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
	return newPort(ctx, listen, number, newHop(ctx, target))
}

// begin starts this machine with a file that is not there yet, and gives it a
// first list.
func begin(t *testing.T, ctx context.Context, list shared.ForwardList) (file string) {
	t.Helper()
	file = filepath.Join(t.TempDir(), "forwards.json")
	Start(ctx, &shared.ForwardingConfig{File: file, Listen: hops[0]})
	if !Apply(list) {
		t.Fatal("the first list is no change")
	}
	return file
}

func reachable(address string) bool {
	c, err := net.DialTimeout("tcp", address, time.Second)
	if err != nil {
		return false
	}
	c.Close()
	return true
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
	begin(t, ctx, shared.ForwardList{{Target: hops[1], Ports: []int{max(taken, free), min(taken, free)}, Check: 1}})
	list, checks := Report()
	if len(checks) != 1 || len(list) != 2 || list[0].Port != min(taken, free) || list[0].Target != hops[1] {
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

func TestListIsChangedWithoutDisturbingTheRest(t *testing.T) {
	stays, goes, comes, control := freePort(t), freePort(t), freePort(t), freePort(t)
	for _, number := range []int{stays, goes, comes} {
		echo(t, at(hops[1], number))
	}
	before := shared.ForwardList{{Target: hops[1], Ports: []int{stays, goes}, Check: control}}
	file := begin(t, t.Context(), before)
	if Apply(before) {
		t.Fatal("the same list again is a change")
	}
	kept, cut, visitor := dial(t, "tcp", at(hops[0], stays)), dial(t, "tcp", at(hops[0], goes)), dial(t, "udp", at(hops[0], goes))
	talk := func(c net.Conn) error {
		if _, err := c.Write([]byte("x")); err != nil {
			return err
		}
		_, err := io.ReadFull(c, make([]byte, 1))
		return err
	}
	if talk(kept) != nil || talk(cut) != nil {
		t.Fatal("the ports do not work")
	}
	ask(t, visitor, "x")

	after := shared.ForwardList{{Target: hops[1], Ports: []int{stays, comes}, Check: control}}
	if !Apply(after) || !reachable(at(hops[0], comes)) || reachable(at(hops[0], goes)) {
		t.Fatal("the ports do not follow the list")
	}
	if err := talk(kept); err != nil {
		t.Fatal("a port that stays lost its connection:", err)
	}
	if talk(cut) == nil {
		t.Fatal("a connection outlives its port")
	}
	_, _ = visitor.Write([]byte("x"))
	_ = visitor.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
	if _, err := visitor.Read(make([]byte, 100)); err == nil {
		t.Fatal("a UDP visitor outlives the port")
	}
	list, _ := Report()
	for _, v := range list {
		if want := map[int]uint64{stays: 2}[v.Port]; v.RXBytes != want || v.Port == goes || v.Error != "" {
			t.Fatalf("%+v", v)
		}
	}

	// The next hop has moved: the same port at once leads to the new one.
	if Apply(shared.ForwardList{{Target: "missing.invalid", Ports: []int{stays}, Check: control}}); talk(kept) == nil {
		t.Fatal("a connection to the old next hop goes on")
	}
	if list, checks := Report(); len(list) != 1 || list[0].Target != "missing.invalid" || list[0].Error != "" || len(checks) != 1 || checks[0].Target != "missing.invalid" {
		t.Fatal(list, checks)
	}

	// The program starts again and does not wait for the monitor.
	Apply(after)
	first := active.Load()
	for _, p := range first.ports {
		p.close()
	}
	Start(t.Context(), &shared.ForwardingConfig{File: file, Listen: hops[0]})
	if list, _ := Report(); len(list) != 2 || !reachable(at(hops[0], stays)) || Apply(after) {
		t.Fatal("the last list is lost", list)
	}
	Apply(nil)
	if list, checks := Report(); len(list)+len(checks) != 0 || reachable(at(hops[0], stays)) {
		t.Fatal("an empty list leaves something open", list, checks)
	}
}

// A deleted port must not come back with the next start because the disk was
// full for a moment.
func TestFailedWriteIsMadeUpFor(t *testing.T) {
	number := freePort(t)
	file := begin(t, t.Context(), shared.ForwardList{{Target: hops[1], Ports: []int{number}, Check: freePort(t)}})
	// A directory in the way of the temporary file fails the write.
	if err := os.Mkdir(file+".new", 0o700); err != nil {
		t.Fatal(err)
	}
	if !Apply(shared.ForwardList{}) || reachable(at(hops[0], number)) {
		t.Fatal("the list does not count without the file")
	}
	Keep()
	if err := os.Remove(file + ".new"); err != nil {
		t.Fatal(err)
	}
	// Neither a reconnect nor another list is needed.
	Keep()
	if data, err := os.ReadFile(file); err != nil || string(data) != "[]" {
		t.Fatal(string(data), err)
	}
	Start(t.Context(), &shared.ForwardingConfig{File: file, Listen: hops[0]})
	if list, _ := Report(); len(list) != 0 {
		t.Fatal("the deleted port is back", list)
	}
	// What is kept already is not written again.
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	Keep()
	if _, err := os.Stat(file); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("written without a need", err)
	}
}

func TestMachineForwardsOnlyIfItsConfigurationSaysSo(t *testing.T) {
	active.Store(nil)
	Start(t.Context(), nil)
	number := freePort(t)
	if Apply(shared.ForwardList{{Target: hops[1], Ports: []int{number}}}) || reachable(at(hops[0], number)) {
		t.Fatal("the monitor opened a port on a machine that does not forward")
	}
	// A damaged file costs the last list, not the start.
	file := filepath.Join(t.TempDir(), "forwards.json")
	if err := os.WriteFile(file, []byte("["), 0o600); err != nil {
		t.Fatal(err)
	}
	Start(t.Context(), &shared.ForwardingConfig{File: file, Listen: hops[0]})
	if list, _ := Report(); len(list) != 0 || !Apply(shared.ForwardList{{Target: hops[1], Ports: []int{number}}}) || !reachable(at(hops[0], number)) {
		t.Fatal(list)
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

// The name of the next hop gets another address while a visitor goes on sending.
func TestUDPSessionsFollowTheNextHop(t *testing.T) {
	number := freePort(t)
	var ends [2]net.PacketConn
	var addresses [2]netip.Addr
	for i := range ends {
		var err error
		if ends[i], err = net.ListenPacket("udp", at(hops[i+1], number)); err != nil {
			t.Fatal(err)
		}
		defer ends[i].Close()
		addresses[i] = netip.MustParseAddr(hops[i+1])
	}
	next := &nextHop{host: "ix.example.invalid"}
	next.address.Store(&addresses[0])
	p := newPort(t.Context(), hops[0], number, next)
	defer p.close()
	visitor := dial(t, "udp", at(hops[0], number))
	buf := make([]byte, 100)
	for i, end := range []int{0, 0, 1, 1} {
		next.address.Store(&addresses[end])
		if _, err := visitor.Write([]byte{byte(i)}); err != nil {
			t.Fatal(err)
		}
		_ = ends[end].SetReadDeadline(time.Now().Add(5 * time.Second))
		n, from, err := ends[end].ReadFrom(buf)
		if err != nil || n != 1 || buf[0] != byte(i) {
			t.Fatal("datagram", i, "did not reach address", end, err)
		}
		_, _ = ends[end].WriteTo([]byte{byte(i)}, from)
		if n, err = visitor.Read(buf); err != nil || n != 1 || buf[0] != byte(i) {
			t.Fatal("no answer to datagram", i, err)
		}
	}
}

// Half a datagram is worse than none, in either direction.
func TestOversizedDatagramsAreDropped(t *testing.T) {
	number := freePort(t)
	end, err := net.ListenPacket("udp", at(hops[1], number))
	if err != nil {
		t.Fatal(err)
	}
	defer end.Close()
	hop(t, t.Context(), hops[0], hops[1], number)
	visitor, buf := dial(t, "udp", at(hops[0], number)), make([]byte, packetSize+10)
	send := func(write func([]byte) (int, error)) {
		t.Helper()
		for _, size := range []int{packetSize + 1, packetSize} {
			if _, err := write(make([]byte, size)); err != nil {
				t.Fatal(size, err)
			}
		}
	}
	send(visitor.Write)
	_ = end.SetReadDeadline(time.Now().Add(5 * time.Second))
	n, from, err := end.ReadFrom(buf)
	if err != nil || n != packetSize {
		t.Fatal("to the next hop:", n, err)
	}
	send(func(b []byte) (int, error) { return end.WriteTo(b, from) })
	if n, err = visitor.Read(buf); err != nil || n != packetSize {
		t.Fatal("to the visitor:", n, err)
	}
	_ = end.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
	if n, _, err = end.ReadFrom(buf); err == nil {
		t.Fatal("one more to the next hop:", n)
	}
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
	begin(t, ctx, shared.ForwardList{{Target: hops[1], Ports: []int{public}, Check: control}})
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
	begin(t, t.Context(), shared.ForwardList{{Target: "localhost", Check: control}})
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
	// The sessions compare the pointer. It stays while the address counts.
	if err := h.lookup(t.Context()); err != nil || h.address.Load() != known {
		t.Fatal(err, h.address.Load())
	}
	// Fails without a question to the DNS, which on some machines has an answer
	// for every name, even for one that cannot exist.
	h.host = ""
	if err := h.lookup(t.Context()); err == nil || h.address.Load() != known {
		t.Fatal(err, h.address.Load())
	}
}
