package overview

import (
	"bytes"
	"context"
	"crypto/tls"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"log"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/fatedier/frp/extension/frpmonitor/shared"
	"github.com/fatedier/frp/extension/frpmonitor/web"
)

const (
	maxStreams      = 128
	maxQueries      = 16
	maxHistoryBytes = 8 << 20
	// The browser aborts a history request after ten seconds; answer first.
	historyTimeout = 8 * time.Second
)

//go:embed regions.html
var regionsHTML string

var regionsPage = template.Must(template.New("regions").Parse(regionsHTML))

var historyWindows = map[string]struct{}{"1h": {}, "6h": {}, "24h": {}, "7d": {}}

// Service serves the merged view. The pages and scripts are the regional
// monitor's own public web application; only the three public data routes are
// implemented here, in the monitor's wire format.
type Service struct {
	regions    []*region
	byID       map[int]*region
	push       time.Duration
	staleAfter time.Duration
	history    time.Duration
	logger     *log.Logger

	public  atomic.Pointer[[]byte]
	status  atomic.Pointer[[]byte]
	streams chan struct{}
	queries chan struct{}

	ctx      context.Context
	cancel   context.CancelFunc
	listener net.Listener
	server   *http.Server
	wg       sync.WaitGroup
	closing  sync.Once
	// failure is why the service stopped by itself; nil after a requested
	// shutdown.
	failure atomic.Pointer[error]
}

// tuning carries the timings that tests shorten; production derives them from
// Config alone.
type tuning struct {
	push, staleAfter, retry time.Duration
	// history is the budget of one forwarded history query; zero means
	// historyTimeout.
	history time.Duration
}

// Start validates cfg, binds the listener and begins following every region.
// A nil logger discards the state-change log.
func Start(ctx context.Context, cfg Config, logger *log.Logger) (*Service, error) {
	if err := cfg.normalize(); err != nil {
		return nil, err
	}
	return start(ctx, cfg, logger, tuning{
		push:       time.Duration(cfg.PushIntervalSeconds) * time.Second,
		staleAfter: time.Duration(cfg.StaleAfterSeconds) * time.Second,
		retry:      time.Second,
	})
}

func start(parent context.Context, cfg Config, logger *log.Logger, t tuning) (*Service, error) {
	if logger == nil {
		logger = log.New(io.Discard, "", 0)
	}
	if t.history == 0 {
		t.history = historyTimeout
	}
	s := &Service{byID: make(map[int]*region, len(cfg.Regions)), push: t.push, staleAfter: t.staleAfter, history: t.history, logger: logger,
		streams: make(chan struct{}, maxStreams), queries: make(chan struct{}, maxQueries)}
	for i, rc := range cfg.Regions {
		client, err := newClient(rc.CAFile)
		if err != nil {
			return nil, fmt.Errorf("regions[%d]: %w", i, err)
		}
		r := &region{id: rc.ID, name: rc.Name, base: rc.Endpoint, adminURL: rc.AdminURL, client: client}
		s.regions = append(s.regions, r)
		s.byID[rc.ID] = r
	}
	// Publication order is the region ID, independent of the file's order.
	for i := 1; i < len(s.regions); i++ {
		for j := i; j > 0 && s.regions[j].id < s.regions[j-1].id; j-- {
			s.regions[j], s.regions[j-1] = s.regions[j-1], s.regions[j]
		}
	}

	listener, err := net.Listen("tcp", net.JoinHostPort(cfg.BindAddr, strconv.Itoa(cfg.BindPort)))
	if err != nil {
		return nil, fmt.Errorf("listen: %w", err)
	}
	if cfg.CertFile != "" {
		certificate, err := tls.LoadX509KeyPair(cfg.CertFile, cfg.KeyFile)
		if err != nil {
			listener.Close()
			return nil, fmt.Errorf("load certificate: %w", err)
		}
		listener = tls.NewListener(listener, &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{certificate}})
	}
	s.listener = listener
	s.ctx, s.cancel = context.WithCancel(parent)

	mux := http.NewServeMux()
	mux.HandleFunc("/api/public/v1/nodes", s.handleNodes)
	mux.HandleFunc("/api/public/v1/nodes/", s.handleHistory)
	mux.HandleFunc("/events/public", s.handleEvents)
	mux.HandleFunc("/api/overview/v1/regions", s.handleRegions)
	// Administration lives on the regional monitors. Their admin shell would
	// only report an unconfigured login here, so the route lists the regions.
	mux.HandleFunc("/admin/", s.handleAdmin)
	mux.HandleFunc("/api/admin/", http.NotFound)
	mux.Handle("/", web.Handler())
	s.server = &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 16 * 1024,
		ErrorLog: log.New(io.Discard, "", 0), BaseContext: func(net.Listener) context.Context { return s.ctx }}

	// Publish before serving so the first request already gets a valid, if
	// empty, snapshot instead of an error the browser would retry on.
	states := make(map[int]string, len(s.regions))
	s.publish(time.Now(), states)

	for _, r := range s.regions {
		s.wg.Add(1)
		go func(r *region) { defer s.wg.Done(); r.run(s.ctx, t.staleAfter, t.retry) }(r)
	}
	s.wg.Add(2)
	go func() {
		defer s.wg.Done()
		ticker := time.NewTicker(t.push)
		defer ticker.Stop()
		for {
			select {
			case <-s.ctx.Done():
				return
			case now := <-ticker.C:
				s.publish(now, states)
			}
		}
	}()
	go func() {
		defer s.wg.Done()
		// Serve returns only when the listener stops accepting. Outside a
		// requested shutdown that would leave a process that still follows
		// its regions but answers nobody, so stop the whole service and let
		// the caller exit for its supervisor to restart it.
		if err := s.server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			err = fmt.Errorf("listener stopped: %w", err)
			s.failure.Store(&err)
			s.logger.Print(err)
			s.cancel()
		}
	}()
	go func() { <-s.ctx.Done(); s.Close() }()
	return s, nil
}

// Address returns the bound listener address.
func (s *Service) Address() string { return s.listener.Addr().String() }

// Done is closed once the service is stopping, whether Close was called, the
// parent context ended or the listener failed.
func (s *Service) Done() <-chan struct{} { return s.ctx.Done() }

// Err reports why the service stopped by itself, or nil if it is running or
// was shut down on request.
func (s *Service) Err() error {
	if err := s.failure.Load(); err != nil {
		return *err
	}
	return nil
}

// Close stops the listener, the upstream streams and every open response.
func (s *Service) Close() {
	s.closing.Do(func() {
		s.cancel()
		_ = s.server.Close()
		s.wg.Wait()
	})
}

// publish encodes the merged snapshot and the region status once; the API and
// every event stream reuse those bytes. states remembers the last logged state
// per region and is only touched by the publishing goroutine.
func (s *Service) publish(now time.Time, states map[int]string) {
	var nodes bytes.Buffer
	nodes.WriteString(`{"nodes":[`)
	statuses := make([]regionStatus, 0, len(s.regions))
	first := true
	for _, r := range s.regions {
		part, status := r.view(s.staleAfter)
		statuses = append(statuses, status)
		if previous := states[r.id]; previous != status.State {
			code := "none"
			if status.Error != nil {
				code = *status.Error
			}
			s.logger.Printf("region %d %s: %s -> %s (error: %s)", r.id, r.name, orUnknown(previous), status.State, code)
			states[r.id] = status.State
		}
		if len(part) == 0 {
			continue
		}
		if !first {
			nodes.WriteByte(',')
		}
		first = false
		nodes.Write(part)
	}
	stamp := now.UTC().Format(time.RFC3339Nano)
	nodes.WriteString(`],"generated_at":"` + stamp + `"}`)
	data := nodes.Bytes()
	s.public.Store(&data)

	encoded, err := json.Marshal(struct {
		Regions     []regionStatus `json:"regions"`
		GeneratedAt string         `json:"generated_at"`
	}{statuses, stamp})
	if err == nil {
		s.status.Store(&encoded)
	}
}

func orUnknown(state string) string {
	if state == "" {
		return "starting"
	}
	return state
}

func publicHeaders(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
}

func allowGet(w http.ResponseWriter, r *http.Request) bool {
	if r.Method == http.MethodGet {
		return true
	}
	w.Header().Set("Allow", http.MethodGet)
	http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	return false
}

func (s *Service) writeJSON(w http.ResponseWriter, data *[]byte) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(5 * time.Second))
	if data != nil {
		_, _ = w.Write(*data)
	}
}

func (s *Service) handleNodes(w http.ResponseWriter, r *http.Request) {
	publicHeaders(w)
	if allowGet(w, r) {
		s.writeJSON(w, s.public.Load())
	}
}

func (s *Service) handleRegions(w http.ResponseWriter, r *http.Request) {
	publicHeaders(w)
	if allowGet(w, r) {
		s.writeJSON(w, s.status.Load())
	}
}

// handleEvents mirrors the monitor's public stream: one snapshot immediately,
// then one per push interval, always the bytes encoded at publish time. It
// keeps sending while regions are unreachable; otherwise the browser's
// watchdog would reconnect in a loop.
func (s *Service) handleEvents(w http.ResponseWriter, r *http.Request) {
	publicHeaders(w)
	if !allowGet(w, r) {
		return
	}
	select {
	case s.streams <- struct{}{}:
		defer func() { <-s.streams }()
	default:
		http.Error(w, "try later", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("X-Accel-Buffering", "no")
	controller := http.NewResponseController(w)
	send := func() bool {
		data := s.public.Load()
		if data == nil || controller.SetWriteDeadline(time.Now().Add(5*time.Second)) != nil {
			return false
		}
		if _, err := fmt.Fprintf(w, "event: snapshot\ndata: %s\n\n", *data); err != nil {
			return false
		}
		return controller.Flush() == nil
	}
	if !send() {
		return
	}
	ticker := time.NewTicker(s.push)
	defer ticker.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-s.ctx.Done():
			return
		case <-ticker.C:
			if !send() {
				return
			}
		}
	}
}

// handleHistory forwards a node's history query to the monitor that owns the
// node. The browser verifies node_id against the ID it asked for, so the
// regional ID in the answer is replaced by the global one.
func (s *Service) handleHistory(w http.ResponseWriter, r *http.Request) {
	publicHeaders(w)
	if !allowGet(w, r) {
		return
	}
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/api/public/v1/nodes/"), "/")
	if len(parts) != 2 || parts[1] != "history" {
		http.NotFound(w, r)
		return
	}
	regionID, local, ok := splitID(parts[0])
	owner := s.byID[regionID]
	if !ok || owner == nil || !owner.publicNode(parts[0]) {
		http.NotFound(w, r)
		return
	}
	query := r.URL.Query()
	window := query.Get("window")
	if window == "" {
		window = "1h"
	}
	// window is the only parameter. Anything else is refused instead of being
	// silently ignored, so a mistyped name cannot pass for the default window.
	given := query["window"]
	if _, valid := historyWindows[window]; !valid || len(given) > 1 || len(query) != len(given) {
		http.Error(w, "invalid history window", http.StatusBadRequest)
		return
	}
	select {
	case s.queries <- struct{}{}:
		defer func() { <-s.queries }()
	default:
		http.Error(w, "try later", http.StatusServiceUnavailable)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), s.history)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, owner.base+"/api/public/v1/nodes/"+local+"/history?window="+window, nil)
	if err != nil {
		http.Error(w, "history unavailable", http.StatusBadGateway)
		return
	}
	response, err := owner.client.Do(request)
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			http.Error(w, "regional monitor timed out", http.StatusGatewayTimeout)
			return
		}
		http.Error(w, "regional monitor unreachable", http.StatusBadGateway)
		return
	}
	defer response.Body.Close()
	switch response.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		http.NotFound(w, r)
		return
	case http.StatusServiceUnavailable, http.StatusTooManyRequests:
		// A regional reverse proxy limits requests per client address, and
		// every forwarded query arrives from this service's address. Its 429
		// therefore means the region is busy, not that the visitor asked too
		// often or that the answer is broken.
		http.Error(w, "try later", http.StatusServiceUnavailable)
		return
	default:
		http.Error(w, "history unavailable", http.StatusBadGateway)
		return
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, maxHistoryBytes+1))
	// The budget covers the body as well as the headers: a monitor that
	// stalls mid-answer timed out, it did not send a broken answer.
	if err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		http.Error(w, "regional monitor timed out", http.StatusGatewayTimeout)
		return
	}
	if err != nil || len(body) > maxHistoryBytes {
		http.Error(w, "history unavailable", http.StatusBadGateway)
		return
	}
	var document shared.PublicHistory
	if json.Unmarshal(body, &document) != nil || document.NodeID != local || document.Window != window ||
		document.GeneratedAt.IsZero() || document.StepSeconds < 1 || document.Points == nil || document.Probes == nil {
		http.Error(w, "history unavailable", http.StatusBadGateway)
		return
	}
	// A node can become private while the regional history query runs.
	if !owner.publicNode(parts[0]) {
		http.NotFound(w, r)
		return
	}
	document.NodeID = parts[0]
	for i := range document.Points {
		p := &document.Points[i]
		p.Fields = shared.PublicHistoryFields(p.Fields)
	}
	encoded, err := json.Marshal(document)
	if err != nil {
		http.Error(w, "history unavailable", http.StatusBadGateway)
		return
	}
	s.writeJSON(w, &encoded)
}

type regionRow struct {
	Name         string
	Tone         string
	Label        string
	LastSnapshot string
	Generated    string
	AdminURL     string
	Nodes        int
}

func (s *Service) handleAdmin(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/admin/" {
		http.NotFound(w, r)
		return
	}
	// Same policy as the embedded pages: no inline script or style.
	w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self'; connect-src 'self'; font-src 'self'; base-uri 'none'; frame-ancestors 'none'; form-action 'none'")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Referrer-Policy", "no-referrer")
	publicHeaders(w)
	if !allowGet(w, r) {
		return
	}
	rows := make([]regionRow, 0, len(s.regions))
	for _, source := range s.regions {
		_, status := source.view(s.staleAfter)
		row := regionRow{Name: source.name, Nodes: status.Nodes, AdminURL: source.adminURL, LastSnapshot: "—", Generated: "—"}
		switch status.State {
		case stateLive:
			row.Tone, row.Label = "wsk-success", "正常"
		case stateStale:
			row.Tone, row.Label = "wsk-warning", "主控失联"
		default:
			row.Tone, row.Label = "wsk-info", "等待首次连接"
		}
		if status.LastSnapshotAt != nil {
			row.LastSnapshot = status.LastSnapshotAt.Format("2006-01-02 15:04:05")
		}
		if status.SourceGeneratedAt != nil {
			row.Generated = status.SourceGeneratedAt.Format("2006-01-02 15:04:05")
		}
		rows = append(rows, row)
	}
	var page bytes.Buffer
	if err := regionsPage.Execute(&page, struct{ Regions []regionRow }{rows}); err != nil {
		http.Error(w, "page unavailable", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(page.Bytes())
}
