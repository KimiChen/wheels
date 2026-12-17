package monitor

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/fatedier/frp/extension/frpmonitor/shared"
)

const oauthCookie = "frp_monitor_oauth"
const oauthTTL = 10 * time.Minute

// Exchanging a code makes this process call GitHub. That many calls may run at
// once; a callback beyond them fails at once instead of queueing. Limiting each
// source is the reverse proxy's job.
const maxOAuthExchanges = 4

// oauthAttempt is one login in progress. It exists only inside the browser's
// OAuth cookie, sealed so the browser can neither read the verifier nor move
// the expiry; nothing is kept here between start and callback.
type oauthAttempt struct {
	State    string `json:"state"`
	Verifier string `json:"verifier"`
	Expires  int64  `json:"expires"`
}

type githubAuth struct {
	clientID, secret, callback string
	allowed                    map[int64]bool
	client                     *http.Client
	// seal's key is drawn at startup and never leaves memory, so a restart
	// voids the logins still in progress.
	seal      cipher.AEAD
	exchanges chan struct{}
}

func newOAuthSeal() (cipher.AEAD, error) {
	key := make([]byte, 32)
	// crypto/rand aborts the process instead of returning an error.
	rand.Read(key)
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(block)
}

func (g *githubAuth) sealAttempt(attempt oauthAttempt) string {
	// Two strings and an integer always encode.
	data, _ := json.Marshal(attempt)
	return base64.RawURLEncoding.EncodeToString(g.seal.Seal(nil, nil, data, nil))
}

// openAttempt accepts only a value this process sealed and that has not expired.
func (g *githubAuth) openAttempt(value string, now time.Time) (oauthAttempt, bool) {
	var attempt oauthAttempt
	sealed, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil {
		return attempt, false
	}
	data, err := g.seal.Open(nil, nil, sealed, nil)
	if err != nil || json.Unmarshal(data, &attempt) != nil || now.Unix() >= attempt.Expires {
		return oauthAttempt{}, false
	}
	return attempt, true
}

func newAdmin(cfg shared.MonitorConfig) (*adminState, error) {
	if cfg.GitHubClientID == "" {
		return nil, nil
	}
	data, err := readPrivate(cfg.GitHubClientSecretFile)
	if err != nil {
		return nil, errors.New("GitHub client secret unavailable")
	}
	secret := strings.TrimSpace(string(data))
	if len(secret) < 8 || len(secret) > 256 || strings.ContainsAny(secret, "\x00\r\n\t ") {
		return nil, errors.New("invalid GitHub client secret")
	}
	seal, err := newOAuthSeal()
	if err != nil {
		return nil, errors.New("OAuth cookie key unavailable")
	}
	g := &githubAuth{clientID: cfg.GitHubClientID, secret: secret, callback: cfg.GitHubCallbackURL, allowed: map[int64]bool{}, seal: seal, exchanges: make(chan struct{}, maxOAuthExchanges), client: &http.Client{Timeout: 8 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	for _, id := range cfg.GitHubAdminIDs {
		g.allowed[id] = true
	}
	return &adminState{sessions: map[string]adminSession{}, github: g}, nil
}

func (s *Service) reloadAdmin() {
	if s.admin == nil {
		return
	}
	s.admin.mu.Lock()
	defer s.admin.mu.Unlock()
	now := time.Now()
	for id, session := range s.admin.sessions {
		if !now.Before(session.ExpiresAt) {
			delete(s.admin.sessions, id)
		}
	}
}

func (s *Service) secureAdminCookie(r *http.Request) bool {
	return r.TLS != nil || strings.HasPrefix(s.cfg.GitHubCallbackURL, "https://")
}
func (s *Service) adminSameOrigin(r *http.Request) bool {
	// newAdmin only exists once the four OAuth settings passed validation, so
	// the callback URL is never empty here; reject explicitly rather than
	// falling back to a weaker host comparison.
	if s.cfg.GitHubCallbackURL == "" {
		return false
	}
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" && site != "none" {
		return false
	}
	origins := r.Header.Values("Origin")
	if len(origins) == 0 {
		return true
	}
	if len(origins) != 1 {
		return false
	}
	callback, err := url.Parse(s.cfg.GitHubCallbackURL)
	if err != nil {
		return false
	}
	origin, err := url.Parse(origins[0])
	if err != nil || origin.User != nil || origin.Opaque != "" || origin.Path != "" || origin.RawQuery != "" || origin.ForceQuery || origin.Fragment != "" || strings.Contains(origins[0], "#") {
		return false
	}
	expected, ok := originAuthority(callback.Scheme, callback.Host)
	actual, valid := originAuthority(origin.Scheme, origin.Host)
	host, hostValid := originAuthority(callback.Scheme, r.Host)
	return ok && valid && hostValid && origin.Scheme == callback.Scheme && actual == expected && host == expected
}

// Browsers omit default ports from Origin. Compare effective ports while still
// requiring the request Host and the complete Origin authority to match.
func originAuthority(scheme, authority string) (string, bool) {
	if scheme != "http" && scheme != "https" || authority == "" || strings.ContainsAny(authority, "/?#@\\") {
		return "", false
	}
	u, err := url.Parse(scheme + "://" + authority)
	if err != nil || u.Host != authority || u.Hostname() == "" || u.User != nil {
		return "", false
	}
	if strings.HasPrefix(authority, "[") {
		if !strings.Contains(u.Hostname(), ":") || net.ParseIP(u.Hostname()) == nil {
			return "", false
		}
	} else if strings.Contains(u.Hostname(), ":") {
		return "", false
	}
	port := 80
	if scheme == "https" {
		port = 443
	}
	if value := u.Port(); value != "" {
		port, err = strconv.Atoi(value)
		if err != nil || port < 1 || port > 65535 {
			return "", false
		}
	} else if strings.HasSuffix(authority, ":") {
		return "", false
	}
	return net.JoinHostPort(strings.ToLower(u.Hostname()), strconv.Itoa(port)), true
}

func (s *Service) githubStart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		methodNotAllowed(w, http.MethodGet)
		return
	}
	if !s.adminSameOrigin(r) {
		http.Error(w, "same origin required", 403)
		return
	}
	state, err := randomToken()
	if err != nil {
		http.Error(w, "unavailable", 503)
		return
	}
	verifier, err := randomToken()
	if err != nil {
		http.Error(w, "unavailable", 503)
		return
	}
	g := s.admin.github
	hash := sha256.Sum256([]byte(verifier))
	query := url.Values{"client_id": {g.clientID}, "redirect_uri": {g.callback}, "state": {state}, "code_challenge": {base64.RawURLEncoding.EncodeToString(hash[:])}, "code_challenge_method": {"S256"}, "allow_signup": {"false"}, "scope": {""}}
	sealed := g.sealAttempt(oauthAttempt{State: state, Verifier: verifier, Expires: time.Now().Add(oauthTTL).Unix()})
	http.SetCookie(w, &http.Cookie{Name: oauthCookie, Value: sealed, Path: "/api/admin/v1/auth/github", MaxAge: int(oauthTTL.Seconds()), HttpOnly: true, Secure: s.secureAdminCookie(r), SameSite: http.SameSiteLaxMode})
	http.Redirect(w, r, "https://github.com/login/oauth/authorize?"+query.Encode(), http.StatusFound)
}

func (s *Service) githubCallback(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		methodNotAllowed(w, http.MethodGet)
		return
	}
	fail := func(kind string) { http.Redirect(w, r, "/admin/?auth_error="+kind, http.StatusSeeOther) }
	g := s.admin.github
	q := r.URL.Query()
	cookie, err := r.Cookie(oauthCookie)
	if err != nil || len(q["state"]) != 1 {
		fail("failed")
		return
	}
	// The cookie is the only record of the attempt. A GitHub code can be
	// redeemed once, which is what stops a replay of the same cookie and state.
	attempt, ok := g.openAttempt(cookie.Value, time.Now())
	if !ok || !equalToken(attempt.State, q.Get("state")) {
		fail("failed")
		return
	}
	http.SetCookie(w, &http.Cookie{Name: oauthCookie, Path: "/api/admin/v1/auth/github", MaxAge: -1, HttpOnly: true, Secure: s.secureAdminCookie(r), SameSite: http.SameSiteLaxMode})
	if q.Get("error") != "" {
		fail("access_denied")
		return
	}
	code := q.Get("code")
	if len(q["code"]) != 1 || len(code) < 1 || len(code) > 512 || strings.ContainsAny(code, "\x00\r\n") {
		fail("failed")
		return
	}
	select {
	case g.exchanges <- struct{}{}:
		defer func() { <-g.exchanges }()
	default:
		fail("failed")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	id, login, err := g.identity(ctx, code, attempt.Verifier)
	if err != nil {
		fail("failed")
		return
	}
	if !g.allowed[id] {
		fail("access_denied")
		return
	}
	if err = s.createAdminSession(w, r, login); err != nil {
		fail("failed")
		return
	}
	http.Redirect(w, r, "/admin/", http.StatusSeeOther)
}

func (g *githubAuth) identity(ctx context.Context, code, verifier string) (int64, string, error) {
	invalid := errors.New("GitHub authentication failed")
	values := url.Values{"client_id": {g.clientID}, "client_secret": {g.secret}, "code": {code}, "redirect_uri": {g.callback}, "code_verifier": {verifier}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://github.com/login/oauth/access_token", strings.NewReader(values.Encode()))
	if err != nil {
		return 0, "", invalid
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "frp-plus/"+shared.Version)
	var token struct {
		AccessToken string `json:"access_token"`
		TokenType   string `json:"token_type"`
		Error       string `json:"error"`
	}
	if err = g.readJSON(req, &token); err != nil || token.Error != "" || token.AccessToken == "" || len(token.AccessToken) > 4096 || strings.ContainsAny(token.AccessToken, "\x00\r\n\t ") || !strings.EqualFold(token.TokenType, "bearer") {
		return 0, "", invalid
	}
	req, err = http.NewRequestWithContext(ctx, http.MethodGet, "https://api.github.com/user", nil)
	if err != nil {
		return 0, "", invalid
	}
	req.Header.Set("Authorization", "Bearer "+token.AccessToken)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "frp-plus/"+shared.Version)
	var user struct {
		Login string `json:"login"`
		ID    int64  `json:"id"`
		Type  string `json:"type"`
	}
	if g.readJSON(req, &user) != nil || user.ID <= 0 || user.Type != "User" || len(user.Login) < 1 || len(user.Login) > 39 {
		return 0, "", invalid
	}
	return user.ID, user.Login, nil
}
func (g *githubAuth) readJSON(req *http.Request, target any) error {
	res, err := g.client.Do(req)
	if err != nil {
		return errors.New("GitHub unavailable")
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return errors.New("GitHub unavailable")
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, 65537))
	if err != nil || len(data) > 65536 {
		return errors.New("invalid GitHub response")
	}
	return json.Unmarshal(data, target)
}
func (s *Service) createAdminSession(w http.ResponseWriter, r *http.Request, login string) error {
	token, err := randomToken()
	if err != nil {
		return err
	}
	csrf, err := randomToken()
	if err != nil {
		return err
	}
	now := time.Now()
	a := s.admin
	a.mu.Lock()
	defer a.mu.Unlock()
	for key, session := range a.sessions {
		if !now.Before(session.ExpiresAt) {
			delete(a.sessions, key)
		}
	}
	if old, e := r.Cookie(adminCookie); e == nil {
		delete(a.sessions, tokenHash(old.Value))
	}
	if len(a.sessions) >= 64 {
		return errors.New("session limit")
	}
	session := adminSession{CSRF: csrf, ExpiresAt: now.Add(adminTTL), Login: login}
	a.sessions[tokenHash(token)] = session
	http.SetCookie(w, &http.Cookie{Name: adminCookie, Value: token, Path: "/", Expires: session.ExpiresAt, MaxAge: int(adminTTL.Seconds()), HttpOnly: true, Secure: s.secureAdminCookie(r), SameSite: http.SameSiteStrictMode})
	return nil
}
