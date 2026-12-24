// Package forward makes this machine a hop of a line. What arrives at one of
// its ports, over TCP or UDP, goes on to the same port of the next hop, and the
// answers go back. The payload is neither read nor changed. The monitor says
// which ports and where to.
package forward

import (
	"bytes"
	"cmp"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	libio "github.com/fatedier/golib/io"

	"github.com/fatedier/frp/extension/frpmonitor/agent/tunnels"
	"github.com/fatedier/frp/extension/frpmonitor/shared"
	"github.com/fatedier/frp/pkg/util/log"
)

const (
	dialTimeout = 10 * time.Second
	// sessionTimeout ends a UDP session nothing passes through.
	sessionTimeout = 90 * time.Second
	// packetSize has room for the largest udpPacketSize the documentation names.
	// The buffers have one byte more, to tell a larger datagram from one that
	// fits: it is dropped, half of it would be of no use to anyone.
	packetSize = 8192
	// lookupInterval is how long a changed name of the next hop goes unnoticed.
	lookupInterval = time.Minute
	lookupTimeout  = 5 * time.Second
)

// Variables so that tests can shrink them.
var (
	// maxSessions bounds the UDP visitors of one port. The port is open to
	// everyone, and the sender of a datagram can be made up.
	maxSessions   = 1024
	retryInterval = 5 * time.Second
	checkInterval = 20 * time.Second
	checkTimeout  = 5 * time.Second
)

// forwarder is what this machine passes on at the moment. The monitor sends the
// whole list, and only the difference is touched.
type forwarder struct {
	ctx    context.Context
	config shared.ForwardingConfig

	mu sync.Mutex
	// list is the encoded shared.ForwardList in effect, and kept the one in the
	// file. They differ after a failed write, until a later one succeeds.
	list   []byte
	kept   []byte
	failed bool
	hops   map[string]*nextHop
	ports  map[int]*port
	checks map[watched]*check
}

// watched is the end of a line as this machine sees it: the next hop and the
// control port of the frps behind it.
type watched struct {
	target string
	port   int
}

// A process is one machine, so there is one of it. It is nil until Start, and
// for good on a machine whose configuration allows no forwarding.
var active atomic.Pointer[forwarder]

// Start goes on with the list this machine had last, so the lines do not wait
// for the monitor.
func Start(ctx context.Context, config *shared.ForwardingConfig) {
	if config == nil {
		return
	}
	f := &forwarder{ctx: ctx, config: *config, hops: map[string]*nextHop{}, ports: map[int]*port{}, checks: map[watched]*check{}}
	defer active.Store(f)
	data, err := os.ReadFile(f.config.File)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	var list shared.ForwardList
	if err == nil {
		err = json.Unmarshal(data, &list)
	}
	if err != nil {
		log.Warnf("frp-plus waits for the monitor, the forwards of the last run are lost: %v", err)
		return
	}
	f.change(list)
	f.kept = f.list
}

// Apply makes this machine pass on what the list says and nothing else. It
// tells whether that was a change.
func Apply(list shared.ForwardList) bool {
	f := active.Load()
	if f == nil {
		if len(list) != 0 {
			log.Warnf("frp-plus forwards nothing: the monitor asks for it, but the configuration has no [forwarding]")
		}
		return false
	}
	changed := f.change(list)
	f.keep()
	return changed
}

// Keep makes up for a failed write. It is called along with every sample and
// has nothing to do as long as the file holds the list in effect.
func Keep() {
	if f := active.Load(); f != nil {
		f.keep()
	}
}

func (f *forwarder) keep() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if bytes.Equal(f.kept, f.list) {
		return
	}
	// Written beside it and renamed, so there is always a whole file.
	file := f.config.File
	err := os.WriteFile(file+".new", f.list, 0o600)
	if err == nil {
		err = os.Rename(file+".new", file)
	}
	if err == nil {
		f.kept = f.list
	}
	// Told once, not with every sample while the disk is full.
	if f.failed != (err != nil) {
		if f.failed = err != nil; f.failed {
			log.Warnf("frp-plus cannot keep its forwards and tries again, until then a restart begins with the ones kept before: %v", err)
		} else {
			log.Infof("frp-plus keeps its forwards again")
		}
	}
}

// change opens what is new on the list and closes what is not on it any more,
// connections included. A port that stays keeps its connections and counters.
func (f *forwarder) change(list shared.ForwardList) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	data, _ := json.Marshal(list)
	if bytes.Equal(data, f.list) {
		return false
	}
	f.list = data
	ports, checks, hops := map[int]string{}, map[watched]bool{}, map[string]bool{}
	for _, c := range list {
		hops[c.Target], checks[watched{c.Target, c.Check}] = true, true
		for _, number := range c.Ports {
			ports[number] = c.Target
		}
	}
	for number, p := range f.ports {
		if ports[number] != p.next.host {
			p.close()
			delete(f.ports, number)
		}
	}
	for key, c := range f.checks {
		if !checks[key] {
			c.cancel()
			delete(f.checks, key)
		}
	}
	for host, h := range f.hops {
		if !hops[host] {
			h.cancel()
			delete(f.hops, host)
		}
	}
	for host := range hops {
		if f.hops[host] == nil {
			f.hops[host] = newHop(f.ctx, host)
		}
	}
	for key := range checks {
		if f.checks[key] == nil {
			f.checks[key] = newCheck(f.ctx, f.hops[key.target], key.port)
		}
	}
	for number, target := range ports {
		if f.ports[number] == nil {
			f.ports[number] = newPort(f.ctx, f.config.Listen, number, f.hops[target])
		}
	}
	log.Infof("frp-plus forwards %d port(s)", len(f.ports))
	return true
}

// Report tells what every port has carried since it was opened, and how the
// lines were at their last check. The order is always the same: a status that
// stands still is not sent again.
func Report() (forwards []shared.Forward, checks []shared.LineCheck) {
	f := active.Load()
	if f == nil {
		return nil, nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, p := range f.ports {
		v := shared.Forward{Port: p.number, Target: p.next.host, Error: p.failure()}
		v.RXBytes, v.TXBytes, v.Connections = p.counter.Read()
		forwards = append(forwards, v)
	}
	for _, c := range f.checks {
		checks = append(checks, c.last())
	}
	slices.SortFunc(forwards, func(a, b shared.Forward) int { return a.Port - b.Port })
	slices.SortFunc(checks, func(a, b shared.LineCheck) int {
		return cmp.Or(cmp.Compare(a.Target, b.Target), a.Port-b.Port)
	})
	return forwards, checks
}

// check looks from this machine to the end of a line. The hops in between
// accept a connection on their own, so only an answer of the frps counts. It
// answers a TLS handshake on its control port, before any sign-in.
type check struct {
	next   *nextHop
	cancel context.CancelFunc
	mu     sync.Mutex
	result shared.LineCheck
}

func newCheck(ctx context.Context, next *nextHop, port int) *check {
	ctx, cancel := context.WithCancel(ctx)
	c := &check{next: next, cancel: cancel, result: shared.LineCheck{Target: next.host, Port: port}}
	go c.run(ctx)
	return c
}

func (c *check) last() shared.LineCheck {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.result
}

func (c *check) run(ctx context.Context) {
	// Until the name has been looked up once, a missing address says nothing
	// about the line.
	select {
	case <-ctx.Done():
		return
	case <-c.next.tried:
	}
	for {
		wait := checkInterval
		if !c.once(ctx) {
			wait = retryInterval
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

func (c *check) once(ctx context.Context) bool {
	took, err := c.handshake(ctx)
	if ctx.Err() != nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	r := &c.result
	if changed := r.SinceMS == 0 || (err != nil) != (r.Error != ""); changed {
		r.SinceMS = time.Now().UnixMilli()
		if err != nil {
			log.Warnf("frp-plus line through [%s] is down: %v", r.Target, err)
		} else {
			log.Infof("frp-plus line through [%s] is up, the frps answered within %s", r.Target, took.Round(time.Millisecond))
		}
	}
	r.LatencyMS, r.Error = took.Milliseconds(), ""
	if err != nil {
		r.LatencyMS, r.Error = 0, shared.Printable(err.Error(), shared.MaxTunnelText)
	}
	return err == nil
}

func (c *check) handshake(ctx context.Context) (time.Duration, error) {
	conn, err := c.next.dial("tcp", c.result.Port)
	if err != nil {
		return 0, err
	}
	defer conn.Close()
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	// The certificate is one that frps makes for itself. Nothing is sent that
	// would need its protection.
	start := time.Now()
	if err = tls.Client(conn, &tls.Config{InsecureSkipVerify: true}).HandshakeContext(ctx); err != nil {
		return 0, fmt.Errorf("no answer from the frps: %w", err)
	}
	return time.Since(start), nil
}

// nextHop knows where the next machine is. Its name is looked up beside the
// traffic, and the last known address stays when a lookup fails: neither a new
// visitor nor an open line waits for the DNS.
type nextHop struct {
	host    string
	cancel  context.CancelFunc
	address atomic.Pointer[netip.Addr]
	// tried is closed when the first lookup has ended, well or not.
	tried chan struct{}
}

func newHop(ctx context.Context, host string) *nextHop {
	ctx, cancel := context.WithCancel(ctx)
	h := &nextHop{host: host, cancel: cancel, tried: make(chan struct{})}
	h.start(ctx)
	return h
}

func (h *nextHop) start(ctx context.Context) {
	if ip, err := netip.ParseAddr(h.host); err == nil {
		h.address.Store(&ip)
		close(h.tried)
		return
	}
	go func() {
		for first := true; ; first = false {
			wait := lookupInterval
			if err := h.lookup(ctx); err != nil {
				log.Warnf("frp-plus cannot look up the next hop: %v", err)
				wait = retryInterval
			}
			if first {
				close(h.tried)
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(wait):
			}
		}
	}()
}

func (h *nextHop) lookup(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, lookupTimeout)
	defer cancel()
	found, err := net.DefaultResolver.LookupNetIP(ctx, "ip", h.host)
	if err != nil {
		return err
	}
	for i := range found {
		found[i] = found[i].Unmap()
	}
	// Some names have several addresses that take turns. One that still counts
	// is kept, because another one starts all UDP sessions over.
	if known := h.address.Load(); known != nil && slices.Contains(found, *known) {
		return nil
	}
	// Like the dialer of Go, prefer IPv4.
	at := max(0, slices.IndexFunc(found, netip.Addr.Is4))
	h.address.Store(&found[at])
	return nil
}

func (h *nextHop) dial(network string, port int) (net.Conn, error) {
	ip := h.address.Load()
	if ip == nil {
		return nil, errors.New("the address of the next hop is not known yet")
	}
	return net.DialTimeout(network, netip.AddrPortFrom(*ip, uint16(port)).String(), dialTimeout)
}

type port struct {
	ctx     context.Context
	cancel  context.CancelFunc
	number  int
	next    *nextHop
	counter tunnels.Counter

	mu        sync.Mutex
	listeners []io.Closer
	failures  map[string]string // by network
}

// newPort returns with the port open. If it cannot be opened, that is reported
// with the reason and tried again; the others work without it.
func newPort(ctx context.Context, listen string, number int, next *nextHop) *port {
	p := &port{number: number, next: next, failures: map[string]string{}}
	p.ctx, p.cancel = context.WithCancel(ctx)
	// The end of the program closes it as well.
	context.AfterFunc(p.ctx, p.close)
	address := net.JoinHostPort(listen, strconv.Itoa(number))
	p.open("tcp", address, p.listenTCP)
	p.open("udp", address, p.listenUDP)
	return p
}

// close returns with the port free, so it can be opened again at once towards
// another machine.
func (p *port) close() {
	p.cancel()
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, l := range p.listeners {
		l.Close()
	}
}

// open listens on one network and keeps trying: whatever holds the port may be
// about to end.
func (p *port) open(network, address string, listen func(string) (io.Closer, error)) {
	try := func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.ctx.Err() != nil {
			return true
		}
		l, err := listen(address)
		if err == nil {
			p.listeners = append(p.listeners, l)
			delete(p.failures, network)
			return true
		}
		if p.failures[network] == "" {
			log.Warnf("frp-plus cannot forward port %d: %v", p.number, err)
		}
		p.failures[network] = err.Error()
		return false
	}
	if try() {
		return
	}
	go func() {
		for {
			select {
			case <-p.ctx.Done():
				return
			case <-time.After(retryInterval):
			}
			if try() {
				return
			}
		}
	}()
}

func (p *port) failure() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	var all []string
	for _, network := range []string{"tcp", "udp"} {
		if text := p.failures[network]; text != "" {
			all = append(all, text)
		}
	}
	return shared.Printable(strings.Join(all, "; "), shared.MaxTunnelText)
}

func (p *port) listenTCP(address string) (io.Closer, error) {
	l, err := net.Listen("tcp", address)
	if err != nil {
		return nil, err
	}
	go func() {
		for {
			conn, err := l.Accept()
			if errors.Is(err, net.ErrClosed) {
				return
			}
			if err != nil {
				// Out of file descriptors, most likely. Some connection will end.
				time.Sleep(100 * time.Millisecond)
				continue
			}
			go p.pass(conn)
		}
	}()
	return l, nil
}

func (p *port) pass(conn net.Conn) {
	// A closed port ends its connections, and with them this function.
	defer context.AfterFunc(p.ctx, func() { conn.Close() })()
	visitor, finish := p.counter.Stream(conn)
	defer finish()
	next, err := p.next.dial("tcp", p.number)
	if err != nil {
		log.Debugf("frp-plus forward of port %d: %v", p.number, err)
		conn.Close()
		return
	}
	libio.Join(next, visitor)
}

func (p *port) listenUDP(address string) (io.Closer, error) {
	conn, err := net.ListenPacket("udp", address)
	if err != nil {
		return nil, err
	}
	go p.relay(conn.(*net.UDPConn))
	return conn, nil
}

// relay gives every visitor a socket of its own towards the next hop, so the
// answers find their way back. The scheme is that of docker-proxy. When the name
// of the next hop gets another address, the visitor gets another socket.
func (p *port) relay(conn *net.UDPConn) {
	type session struct {
		net.Conn
		to *netip.Addr
	}
	var mu sync.Mutex
	sessions := map[netip.AddrPort]*session{}
	buf := make([]byte, packetSize+1)
	for {
		n, visitor, err := conn.ReadFromUDPAddrPort(buf)
		if errors.Is(err, net.ErrClosed) {
			break
		}
		if err != nil {
			continue
		}
		if n > packetSize {
			continue
		}
		p.counter.Received(n)
		to := p.next.address.Load()
		mu.Lock()
		next := sessions[visitor]
		if next != nil && next.to != to {
			next.Close()
			delete(sessions, visitor)
			next = nil
		}
		if next == nil && len(sessions) < maxSessions {
			// Opening a UDP socket does not wait for the network.
			if c, err := p.next.dial("udp", p.number); err == nil {
				next = &session{c, to}
				sessions[visitor] = next
				go func() {
					p.answer(conn, next, visitor)
					mu.Lock()
					if sessions[visitor] == next {
						delete(sessions, visitor)
					}
					mu.Unlock()
					next.Close()
				}()
			}
		}
		mu.Unlock()
		if next == nil {
			continue
		}
		_ = next.SetReadDeadline(time.Now().Add(sessionTimeout))
		_, _ = next.Write(buf[:n])
	}
	mu.Lock()
	defer mu.Unlock()
	for _, next := range sessions {
		next.Close()
	}
}

// answer returns when the session is idle or the next hop refuses it. The next
// datagram of the visitor opens another one.
func (p *port) answer(conn *net.UDPConn, next net.Conn, visitor netip.AddrPort) {
	buf := make([]byte, packetSize+1)
	for {
		n, err := next.Read(buf)
		if err != nil {
			return
		}
		_ = next.SetReadDeadline(time.Now().Add(sessionTimeout))
		if n > packetSize {
			continue
		}
		if _, err = conn.WriteToUDPAddrPort(buf[:n], visitor); err == nil {
			p.counter.Sent(n)
		}
	}
}
