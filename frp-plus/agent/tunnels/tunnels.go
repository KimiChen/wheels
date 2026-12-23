// Package tunnels counts what passes through the tunnels of this node's frpc.
// The patched frpc hands it every accepted connection. No forwarding decision
// depends on it: a counter is a few atomic additions beside the copy loop, and
// while monitoring is off every connection passes through untouched.
package tunnels

import (
	"io"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/fatedier/frp/extension/frpmonitor/shared"
)

// Counter holds the totals of one tunnel. It outlives reconnects and reloads
// of frpc, so the totals only start over with the process.
type Counter struct {
	rx, tx      atomic.Uint64
	connections atomic.Int64
}

type key struct{ name, kind string }

type registry struct {
	mu       sync.Mutex
	counters map[key]*Counter
}

// A process is one node and runs one frpc, so there is one registry. It is nil
// until Enable, which is what turns counting on.
var active atomic.Pointer[registry]

// Enable starts counting. It is called before the first sign-in to the frps,
// so no connection is missed.
func Enable() {
	active.CompareAndSwap(nil, &registry{counters: map[key]*Counter{}})
}

// Of returns the counter of one tunnel, or nil while counting is off. Every
// method of a nil counter does nothing.
func Of(name, kind string) *Counter {
	r := active.Load()
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	k := key{name, kind}
	c := r.counters[k]
	if c == nil {
		c = &Counter{}
		r.counters[k] = c
	}
	return c
}

// Received counts payload that arrived from the frps.
func (c *Counter) Received(n int) {
	if c != nil && n > 0 {
		c.rx.Add(uint64(n))
	}
}

// Sent counts payload that went to the frps.
func (c *Counter) Sent(n int) {
	if c != nil && n > 0 {
		c.tx.Add(uint64(n))
	}
}

// Read returns the totals. Each value is current, together they are no snapshot.
func (c *Counter) Read() (rx, tx, connections uint64) {
	return c.rx.Load(), c.tx.Load(), uint64(max(c.connections.Load(), 0))
}

// Stream counts one connection from now until it is closed or finish is
// called, whichever comes first, and every byte read from or written to it.
// Both ends are needed: frpc closes only the inner connection when the local
// service cannot be reached, and an frpc plugin keeps the connection after the
// call that accepted it has returned.
func (c *Counter) Stream(conn io.ReadWriteCloser) (counted io.ReadWriteCloser, finish func()) {
	if c == nil {
		return conn, func() {}
	}
	c.connections.Add(1)
	s := &stream{ReadWriteCloser: conn, counter: c, finish: sync.OnceFunc(func() { c.connections.Add(-1) })}
	return s, s.finish
}

type stream struct {
	io.ReadWriteCloser
	counter *Counter
	finish  func()
}

func (s *stream) Read(p []byte) (int, error) {
	n, err := s.ReadWriteCloser.Read(p)
	s.counter.Received(n)
	return n, err
}

func (s *stream) Write(p []byte) (int, error) {
	n, err := s.ReadWriteCloser.Write(p)
	s.counter.Sent(n)
	return n, err
}

func (s *stream) Close() error {
	s.finish()
	return s.ReadWriteCloser.Close()
}

// The phases of a proxy in frpc (client/proxy/proxy_wrapper.go).
var states = map[string]string{
	"new":          shared.TunnelStarting,
	"wait start":   shared.TunnelStarting,
	"running":      shared.TunnelRunning,
	"start error":  shared.TunnelFailed,
	"check failed": shared.TunnelUnhealthy,
	"closed":       shared.TunnelStopped,
}

// Proxy is a tunnel as frpc knows it. Phase is empty while frpc is not signed
// in to an frps.
type Proxy struct {
	Name, Type, Phase, Error, RemoteAddr string
}

// Report adds the counters to the tunnels frpc has now. It also drops the
// counters of tunnels that are gone and idle, so renaming tunnels in a running
// frpc does not fill the memory.
func Report(proxies []Proxy) (list []shared.Tunnel, omitted int) {
	list = make([]shared.Tunnel, 0, len(proxies))
	present := make(map[key]bool, len(proxies))
	for _, p := range proxies {
		present[key{p.Name, p.Type}] = true
		if !shared.ValidTunnelName(p.Name) {
			omitted++
			continue
		}
		t := shared.Tunnel{Name: p.Name, Type: p.Type, State: shared.TunnelStopped, Error: shared.Printable(p.Error, shared.MaxTunnelText), RemoteAddr: shared.Printable(p.RemoteAddr, shared.MaxTunnelText)}
		if state, ok := states[p.Phase]; ok {
			t.State = state
		}
		if c := Of(p.Name, p.Type); c != nil {
			var open uint64
			t.RXBytes, t.TXBytes, open = c.Read()
			// UDP and SUDP carry datagrams of many visitors over one connection.
			if p.Type != "udp" && p.Type != "sudp" {
				t.Connections = &open
			}
		}
		list = append(list, t)
	}
	if r := active.Load(); r != nil {
		r.mu.Lock()
		for k, c := range r.counters {
			if !present[k] && c.connections.Load() <= 0 {
				delete(r.counters, k)
			}
		}
		r.mu.Unlock()
	}
	slices.SortFunc(list, func(a, b shared.Tunnel) int { return strings.Compare(a.Name, b.Name) })
	if len(list) > shared.MaxTunnels {
		omitted += len(list) - shared.MaxTunnels
		list = list[:shared.MaxTunnels]
	}
	return list, omitted
}
