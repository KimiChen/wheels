package monitor

import (
	"fmt"
	"net/http"
	"strings"
	"time"

	flog "github.com/fatedier/frp/pkg/util/log"
)

// handleEnroll registers the calling machine as a new node. The caller proves
// itself with the installation key, which every machine of this region shares
// and which opens nothing else: the answer carries a token of the new node's
// own, and from then on the node is known, rotated and removed by that token.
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
	key, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	s.mu.Lock()
	want := s.enrollment.TokenSHA256
	s.mu.Unlock()
	if want == "" || !equalToken(tokenHash(key), want) {
		w.Header().Set("WWW-Authenticate", "Bearer")
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if !s.admit() {
		http.Error(w, "try later", http.StatusTooManyRequests)
		return
	}
	// The node logs in to the frps of this process, so both its port and its
	// token must be known before a node is created for nothing.
	frps := s.serverSnapshot.Load()
	if s.frpToken == "" || frps == nil || frps.BindPort == 0 {
		http.Error(w, "enrollment unavailable", http.StatusServiceUnavailable)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if r.ParseForm() != nil || len(r.PostForm) != 1 || len(r.PostForm["name"]) != 1 || !validName(r.PostForm.Get("name")) {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return
	}
	created, token, err := s.addNode(r.PostForm.Get("name"))
	if err != nil {
		controlError(w, r, err)
		return
	}
	// The name comes from the machine and stays out of the log.
	flog.Infof("frp-plus registered node %s with the installation key", created.ID)
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusCreated)
	fmt.Fprintf(w, "id=%s\ntoken=%s\nclient_id=node-%s\nfrp_port=%d\nfrp_token=%s\n", created.ID, token, created.ID, frps.BindPort, s.frpToken)
}
