// Package monitor owns the independent monitoring listener and latest snapshots.
// It never imports FRP's client/server roots or participates in data forwarding.
package monitor

import (
	"context"
	"crypto/subtle"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/fatedier/frp/extension/frpmonitor/monitor/control"
	"github.com/fatedier/frp/extension/frpmonitor/monitor/store"
	"github.com/fatedier/frp/extension/frpmonitor/shared"
	"github.com/fatedier/frp/extension/frpmonitor/web"
	flog "github.com/fatedier/frp/pkg/util/log"
	"github.com/gorilla/websocket"
)

const heartbeat = 5 * time.Second
const readTimeout = 15 * time.Second

// credential is what a connection was authorized with. It stays with the
// connection, so a later change of the node's token can tell old sockets apart.
type credential struct {
	AgentID     string
	TokenSHA256 string
}

// node is the runtime state of one configured node. config is its committed
// configuration, replaced as a whole and never changed in place; like every
// other field it is read under Service.mu.
type node struct {
	config              *control.Node
	conn                *websocket.Conn
	seen                bool
	lastSeen, metricsAt time.Time
	facts               *shared.Facts
	network             shared.NetworkSnapshot
	metrics             *shared.Metrics
	// The digest of a pending reinstall key and when it expires; see
	// createReinstallKey. A new node token drops it along with the rest.
	reinstallSHA256 string
	reinstallUntil  time.Time
}

type Service struct {
	clientEventsFailed atomic.Bool
	// cfg is immutable after Start returns. Reads happen in Start itself or
	// while holding s.mu; tests adjusting ReportIntervalSeconds also hold s.mu.
	cfg      shared.MonitorConfig
	ctx      context.Context
	cancel   context.CancelFunc
	server   *http.Server
	listener net.Listener
	// location is the accounting calendar timezone shared with the control
	// store, used by the today-traffic DTO for day boundaries.
	location        *time.Location
	mu              sync.Mutex
	nodes           map[string]*node
	enrollment      control.Enrollment
	connections     map[*websocket.Conn]credential
	stopped         bool
	wg              sync.WaitGroup
	closeOnce       sync.Once
	closeDeadline   time.Time
	done            chan struct{}
	handshakes      chan struct{}
	streamsPublic   chan struct{}
	rateMu          sync.Mutex
	rateTokens      float64
	rateAt          time.Time
	publicJSON      atomic.Pointer[[]byte]
	publishMu       sync.Mutex
	control         *control.Store
	store           *store.Store
	storeFailed     bool
	queries         chan struct{}
	configMu        sync.Mutex
	credentialError atomic.Bool
	admin           *adminState
	serverProvider  shared.ServerProvider
	serverSnapshot  atomic.Pointer[shared.ServerSnapshot]
	// frpToken is the content of cfg.FRPTokenFile, read once at start: frps
	// reads the same file once, so a later change needs a restart of both.
	frpToken string
}

// Start takes the read-only snapshot provider of the frps in this process.
// Without one the FRP pages stay empty.
func Start(ctx context.Context, cfg shared.MonitorConfig, providers ...shared.ServerProvider) (*Service, error) {
	var server shared.ServerProvider
	if len(providers) > 0 {
		server = providers[0]
	}
	if !cfg.Enabled {
		return nil, nil
	}
	if err := cfg.Validate(); err != nil {
		return nil, errors.New("invalid monitor configuration")
	}
	// Pass the accounting timezone explicitly so the control store and the
	// today-traffic DTO below can never disagree on day boundaries.
	db, err := control.Open(control.Config{Path: cfg.DatabaseFile, Location: time.Local})
	if err != nil {
		return nil, errors.New("control database unavailable")
	}
	started := false
	defer func() {
		if !started {
			db.Close()
		}
	}()

	child, cancel := context.WithCancel(ctx)
	s := &Service{cfg: cfg, ctx: child, cancel: cancel, location: time.Local, nodes: map[string]*node{}, control: db, connections: map[*websocket.Conn]credential{}, handshakes: make(chan struct{}, 32), streamsPublic: make(chan struct{}, 128), done: make(chan struct{}), rateTokens: 40, rateAt: time.Now()}
	s.serverProvider = server
	if cfg.FRPTokenFile != "" {
		data, err := shared.ReadPrivateFile(cfg.FRPTokenFile, 4096)
		s.frpToken = strings.TrimSpace(string(data))
		if err != nil || s.frpToken == "" || strings.ContainsAny(s.frpToken, "\r\n") {
			cancel()
			return nil, errors.New("FRP token file unavailable")
		}
	}
	s.admin, err = newAdmin(cfg)
	if err != nil {
		cancel()
		return nil, err
	}
	initialCtx, initialCancel := context.WithTimeout(child, 3*time.Second)
	err = s.refreshNodes(initialCtx)
	initialCancel()
	if err != nil {
		cancel()
		return nil, err
	}
	s.queries = make(chan struct{}, 8)
	mux := http.NewServeMux()
	mux.HandleFunc("/agent/v1/ws", s.handleWS)
	mux.HandleFunc("/agent/v1/enroll", s.handleEnroll)
	mux.HandleFunc("/api/public/v1/nodes", s.handleNodes)
	mux.HandleFunc("/api/public/v1/nodes/", s.handleHistory)
	mux.HandleFunc("/events/public", s.handleEvents)
	mux.HandleFunc("/api/admin/v1/", s.handleAdmin)
	mux.Handle("/", web.Handler())
	s.server = &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 16 * 1024, ErrorLog: log.New(io.Discard, "", 0), BaseContext: func(net.Listener) context.Context { return child }}
	ln, err := net.Listen("tcp", net.JoinHostPort(cfg.BindAddr, fmt.Sprint(cfg.BindPort)))
	if err != nil {
		cancel()
		return nil, errors.New("monitor listener unavailable")
	}
	s.listener = ln
	// Load TLS material before returning success; ServeTLS errors must not look like a running service.
	if cfg.CertFile != "" {
		tlsCfg, err := serverTLS(cfg.CertFile, cfg.KeyFile)
		if err != nil {
			ln.Close()
			cancel()
			return nil, errors.New("monitor TLS configuration unavailable")
		}
		s.server.TLSConfig = tlsCfg
	}
	if cfg.HistoryDataPath != "" {
		s.store, err = store.Open(store.Config{Path: cfg.HistoryDataPath, RetentionDays: cfg.RetentionDays})
		s.storeFailed = err != nil
	}
	s.publishSnapshot(time.Now())
	s.wg.Add(6)
	// Agent handlers join wg for as long as they run. This reference keeps the
	// counter above zero until admission is closed under s.mu, so a handler's
	// Add can never start from zero while the Wait below is already running.
	go func() {
		<-child.Done()
		s.mu.Lock()
		s.stopped = true
		s.mu.Unlock()
		s.wg.Done()
	}()
	go s.clientEventLoop()
	go s.serverLoop()
	go s.configLoop()
	go func() {
		defer s.wg.Done()
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-child.Done():
				return
			case <-ticker.C:
				s.publishSnapshot(time.Now())
			}
		}
	}()
	go func() {
		defer s.wg.Done()
		if s.server.TLSConfig != nil {
			_ = s.server.ServeTLS(ln, "", "")
		} else {
			_ = s.server.Serve(ln)
		}
		cancel()
	}()
	go func() { s.wg.Wait(); close(s.done) }()
	go func() { <-child.Done(); s.Close() }()
	started = true
	return s, nil
}

func (s *Service) Address() string { return s.listener.Addr().String() }

// ShutdownTimeout is the one budget for stopping the monitor. Close returns
// within it, frps waits that long plus a second before it exits, and the
// systemd unit written by scripts/ops.py kills the process only after that.
const ShutdownTimeout = 8 * time.Second

// Close writes what was already accepted, the accounting first and the history
// after it, and says so in the log when the budget or the disk did not allow it.
func (s *Service) Close() {
	if s == nil {
		return
	}
	s.closeOnce.Do(func() {
		s.closeDeadline = time.Now().Add(ShutdownTimeout)
		s.cancel()
		_ = s.server.Close()
		s.mu.Lock()
		for c := range s.connections {
			_ = c.Close()
		}
		s.mu.Unlock()
		if s.control != nil {
			// A write that outlasts the budget keeps running in the background;
			// the process may end before it commits.
			written := make(chan error, 1)
			go func() { written <- s.control.Close() }()
			select {
			case err := <-written:
				if err != nil {
					flog.Warnf("frp-plus accounting was not fully written at shutdown: %v", err)
				}
			case <-time.After(time.Until(s.closeDeadline)):
				flog.Warnf("frp-plus accounting is still being written after %s; the last samples may be lost", ShutdownTimeout)
			}
		}
		if s.store != nil {
			// The store goes on closing in the background after the deadline;
			// history must not be reopened in this process before it is done.
			ctx, cancel := context.WithDeadline(context.Background(), s.closeDeadline)
			defer cancel()
			if err := s.store.Close(ctx); err != nil {
				flog.Warnf("frp-plus history was not fully written at shutdown: %v", err)
			}
		}
	})
	select {
	case <-s.done:
	case <-time.After(time.Until(s.closeDeadline)):
	}
}

// validNodeID matches control.validID: a positive decimal integer that
// round-trips through int64, so 19-digit values beyond int64 are rejected.
func validNodeID(id string) bool {
	n, err := strconv.ParseInt(id, 10, 64)
	return err == nil && n > 0 && strconv.FormatInt(n, 10) == id
}

// nodeIDLess orders node IDs numerically. IDs come from the control store's
// autoincrement and always parse.
func nodeIDLess(a, b string) bool {
	ai, _ := strconv.ParseInt(a, 10, 64)
	bi, _ := strconv.ParseInt(b, 10, 64)
	return ai < bi
}

func (s *Service) authenticateCredential(r *http.Request) credential {
	if s.credentialError.Load() {
		return credential{}
	}
	value := r.Header.Get("Authorization")
	if !strings.HasPrefix(value, "Bearer ") || len(value) > 512 {
		return credential{}
	}
	token := strings.TrimPrefix(value, "Bearer ")
	if len(token) < 43 || strings.ContainsAny(token, " \r\n\t") {
		return credential{}
	}
	want := tokenHash(token)
	match := credential{}
	s.mu.Lock()
	defer s.mu.Unlock()
	// Constant-time digest comparisons; neither credential values nor client identifiers are logged.
	for _, n := range s.nodes {
		if subtle.ConstantTimeCompare([]byte(n.config.TokenSHA256), []byte(want)) == 1 {
			match = credential{AgentID: n.config.ID, TokenSHA256: n.config.TokenSHA256}
		}
	}
	return match
}
func (s *Service) admit() bool {
	s.rateMu.Lock()
	defer s.rateMu.Unlock()
	now := time.Now()
	s.rateTokens += now.Sub(s.rateAt).Seconds() * 20
	if s.rateTokens > 40 {
		s.rateTokens = 40
	}
	s.rateAt = now
	if s.rateTokens < 1 {
		return false
	}
	s.rateTokens--
	return true
}
func (s *Service) handleWS(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		methodNotAllowed(w, http.MethodGet)
		return
	}
	// Authentication is a cheap in-memory digest lookup and runs before the
	// handshake rate limit. A control store failure answers 503, distinct
	// from a bad credential's 401.
	if s.credentialError.Load() {
		http.Error(w, "control unavailable", http.StatusServiceUnavailable)
		return
	}
	grant := s.authenticateCredential(r)
	id := grant.AgentID
	if id == "" {
		w.Header().Set("WWW-Authenticate", "Bearer")
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if !s.admit() {
		http.Error(w, "try later", http.StatusTooManyRequests)
		return
	}
	select {
	case s.handshakes <- struct{}{}:
	default:
		http.Error(w, "try later", http.StatusServiceUnavailable)
		return
	}
	releaseHandshake := sync.OnceFunc(func() { <-s.handshakes })
	defer releaseHandshake()
	// Browser origins are unnecessary for an agent and would enable credential misuse from pages.
	up := websocket.Upgrader{HandshakeTimeout: 5 * time.Second, ReadBufferSize: 4096, WriteBufferSize: 4096, CheckOrigin: func(r *http.Request) bool { return r.Header.Get("Origin") == "" }}
	c, err := up.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	s.mu.Lock()
	// stopped closes admission under this lock before the service releases
	// its own WaitGroup reference; the context check alone leaves a window in
	// which the counter can reach zero between the check and the Add below.
	stopping := s.stopped
	select {
	case <-s.ctx.Done():
		stopping = true
	default:
	}
	if stopping {
		s.mu.Unlock()
		c.Close()
		return
	}
	if n := s.nodes[id]; n == nil || n.config.TokenSHA256 != grant.TokenSHA256 {
		s.mu.Unlock()
		c.Close()
		return
	}
	s.connections[c] = grant
	s.wg.Add(1)
	s.mu.Unlock()
	defer s.wg.Done()
	defer func() {
		c.Close()
		s.mu.Lock()
		delete(s.connections, c)
		n := s.nodes[id]
		if n != nil && n.conn == c {
			n.conn = nil
		}
		s.mu.Unlock()
	}()
	c.SetReadLimit(shared.MaxFrameBytes)
	_ = c.SetReadDeadline(time.Now().Add(10 * time.Second))
	kind, data, err := c.ReadMessage()
	if err != nil || kind != websocket.TextMessage {
		return
	}
	frame, err := shared.DecodeFrame(data)
	if err != nil || frame.Hello == nil {
		closeProtocol(c)
		return
	}
	releaseHandshake()
	hello := frame.Hello
	s.mu.Lock()
	n := s.nodes[id]
	if n == nil || n.config.TokenSHA256 != grant.TokenSHA256 {
		s.mu.Unlock()
		c.Close()
		return
	}
	old := n.conn
	n.conn = c
	n.seen = true
	n.lastSeen = time.Now()
	n.facts = &hello.Facts
	// The egress of the previous session may no longer hold; the agent sends
	// its current one right after the handshake.
	n.network = shared.NetworkSnapshot{}
	interval := s.cfg.ReportIntervalSeconds
	s.mu.Unlock()
	if old != nil {
		old.Close()
	}
	result := shared.HelloResult{ReportInterval: uint32(interval)}
	_ = c.SetWriteDeadline(time.Now().Add(5 * time.Second))
	if c.WriteJSON(struct {
		JSONRPC string             `json:"jsonrpc"`
		ID      string             `json:"id"`
		Result  shared.HelloResult `json:"result"`
	}{"2.0", frame.ID, result}) != nil {
		return
	}
	_ = c.SetReadDeadline(time.Now().Add(readTimeout))
	c.SetPongHandler(func(string) error {
		_ = c.SetReadDeadline(time.Now().Add(readTimeout))
		s.mu.Lock()
		if n != nil && n.conn == c {
			n.lastSeen = time.Now()
		}
		s.mu.Unlock()
		return nil
	})
	done := make(chan struct{})
	defer close(done)
	go func() {
		defer func() {
			if recover() != nil {
				c.Close()
			}
		}()
		ticker := time.NewTicker(heartbeat)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-s.ctx.Done():
				return
			case <-ticker.C:
				if c.WriteControl(websocket.PingMessage, nil, time.Now().Add(3*time.Second)) != nil {
					c.Close()
					return
				}
			}
		}
	}()
	// An agent sends one report per interval and an address update far less
	// often, so a small budget is enough to cut off a flood.
	const rate, burst = 6.0, 16.0
	tokens, last := burst, time.Now()
	for {
		kind, data, err = c.ReadMessage()
		if err != nil {
			return
		}
		if kind != websocket.TextMessage {
			closeProtocol(c)
			return
		}
		now := time.Now()
		tokens += now.Sub(last).Seconds() * rate
		last = now
		if tokens > burst {
			tokens = burst
		}
		if tokens < 1 {
			closeProtocol(c)
			return
		}
		tokens--
		frame, err = shared.DecodeFrame(data)
		if err != nil || (frame.Network == nil && frame.Report == nil) {
			closeProtocol(c)
			return
		}
		if !s.accept(n, c, now, frame) {
			closeProtocol(c)
			return
		}
	}
}

// accept applies a report or an address frame to the node its connection
// authenticated as. It refuses the frame when that node is no longer served by
// this connection: the node was removed, its token was rotated, or a newer
// session took over.
func (s *Service) accept(n *node, c *websocket.Conn, now time.Time, frame *shared.Frame) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := n.config.ID
	if s.nodes[id] != n || n.conn != c {
		return false
	}
	// The egress addresses are shown to administrators only: they neither bind
	// node identity nor turn an exit IP into an inbound FRP endpoint. An address
	// frame does not advance metricsAt or lastSeen.
	if frame.Network != nil {
		n.network = *frame.Network
		return true
	}
	report := frame.Report
	n.lastSeen = now
	if report.Metrics != nil {
		n.metrics = report.Metrics
		n.metricsAt = now
		// Lock order: s.mu is held while calling into both stores, so
		// control.Accept and store.Accept must remain non-blocking (bounded
		// queue, drop when full) and must never acquire s.mu; otherwise the
		// report loop deadlocks or stalls behind database backpressure.
		if s.control != nil {
			s.control.Accept(id, now, *report.Metrics)
		}
		if s.store != nil {
			s.store.Accept(id, now, *report.Metrics)
		}
	}
	if report.Facts != nil {
		n.facts = report.Facts
	}
	return true
}
func closeProtocol(c *websocket.Conn) {
	_ = c.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.ClosePolicyViolation, "invalid monitor frame"), time.Now().Add(time.Second))
}

type PublicHardware = shared.PublicHardware
type PublicMetrics = shared.PublicMetrics
type PublicNode = shared.PublicNode

// publicRefresh is the pace of the public event stream. Public pages tolerate
// two seconds, which caps the bandwidth of repeated full snapshots
// independently of the one-second publication in memory.
const publicRefresh = 2 * time.Second

type PublicSnapshot struct {
	Nodes       []PublicNode `json:"nodes"`
	GeneratedAt time.Time    `json:"generated_at"`
	// RefreshSeconds is the pace of the event stream, which the page shows.
	RefreshSeconds int `json:"refresh_seconds"`
}

// snapshot holds the published nodes only.
func (s *Service) snapshot(now time.Time) PublicSnapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := PublicSnapshot{Nodes: make([]PublicNode, 0, len(s.nodes)), GeneratedAt: now.UTC(), RefreshSeconds: int(publicRefresh / time.Second)}
	for _, n := range s.nodes {
		if n.config.IsPublic {
			out.Nodes = append(out.Nodes, s.publicNode(n, now))
		}
	}
	sort.Slice(out.Nodes, func(i, j int) bool { return nodeIDLess(out.Nodes[i].ID, out.Nodes[j].ID) })
	return out
}

// publicNode is the one place that decides what visitors see of a node. The
// administrators' row starts from these values and adds the private ones, so
// nothing reaches a visitor that is not written here. Caller holds s.mu.
func (s *Service) publicNode(n *node, now time.Time) PublicNode {
	config := n.config
	p := PublicNode{ID: config.ID, Name: config.Name, Session: "waiting", Freshness: "waiting", IntervalSeconds: s.cfg.ReportIntervalSeconds}
	p.AccountingState = "ready"
	if s.control != nil && !s.control.Healthy() {
		p.AccountingState = "degraded"
	}
	p.PublicNote = config.PublicNote
	p.TrafficToday = todayDTO(config, now, s.location)
	p.Billing = billingDTO(config)
	p.TrafficPlan = planDTO(config)
	if n.facts != nil {
		p.Hardware = &PublicHardware{
			OS: n.facts.OS, Arch: n.facts.Arch, Virt: n.facts.Virt,
			CPUName: n.facts.CPUName, CPUCores: n.facts.CPUCores,
			AgentVersion: n.facts.AgentVersion,
		}
	}
	if n.seen {
		p.Session = "offline"
		if n.conn != nil {
			p.Session = "online"
		}
		v := n.lastSeen.UTC()
		p.LastSeen = &v
	}
	if n.metrics != nil {
		m := n.metrics.Public()
		p.Metrics = &m
		v := n.metricsAt.UTC()
		p.MetricsAt = &v
		p.Freshness = "fresh"
		age := time.Duration(s.cfg.ReportIntervalSeconds*3) * time.Second
		if age < 10*time.Second {
			age = 10 * time.Second
		}
		if now.Sub(n.metricsAt) > age {
			p.Freshness = "stale"
		}
	}
	return p
}
func publicHeaders(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
}
func (s *Service) handleNodes(w http.ResponseWriter, r *http.Request) {
	publicHeaders(w)
	if r.Method != http.MethodGet {
		methodNotAllowed(w, http.MethodGet)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(5 * time.Second))
	// Reuse the encoding produced at publish time instead of marshaling per
	// request. New publishes before the listener serves, so it is always set.
	_, _ = w.Write(*s.publicJSON.Load())
}
func (s *Service) handleEvents(w http.ResponseWriter, r *http.Request) {
	publicHeaders(w)
	if r.Method != http.MethodGet {
		methodNotAllowed(w, http.MethodGet)
		return
	}
	web.ServeEvents(w, r, s.ctx.Done(), s.streamsPublic, publicRefresh, s.publicJSON.Load)
}

// Serialize computing and publishing so a pre-revocation snapshot cannot
// overwrite the immediate post-revocation snapshot in the public cache.
// The snapshot is encoded once here; the public API and every public SSE
// client reuse the cached bytes. A marshal failure (none of the DTOs can
// produce one) keeps the previous bytes.
func (s *Service) publishSnapshot(now time.Time) {
	s.publishMu.Lock()
	defer s.publishMu.Unlock()
	data, err := json.Marshal(s.snapshot(now))
	if err != nil {
		return
	}
	s.publicJSON.Store(&data)
}

func serverTLS(certFile, keyFile string) (*tls.Config, error) {
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return nil, err
	}
	return &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{cert}}, nil
}

// Discard legacy agent identities and targets after decoding. Agent health
// never selects a server client, traffic counter or history series.
