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
	"sync"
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
func TestAdminSessionExpiryAndSecureCookie(t *testing.T) {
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
}
func TestGitHubRejectsBadAttemptAndNonAdmin(t *testing.T) {
	s, _, _ := testAdmin(t)
	cookie, state := oauthStart(t, s)
	if res := oauthCallback(t, s, nil, state); res.Header.Get("Location") != "/admin/?auth_error=failed" {
		t.Fatal("missing browser state accepted")
	}
	// The first character always carries bits of the sealed value.
	altered := "A" + cookie.Value[1:]
	if cookie.Value[0] == 'A' {
		altered = "B" + cookie.Value[1:]
	}
	// Any other key, such as the one a restarted process draws, is foreign.
	otherKey, err := newOAuthSeal()
	if err != nil {
		t.Fatal(err)
	}
	attempt := oauthAttempt{State: state, Verifier: "synthetic-verifier", Expires: time.Now().Add(time.Minute).Unix()}
	foreign := (&githubAuth{seal: otherKey}).sealAttempt(attempt)
	attempt.Expires = time.Now().Add(-time.Second).Unix()
	expired := s.admin.github.sealAttempt(attempt)
	for name, value := range map[string]string{"foreign": foreign, "altered": altered, "expired": expired} {
		if res := oauthCallback(t, s, &http.Cookie{Name: oauthCookie, Value: value}, state); res.Header.Get("Location") != "/admin/?auth_error=failed" {
			t.Fatalf("%s OAuth cookie accepted", name)
		}
	}
	_, otherState := oauthStart(t, s)
	if res := oauthCallback(t, s, cookie, otherState); res.Header.Get("Location") != "/admin/?auth_error=failed" {
		t.Fatal("state of another attempt accepted")
	}
	if res := oauthCallback(t, s, cookie, state); res.Header.Get("Location") != "/admin/" {
		t.Fatal("valid state rejected")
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

func TestGitHubCallbackBoundsOutboundExchanges(t *testing.T) {
	s, _, _ := testAdmin(t)
	fixture := s.admin.github.client.Transport
	entered, release := make(chan struct{}, maxOAuthExchanges+1), make(chan struct{})
	free := sync.OnceFunc(func() { close(release) })
	defer free()
	// Hold every token exchange open, as a slow GitHub would.
	s.admin.github.client = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodPost {
			entered <- struct{}{}
			<-release
		}
		return fixture.RoundTrip(r)
	})}
	held := make(chan string, maxOAuthExchanges)
	for i := 0; i < maxOAuthExchanges; i++ {
		cookie, state := oauthStart(t, s)
		go func() {
			req := httptest.NewRequest("GET", "/api/admin/v1/auth/github/callback?code=synthetic-code&state="+state, nil)
			req.AddCookie(cookie)
			record := httptest.NewRecorder()
			s.githubCallback(record, req)
			held <- record.Header().Get("Location")
		}()
		select {
		case <-entered:
		case location := <-held:
			t.Fatalf("callback %d ended before reaching GitHub: %s", i+1, location)
		}
	}
	// oauthCallback gives up after a second, so a callback that queued behind
	// the held exchanges, or started one more, fails the test instead.
	cookie, state := oauthStart(t, s)
	if res := oauthCallback(t, s, cookie, state); res.Header.Get("Location") != "/admin/?auth_error=failed" {
		t.Fatal("callback accepted beyond the outbound limit")
	}
	free()
	for i := 0; i < maxOAuthExchanges; i++ {
		if location := <-held; location != "/admin/" {
			t.Fatalf("held callback: %s", location)
		}
	}
	// Finished exchanges give their slots back.
	cookie, state = oauthStart(t, s)
	if res := oauthCallback(t, s, cookie, state); res.Header.Get("Location") != "/admin/" {
		t.Fatal("exchange slots not returned")
	}
}

func TestGitHubOnlyAndUnconfiguredAdmin(t *testing.T) {
	s, _ := testMonitor(t)
	expectStatus(t, adminRequest(t, s, "GET", "/api/admin/v1/auth", "", nil, "", nil), 200)
	expectStatus(t, adminRequest(t, s, "POST", "/api/admin/v1/login", `{"token":"anything"}`, nil, "", nil), 404)
	expectStatus(t, adminRequest(t, s, "GET", "/api/admin/v1/auth/github", "", nil, "", nil), 404)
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
