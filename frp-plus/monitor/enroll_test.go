package monitor

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fatedier/frp/extension/frpmonitor/shared"
	"github.com/gorilla/websocket"
)

// enroll sends what the install script sends and splits the answer the way the
// script does: one name=value per line, cut at the first "=".
func enroll(t *testing.T, s *Service, key, form string) (int, map[string]string) {
	t.Helper()
	r, err := http.NewRequest(http.MethodPost, "http://"+s.Address()+"/agent/v1/enroll", strings.NewReader(form))
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if key != "" {
		r.Header.Set("Authorization", "Bearer "+key)
	}
	response, err := (&http.Client{Timeout: 3 * time.Second}).Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	data, _ := io.ReadAll(response.Body)
	fields := map[string]string{}
	for _, line := range strings.Split(string(data), "\n") {
		if name, value, found := strings.Cut(line, "="); found {
			fields[name] = value
		}
	}
	return response.StatusCode, fields
}

// installationKey generates a key the way the admin page does.
func installationKey(t *testing.T, s *Service, cookie *http.Cookie, csrf string) string {
	t.Helper()
	response := adminRequest(t, s, "POST", "/api/admin/v1/enrollment", "", cookie, csrf, nil)
	expectStatus(t, response, 200)
	var answer map[string]string
	if err := json.NewDecoder(response.Body).Decode(&answer); err != nil || len(answer["token"]) != 43 {
		t.Fatal("no installation key:", answer, err)
	}
	return answer["token"]
}

// refused reports whether the monitor turns away an agent session with token.
func refused(s *Service, token string) bool {
	c, r, err := websocket.DefaultDialer.Dial("ws://"+s.Address()+"/agent/v1/ws", http.Header{"Authorization": []string{"Bearer " + token}})
	if c != nil {
		c.Close()
	}
	if r != nil {
		r.Body.Close()
	}
	return err != nil && r != nil && r.StatusCode == 401
}

// withFRPS gives the monitor what it has inside a running frps: the port the
// provider reports and the token read from frpTokenFile at start.
func withFRPS(s *Service) {
	s.frpToken = "frp secret=with/signs"
	s.serverSnapshot.Store(&shared.ServerSnapshot{BindPort: 9737})
}

func TestInstallationKeyRegistersNodesWithTheirOwnTokens(t *testing.T) {
	s, _, admin := testAdmin(t)
	withFRPS(s)
	cookie, session := login(t, s, admin)
	form := url.Values{"name": {"host-a.example.invalid"}}.Encode()

	// Nothing registers before a key exists, with or without a guess.
	for _, key := range []string{"", randomToken()} {
		if status, _ := enroll(t, s, key, form); status != 401 {
			t.Fatalf("registered without a key: %d", status)
		}
	}
	expectStatus(t, adminRequest(t, s, "POST", "/api/admin/v1/enrollment", "", cookie, "", nil), 403)
	expectStatus(t, adminRequest(t, s, "GET", "/api/admin/v1/enrollment", "", cookie, "", nil), 405)
	key := installationKey(t, s, cookie, session.CSRF)

	status, first := enroll(t, s, key, form)
	if status != 201 || first["id"] != "2" || first["client_id"] != "node-2" || first["frp_port"] != "9737" || first["frp_token"] != "frp secret=with/signs" || len(first["token"]) != 43 {
		t.Fatalf("first registration: %d %v", status, first)
	}
	status, second := enroll(t, s, key, url.Values{"name": {"主机 乙"}}.Encode())
	if status != 201 || second["id"] != "3" || second["token"] == first["token"] {
		t.Fatalf("second registration: %d %v", status, second)
	}
	// Each token opens a session for its own node, at once.
	dial(t, s, first["token"])
	dial(t, s, second["token"])
	nodes, err := s.control.Nodes(context.Background())
	if err != nil || len(nodes) != 3 || nodes[1].Name != "host-a.example.invalid" || nodes[2].Name != "主机 乙" || !nodes[1].IsPublic {
		t.Fatal("registered nodes are not stored as sent:", nodes, err)
	}
	// The installation key is no node token, and a node token registers nothing.
	if !refused(s, key) {
		t.Fatal("the installation key opened an agent session")
	}
	if status, _ = enroll(t, s, first["token"], form); status != 401 {
		t.Fatalf("a node token registered a node: %d", status)
	}

	// Removing one node leaves the other and the key alone.
	expectStatus(t, adminRequest(t, s, "DELETE", "/api/admin/v1/nodes/2", "", cookie, session.CSRF, nil), 204)
	if !refused(s, first["token"]) {
		t.Fatal("a removed node still connects")
	}
	dial(t, s, second["token"])

	// A new key ends the old one; the node registered with the old one stays.
	replacement := installationKey(t, s, cookie, session.CSRF)
	if status, _ = enroll(t, s, key, form); status != 401 {
		t.Fatalf("the replaced key still registers: %d", status)
	}
	if status, _ = enroll(t, s, replacement, form); status != 201 {
		t.Fatalf("the new key does not register: %d", status)
	}
	dial(t, s, second["token"])

	// Only digests are stored, and the admin snapshot shows the time alone.
	stored, _ := os.ReadFile(s.cfg.DatabaseFile)
	wal, _ := os.ReadFile(s.cfg.DatabaseFile + "-wal")
	snapshot := adminRequest(t, s, "GET", "/api/admin/v1/nodes", "", cookie, "", nil)
	body, _ := io.ReadAll(snapshot.Body)
	for _, secret := range []string{key, replacement, first["token"], second["token"], "frp secret"} {
		if strings.Contains(string(stored)+string(wal)+string(body), secret) {
			t.Fatalf("%q is stored or shown to the admin page", secret)
		}
	}
	if !strings.Contains(string(body), `"enrollment_at":"20`) {
		t.Fatal("the admin snapshot does not say when the key was generated")
	}
}

func TestEnrollmentRefusesWhatItCannotComplete(t *testing.T) {
	s, _, admin := testAdmin(t)
	cookie, session := login(t, s, admin)
	key := installationKey(t, s, cookie, session.CSRF)
	form := url.Values{"name": {"host"}}.Encode()
	count := func() int {
		nodes, err := s.control.Nodes(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		return len(nodes)
	}

	// Without the port and token of frps the answer would be useless to the
	// node, so no node is created for it.
	if status, _ := enroll(t, s, key, form); status != 503 {
		t.Fatalf("registered without FRP access: %d", status)
	}
	withFRPS(s)
	for name, body := range map[string]string{
		"no name":       "",
		"empty name":    "name=",
		"two names":     "name=a&name=b",
		"another field": "name=a&public=0",
		"line break":    "name=a%0Ab",
		"too long":      "name=" + strings.Repeat("a", 129),
		"oversized":     "name=" + strings.Repeat("a", 5000),
	} {
		if status, _ := enroll(t, s, key, body); status != 400 {
			t.Fatalf("%s: status %d", name, status)
		}
	}
	request, _ := http.NewRequest(http.MethodGet, "http://"+s.Address()+"/agent/v1/enroll", nil)
	request.Header.Set("Authorization", "Bearer "+key)
	response, err := http.DefaultClient.Do(request)
	if err != nil || response.StatusCode != 405 {
		t.Fatal("GET is not refused:", response, err)
	}
	response.Body.Close()
	if count() != 1 {
		t.Fatal("a refused registration created a node")
	}
	s.invalidateCredentials()
	if status, _ := enroll(t, s, key, form); status != 503 {
		t.Fatalf("registered while the control store is unavailable: %d", status)
	}
}

func TestFRPTokenFileIsReadAtStart(t *testing.T) {
	for name, tc := range map[string]struct {
		content string
		mode    os.FileMode
		want    string
	}{
		"trimmed":     {"  frp-token\n", 0600, "frp-token"},
		"empty":       {"\n", 0600, ""},
		"two lines":   {"a\nb\n", 0600, ""},
		"world read":  {"frp-token\n", 0644, ""},
		"not written": {"", 0, ""},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := testControlConfig(t, "node", randomToken())
			cfg.FRPTokenFile = filepath.Join(filepath.Dir(cfg.DatabaseFile), "frp.token")
			if tc.mode != 0 {
				if err := os.WriteFile(cfg.FRPTokenFile, []byte(tc.content), tc.mode); err != nil {
					t.Fatal(err)
				}
			}
			s, err := Start(context.Background(), cfg)
			if s != nil {
				defer s.Close()
			}
			if tc.want == "" {
				if err == nil {
					t.Fatal("started with an unusable FRP token file")
				}
				return
			}
			if err != nil || s.frpToken != tc.want {
				t.Fatal("FRP token not read:", err)
			}
		})
	}
}
