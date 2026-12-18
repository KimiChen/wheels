// Package address discovers the public egress of each address family without
// coupling external network requests to host metrics or FRP forwarding.
package address

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/fatedier/frp/extension/frpmonitor/shared"
)

const responseLimit = 4096

// The schedule is fixed. An egress address rarely changes, and a query that
// needs longer than this has failed for every practical purpose.
const (
	refreshInterval = 30 * time.Minute
	requestTimeout  = 5 * time.Second
	roundBudget     = 10 * time.Second
)

var defaultEndpoints = []string{
	"https://www.cloudflare.com/cdn-cgi/trace",
	"https://api64.ipify.org",
}

// Engine keeps the last address it found for each family. Run has one owner;
// Snapshot may be called concurrently by the telemetry writer.
type Engine struct {
	cfg       shared.PublicIPConfig
	endpoints []string
	clients   [2]*http.Client
	mu        sync.Mutex
	latest    shared.NetworkSnapshot
	// timeout bounds one request and budget one round over every endpoint.
	timeout, budget time.Duration
	clock           func() time.Time
	jitter          func(time.Duration) time.Duration
}

// New never queries for a nil or disabled configuration.
func New(cfg *shared.PublicIPConfig) *Engine {
	e := &Engine{endpoints: defaultEndpoints, timeout: requestTimeout, budget: roundBudget, clock: time.Now, jitter: jitter}
	if cfg != nil {
		e.cfg = *cfg
	}
	if len(e.cfg.Endpoints) != 0 {
		e.endpoints = e.cfg.Endpoints
	}
	for i, network := range []string{"tcp4", "tcp6"} {
		dialer := &net.Dialer{Timeout: requestTimeout, KeepAlive: 30 * time.Second, Resolver: &net.Resolver{PreferGo: true}}
		transport := &http.Transport{
			// Proxy deliberately remains nil: the service observes this host's
			// direct egress even if HTTP_PROXY/HTTPS_PROXY is set.
			DialContext: func(ctx context.Context, _ string, addr string) (net.Conn, error) {
				return dialer.DialContext(ctx, network, addr)
			},
			TLSClientConfig:        &tls.Config{MinVersion: tls.VersionTLS12},
			TLSHandshakeTimeout:    requestTimeout,
			ResponseHeaderTimeout:  requestTimeout,
			MaxResponseHeaderBytes: 8192,
			DisableCompression:     true,
			MaxIdleConnsPerHost:    1,
			IdleConnTimeout:        30 * time.Second,
		}
		e.clients[i] = &http.Client{Transport: transport, Timeout: requestTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	return e
}

func (e *Engine) Snapshot() shared.NetworkSnapshot {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.latest
}

// Run performs one immediate round, then refreshes independently. Both address
// families have separate direct connections but share the complete round's hard
// budget; an IPv6 failure cannot consume the IPv4 request budget or delay its
// successful publication. Cancellation also reaches DNS and response reads.
// notify is called whenever a family's address changes.
func (e *Engine) Run(ctx context.Context, notify func()) {
	defer func() {
		for _, client := range e.clients {
			client.CloseIdleConnections()
		}
	}()
	if !e.cfg.Enabled {
		return
	}
	failures := [2]uint{}
	next := [2]time.Time{}
	for ctx.Err() == nil {
		now := e.clock()
		wanted := [2]bool{!now.Before(next[0]), !now.Before(next[1])}
		result := e.round(ctx, notify, wanted)
		if ctx.Err() != nil {
			return
		}
		now = e.clock()
		for family := range wanted {
			if !wanted[family] {
				continue
			}
			if result[family] {
				failures[family] = 0
			} else if failures[family] < 6 {
				failures[family]++
			}
			next[family] = now.Add(e.jitter(retryDelay(failures[family])))
		}
		// A healthy IPv4 keeps its 30-minute cadence even when a missing
		// IPv6 route is using the shorter retry schedule, and vice versa.
		wake := next[0]
		if next[1].Before(wake) {
			wake = next[1]
		}
		timer := time.NewTimer(wake.Sub(now))
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

// retryDelay is the wait before a family's next query: the ordinary refresh
// after a success, otherwise 30 seconds doubling up to 10 minutes.
func retryDelay(failures uint) time.Duration {
	if failures == 0 {
		return refreshInterval
	}
	if failures > 6 {
		failures = 6
	}
	retry := 30 * time.Second * time.Duration(1<<(failures-1))
	if retry > 10*time.Minute {
		retry = 10 * time.Minute
	}
	return retry
}

// round queries the wanted families side by side and reports which of them
// answered. A family publishes as soon as it has an address; one that fails
// keeps the address it found earlier.
func (e *Engine) round(ctx context.Context, notify func(), wanted [2]bool) [2]bool {
	ctx, cancel := context.WithTimeout(ctx, e.budget)
	defer cancel()
	type outcome struct {
		family  int
		success bool
	}
	results := make(chan outcome, 2)
	count := 0
	for family := 0; family < 2; family++ {
		if !wanted[family] {
			continue
		}
		count++
		go func() {
			address, ok := e.query(ctx, family)
			if ok {
				e.mu.Lock()
				current := &e.latest.IPv4
				if family == 1 {
					current = &e.latest.IPv6
				}
				changed := *current != address
				*current = address
				e.mu.Unlock()
				if changed && notify != nil {
					notify()
				}
			}
			results <- outcome{family, ok}
		}()
	}
	success := [2]bool{}
	for i := 0; i < count; i++ {
		result := <-results
		success[result.family] = result.success
	}
	return success
}

// query asks each endpoint in turn until one returns a usable address.
func (e *Engine) query(ctx context.Context, family int) (string, bool) {
	for _, endpoint := range e.endpoints {
		if ctx.Err() != nil {
			break
		}
		attempt, cancel := context.WithTimeout(ctx, e.timeout)
		value, ok := request(attempt, e.clients[family], endpoint, family)
		cancel()
		if ok {
			return value, true
		}
	}
	return "", false
}

func request(ctx context.Context, client *http.Client, endpoint string, family int) (string, bool) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return "", false
	}
	req.Header.Set("Accept", "text/plain")
	req.Header.Set("User-Agent", "frp-plus-public-address/1")
	res, err := client.Do(req)
	if err != nil {
		return "", false
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return "", false
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, responseLimit+1))
	if err != nil || len(data) > responseLimit {
		return "", false
	}
	return parse(data, family)
}

// parse accepts a bare address or a key=value trace with exactly one ip line.
// The address must be a public one of the queried family.
func parse(data []byte, family int) (string, bool) {
	text := strings.TrimSpace(string(data))
	if strings.ContainsAny(text, "\x00") || text == "" {
		return "", false
	}
	value := text
	if strings.Contains(text, "\n") || strings.Contains(text, "=") {
		value = ""
		seen := false
		for _, line := range strings.Split(text, "\n") {
			key, v, ok := strings.Cut(strings.TrimSpace(line), "=")
			if ok && key == "ip" {
				if seen || strings.TrimSpace(v) == "" {
					return "", false
				}
				seen = true
				value = strings.TrimSpace(v)
			}
		}
	}
	ip, err := netip.ParseAddr(value)
	if err != nil || ip.Is4In6() || ip.Is6() != (family == 1) || !shared.IsPublicAddr(ip) {
		return "", false
	}
	return ip.String(), true
}

func jitter(base time.Duration) time.Duration {
	var b [1]byte
	_, _ = rand.Read(b[:])
	// 90–110% spreads startup-aligned nodes without shortening the 30-second
	// first retry by more than a tenth.
	return base*9/10 + time.Duration(b[0])*base/1275
}
