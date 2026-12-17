package monitor

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/fatedier/frp/extension/frpmonitor/shared"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func githubFixtureClient(login string) *http.Client                       { return githubFixtureIdentity(login, 42) }
func githubFixtureIdentity(login string, id int64) *http.Client {
	return &http.Client{Timeout: time.Second, Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		body := `{"access_token":"github-test","token_type":"bearer"}`
		switch r.URL.String() {
		case "https://github.com/login/oauth/access_token":
			if r.Method != "POST" || r.ParseForm() != nil || r.Form.Get("code_verifier") == "" {
				return nil, errors.New("missing PKCE")
			}
		case "https://api.github.com/user":
			if r.Header.Get("Authorization") != "Bearer github-test" {
				return nil, errors.New("missing authorization")
			}
			body = `{"login":"` + login + `","id":` + fmt.Sprint(id) + `,"type":"User"}`
		default:
			return nil, errors.New("unexpected OAuth endpoint")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}}, nil
	})}
}
func oauthStart(t *testing.T, s *Service) (*http.Cookie, string) {
	t.Helper()
	client := &http.Client{Timeout: time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Get("http://" + s.Address() + "/api/admin/v1/auth/github")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != 302 {
		t.Fatalf("OAuth start: %d", res.StatusCode)
	}
	u, err := url.Parse(res.Header.Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	if u.Host != "github.com" || u.Query().Get("code_challenge_method") != "S256" || len(u.Query().Get("code_challenge")) != 43 || u.Query().Get("scope") != "" {
		t.Fatal("unsafe OAuth authorization request")
	}
	cookies := res.Cookies()
	if len(cookies) != 1 || cookies[0].SameSite != http.SameSiteLaxMode || !cookies[0].HttpOnly {
		t.Fatal("OAuth cookie")
	}
	return cookies[0], u.Query().Get("state")
}
func oauthCallback(t *testing.T, s *Service, cookie *http.Cookie, state string) *http.Response {
	t.Helper()
	client := &http.Client{Timeout: time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, _ := http.NewRequest("GET", "http://"+s.Address()+"/api/admin/v1/auth/github/callback?code=synthetic-code&state="+url.QueryEscape(state), nil)
	if cookie != nil {
		req.AddCookie(cookie)
	}
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { res.Body.Close() })
	return res
}
func login(t *testing.T, s *Service, _ string) (*http.Cookie, adminSession) {
	t.Helper()
	oauthCookie, state := oauthStart(t, s)
	res := oauthCallback(t, s, oauthCookie, state)
	if res.StatusCode != 303 || res.Header.Get("Location") != "/admin/" {
		t.Fatalf("OAuth callback %d %s", res.StatusCode, res.Header.Get("Location"))
	}
	var cookie *http.Cookie
	for _, c := range res.Cookies() {
		if c.Name == adminCookie {
			cookie = c
		}
	}
	if cookie == nil || !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode || cookie.MaxAge != 28800 {
		t.Fatal("unsafe admin cookie")
	}
	response := adminRequest(t, s, "GET", "/api/admin/v1/session", "", cookie, "", nil)
	var session adminSession
	if response.StatusCode != 200 || json.NewDecoder(response.Body).Decode(&session) != nil {
		t.Fatal("session unavailable")
	}
	return cookie, session
}
func TestAdminSessionExpirySecureCookieAndLoginThrottle(t *testing.T) {
	s, _, admin := testAdmin(t)
	cookie, _ := login(t, s, admin)
	s.admin.mu.Lock()
	session := s.admin.sessions[tokenHash(cookie.Value)]
	session.ExpiresAt = time.Now().Add(-time.Second)
	s.admin.sessions[tokenHash(cookie.Value)] = session
	s.admin.mu.Unlock()
	expectStatus(t, adminRequest(t, s, "GET", "/api/admin/v1/session", "", cookie, "", nil), 401)
	req := httptest.NewRequest("GET", "https://monitor.invalid/", nil)
	record := httptest.NewRecorder()
	if err := s.createAdminSession(record, req, "operator"); err != nil {
		t.Fatal(err)
	}
	if !record.Result().Cookies()[0].Secure {
		t.Fatal("TLS cookie not secure")
	}
	s.admin.mu.Lock()
	s.admin.github.tokens = 0
	s.admin.github.at = time.Now()
	s.admin.mu.Unlock()
	record = httptest.NewRecorder()
	s.githubStart(record, httptest.NewRequest("GET", "http://"+s.Address()+"/api/admin/v1/auth/github", nil))
	if record.Code != 429 {
		t.Fatal("OAuth attempts unbounded")
	}
}
func TestGitHubRejectsMissingStateReplayAndNonAdmin(t *testing.T) {
	s, _, _ := testAdmin(t)
	cookie, state := oauthStart(t, s)
	if res := oauthCallback(t, s, nil, state); res.Header.Get("Location") != "/admin/?auth_error=failed" {
		t.Fatal("missing browser state accepted")
	}
	if res := oauthCallback(t, s, cookie, state); res.Header.Get("Location") != "/admin/" {
		t.Fatal("valid state rejected")
	}
	if res := oauthCallback(t, s, cookie, state); res.Header.Get("Location") != "/admin/?auth_error=failed" {
		t.Fatal("replayed state accepted")
	}
	cookie, state = oauthStart(t, s)
	s.admin.github.client = githubFixtureIdentity("operator", 43)
	res := oauthCallback(t, s, cookie, state)
	if res.Header.Get("Location") != "/admin/?auth_error=access_denied" {
		t.Fatal("non-admin GitHub identity accepted")
	}
	for _, c := range res.Cookies() {
		if c.Name == adminCookie && c.Value != "" {
			t.Fatal("non-admin received session")
		}
	}
}
func TestGitHubOnlyAndUnconfiguredAdmin(t *testing.T) {
	s, _ := testMonitor(t)
	expectStatus(t, adminRequest(t, s, "GET", "/api/admin/v1/auth", "", nil, "", nil), 200)
	expectStatus(t, adminRequest(t, s, "POST", "/api/admin/v1/login", `{"token":"anything"}`, nil, "", nil), 404)
	expectStatus(t, adminRequest(t, s, "GET", "/api/admin/v1/auth/github", "", nil, "", nil), 404)
}
func TestGitHubPendingSharedProxyEvictsOldestPeer(t *testing.T) {
	s, _, _ := testAdmin(t)
	a := s.admin
	// Other peers' older attempts must survive even when both the global
	// table and the shared proxy's share are full.
	a.mu.Lock()
	for i := 0; i < maxOAuthPending-maxOAuthPendingPerIP; i++ {
		a.github.pending[fmt.Sprintf("other-peer-%d", i)] = oauthAttempt{ip: fmt.Sprintf("198.51.100.%d", i+1), expires: time.Now().Add(time.Minute)}
	}
	a.mu.Unlock()
	var oldest string
	var oldestCookie, latestCookie *http.Cookie
	for i := 0; i <= maxOAuthPendingPerIP; i++ {
		a.mu.Lock()
		// Isolate pending capacity from the short-term initiation rate limit.
		a.github.tokens, a.github.at = 5, time.Now()
		a.mu.Unlock()
		req := httptest.NewRequest("GET", "http://"+s.Address()+"/api/admin/v1/auth/github", nil)
		req.RemoteAddr = "127.0.0.1:1234"
		req.Header.Set("X-Forwarded-For", fmt.Sprintf("203.0.113.%d", i+1))
		record := httptest.NewRecorder()
		s.githubStart(record, req)
		if record.Code != 302 {
			t.Fatalf("proxy login %d: %d", i+1, record.Code)
		}
		latestCookie = record.Result().Cookies()[0]
		if i == 0 {
			oldestCookie = latestCookie
			oldest = tokenHash(oldestCookie.Value)
			a.mu.Lock()
			attempt := a.github.pending[oldest]
			attempt.expires = time.Now().Add(2 * time.Minute)
			a.github.pending[oldest] = attempt
			a.mu.Unlock()
		}
	}
	a.mu.Lock()
	_, keptOldest := a.github.pending[oldest]
	total := len(a.github.pending)
	peers := 0
	for _, attempt := range a.github.pending {
		if attempt.ip == "127.0.0.1" {
			peers++
		}
	}
	otherPeers := 0
	for i := 0; i < maxOAuthPending-maxOAuthPendingPerIP; i++ {
		if _, kept := a.github.pending[fmt.Sprintf("other-peer-%d", i)]; kept {
			otherPeers++
		}
	}
	a.mu.Unlock()
	if keptOldest || peers != maxOAuthPendingPerIP || total != maxOAuthPending || otherPeers != maxOAuthPending-maxOAuthPendingPerIP {
		t.Fatalf("wrong proxy eviction: oldest=%v peer=%d total=%d other=%d", keptOldest, peers, total, otherPeers)
	}
	if res := oauthCallback(t, s, oldestCookie, oldestCookie.Value); res.Header.Get("Location") != "/admin/?auth_error=failed" {
		t.Fatal("evicted OAuth attempt still accepted")
	}
	if res := oauthCallback(t, s, latestCookie, latestCookie.Value); res.Header.Get("Location") != "/admin/" {
		t.Fatal("new OAuth attempt behind shared proxy could not log in")
	}
}

func TestGitHubPendingCookieReplacementAtCapacity(t *testing.T) {
	for _, size := range []int{maxOAuthPendingPerIP, maxOAuthPending} {
		t.Run(fmt.Sprintf("pending_%d", size), func(t *testing.T) {
			s, _, _ := testAdmin(t)
			a := s.admin
			oldCookie := &http.Cookie{Name: oauthCookie, Value: strings.Repeat("a", 43)}
			oldKey := tokenHash(oldCookie.Value)
			a.mu.Lock()
			for i := 0; i < size; i++ {
				key, ip := fmt.Sprintf("attempt-%d", i), "127.0.0.1"
				if i == maxOAuthPendingPerIP-1 {
					key = oldKey
				} else if i >= maxOAuthPendingPerIP {
					ip = fmt.Sprintf("198.51.100.%d", i)
				}
				a.github.pending[key] = oauthAttempt{ip: ip, expires: time.Now().Add(time.Duration(i+1) * time.Minute)}
			}
			a.mu.Unlock()
			req := httptest.NewRequest("GET", "http://"+s.Address()+"/api/admin/v1/auth/github", nil)
			req.RemoteAddr = "127.0.0.1:1234"
			req.AddCookie(oldCookie)
			record := httptest.NewRecorder()
			s.githubStart(record, req)
			if record.Code != 302 {
				t.Fatalf("cookie replacement rejected: %d", record.Code)
			}
			a.mu.Lock()
			defer a.mu.Unlock()
			if _, kept := a.github.pending[oldKey]; kept {
				t.Fatal("old cookie attempt not removed")
			}
			if len(a.github.pending) != size {
				t.Fatalf("replacement removed extra attempts: pending=%d want=%d", len(a.github.pending), size)
			}
			for i := 0; i < size; i++ {
				if i == maxOAuthPendingPerIP-1 {
					continue
				}
				if _, kept := a.github.pending[fmt.Sprintf("attempt-%d", i)]; !kept {
					t.Fatalf("replacement removed unrelated attempt %d", i)
				}
			}
		})
	}
}

func TestGitHubPendingGlobalEvictionAndExpiredCleanup(t *testing.T) {
	for _, expired := range []int{0, 2} {
		t.Run(fmt.Sprintf("expired_%d", expired), func(t *testing.T) {
			s, _, _ := testAdmin(t)
			a := s.admin
			a.mu.Lock()
			for i := 0; i < maxOAuthPending; i++ {
				ttl := time.Duration(i+1) * time.Minute
				if i < expired {
					ttl = -time.Minute
				}
				a.github.pending[fmt.Sprintf("attempt-%d", i)] = oauthAttempt{ip: fmt.Sprintf("198.51.100.%d", i+1), expires: time.Now().Add(ttl)}
			}
			a.mu.Unlock()
			record := httptest.NewRecorder()
			req := httptest.NewRequest("GET", "http://"+s.Address()+"/api/admin/v1/auth/github", nil)
			req.RemoteAddr = "127.0.0.1:1234"
			s.githubStart(record, req)
			if record.Code != 302 {
				t.Fatalf("full table rejected login: %d", record.Code)
			}
			a.mu.Lock()
			defer a.mu.Unlock()
			removed := max(expired, 1)
			if len(a.github.pending) != maxOAuthPending-removed+1 {
				t.Fatalf("unexpected pending count: %d", len(a.github.pending))
			}
			for i := 0; i < maxOAuthPending; i++ {
				_, kept := a.github.pending[fmt.Sprintf("attempt-%d", i)]
				if kept != (i >= removed) {
					t.Fatalf("wrong eviction for attempt %d: kept=%v", i, kept)
				}
			}
		})
	}
}

func TestGitHubPendingThrottlePreservesExistingAttempt(t *testing.T) {
	s, _, _ := testAdmin(t)
	cookie, _ := oauthStart(t, s)
	s.admin.mu.Lock()
	s.admin.github.tokens, s.admin.github.at = 0, time.Now()
	s.admin.mu.Unlock()
	req := httptest.NewRequest("GET", "http://"+s.Address()+"/api/admin/v1/auth/github", nil)
	req.AddCookie(cookie)
	record := httptest.NewRecorder()
	s.githubStart(record, req)
	if record.Code != 429 || record.Header().Get("Retry-After") != "3" {
		t.Fatalf("throttle response: status=%d retry=%q", record.Code, record.Header().Get("Retry-After"))
	}
	s.admin.mu.Lock()
	defer s.admin.mu.Unlock()
	if _, kept := s.admin.github.pending[tokenHash(cookie.Value)]; !kept || len(s.admin.github.pending) != 1 {
		t.Fatal("throttled login changed pending attempts")
	}
}

func TestGitHubStartBudgetPerDirectSource(t *testing.T) {
	s, _, _ := testAdmin(t)
	s.cfg.TrustedProxyCIDRs = []string{"203.0.113.0/24"}
	start := func(peer string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", "http://"+s.Address()+"/api/admin/v1/auth/github", nil)
		req.RemoteAddr = peer + ":1234"
		record := httptest.NewRecorder()
		s.githubStart(record, req)
		return record
	}
	refill := func() {
		s.admin.mu.Lock()
		s.admin.github.tokens, s.admin.github.at = 5, time.Now()
		s.admin.mu.Unlock()
	}
	for i := 0; i < oauthPeerBurst; i++ {
		if code := start("198.51.100.7").Code; code != 302 {
			t.Fatalf("direct start %d: %d", i+1, code)
		}
	}
	record := start("198.51.100.7")
	if record.Code != 429 || record.Header().Get("Retry-After") != "10" {
		t.Fatalf("direct source not throttled: status=%d retry=%q", record.Code, record.Header().Get("Retry-After"))
	}
	// The throttled request left the site-wide capacity for other sources.
	s.admin.mu.Lock()
	remaining := s.admin.github.tokens
	s.admin.mu.Unlock()
	if remaining < 5-oauthPeerBurst || start("198.51.100.8").Code != 302 {
		t.Fatalf("one source consumed the shared capacity: %.2f tokens left", remaining)
	}
	// Reverse proxies carry every visitor on one peer address; limiting each
	// visitor is their job, so only the site-wide capacity applies.
	for _, proxy := range []string{"127.0.0.1", "203.0.113.9"} {
		refill()
		for i := 0; i <= oauthPeerBurst; i++ {
			if code := start(proxy).Code; code != 302 {
				t.Fatalf("shared peer %s start %d: %d", proxy, i+1, code)
			}
		}
	}
}

func TestAdminSameOriginRejectsMissingCallback(t *testing.T) {
	s, _, _ := testAdmin(t)
	s.cfg.GitHubCallbackURL = ""
	record := httptest.NewRecorder()
	s.githubStart(record, httptest.NewRequest("GET", "http://"+s.Address()+"/api/admin/v1/auth/github", nil))
	if record.Code != 403 {
		t.Fatalf("missing callback tolerated: %d", record.Code)
	}
}

func TestAdminSameOriginNormalizesDefaultPorts(t *testing.T) {
	for _, tc := range []struct {
		name, callback, origin, host string
		want                         bool
	}{
		{"https omitted", "https://monitor.example.invalid:443", "https://monitor.example.invalid", "monitor.example.invalid", true},
		{"https explicit", "https://monitor.example.invalid", "https://monitor.example.invalid:443", "monitor.example.invalid:443", true},
		{"http omitted", "http://127.0.0.1:80", "http://127.0.0.1", "127.0.0.1", true},
		{"http explicit", "http://127.0.0.1", "http://127.0.0.1:80", "127.0.0.1:80", true},
		{"hostname case", "https://MONITOR.example.invalid:443", "https://monitor.example.invalid", "monitor.example.invalid", true},
		{"ipv6", "http://[::1]:80", "http://[::1]", "[::1]", true},
		{"unbracketed ipv6", "http://[::1]:80", "http://::1:80", "[::1]", false},
		{"bracketed domain", "https://monitor.example.invalid", "https://[monitor.example.invalid]", "monitor.example.invalid", false},
		{"custom port", "https://monitor.example.invalid:8443", "https://monitor.example.invalid:8443", "monitor.example.invalid:8443", true},
		{"wrong origin port", "https://monitor.example.invalid", "https://monitor.example.invalid:8443", "monitor.example.invalid", false},
		{"wrong host port", "https://monitor.example.invalid", "https://monitor.example.invalid", "monitor.example.invalid:8443", false},
		{"wrong host", "https://monitor.example.invalid", "https://monitor.example.invalid", "other.example.invalid", false},
		{"wrong scheme", "https://monitor.example.invalid", "http://monitor.example.invalid", "monitor.example.invalid", false},
		{"userinfo", "https://monitor.example.invalid", "https://user@monitor.example.invalid", "monitor.example.invalid", false},
		{"path", "https://monitor.example.invalid", "https://monitor.example.invalid/", "monitor.example.invalid", false},
		{"query", "https://monitor.example.invalid", "https://monitor.example.invalid?x=1", "monitor.example.invalid", false},
		{"empty query", "https://monitor.example.invalid", "https://monitor.example.invalid?", "monitor.example.invalid", false},
		{"fragment", "https://monitor.example.invalid", "https://monitor.example.invalid#x", "monitor.example.invalid", false},
		{"empty fragment", "https://monitor.example.invalid", "https://monitor.example.invalid#", "monitor.example.invalid", false},
		{"empty port", "https://monitor.example.invalid", "https://monitor.example.invalid:", "monitor.example.invalid", false},
		{"overflow port", "https://monitor.example.invalid", "https://monitor.example.invalid:65536", "monitor.example.invalid", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &Service{cfg: shared.MonitorConfig{GitHubCallbackURL: tc.callback + "/api/admin/v1/auth/github/callback"}}
			r := httptest.NewRequest(http.MethodPatch, "https://monitor.example.invalid/api/admin/v1/nodes/1/settings", nil)
			r.Host = tc.host
			r.Header.Set("Origin", tc.origin)
			r.Header.Set("Sec-Fetch-Site", "same-origin")
			if got := s.adminSameOrigin(r); got != tc.want {
				t.Fatalf("same origin = %v, want %v", got, tc.want)
			}
			r.Header.Add("Origin", tc.origin)
			if s.adminSameOrigin(r) {
				t.Fatal("multiple Origin headers accepted")
			}
		})
	}
}
