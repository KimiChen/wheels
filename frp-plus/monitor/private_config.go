package monitor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"time"
	"unicode/utf8"
)

// strictJSON decodes exactly one JSON value into target. Unknown fields,
// trailing data and invalid UTF-8 are rejected; everything else follows
// encoding/json, which is enough for a body sent by a signed-in administrator.
func strictJSON(data []byte, target any) error {
	if !utf8.Valid(data) {
		return errors.New("invalid JSON")
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(target); err != nil {
		return err
	}
	if _, err := d.Token(); err != io.EOF {
		return errors.New("trailing JSON")
	}
	return nil
}

// readPrivate reads a secret file once at startup. The mode check is a
// deployment self-check: a secret that group or others can read is a mistake.
func readPrivate(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, errors.New("private file unavailable")
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || info.Mode().Perm() != 0600 {
		return nil, errors.New("private file unavailable")
	}
	data, err := io.ReadAll(io.LimitReader(f, 1024*1024+1))
	if err != nil || len(data) > 1024*1024 {
		return nil, errors.New("private file too large")
	}
	return data, nil
}

// Caller holds configMu. An unchanged credential preserves the latest snapshot;
// token rotation clears it and closes every socket, including pending hellos.
func (s *Service) applyCredentials(creds []credential) {
	s.mu.Lock()
	next := make(map[string]*node, len(creds))
	for _, c := range creds {
		n := s.nodes[c.AgentID]
		if n == nil || n.credential.TokenSHA256 != c.TokenSHA256 {
			n = &node{}
		}
		n.credential = c
		next[c.AgentID] = n
	}
	for conn, grant := range s.connections {
		if n := next[grant.AgentID]; n == nil || n.credential.TokenSHA256 != grant.TokenSHA256 {
			_ = conn.Close()
		}
	}
	s.nodes = next
	s.mu.Unlock()
	s.credentialError.Store(false)
	s.invalidateAdminSnapshot()
	// Remove stale cached public rows immediately when authorization is revoked.
	s.publishSnapshot(time.Now())
}
func (s *Service) reloadCredentials() {
	ctx, cancel := context.WithTimeout(s.ctx, 2*time.Second)
	defer cancel()
	if s.refreshNodes(ctx) != nil {
		s.credentialError.Store(true)
		s.invalidateAdminSnapshot()
	}
}
