// Package forward makes this machine a hop of a line. What arrives at one of
// its ports, over TCP or UDP, goes on to the same port of the next hop, and the
// answers go back. The payload is neither read nor changed.
package forward

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/netip"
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

type forwarder struct {
	ports  []*port
	checks []*check
}

// A process is one machine, so there is one of it. It is nil until Start.
var active atomic.Pointer[forwarder]

// Start opens the ports and returns. One that cannot be opened is reported with
// the reason and tried again, the others work without it.
func Start(ctx context.Context, configs []shared.ForwardConfig) {
	f := &forwarder{}
	for _, c := range configs {
		next := &nextHop{host: c.Target, tried: make(chan struct{})}
		next.start(ctx)
		if c.Check != 0 {
			line := &check{next: next, result: shared.LineCheck{Target: c.Target, Port: c.Check}}
			f.checks = append(f.checks, line)
			go line.run(ctx)
		}
		for _, number := range c.Ports {
			p := &port{number: number, next: next, failures: map[string]string{}}
			address := net.JoinHostPort(c.Listen, strconv.Itoa(number))
			p.open(ctx, "tcp", func() error { return p.listenTCP(ctx, address) })
			p.open(ctx, "udp", func() error { return p.listenUDP(ctx, address) })
			f.ports = append(f.ports, p)
		}
	}
	slices.SortFunc(f.ports, func(a, b *port) int { return a.number - b.number })
	active.Store(f)
}

// Report tells what every port has carried since the program started, and how
// the lines were at their last check.
func Report() (forwards []shared.Forward, checks []shared.LineCheck) {
	f := active.Load()
	if f == nil {
		return nil, nil
	}
	for _, p := range f.ports {
		v := shared.Forward{Port: p.number, Target: p.next.host, Error: p.failure()}
		v.RXBytes, v.TXBytes, v.Connections = p.counter.Read()
		forwards = append(forwards, v)
	}
	for _, c := range f.checks {
		checks = append(checks, c.last())
	}
	return forwards, checks
}

// check looks from this machine to the end of a line. The hops in between
// accept a connection on their own, so only an answer of the frps counts. It
// answers a TLS handshake on its control port, before any sign-in.
type check struct {
	next   *nextHop
	mu     sync.Mutex
	result shared.LineCheck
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
	address atomic.Pointer[netip.Addr]
	// tried is closed when the first lookup has ended, well or not.
	tried chan struct{}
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
	// Like the dialer of Go, prefer IPv4.
	at := max(0, slices.IndexFunc(found, func(ip netip.Addr) bool { return ip.Unmap().Is4() }))
	ip := found[at].Unmap()
	h.address.Store(&ip)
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
	number  int
	next    *nextHop
	counter tunnels.Counter

	mu       sync.Mutex
	failures map[string]string // by network
}

// open listens on one network and keeps trying: whatever holds the port may be
// about to end.
func (p *port) open(ctx context.Context, network string, listen func() error) {
	try := func() bool {
		err := listen()
		p.mu.Lock()
		defer p.mu.Unlock()
		if err == nil {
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
			case <-ctx.Done():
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

func (p *port) listenTCP(ctx context.Context, address string) error {
	l, err := net.Listen("tcp", address)
	if err != nil {
		return err
	}
	context.AfterFunc(ctx, func() { l.Close() })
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
	return nil
}

func (p *port) pass(conn net.Conn) {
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

func (p *port) listenUDP(ctx context.Context, address string) error {
	conn, err := net.ListenPacket("udp", address)
	if err != nil {
		return err
	}
	context.AfterFunc(ctx, func() { conn.Close() })
	go p.relay(conn.(*net.UDPConn))
	return nil
}

// relay gives every visitor a socket of its own towards the next hop, so the
// answers find their way back. The scheme is that of docker-proxy.
func (p *port) relay(conn *net.UDPConn) {
	var mu sync.Mutex
	sessions := map[netip.AddrPort]net.Conn{}
	buf := make([]byte, packetSize)
	for {
		n, visitor, err := conn.ReadFromUDPAddrPort(buf)
		if errors.Is(err, net.ErrClosed) {
			break
		}
		if err != nil {
			continue
		}
		p.counter.Received(n)
		mu.Lock()
		next := sessions[visitor]
		if next == nil && len(sessions) < maxSessions {
			// Opening a UDP socket does not wait for the network.
			if next, err = p.next.dial("udp", p.number); err == nil {
				sessions[visitor] = next
				go func() {
					p.answer(conn, next, visitor)
					mu.Lock()
					delete(sessions, visitor)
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
	buf := make([]byte, packetSize)
	for {
		n, err := next.Read(buf)
		if err != nil {
			return
		}
		_ = next.SetReadDeadline(time.Now().Add(sessionTimeout))
		if _, err = conn.WriteToUDPAddrPort(buf[:n], visitor); err == nil {
			p.counter.Sent(n)
		}
	}
}
