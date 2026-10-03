package address

import (
	"context"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fatedier/frp/extension/frpmonitor/shared"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func reply(body string) *http.Response {
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}
}
func fakeEngine() *Engine {
	e := New(&shared.PublicIPConfig{Enabled: true})
	e.endpoints = []string{"https://address.example.invalid/"}
	for family, ip := range []string{"1.1.1.1", "2606:4700:4700::1111"} {
		e.clients[family] = &http.Client{Transport: roundTrip(func(*http.Request) (*http.Response, error) { return reply(ip), nil })}
	}
	return e
}

func TestPlainAndTracePublicAddressValidation(t *testing.T) {
	for _, tt := range []struct {
		text         string
		family       int
		want, reason string
	}{
		{"1.1.1.1\n", 0, "1.1.1.1", ""},
		{"fl=1\nip=8.8.8.8\nhttp=http/2\n", 0, "8.8.8.8", ""},
		{"2606:4700:4700:0000:0000:0000:0000:1111", 1, "2606:4700:4700::1111", ""},
		{"ip=2606:4700:4700::1111\nloc=US", 1, "2606:4700:4700::1111", ""},
		{"", 0, "", "invalid_response"},
		{"ip=1.1.1.1\nip=8.8.8.8", 0, "", "invalid_response"},
		{"ip=\nip=1.1.1.1", 0, "", "invalid_response"},
		{"fl=1\nloc=US", 0, "", "invalid_response"},
		{"<html>1.1.1.1</html>", 0, "", "invalid_address"},
		{"1.1.1.1\x00", 0, "", "invalid_response"},
		{"2606:4700:4700::1111", 0, "", "address_family_mismatch"},
		{"1.1.1.1", 1, "", "address_family_mismatch"},
		{"::ffff:1.1.1.1", 1, "", "invalid_address"},
		{"2606:4700:4700::1111%eth0", 1, "", "invalid_address"},
		{"127.0.0.1", 0, "", "invalid_address"},
		{"10.0.0.1", 0, "", "invalid_address"},
		{"100.64.1.1", 0, "", "invalid_address"},
		{"192.0.2.1", 0, "", "invalid_address"},
		{"198.18.0.1", 0, "", "invalid_address"},
		{"240.0.0.1", 0, "", "invalid_address"},
		{"fe80::1", 1, "", "invalid_address"},
		{"fc00::1", 1, "", "invalid_address"},
		{"2001:db8::1", 1, "", "invalid_address"},
		{"2002:0808:0808::1", 1, "", "invalid_address"},
		{"3fff::1", 1, "", "invalid_address"},
	} {
		t.Run(tt.text, func(t *testing.T) {
			got, reason := parse([]byte(tt.text), tt.family)
			if got != tt.want || reason != tt.reason {
				t.Fatalf("got (%q, %q), want (%q, %q)", got, reason, tt.want, tt.reason)
			}
		})
	}
}

func TestSuccessFailureCacheAndIndependentFamilyPublication(t *testing.T) {
	e := fakeEngine()
	e.round(context.Background(), nil)
	first := e.Snapshot()
	if err := first.Validate(); err != nil {
		t.Fatal(err)
	}
	if first.IPv4.State != "fresh" || first.IPv6.State != "fresh" {
		t.Fatal("missing initial success")
	}
	*first.IPv4.Address = "8.8.8.8"
	if *e.Snapshot().IPv4.Address != "1.1.1.1" {
		t.Fatal("Snapshot shared mutable pointer")
	}
	e.clients[0].Transport = roundTrip(func(*http.Request) (*http.Response, error) { return reply("10.0.0.1"), nil })
	e.clients[1].Transport = roundTrip(func(*http.Request) (*http.Response, error) { return reply("2606:4700:4700::1001"), nil })
	e.round(context.Background(), nil)
	second := e.Snapshot()
	if err := second.Validate(); err != nil {
		t.Fatal(err)
	}
	if second.IPv4.State != "stale" || second.IPv4.Error != "invalid_address" || *second.IPv4.Address != "1.1.1.1" || *second.IPv4.LastSuccessAt != *first.IPv4.LastSuccessAt {
		t.Fatal("failure overwrote last known success")
	}
	if second.IPv6.State != "fresh" || *second.IPv6.Address != "2606:4700:4700::1001" {
		t.Fatal("IPv4 failure changed IPv6")
	}
	e.clients[0].Transport = roundTrip(func(*http.Request) (*http.Response, error) { return reply("8.8.8.8"), nil })
	e.round(context.Background(), nil, [2]bool{true, false})
	third := e.Snapshot()
	if third.IPv4.State != "fresh" || third.IPv4.Error != "" || *third.IPv4.Address != "8.8.8.8" || *third.IPv6.LastAttemptAt != *second.IPv6.LastAttemptAt {
		t.Fatal("selected-family recovery lost other-family cache")
	}
}

func TestFirstFailureIsUnavailableAndNeverExposesErrorOrEndpoint(t *testing.T) {
	e := fakeEngine()
	for _, client := range e.clients {
		client.Transport = roundTrip(func(*http.Request) (*http.Response, error) { return nil, errors.New("secret hostname and credentials") })
	}
	e.round(context.Background(), nil)
	snapshot := e.Snapshot()
	if err := snapshot.Validate(); err != nil {
		t.Fatal(err)
	}
	if snapshot.IPv4.State != "unavailable" || snapshot.IPv4.Address != nil || snapshot.IPv4.LastSuccessAt != nil || snapshot.IPv4.Error != "request_failed" {
		t.Fatal("invalid failure semantics")
	}
}

func TestFastFamilyPublishesBeforeSlowFamilyAndRoundBudget(t *testing.T) {
	e := fakeEngine()
	e.cfg.RoundTimeoutSeconds, e.cfg.TimeoutSeconds = 1, 1
	e.endpoints = []string{"https://one.example.invalid/", "https://two.example.invalid/"}
	e.clients[1].Transport = roundTrip(func(r *http.Request) (*http.Response, error) { <-r.Context().Done(); return nil, r.Context().Err() })
	changes := make(chan shared.NetworkSnapshot, 8)
	done := make(chan struct{})
	begin := time.Now()
	go func() { e.round(context.Background(), func() { changes <- e.Snapshot() }); close(done) }()
	deadline := time.After(300 * time.Millisecond)
	for {
		select {
		case s := <-changes:
			if s.IPv4.State == "fresh" && s.IPv6.State == "warming_up" {
				goto ready
			}
		case <-deadline:
			t.Fatal("fast family waited for slow family")
		}
	}
ready:
	select {
	case <-done:
	case <-time.After(1300 * time.Millisecond):
		t.Fatal("candidate count multiplied round budget")
	}
	if time.Since(begin) > 1300*time.Millisecond {
		t.Fatal("round exceeded its hard budget")
	}
	if e.Snapshot().IPv6.Error != "timeout" {
		t.Fatal("timeout did not remain unavailable")
	}
}

func TestRunCancellationInterruptsRequests(t *testing.T) {
	e := fakeEngine()
	started := make(chan struct{}, 2)
	for _, client := range e.clients {
		client.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
			started <- struct{}{}
			<-r.Context().Done()
			return nil, r.Context().Err()
		})
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { e.Run(ctx, nil); close(done) }()
	for i := 0; i < 2; i++ {
		select {
		case <-started:
		case <-time.After(time.Second):
			t.Fatal("family not started")
		}
	}
	cancel()
	select {
	case <-done:
	case <-time.After(200 * time.Millisecond):
		t.Fatal("cancellation blocked on request or DNS")
	}
}

func TestFailedFamilyRetriesWithoutRefreshingHealthyFamily(t *testing.T) {
	e := fakeEngine()
	var v4, v6 atomic.Int32
	e.clients[0].Transport = roundTrip(func(*http.Request) (*http.Response, error) {
		v4.Add(1)
		return reply("1.1.1.1"), nil
	})
	e.clients[1].Transport = roundTrip(func(*http.Request) (*http.Response, error) {
		if v6.Add(1) < 3 {
			return reply("not-an-address"), nil
		}
		return reply("2606:4700:4700::1111"), nil
	})
	e.jitter = func(base time.Duration) time.Duration {
		if base == 1800*time.Second {
			return time.Hour
		}
		return 5 * time.Millisecond
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() { e.Run(ctx, nil); close(done) }()
	deadline := time.Now().Add(time.Second)
	for e.Snapshot().IPv6.State != "fresh" && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if e.Snapshot().IPv6.State != "fresh" || v6.Load() != 3 || v4.Load() != 1 {
		t.Fatal("family retry rescheduled healthy address or did not recover")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(200 * time.Millisecond):
		t.Fatal("retry worker did not stop")
	}
}

func TestDisabledDoesNotQuery(t *testing.T) {
	for _, cfg := range []*shared.PublicIPConfig{nil, {Enabled: false}} {
		e := New(cfg)
		for _, client := range e.clients {
			client.Transport = roundTrip(func(*http.Request) (*http.Response, error) {
				t.Error("disabled query performed")
				return reply("1.1.1.1"), nil
			})
		}
		e.Run(context.Background(), func() { t.Error("disabled worker notified") })
		if err := e.Snapshot().Validate(); err != nil {
			t.Fatal(err)
		}
		if e.Snapshot().IPv4.State != "disabled" {
			t.Fatal("disabled state missing")
		}
	}
}

func TestCandidateFallbackSizeStatusAndRedirectRejection(t *testing.T) {
	e := fakeEngine()
	e.endpoints = []string{"https://failed.example.invalid/", "https://good.example.invalid/"}
	var calls atomic.Int32
	e.clients[0].Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		if strings.Contains(r.URL.Host, "failed") {
			return reply("<html>bad</html>"), nil
		}
		return reply("8.8.8.8"), nil
	})
	if got, err := e.query(context.Background(), 0); got != "8.8.8.8" || err != "" || calls.Load() != 2 {
		t.Fatal("candidate fallback failed")
	}
	for _, tt := range []struct {
		status       int
		body, reason string
	}{{503, "1.1.1.1", "http_status"}, {302, "1.1.1.1", "http_status"}, {200, strings.Repeat("x", responseLimit+1), "response_too_large"}} {
		e.clients[0].Transport = roundTrip(func(*http.Request) (*http.Response, error) {
			r := reply(tt.body)
			r.StatusCode = tt.status
			return r, nil
		})
		if _, reason := request(context.Background(), e.clients[0], e.endpoints[0], 0); reason != tt.reason {
			t.Fatalf("got %q want %q", reason, tt.reason)
		}
	}
}

func TestHTTPSUsesSystemTrustAndDoesNotFollowRedirect(t *testing.T) {
	var redirects atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "/value", http.StatusFound)
			return
		}
		redirects.Add(1)
		_, _ = w.Write([]byte("1.1.1.1"))
	}))
	defer server.Close()
	e := New(&shared.PublicIPConfig{Enabled: true})
	transport := e.clients[0].Transport.(*http.Transport)
	if transport.Proxy != nil || transport.TLSClientConfig.InsecureSkipVerify || transport.TLSClientConfig.RootCAs != nil {
		t.Fatal("query transport replaced system trust or enabled proxy")
	}
	if _, reason := request(context.Background(), e.clients[0], server.URL+"/value", 0); reason != "request_failed" {
		t.Fatal("untrusted TLS accepted")
	}
	pool := x509.NewCertPool()
	pool.AddCert(server.Certificate())
	transport.TLSClientConfig.RootCAs = pool
	if _, reason := request(context.Background(), e.clients[0], server.URL+"/redirect", 0); reason != "http_status" {
		t.Fatal("redirect was followed")
	}
	if redirects.Load() != 0 {
		t.Fatal("redirect reached alternate path")
	}
	if got, reason := request(context.Background(), e.clients[0], server.URL+"/value", 0); got != "1.1.1.1" || reason != "" {
		t.Fatal("trusted HTTPS did not read valid address")
	}
	for _, client := range e.clients {
		client.CloseIdleConnections()
	}
}

func TestDialAddressFamiliesAndRetrySchedule(t *testing.T) {
	e := New(&shared.PublicIPConfig{Enabled: true})
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	conn, err := e.clients[0].Transport.(*http.Transport).DialContext(ctx, "tcp", listener.Addr().String())
	if err != nil {
		t.Fatal("IPv4 dial failed", err)
	}
	conn.Close()
	conn, err = e.clients[1].Transport.(*http.Transport).DialContext(ctx, "tcp", listener.Addr().String())
	if conn != nil {
		conn.Close()
	}
	if err == nil {
		t.Fatal("IPv6 query silently used IPv4")
	}
	for failures, want := range []time.Duration{1800 * time.Second, 30 * time.Second, 60 * time.Second, 120 * time.Second, 240 * time.Second, 480 * time.Second, 600 * time.Second, 600 * time.Second} {
		if got := retryDelay(1800*time.Second, uint(failures)); got != want {
			t.Fatalf("retry %d got %v want %v", failures, got, want)
		}
	}
	if retryDelay(30*time.Second, 6) != 30*time.Second {
		t.Fatal("retry exceeded configured refresh")
	}
}
