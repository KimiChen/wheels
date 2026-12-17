// Package service samples locally and streams only the latest observation on an
// independent connection. Neither collection nor reconnection blocks FRP traffic.
package service

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"os"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/fatedier/frp/extension/frpmonitor/agent/address"
	"github.com/fatedier/frp/extension/frpmonitor/agent/collect"
	"github.com/fatedier/frp/extension/frpmonitor/agent/probe"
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
	facts      shared.Facts
	metrics    shared.Metrics
	frp        *shared.FRP
	generation uint64
}
type addressWorker interface {
	Snapshot() shared.NetworkSnapshot
	Run(context.Context, func())
}
type networkObservation struct {
	snapshot   shared.NetworkSnapshot
	generation uint64
}
type Service struct {
	ctx             context.Context
	cancel          context.CancelFunc
	cfg             shared.AgentConfig
	token           string
	dialer          websocket.Dialer
	collector       sampler
	snapshot        func() shared.FRP
	mu              sync.Mutex
	latest          observation
	addresses       addressWorker
	latestNetwork   networkObservation
	conn            *websocket.Conn
	interval        atomic.Int64
	notify          chan struct{}
	intervalChanged chan struct{}
	wg              sync.WaitGroup
	closeOnce       sync.Once
	ready           chan struct{}
	done            chan struct{}
	readyOnce       sync.Once
	sampleWarn      warnEvery
	connectWarn     warnEvery
}

func Start(ctx context.Context, cfg shared.AgentConfig, snapshot func() shared.FRP) (*Service, error) {
	if !cfg.Enabled {
		return nil, nil
	}
	c, err := collect.New(collect.Config{Iface: cfg.Iface, Version: shared.Version})
	if err != nil {
		return nil, errors.New("telemetry collector unavailable")
	}
	return start(ctx, cfg, snapshot, c)
}

func start(ctx context.Context, cfg shared.AgentConfig, snapshot func() shared.FRP, c sampler, workers ...addressWorker) (*Service, error) {
	token, err := readToken(cfg.TokenFile)
	if err != nil {
		return nil, err
	}
	tlsCfg := &tls.Config{MinVersion: tls.VersionTLS12}
	if cfg.CAFile != "" {
		pem, err := readLocalFile(cfg.CAFile, 1024*1024, false)
		if err != nil {
			return nil, errors.New("telemetry CA unavailable")
		}
		// An explicit caFile pins trust to that CA alone: merging the system
		// roots would let any public CA impersonate the monitor.
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, errors.New("telemetry CA invalid")
		}
		tlsCfg.RootCAs = pool
	}
	child, cancel := context.WithCancel(ctx)
	s := &Service{ctx: child, cancel: cancel, cfg: cfg, token: token, collector: c, snapshot: snapshot, notify: make(chan struct{}, 1), intervalChanged: make(chan struct{}, 1), ready: make(chan struct{}), done: make(chan struct{}), dialer: websocket.Dialer{HandshakeTimeout: 5 * time.Second, TLSClientConfig: tlsCfg, ReadBufferSize: 4096, WriteBufferSize: 4096}}
	s.addresses = address.New(cfg.PublicIP)
	if len(workers) != 0 && workers[0] != nil {
		s.addresses = workers[0]
	}
	s.latestNetwork = networkObservation{snapshot: s.addresses.Snapshot(), generation: 1}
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

// readLocalFile reads one startup file of at most limit bytes. The local
// filesystem belongs to the service account, so the path is opened as given.
// A private file must have mode 0600: a credential readable by group or others
// is a deployment mistake worth refusing to start on. Windows has no such bits.
func readLocalFile(path string, limit int64, private bool) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, errors.New("local telemetry file unavailable")
	}
	defer f.Close()
	if private && runtime.GOOS != "windows" {
		st, err := f.Stat()
		if err != nil || st.Mode().Perm() != 0600 {
			return nil, errors.New("invalid local telemetry file")
		}
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || int64(len(data)) > limit {
		return nil, errors.New("invalid local telemetry file")
	}
	return data, nil
}
func readToken(path string) (string, error) {
	data, err := readLocalFile(path, 512, true)
	if err != nil {
		return "", errors.New("telemetry credential requires a readable 0600 file")
	}
	token := strings.TrimSpace(string(data))
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil || len(raw) < 32 || len(raw) > 256 {
		return "", errors.New("telemetry credential must be base64url with at least 32 bytes")
	}
	return token, nil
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
	value := observation{facts: s.collector.Facts(), metrics: s.collector.Metrics(), frp: s.frpSnapshot()}
	if value.facts.Validate() != nil || value.metrics.Validate() != nil {
		if s.sampleWarn.allow(time.Now(), 5*time.Minute) {
			log.Warnf("frp-plus telemetry keeps dropping invalid local samples")
		}
		return
	}
	s.mu.Lock()
	value.generation = s.latest.generation + 1
	s.latest = value
	s.mu.Unlock()
	s.readyOnce.Do(func() { close(s.ready) })
	select {
	case s.notify <- struct{}{}:
	default:
	}
}
func (s *Service) frpSnapshot() *shared.FRP {
	if s.snapshot == nil {
		return nil
	}
	got := s.snapshot()
	return &got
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
			timer.Reset(time.Duration(s.interval.Load()) * time.Second)
		case <-s.intervalChanged:
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer.Reset(time.Duration(s.interval.Load()) * time.Second)
		}
	}
}
func (s *Service) current() observation { s.mu.Lock(); defer s.mu.Unlock(); return s.latest }
func (s *Service) currentNetwork() networkObservation {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.latestNetwork
}
func (s *Service) addressLoop() {
	s.addresses.Run(s.ctx, s.publishNetwork)
}
func (s *Service) publishNetwork() {
	// Both address families may finish together. Read and publish under the
	// same lock so an earlier detached snapshot cannot overwrite a newer one
	// after another callback has already published it.
	s.mu.Lock()
	value := networkObservation{snapshot: s.addresses.Snapshot()}
	value.generation = s.latestNetwork.generation + 1
	s.latestNetwork = value
	s.mu.Unlock()
	select {
	case s.notify <- struct{}{}:
	default:
	}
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
			if delay < 30*time.Second {
				delay *= 2
				if delay > 30*time.Second {
					delay = 30 * time.Second
				}
			}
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
	header.Set("Authorization", "Bearer "+s.token)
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
	hello := shared.Hello{Schema: shared.SchemaVersion, Probe: s.cfg.ProbeEnabled, Facts: current.facts, FRP: current.frp}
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
	established := time.Now()
	stable := func() bool { return time.Since(established) >= minStableSession }
	_ = c.SetReadDeadline(time.Now().Add(15 * time.Second))
	c.SetPongHandler(func(string) error { return c.SetReadDeadline(time.Now().Add(15 * time.Second)) })
	var probes *probe.Engine
	var results <-chan shared.PingResult
	if s.cfg.ProbeEnabled {
		probes = probe.New(s.ctx, probe.Config{AllowPrivate: s.cfg.ProbeAllowPrivate})
		results = probes.Results()
		defer probes.Close()
	}
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		defer c.Close()
		for {
			_, data, err := c.ReadMessage()
			if err != nil {
				return
			}
			// Probe tasks are the only frames a monitor sends after the handshake.
			frame, err := shared.DecodeFrame(data)
			if err != nil || frame.PingTasks == nil || probes == nil {
				return
			}
			probes.Replace(*frame.PingTasks)
			_ = c.SetReadDeadline(time.Now().Add(15 * time.Second))
		}
	}()
	defer func() { c.Close(); <-readDone }()
	var lastGeneration, lastNetworkGeneration uint64
	send := func() bool {
		if latest := s.current(); latest.generation != lastGeneration {
			if writeFrame(c, "report", "", shared.Report{Facts: &latest.facts, Metrics: &latest.metrics, FRP: latest.frp}) != nil {
				return false
			}
			lastGeneration = latest.generation
		}
		if latest := s.currentNetwork(); latest.generation != lastNetworkGeneration {
			if writeFrame(c, "network.addresses", "", latest.snapshot) != nil {
				return false
			}
			lastNetworkGeneration = latest.generation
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
		case result := <-results:
			if writeFrame(c, "ping.result", "", result) != nil {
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
