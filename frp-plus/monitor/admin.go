package monitor

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/fatedier/frp/extension/frpmonitor/monitor/control"
	"github.com/fatedier/frp/extension/frpmonitor/shared"
)

const adminCookie = "frp_monitor_admin"
const adminTTL = 8 * time.Hour

type adminSession struct {
	CSRF      string    `json:"csrf_token"`
	ExpiresAt time.Time `json:"expires_at"`
	Login     string    `json:"login"`
}
type adminState struct {
	mu       sync.Mutex
	sessions map[string]adminSession
	github   *githubAuth
}

// crypto/rand never returns an error; it aborts the process if the system
// source of randomness fails.
func randomToken() string {
	data := make([]byte, 32)
	rand.Read(data)
	return base64.RawURLEncoding.EncodeToString(data)
}
func tokenHash(value string) string {
	digest := sha256.Sum256([]byte(value))
	return hex.EncodeToString(digest[:])
}
func equalToken(a, b string) bool { return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1 }

func (s *Service) session(r *http.Request) (adminSession, string, bool) {
	if s.admin == nil {
		return adminSession{}, "", false
	}
	cookie, err := r.Cookie(adminCookie)
	if err != nil || len(cookie.Value) != 43 {
		return adminSession{}, "", false
	}
	key := tokenHash(cookie.Value)
	s.admin.mu.Lock()
	defer s.admin.mu.Unlock()
	session, ok := s.admin.sessions[key]
	if !ok || !time.Now().Before(session.ExpiresAt) {
		delete(s.admin.sessions, key)
		return adminSession{}, "", false
	}
	return session, key, true
}
func adminJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
func methodNotAllowed(w http.ResponseWriter, methods ...string) {
	w.Header().Set("Allow", strings.Join(methods, ", "))
	w.WriteHeader(http.StatusMethodNotAllowed)
}
func decodeAdmin(w http.ResponseWriter, r *http.Request, target any) bool {
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || !strings.EqualFold(mediaType, "application/json") {
		http.Error(w, "application/json required", http.StatusUnsupportedMediaType)
		return false
	}
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1024*1024))
	if err != nil || shared.StrictJSON(data, target) != nil {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return false
	}
	return true
}
func (s *Service) handleAdmin(w http.ResponseWriter, r *http.Request) {
	publicHeaders(w)
	w.Header().Set("Referrer-Policy", "no-referrer")
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(5 * time.Second))
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(10 * time.Second))
	path := strings.TrimPrefix(r.URL.Path, "/api/admin/v1/")
	if path == "auth" {
		if r.Method != http.MethodGet {
			methodNotAllowed(w, http.MethodGet)
			return
		}
		adminJSON(w, 200, map[string]any{"provider": "github", "enabled": s.admin != nil})
		return
	}
	if s.admin == nil || path == "login" {
		http.NotFound(w, r)
		return
	}
	if path == "auth/github" {
		s.githubStart(w, r)
		return
	}
	if path == "auth/github/callback" {
		s.githubCallback(w, r)
		return
	}
	if !s.adminSameOrigin(r) {
		http.Error(w, "same origin required", http.StatusForbidden)
		return
	}
	session, key, ok := s.session(r)
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead && (!equalToken(r.Header.Get("X-CSRF-Token"), session.CSRF) || len(r.Header.Values("X-CSRF-Token")) != 1) {
		http.Error(w, "CSRF token required", http.StatusForbidden)
		return
	}
	if s.handleFRPAdmin(w, r, path) {
		return
	}
	switch path {
	case "session":
		if r.Method != http.MethodGet {
			methodNotAllowed(w, http.MethodGet)
			return
		}
		adminJSON(w, 200, session)
	case "logout":
		if r.Method != http.MethodPost {
			methodNotAllowed(w, http.MethodPost)
			return
		}
		s.admin.mu.Lock()
		delete(s.admin.sessions, key)
		s.admin.mu.Unlock()
		http.SetCookie(w, &http.Cookie{Name: adminCookie, Path: "/", MaxAge: -1, Secure: s.secureAdminCookie(r), HttpOnly: true, SameSite: http.SameSiteStrictMode})
		w.WriteHeader(204)
	case "enrollment":
		if r.Method != http.MethodPost {
			methodNotAllowed(w, http.MethodPost)
			return
		}
		s.rotateEnrollment(w, r)
	case "nodes":
		if r.Method == http.MethodGet {
			adminJSON(w, 200, s.adminSnapshot())
			return
		}
		if r.Method == http.MethodPost {
			s.createNode(w, r)
			return
		}
		methodNotAllowed(w, http.MethodGet, http.MethodPost)
	default:
		if strings.HasPrefix(path, "nodes/") {
			s.mutateNode(w, r, strings.TrimPrefix(path, "nodes/"))
			return
		}
		http.NotFound(w, r)
	}
}

type adminNode struct {
	ID              string                 `json:"id"`
	Name            string                 `json:"name"`
	Session         string                 `json:"session"`
	Freshness       string                 `json:"freshness"`
	LastSeen        *time.Time             `json:"last_seen"`
	MetricsAt       *time.Time             `json:"metrics_at"`
	IntervalSeconds int                    `json:"interval_seconds"`
	AccountingState string                 `json:"accounting_state"`
	Metrics         *PublicMetrics         `json:"metrics"`
	Facts           *shared.Facts          `json:"facts"`
	Network         shared.NetworkSnapshot `json:"network"`
	Settings        *nodeSettings          `json:"settings"`
	Billing         *nodeBilling           `json:"billing"`
	TrafficToday    *nodeToday             `json:"traffic_today"`
	TrafficPlan     *nodePlan              `json:"traffic_plan"`
}
type adminSnapshot struct {
	GeneratedAt      time.Time   `json:"generated_at"`
	Nodes            []adminNode `json:"nodes"`
	CredentialsState string      `json:"credentials_state"`
	// EnrollmentAt is when the installation key was generated, nil while none
	// exists. The key itself is shown once, in the answer that generates it.
	EnrollmentAt *time.Time            `json:"enrollment_at"`
	FRP          shared.ServerSnapshot `json:"frp"`
}

// adminSnapshot is built for every request and never cached: only signed-in
// administrators ask for it, once a second at most per open page, and a
// request right after a configuration change has to show that change.
func (s *Service) adminSnapshot() adminSnapshot {
	// Settings/revision and billing/usage must describe the same configuration.
	// Otherwise an editor could submit old calibrated usage with a newer revision.
	s.configMu.Lock()
	defer s.configMu.Unlock()
	now := time.Now()
	out := adminSnapshot{GeneratedAt: now.UTC(), CredentialsState: "ready"}
	if s.credentialError.Load() {
		out.CredentialsState = "degraded"
	}
	s.mu.Lock()
	if s.enrollment.TokenSHA256 != "" {
		at := time.UnixMilli(s.enrollment.CreatedAtMS).UTC()
		out.EnrollmentAt = &at
	}
	out.Nodes = make([]adminNode, 0, len(s.nodes))
	for _, n := range s.nodes {
		p := s.publicNode(n, now)
		row := adminNode{ID: p.ID, Name: p.Name, Session: p.Session, Freshness: p.Freshness, LastSeen: p.LastSeen, MetricsAt: p.MetricsAt, IntervalSeconds: p.IntervalSeconds, AccountingState: p.AccountingState, Metrics: p.Metrics, Facts: n.facts, Network: n.network, Billing: p.Billing, TrafficToday: p.TrafficToday, TrafficPlan: p.TrafficPlan}
		row.Settings = &nodeSettings{n.config.NodeConfig, n.config.ConfigRevision}
		out.Nodes = append(out.Nodes, row)
	}
	s.mu.Unlock()
	sort.Slice(out.Nodes, func(i, j int) bool { return nodeIDLess(out.Nodes[i].ID, out.Nodes[j].ID) })
	out.FRP = s.currentServerSnapshot(now)
	return out
}
func validName(name string) bool {
	return strings.TrimSpace(name) != "" && len(name) <= 128 && !strings.ContainsAny(name, "\x00\r\n")
}
func (s *Service) createNode(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Name string `json:"name"`
	}
	if !decodeAdmin(w, r, &input) {
		return
	}
	if !validName(input.Name) {
		http.Error(w, "invalid node", 400)
		return
	}
	created, token, err := s.addNode(input.Name)
	if err != nil {
		controlError(w, r, err)
		return
	}
	adminJSON(w, 201, map[string]string{"id": created.ID, "name": created.Name, "token": token})
}

// addNode creates a node with the default settings and a token of its own, and
// publishes it before returning. The token is returned once and stored nowhere.
func (s *Service) addNode(name string) (*control.Node, string, error) {
	token := randomToken()
	s.configMu.Lock()
	defer s.configMu.Unlock()
	created, err := s.control.CreateNode(s.ctx, control.DefaultNodeConfig(name), tokenHash(token))
	if err != nil {
		return nil, "", err
	}
	s.refreshCommitted()
	return created, token, nil
}

// rotateEnrollment generates the installation key, replacing the one before it.
func (s *Service) rotateEnrollment(w http.ResponseWriter, r *http.Request) {
	token := randomToken()
	err := func() error {
		s.configMu.Lock()
		defer s.configMu.Unlock()
		if err := s.control.SetEnrollment(s.ctx, tokenHash(token)); err != nil {
			return err
		}
		s.refreshCommitted()
		return nil
	}()
	if err != nil {
		controlError(w, r, err)
		return
	}
	adminJSON(w, 200, map[string]string{"token": token})
}
func (s *Service) mutateNode(w http.ResponseWriter, r *http.Request, path string) {
	parts := strings.Split(path, "/")
	if len(parts) > 2 || !validNodeID(parts[0]) {
		http.NotFound(w, r)
		return
	}
	id := parts[0]
	action := ""
	if len(parts) == 2 {
		action = parts[1]
	}
	if action == "settings" || action == "reset-traffic" {
		s.updateSettings(w, r, id, action == "reset-traffic")
		return
	}
	var methods []string
	switch action {
	case "":
		methods = []string{http.MethodDelete}
	case "rotate":
		methods = []string{http.MethodPost}
	default:
		http.NotFound(w, r)
		return
	}
	if !(action == "" && r.Method == http.MethodDelete || action == "rotate" && r.Method == http.MethodPost) {
		methodNotAllowed(w, methods...)
		return
	}
	var token string
	if action == "rotate" {
		token = randomToken()
	}
	var err error
	err = func() error {
		s.configMu.Lock()
		defer s.configMu.Unlock()
		switch action {
		case "":
			err = s.control.DeleteNode(s.ctx, id)
		case "rotate":
			err = s.control.RotateToken(s.ctx, id, tokenHash(token))
		}
		if err != nil {
			return err
		}
		s.refreshCommitted()
		return nil
	}()
	if err != nil {
		controlError(w, r, err)
		return
	}
	if action == "rotate" {
		adminJSON(w, 200, map[string]string{"id": id, "token": token})
		return
	}
	w.WriteHeader(204)
}

func (s *Service) serverLoop() {
	defer s.wg.Done()
	if s.serverProvider == nil {
		return
	}
	update := func() {
		defer func() {
			if recover() != nil {
				s.serverSnapshot.Store(&shared.ServerSnapshot{})
			}
		}()
		previous := s.serverSnapshot.Load()
		v := summarizeServer(s.serverProvider(), previous)
		s.serverSnapshot.Store(&v)
		s.recordFRPSTotals(v, previous)
	}
	update()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-ticker.C:
			update()
		}
	}
}

// A delayed sampler cannot keep an old ready registry looking current forever.
// Sampling remains synchronous and bounded to one worker; callers never wait on
// the provider and no timeout goroutine is created per tick.
func (s *Service) currentServerSnapshot(now time.Time) shared.ServerSnapshot {
	cached := s.serverSnapshot.Load()
	if cached == nil {
		return shared.ServerSnapshot{State: "unavailable"}
	}
	copy := *cached
	age := now.Sub(copy.GeneratedAt)
	if copy.GeneratedAt.IsZero() || age > 5*time.Second || age < -5*time.Second {
		copy.State = "unavailable"
		copy.Totals = shared.ServerTotals{}
		copy.Clients = nil
		copy.Proxies = nil
	}
	return copy
}
