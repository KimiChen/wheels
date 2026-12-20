package overview

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/fatedier/frp/extension/frpmonitor/shared"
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

	// pollInterval is how often a monitor renews its public snapshot; asking
	// more often would only return the same one.
	pollInterval = 2 * time.Second
	maxBackoff   = 30 * time.Second
)

// region polls one monitor's public node list and keeps its latest valid
// snapshot. A failed or malformed answer never clears that snapshot.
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
	config, err := shared.ClientTLS(caFile)
	if err != nil {
		return nil, err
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

// run polls the monitor until ctx ends: every interval while it answers, and
// with a delay that doubles up to maxBackoff while it does not.
func (r *region) run(ctx context.Context, interval, timeout time.Duration) {
	delay := interval
	for {
		code := r.poll(ctx, timeout)
		if ctx.Err() != nil {
			return
		}
		r.mu.Lock()
		r.failure = code
		r.mu.Unlock()
		if code == "" {
			delay = interval
		} else if delay *= 2; delay > maxBackoff {
			delay = maxBackoff
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

// poll fetches the monitor's public snapshot once and returns the failure
// code, empty when the monitor answered with a valid snapshot. timeout bounds
// the whole exchange, so a silent upstream is treated like an unreachable one.
func (r *region) poll(parent context.Context, timeout time.Duration) string {
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	failed := func(code string) string {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return failTimeout
		}
		return code
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, r.base+"/api/public/v1/nodes", nil)
	if err != nil {
		return failConnect
	}
	response, err := r.client.Do(request)
	if err != nil {
		return failed(failConnect)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return failResponse
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, maxSnapshotBytes+1))
	if err != nil {
		return failed(failClosed)
	}
	if len(data) > maxSnapshotBytes {
		return failTooLarge
	}
	snapshot, err := transform(r.id, r.name, data)
	now := time.Now()
	if err != nil || snapshot.generated.After(now.Add(time.Minute)) {
		return failInvalid
	}
	// A cached answer must not extend freshness or restore a node that has
	// since become private: only an advancing source clock replaces the
	// snapshot and renews the time it was received.
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.valid || snapshot.generated.After(r.snapshot.generated) {
		r.snapshot, r.received, r.valid = snapshot, now, true
		return ""
	}
	// Seeing the same snapshot again is normal within one publishing period.
	// A monitor that still has nothing newer after timeout is reported like
	// one that stopped answering, so a stale region always names a cause.
	if time.Since(r.received) > timeout {
		return failTimeout
	}
	return ""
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
	status.LastSnapshotAt, status.Nodes = &at, len(r.snapshot.visible)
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
