package monitor

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/fatedier/frp/extension/frpmonitor/monitor/control"
	"github.com/fatedier/frp/extension/frpmonitor/shared"
	flog "github.com/fatedier/frp/pkg/util/log"
)

// reinstallKeyLifetime bounds how long a generated reinstall command works.
// The key takes over an existing node, so an unused one must not stay valid in
// a shell history or a chat.
const reinstallKeyLifetime = time.Hour

// handleEnroll registers the calling machine. The key it presents decides as
// what: the installation key, which every machine of one region shares, makes it
// a new node of that region; a reinstall key makes it the one node the key was
// generated for. The relays share an installation key of their own. No key opens
// anything else. The answer carries a token of the node's own, and from then on
// the node is known, rotated and removed by it.
//
// The install script talks to this endpoint with curl and sed, so the request
// is a form and the answer is one name=value per line.
func (s *Service) handleEnroll(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		methodNotAllowed(w, http.MethodPost)
		return
	}
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(5 * time.Second))
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(10 * time.Second))
	// As for an agent session: a control store failure answers 503, a wrong key
	// 401, and only a caller holding the key counts against the rate limit.
	if s.credentialError.Load() {
		http.Error(w, "control unavailable", http.StatusServiceUnavailable)
		return
	}
	unauthorized := func() {
		w.Header().Set("WWW-Authenticate", "Bearer")
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	}
	key, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	hash := tokenHash(key)
	s.mu.Lock()
	region, known := "", false
	node := s.reinstallTarget(hash)
	if reinstalled := s.nodes[node]; reinstalled != nil {
		region, known = reinstalled.config.Region, true
	}
	for id, key := range s.enrollment {
		if equalToken(hash, key.TokenSHA256) {
			region, known = id, true
		}
	}
	s.mu.Unlock()
	reinstall := node != ""
	if !known {
		unauthorized()
		return
	}
	if !s.admit() {
		http.Error(w, "try later", http.StatusTooManyRequests)
		return
	}
	// The node signs in to the frps of its region, so the region must still be
	// configured before a node is created, or a key spent, for nothing. A relay
	// signs in to none.
	frps, ok := s.regionConfig(region)
	if !ok && region != shared.RelayRegion {
		http.Error(w, "the region is not configured", http.StatusServiceUnavailable)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if r.ParseForm() != nil || len(r.PostForm) != 1 || len(r.PostForm["name"]) != 1 || !validName(r.PostForm.Get("name")) {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return
	}
	var id, token string
	var err error
	if reinstall {
		// The node keeps the name it has: an administrator may have changed it.
		id, token, err = s.reinstallNode(hash)
	} else {
		id, token, err = s.addNode(region, r.PostForm.Get("name"))
	}
	if errors.Is(err, control.ErrNotFound) {
		// The reinstall key was spent, replaced or dropped since the check above.
		unauthorized()
		return
	}
	if err != nil {
		controlError(w, r, err)
		return
	}
	// The name comes from the machine and stays out of the log.
	if reinstall {
		flog.Infof("registered node %s of region %s again with its reinstall key", id, region)
	} else {
		flog.Infof("registered node %s with the installation key of region %s", id, region)
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusCreated)
	fmt.Fprintf(w, "id=%s\ntoken=%s\n", id, token)
	// Without these lines the script sets up a relay.
	if region != shared.RelayRegion {
		fmt.Fprintf(w, "client_id=node-%s\nfrp_addr=%s\nfrp_port=%d\nfrp_token=%s\n", id, frps.ServerAddr, frps.ServerPort, frps.Token)
	}
}

func (s *Service) regionConfig(id string) (shared.RegionConfig, bool) {
	for _, r := range s.cfg.Regions {
		if r.ID == id {
			return r, true
		}
	}
	return shared.RegionConfig{}, false
}

// createReinstallKey generates the key of one node's reinstall command and
// replaces the one before it. Nothing else changes yet: a node that is still
// running keeps its session until a machine registers with the key.
//
// The key is kept in memory only. It is short-lived, and after a restart of the
// monitor the administrator generates another.
func (s *Service) createReinstallKey(w http.ResponseWriter, r *http.Request, id string) {
	if r.Method != http.MethodPost {
		methodNotAllowed(w, http.MethodPost)
		return
	}
	// Without the control store the node list is empty, which is no 404.
	if s.credentialError.Load() {
		http.Error(w, "control unavailable", http.StatusServiceUnavailable)
		return
	}
	token, until := randomToken(), time.Now().Add(reinstallKeyLifetime)
	s.mu.Lock()
	n := s.nodes[id]
	if n != nil {
		n.reinstallSHA256, n.reinstallUntil = tokenHash(token), until
	}
	s.mu.Unlock()
	if n == nil {
		http.NotFound(w, r)
		return
	}
	adminJSON(w, 200, map[string]any{"id": id, "token": token, "expires_at": until.UTC()})
}

// reinstallTarget returns the ID of the node whose valid reinstall key has this
// digest, or "" when there is none. Caller holds mu.
func (s *Service) reinstallTarget(hash string) string {
	now := time.Now()
	for id, n := range s.nodes {
		if n.reinstallSHA256 != "" && now.Before(n.reinstallUntil) && equalToken(hash, n.reinstallSHA256) {
			return id
		}
	}
	return ""
}

// reinstallNode gives the node its reinstall key belongs to a new token and
// leaves its settings, traffic account and history alone. The token change also
// spends the key and closes the session of the previous installation
// (applyNodes). configMu is held from the lookup to the publication, so of two
// machines presenting the same key only the first gets the node; the other
// finds none and gets ErrNotFound.
func (s *Service) reinstallNode(hash string) (string, string, error) {
	token := randomToken()
	s.configMu.Lock()
	defer s.configMu.Unlock()
	s.mu.Lock()
	id := s.reinstallTarget(hash)
	s.mu.Unlock()
	if id == "" {
		return "", "", control.ErrNotFound
	}
	if err := s.control.RotateToken(s.ctx, id, tokenHash(token)); err != nil {
		return "", "", err
	}
	s.refreshCommitted()
	return id, token, nil
}
