// Package service samples locally and streams only the latest observation on an
// independent connection. Neither collection nor reconnection blocks FRP traffic.
package service

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/fatedier/frp/extension/frpmonitor/agent/address"
	"github.com/fatedier/frp/extension/frpmonitor/agent/collect"
	"github.com/fatedier/frp/extension/frpmonitor/agent/forward"
	"github.com/fatedier/frp/extension/frpmonitor/agent/tunnels"
	"github.com/fatedier/frp/extension/frpmonitor/shared"
	"github.com/fatedier/frp/pkg/util/log"
	"github.com/gorilla/websocket"
)

// minStableSession is the lifetime a session must reach to prove a healthy
// endpoint; shorter sessions keep the reconnect backoff growing. It is a
// variable so tests can shrink it.
var minStableSession = 10 * time.Second

// warnEvery throttles a repeating warning to at most one log line per interval.
type warnEvery struct {
	mu   sync.Mutex
	last time.Time
}

func (w *warnEvery) allow(now time.Time, interval time.Duration) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if now.Sub(w.last) < interval {
		return false
	}
	w.last = now
	return true
}

type sampler interface {
	Facts() shared.Facts
	Metrics() shared.Metrics
}
type observation struct {
	facts   shared.Facts
	metrics shared.Metrics
	// frp is the encoded shared.FRPStatus, nil when there is no frpc to ask.
	frp        json.RawMessage
	generation uint64
	// at is when the collector delivered the sample.
	at time.Time
}
type addressWorker interface {
	Snapshot() shared.NetworkSnapshot
	Run(context.Context, func())
}

// FRPC reads the frpc of this process: its current session with the frps, nil
// while it is not signed in, and its tunnels. A new session is a new value. It
// is called once per sample and must not wait for the network.
type FRPC func() (session any, proxies []tunnels.Proxy)

type Service struct {
	ctx       context.Context
	cancel    context.CancelFunc
	cfg       shared.AgentConfig
	dialer    websocket.Dialer
	collector sampler
	frpc      FRPC
	// Only the sampling goroutine uses these two.
	frpSession      any
	frpSince        time.Time
	mu              sync.Mutex
	latest          observation
	addresses       addressWorker
	conn            *websocket.Conn
	interval        atomic.Int64
	notify          chan struct{}
	intervalChanged chan struct{}
	forwarded       chan struct{}
	wg              sync.WaitGroup
	closeOnce       sync.Once
	ready           chan struct{}
	done            chan struct{}
	readyOnce       sync.Once
	sampleWarn      warnEvery
	connectWarn     warnEvery
}

func Start(ctx context.Context, cfg shared.AgentConfig, frpc FRPC) (*Service, error) {
	if !cfg.Enabled {
		return nil, nil
	}
	c, err := collect.New(collect.Config{Iface: cfg.Iface, Version: shared.Version})
	if err != nil {
		return nil, fmt.Errorf("telemetry collector unavailable: %w", err)
	}
	return start(ctx, cfg, c, frpc)
}

func start(ctx context.Context, cfg shared.AgentConfig, c sampler, frpc FRPC, workers ...addressWorker) (*Service, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	tlsCfg, err := shared.ClientTLS(cfg.CAFile)
	if err != nil {
		return nil, errors.New("telemetry CA unavailable")
	}
	child, cancel := context.WithCancel(ctx)
	s := &Service{ctx: child, cancel: cancel, cfg: cfg, collector: c, frpc: frpc, notify: make(chan struct{}, 1), intervalChanged: make(chan struct{}, 1), forwarded: make(chan struct{}, 1), ready: make(chan struct{}), done: make(chan struct{}), dialer: websocket.Dialer{HandshakeTimeout: 5 * time.Second, TLSClientConfig: tlsCfg, ReadBufferSize: 4096, WriteBufferSize: 4096}}
	s.addresses = address.New(cfg.PublicIP)
	if len(workers) != 0 && workers[0] != nil {
		s.addresses = workers[0]
	}
	if cfg.PublicIP != nil && cfg.PublicIP.Enabled {
		s.wg.Add(1)
		go s.guarded(s.addressLoop)
	}
	// The monitor names the interval in its answer to hello. Until then one
	// second gives the rate fields a baseline before the first report.
	s.interval.Store(1)
	s.wg.Add(2)
	go s.guarded(s.sampleLoop)
	go s.guarded(s.connectLoop)
	go func() { s.wg.Wait(); close(s.done) }()
	go func() { <-child.Done(); s.Close() }()
	return s, nil
}

func (s *Service) guarded(run func()) {
	defer s.wg.Done()
	defer func() {
		if recover() != nil {
			s.cancel()
		}
	}()
	run()
}
func (s *Service) Close() {
	if s == nil {
		return
	}
	s.closeOnce.Do(func() {
		s.cancel()
		s.mu.Lock()
		if s.conn != nil {
			s.conn.Close()
		}
		s.mu.Unlock()
	})
	select {
	case <-s.done:
	case <-time.After(2 * time.Second):
	}
}
func (s *Service) sample() {
	value := observation{facts: s.collector.Facts(), metrics: s.collector.Metrics(), at: time.Now()}
	if value.facts.Validate() != nil || value.metrics.Validate() != nil {
		if s.sampleWarn.allow(time.Now(), 5*time.Minute) {
			log.Warnf("frp-plus telemetry keeps dropping invalid local samples")
		}
		return
	}
	value.frp = s.sampleFRP(value.at)
	s.mu.Lock()
	value.generation = s.latest.generation + 1
	s.latest = value
	s.mu.Unlock()
	s.readyOnce.Do(func() { close(s.ready) })
	s.wake()
}

// maxFRPStatus leaves room for the envelope of the frame.
const maxFRPStatus = shared.MaxFrameBytes - 1024

// sampleFRP encodes what frpc says about its session and its tunnels. The
// writer compares these bytes with the ones it sent last.
func (s *Service) sampleFRP(now time.Time) json.RawMessage {
	if s.frpc == nil {
		return nil
	}
	session, proxies := s.frpc()
	if session != s.frpSession {
		s.frpSession, s.frpSince = session, now
	}
	status := shared.FRPStatus{}
	status.Forwards, status.Checks = forward.Report()
	if session != nil {
		status.ConnectedAtMS = s.frpSince.UnixMilli()
	}
	status.Tunnels, status.Omitted = tunnels.Report(proxies)
	for {
		data, err := json.Marshal(status)
		if err != nil {
			return nil
		}
		if len(data) <= maxFRPStatus || len(status.Tunnels) == 0 {
			return data
		}
		// Many long names and errors together can exceed one frame.
		keep := len(status.Tunnels) / 2
		status.Omitted += len(status.Tunnels) - keep
		status.Tunnels = status.Tunnels[:keep]
	}
}

// wake tells the writer that a sample or an address is new. One pending signal
// is enough: the writer reads the latest of both when it runs.
func (s *Service) wake() {
	select {
	case s.notify <- struct{}{}:
	default:
	}
}

func (s *Service) sampleLoop() {
	s.sample()
	timer := time.NewTimer(time.Duration(s.interval.Load()) * time.Second)
	defer timer.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-timer.C:
			s.sample()
			forward.Keep()
		case <-s.intervalChanged:
		case <-s.forwarded:
			s.sample()
		}
		// A reset timer delivers no tick of its earlier schedule, so a changed
		// interval needs no stop and drain first.
		timer.Reset(time.Duration(s.interval.Load()) * time.Second)
	}
}

// forward follows a list of the monitor. The outcome is reported at once: an
// administrator is waiting for it.
func (s *Service) forward(list shared.ForwardList) {
	if err := list.Validate(); err != nil {
		log.Warnf("frp-plus keeps its forwards, the monitor sent a list that is not allowed: %v", err)
		return
	}
	if !forward.Apply(list) {
		return
	}
	select {
	case s.forwarded <- struct{}{}:
	default:
	}
}
func (s *Service) current() observation { s.mu.Lock(); defer s.mu.Unlock(); return s.latest }
func (s *Service) addressLoop() {
	s.addresses.Run(s.ctx, s.wake)
}
func (s *Service) connectLoop() {
	select {
	case <-s.ctx.Done():
		return
	case <-s.ready:
	}
	delay := time.Second
	for {
		if s.ctx.Err() != nil {
			return
		}
		stable, unauthorized := s.connect()
		if s.ctx.Err() != nil {
			return
		}
		if stable {
			delay = time.Second
		} else {
			if s.connectWarn.allow(time.Now(), 5*time.Minute) {
				if unauthorized {
					log.Warnf("frp-plus telemetry was rejected by the monitor; check the token")
				} else {
					log.Warnf("frp-plus telemetry cannot hold a monitor session; reconnecting with backoff")
				}
			}
			delay = min(2*delay, 30*time.Second)
		}
		wait := jitter(delay)
		if unauthorized {
			wait = jitter(60 * time.Second)
		}
		timer := time.NewTimer(wait)
		select {
		case <-s.ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}
func jitter(base time.Duration) time.Duration {
	var raw [1]byte
	_, _ = rand.Read(raw[:])
	return base*3/4 + time.Duration(raw[0])*base/512
}

// connect returns stable=true only when the session survived minStableSession.
// A server that drops sessions right after accepting hello must not reset the
// reconnect backoff.
func (s *Service) connect() (bool, bool) {
	header := http.Header{}
	header.Set("Authorization", "Bearer "+s.cfg.Token)
	c, response, err := s.dialer.DialContext(s.ctx, s.cfg.Endpoint, header)
	if err != nil {
		if response != nil {
			if response.Body != nil {
				response.Body.Close()
			}
			return false, response.StatusCode == http.StatusUnauthorized
		}
		return false, false
	}
	s.mu.Lock()
	if s.ctx.Err() != nil {
		s.mu.Unlock()
		c.Close()
		return false, false
	}
	s.conn = c
	s.mu.Unlock()
	defer func() {
		c.Close()
		s.mu.Lock()
		if s.conn == c {
			s.conn = nil
		}
		s.mu.Unlock()
	}()
	c.SetReadLimit(shared.MaxFrameBytes)
	current := s.current()
	hello := shared.Hello{Schema: shared.SchemaVersion, Facts: current.facts}
	if writeFrame(c, "hello", "hello", hello) != nil {
		return false, false
	}
	_ = c.SetReadDeadline(time.Now().Add(10 * time.Second))
	var answer struct {
		Result shared.HelloResult `json:"result"`
	}
	// A monitor that refuses the hello closes the connection or answers without
	// a result; both leave the interval at zero.
	if c.ReadJSON(&answer) != nil || answer.Result.ReportInterval == 0 {
		return false, false
	}
	negotiated := int64(answer.Result.ReportInterval)
	if s.interval.Swap(negotiated) != negotiated {
		select {
		case s.intervalChanged <- struct{}{}:
		default:
		}
	}
	s.forward(answer.Result.Forwards)
	established := time.Now()
	stable := func() bool { return time.Since(established) >= minStableSession }
	_ = c.SetReadDeadline(time.Now().Add(15 * time.Second))
	c.SetPongHandler(func(string) error { return c.SetReadDeadline(time.Now().Add(15 * time.Second)) })
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		defer c.Close()
		// Besides pings, which this read answers, a monitor sends only a new
		// list of forwards. Anything else ends the session.
		for {
			_, data, err := c.ReadMessage()
			if err != nil {
				return
			}
			list, err := shared.DecodeForwards(data)
			if err != nil {
				return
			}
			s.forward(list)
		}
	}()
	defer func() { c.Close(); <-readDone }()
	var lastGeneration uint64
	var sentNetwork shared.NetworkSnapshot
	var sentFRP json.RawMessage
	// A new connection starts with the latest sample, so a restarted monitor
	// shows metrics at once. The monitor dates a report by its arrival, though:
	// a sample the collector has not replaced for two intervals stays unsent,
	// or every reconnect would make the metrics of a stuck collector look
	// fresh. The session and its heartbeat go on without it.
	if latest := s.current(); time.Since(latest.at) > 2*time.Duration(negotiated)*time.Second {
		lastGeneration = latest.generation
	}
	send := func() bool {
		if latest := s.current(); latest.generation != lastGeneration {
			// Tunnels that stand still are not sent again. The monitor counts
			// from one report to the next, so the status they belong to goes
			// out ahead of the report.
			if !bytes.Equal(latest.frp, sentFRP) {
				if writeFrame(c, "frp.status", "", latest.frp) != nil {
					return false
				}
				sentFRP = latest.frp
			}
			if writeFrame(c, "report", "", shared.Report{Facts: &latest.facts, Metrics: &latest.metrics}) != nil {
				return false
			}
			lastGeneration = latest.generation
		}
		// The address worker holds the only copy of the egress addresses. A
		// connection starts from the empty value: what is known goes out again,
		// and nothing is sent while no egress has been found yet.
		if network := s.addresses.Snapshot(); network != sentNetwork {
			if writeFrame(c, "network.addresses", "", network) != nil {
				return false
			}
			sentNetwork = network
		}
		return true
	}
	if !send() {
		return stable(), false
	}
	ping := time.NewTicker(5 * time.Second)
	defer ping.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return stable(), false
		case <-readDone:
			return stable(), false
		case <-ping.C:
			if c.WriteControl(websocket.PingMessage, nil, time.Now().Add(3*time.Second)) != nil {
				return stable(), false
			}
		case <-s.notify:
			if !send() {
				return stable(), false
			}
		}
	}
}

func writeFrame(c *websocket.Conn, method, id string, params any) error {
	_ = c.SetWriteDeadline(time.Now().Add(5 * time.Second))
	return c.WriteJSON(struct {
		JSONRPC string `json:"jsonrpc"`
		ID      string `json:"id,omitempty"`
		Method  string `json:"method"`
		Params  any    `json:"params"`
	}{"2.0", id, method, params})
}
