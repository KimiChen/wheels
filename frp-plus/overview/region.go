package overview

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Region states and failure codes are fixed enumerations. Raw upstream errors
// can contain addresses and are neither published nor logged.
const (
	// connecting: no valid snapshot yet; stale: the last one is older than
	// staleAfter.
	stateConnecting = "connecting"
	stateLive       = "live"
	stateStale      = "stale"

	failConnect  = "connect_failed"
	failResponse = "bad_response"
	failInvalid  = "invalid_snapshot"
	failTooLarge = "too_large"
	failTimeout  = "timeout"
	failClosed   = "closed"

	maxBackoff = 30 * time.Second
)

var errTooLarge = errors.New("line exceeds limit")

// region follows one monitor's public event stream and keeps its latest valid
// snapshot. A failed or malformed stream never clears that snapshot.
type region struct {
	id       int
	name     string
	base     string
	adminURL string
	client   *http.Client

	mu       sync.Mutex
	snapshot regionalSnapshot
	received time.Time
	valid    bool
	failure  string
}

type regionStatus struct {
	ID                int        `json:"id"`
	Name              string     `json:"name"`
	State             string     `json:"state"`
	Nodes             int        `json:"nodes"`
	LastSnapshotAt    *time.Time `json:"last_snapshot_at"`
	SourceGeneratedAt *time.Time `json:"source_generated_at"`
	Error             *string    `json:"error"`
}

// newClient builds the upstream client. With caFile only that CA is trusted,
// matching the agent's rule for a private monitor CA. Environment proxies and
// redirects are disabled so a snapshot always comes from the configured host.
func newClient(caFile string) (*http.Client, error) {
	config := &tls.Config{MinVersion: tls.VersionTLS12}
	if caFile != "" {
		pem, err := os.ReadFile(caFile)
		if err != nil {
			return nil, fmt.Errorf("read caFile: %w", err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, errors.New("caFile contains no PEM certificate")
		}
		config.RootCAs = pool
	}
	transport := &http.Transport{
		Proxy:                 nil,
		DialContext:           (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSClientConfig:       config,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 10 * time.Second,
		MaxIdleConnsPerHost:   4,
		IdleConnTimeout:       60 * time.Second,
		ForceAttemptHTTP2:     true,
	}
	return &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, nil
}

// run reconnects until ctx ends. The delay doubles after each attempt that
// delivered nothing and returns to retry once a stream produced a snapshot.
func (r *region) run(ctx context.Context, idle, retry time.Duration) {
	backoff := retry
	for ctx.Err() == nil {
		delivered, code := r.stream(ctx, idle)
		if ctx.Err() != nil {
			return
		}
		r.mu.Lock()
		r.failure = code
		r.mu.Unlock()
		if delivered {
			backoff = retry
		}
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		if backoff *= 2; backoff > maxBackoff {
			backoff = maxBackoff
		}
	}
}

// stream reads one server-sent event connection. idle bounds the wait for the
// connection and for each following snapshot, so a silent upstream is treated
// like a closed one.
func (r *region) stream(parent context.Context, idle time.Duration) (delivered bool, code string) {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	var timedOut atomic.Bool
	watchdog := time.AfterFunc(idle, func() { timedOut.Store(true); cancel() })
	defer watchdog.Stop()

	request, err := http.NewRequestWithContext(ctx, http.MethodGet, r.base+"/events/public", nil)
	if err != nil {
		return false, failConnect
	}
	request.Header.Set("Accept", "text/event-stream")
	response, err := r.client.Do(request)
	if err != nil {
		if timedOut.Load() {
			return false, failTimeout
		}
		return false, failConnect
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK || !strings.HasPrefix(response.Header.Get("Content-Type"), "text/event-stream") {
		return false, failResponse
	}

	reader := bufio.NewReaderSize(response.Body, 64<<10)
	var event string
	var data []byte
	hasData := false
	for {
		line, err := readLine(reader, maxSnapshotBytes)
		if err != nil {
			switch {
			case timedOut.Load():
				return delivered, failTimeout
			case errors.Is(err, errTooLarge):
				return delivered, failTooLarge
			default:
				return delivered, failClosed
			}
		}
		if len(line) == 0 {
			// A blank line dispatches the accumulated event.
			if event == "snapshot" && hasData {
				snapshot, err := transform(r.id, r.name, data)
				if err != nil {
					return delivered, failInvalid
				}
				now := time.Now()
				// A cached SSE frame must not extend freshness or restore a
				// node that has since become private. Only reset the watchdog
				// for an advancing source clock, including after reconnects.
				if snapshot.generated.After(now.Add(time.Minute)) {
					return delivered, failInvalid
				}
				r.mu.Lock()
				advanced := !r.valid || snapshot.generated.After(r.snapshot.generated)
				if advanced {
					r.snapshot, r.received, r.valid, r.failure = snapshot, now, true, ""
				}
				r.mu.Unlock()
				if advanced {
					delivered = true
					watchdog.Reset(idle)
				}
			}
			event, data, hasData = "", nil, false
			continue
		}
		if line[0] == ':' {
			continue
		}
		field, value, _ := bytes.Cut(line, []byte(":"))
		value = bytes.TrimPrefix(value, []byte(" "))
		switch string(field) {
		case "event":
			event = string(value)
		case "data":
			if len(data)+len(value)+1 > maxSnapshotBytes {
				return delivered, failTooLarge
			}
			if hasData {
				data = append(data, '\n')
			}
			// Copy: short lines alias the reader's buffer.
			data = append(data, value...)
			hasData = true
		}
	}
}

// readLine returns one line without its terminator, refusing lines beyond
// limit. A short line aliases the reader's buffer until the next read.
func readLine(reader *bufio.Reader, limit int) ([]byte, error) {
	var long []byte
	for {
		chunk, err := reader.ReadSlice('\n')
		if errors.Is(err, bufio.ErrBufferFull) {
			if len(long)+len(chunk) > limit {
				return nil, errTooLarge
			}
			long = append(long, chunk...)
			continue
		}
		if err != nil {
			return nil, err
		}
		if long != nil {
			if len(long)+len(chunk) > limit {
				return nil, errTooLarge
			}
			chunk = append(long, chunk...)
		}
		chunk = bytes.TrimSuffix(chunk, []byte("\n"))
		return bytes.TrimSuffix(chunk, []byte("\r")), nil
	}
}

// view returns the nodes to publish now together with the region's status.
func (r *region) view(staleAfter time.Duration) ([]byte, regionStatus) {
	r.mu.Lock()
	defer r.mu.Unlock()
	status := regionStatus{ID: r.id, Name: r.name, State: stateConnecting}
	if r.failure != "" {
		code := r.failure
		status.Error = &code
	}
	if !r.valid {
		return nil, status
	}
	at := r.received.UTC()
	status.LastSnapshotAt, status.Nodes = &at, r.snapshot.count
	source := r.snapshot.generated
	status.SourceGeneratedAt = &source
	// time.Since uses the monotonic reading, so a wall-clock step cannot make
	// a healthy region look stale.
	if time.Since(r.received) <= staleAfter {
		status.State = stateLive
		return r.snapshot.live, status
	}
	status.State = stateStale
	return r.snapshot.stale, status
}

func (r *region) publicNode(global string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.snapshot.visible[global]
	return ok
}
