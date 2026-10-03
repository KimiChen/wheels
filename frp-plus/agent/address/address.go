// Package address discovers the public egress of each address family without
// coupling external network requests to host metrics or FRP forwarding.
package address

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"errors"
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

var defaultEndpoints = []string{
	"https://www.cloudflare.com/cdn-cgi/trace",
	"https://api64.ipify.org",
}

// Engine retains only the latest result. Run has one owner; Snapshot may be
// called concurrently by the sole telemetry writer and returns detached data.
type Engine struct {
	cfg       shared.PublicIPConfig
	endpoints []string
	clients   [2]*http.Client
	mu        sync.Mutex
	latest    shared.NetworkSnapshot
	clock     func() time.Time
	jitter    func(time.Duration) time.Duration
}

func New(cfg *shared.PublicIPConfig) *Engine {
	c := shared.PublicIPConfig{}
	if cfg != nil {
		c = *cfg
		c.Endpoints = append([]string(nil), cfg.Endpoints...)
	}
	// Complete is also performed by AgentConfig; local defaults preserve the
	// disabled snapshot contract for legacy configurations with a nil section.
	if c.IntervalSeconds == 0 {
		c.IntervalSeconds = 1800
	}
	if c.TimeoutSeconds == 0 {
		c.TimeoutSeconds = 5
	}
	if c.RoundTimeoutSeconds == 0 {
		c.RoundTimeoutSeconds = 10
	}
	endpoints := append([]string(nil), c.Endpoints...)
	if len(endpoints) == 0 {
		endpoints = append(endpoints, defaultEndpoints...)
	}
	state := "disabled"
	if c.Enabled {
		state = "warming_up"
	}
	e := &Engine{cfg: c, endpoints: endpoints, clock: time.Now, jitter: jitter,
		latest: shared.NetworkSnapshot{IPv4: shared.AddressObservation{State: state}, IPv6: shared.AddressObservation{State: state}, RefreshSeconds: uint32(c.IntervalSeconds)}}
	for i, network := range []string{"tcp4", "tcp6"} {
		dialer := &net.Dialer{Timeout: time.Duration(c.TimeoutSeconds) * time.Second, KeepAlive: 30 * time.Second,
			Resolver: &net.Resolver{PreferGo: true}}
		transport := &http.Transport{
			// Proxy deliberately remains nil: the service observes this host's
			// direct egress even if HTTP_PROXY/HTTPS_PROXY is set.
			DialContext: func(ctx context.Context, _ string, addr string) (net.Conn, error) {
				return dialer.DialContext(ctx, network, addr)
			},
			TLSClientConfig:        &tls.Config{MinVersion: tls.VersionTLS12},
			TLSHandshakeTimeout:    time.Duration(c.TimeoutSeconds) * time.Second,
			ResponseHeaderTimeout:  time.Duration(c.TimeoutSeconds) * time.Second,
			MaxResponseHeaderBytes: 8192,
			DisableCompression:     true,
			MaxIdleConnsPerHost:    1,
			IdleConnTimeout:        30 * time.Second,
		}
		e.clients[i] = &http.Client{Transport: transport, Timeout: time.Duration(c.TimeoutSeconds) * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	return e
}

func (e *Engine) Snapshot() shared.NetworkSnapshot {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := e.latest
	out.IPv4, out.IPv6 = clone(out.IPv4), clone(out.IPv6)
	return out
}

func clone(v shared.AddressObservation) shared.AddressObservation {
	copyString := func(p *string) *string {
		if p == nil {
			return nil
		}
		v := *p
		return &v
	}
	v.Address, v.LastAttemptAt, v.LastSuccessAt = copyString(v.Address), copyString(v.LastAttemptAt), copyString(v.LastSuccessAt)
	return v
}

// Run performs one immediate round, then refreshes independently. Both address
// families have separate direct connections but share the complete round's hard
// budget; an IPv6 failure cannot consume the IPv4 request budget or delay its
// successful publication. Cancellation also reaches DNS and response reads.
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
			next[family] = now.Add(e.jitter(retryDelay(time.Duration(e.cfg.IntervalSeconds)*time.Second, failures[family])))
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

func retryDelay(interval time.Duration, failures uint) time.Duration {
	if failures == 0 {
		return interval
	}
	if failures > 6 {
		failures = 6
	}
	retry := 30 * time.Second * time.Duration(1<<(failures-1))
	if retry > 10*time.Minute {
		retry = 10 * time.Minute
	}
	if retry < interval {
		return retry
	}
	return interval
}

func (e *Engine) round(ctx context.Context, notify func(), selected ...[2]bool) [2]bool {
	ctx, cancel := context.WithTimeout(ctx, time.Duration(e.cfg.RoundTimeoutSeconds)*time.Second)
	defer cancel()
	wanted := [2]bool{true, true}
	if len(selected) != 0 {
		wanted = selected[0]
	}
	at := e.clock().UTC().Format(time.RFC3339Nano)
	e.mu.Lock()
	if wanted[0] {
		e.latest.IPv4.LastAttemptAt = &at
	}
	if wanted[1] {
		e.latest.IPv6.LastAttemptAt = &at
	}
	e.mu.Unlock()
	if notify != nil {
		notify()
	}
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
			address, reason := e.query(ctx, family)
			if ctx.Err() != nil && errors.Is(ctx.Err(), context.Canceled) {
				results <- outcome{family, false}
				return
			}
			now := e.clock().UTC().Format(time.RFC3339Nano)
			e.mu.Lock()
			observation := &e.latest.IPv4
			if family == 1 {
				observation = &e.latest.IPv6
			}
			if reason == "" {
				observation.State, observation.Address, observation.LastSuccessAt, observation.Error, observation.Source = "fresh", &address, &now, "", "https"
			} else {
				observation.State, observation.Error = "unavailable", reason
				if observation.Address != nil {
					observation.State = "stale"
				}
			}
			e.mu.Unlock()
			if notify != nil {
				notify()
			}
			results <- outcome{family, reason == ""}
		}()
	}
	success := [2]bool{}
	for i := 0; i < count; i++ {
		result := <-results
		success[result.family] = result.success
	}
	return success
}

func (e *Engine) query(ctx context.Context, family int) (string, string) {
	reason := "request_failed"
	for _, endpoint := range e.endpoints {
		if ctx.Err() != nil {
			return "", "timeout"
		}
		attempt, cancel := context.WithTimeout(ctx, time.Duration(e.cfg.TimeoutSeconds)*time.Second)
		value, err := request(attempt, e.clients[family], endpoint, family)
		cancel()
		if err == "" {
			return value, ""
		}
		reason = err
	}
	return "", reason
}

func request(ctx context.Context, client *http.Client, endpoint string, family int) (string, string) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil || req.URL.Scheme != "https" || req.URL.Hostname() == "" || req.URL.User != nil || req.URL.Fragment != "" || req.URL.RawQuery != "" || req.URL.Opaque != "" {
		return "", "request_failed"
	}
	req.Header.Set("Accept", "text/plain")
	req.Header.Set("User-Agent", "frp-plus-public-address/1")
	res, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return "", "timeout"
		}
		var timeout net.Error
		if errors.As(err, &timeout) && timeout.Timeout() {
			return "", "timeout"
		}
		return "", "request_failed"
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return "", "http_status"
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, responseLimit+1))
	if err != nil {
		if ctx.Err() != nil {
			return "", "timeout"
		}
		return "", "request_failed"
	}
	if len(data) > responseLimit {
		return "", "response_too_large"
	}
	return parse(data, family)
}

func parse(data []byte, family int) (string, string) {
	text := strings.TrimSpace(string(data))
	if strings.ContainsAny(text, "\x00") || text == "" {
		return "", "invalid_response"
	}
	value := text
	if strings.Contains(text, "\n") || strings.Contains(text, "=") {
		value = ""
		seen := false
		for _, line := range strings.Split(text, "\n") {
			key, v, ok := strings.Cut(strings.TrimSpace(line), "=")
			if ok && key == "ip" {
				if seen || strings.TrimSpace(v) == "" {
					return "", "invalid_response"
				}
				seen = true
				value = strings.TrimSpace(v)
			}
		}
		if value == "" {
			return "", "invalid_response"
		}
	}
	ip, err := netip.ParseAddr(value)
	if err != nil || ip.Zone() != "" || ip.Is4In6() {
		return "", "invalid_address"
	}
	if (family == 0 && !ip.Is4()) || (family == 1 && !ip.Is6()) {
		return "", "address_family_mismatch"
	}
	value = ip.String()
	if !shared.IsPublicAddress(value) {
		return "", "invalid_address"
	}
	return value, ""
}

func jitter(base time.Duration) time.Duration {
	var b [1]byte
	_, _ = rand.Read(b[:])
	// 90–110% spreads startup-aligned nodes without shortening the ordinary
	// 30-second minimum by more than its documented scheduling jitter.
	return base*9/10 + time.Duration(b[0])*base/1275
}
