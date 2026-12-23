package monitor

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/fatedier/frp/extension/frpmonitor/monitor/control"
	"github.com/fatedier/frp/extension/frpmonitor/shared"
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
func installationKey(t *testing.T, s *Service, region string, cookie *http.Cookie, csrf string) string {
	t.Helper()
	response := adminRequest(t, s, "POST", "/api/admin/v1/enrollment", `{"region":"`+region+`"}`, cookie, csrf, nil)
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

func TestInstallationKeyRegistersNodesWithTheirOwnTokens(t *testing.T) {
	s, _, admin := testAdmin(t)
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
	key := installationKey(t, s, "hk", cookie, session.CSRF)

	status, first := enroll(t, s, key, form)
	if status != 201 || first["id"] != "2" || first["client_id"] != "node-2" || first["frp_addr"] != "hk.example.invalid" || first["frp_port"] != "21000" || first["frp_token"] != "frp secret=with/signs" || len(first["token"]) != 43 {
		t.Fatalf("first registration: %d %v", status, first)
	}
	// Every region has a key of its own, which leads to the frps of that region.
	elsewhere := installationKey(t, s, "tyo", cookie, session.CSRF)
	status, second := enroll(t, s, elsewhere, url.Values{"name": {"主机 乙"}}.Encode())
	if status != 201 || second["id"] != "3" || second["frp_addr"] != "192.0.2.2" || second["frp_port"] != "22000" || second["frp_token"] != "another-token" || second["token"] == first["token"] {
		t.Fatalf("second registration: %d %v", status, second)
	}
	// Each token opens a session for its own node, at once.
	dial(t, s, first["token"])
	dial(t, s, second["token"])
	nodes, err := s.control.Nodes(context.Background())
	if err != nil || len(nodes) != 3 || nodes[1].Name != "host-a.example.invalid" || nodes[2].Name != "主机 乙" || nodes[1].Region != "hk" || nodes[2].Region != "tyo" || !nodes[1].IsPublic {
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
	replacement := installationKey(t, s, "hk", cookie, session.CSRF)
	if status, _ = enroll(t, s, key, form); status != 401 {
		t.Fatalf("the replaced key still registers: %d", status)
	}
	for _, valid := range []string{replacement, elsewhere} {
		if status, _ = enroll(t, s, valid, form); status != 201 {
			t.Fatalf("a current key does not register: %d", status)
		}
	}
	dial(t, s, second["token"])

	// Only digests are stored, and the admin snapshot shows the time alone.
	stored, _ := os.ReadFile(s.cfg.DatabaseFile)
	wal, _ := os.ReadFile(s.cfg.DatabaseFile + "-wal")
	snapshot := adminRequest(t, s, "GET", "/api/admin/v1/nodes", "", cookie, "", nil)
	body, _ := io.ReadAll(snapshot.Body)
	for _, secret := range []string{key, replacement, elsewhere, first["token"], second["token"], "frp secret", "another-token"} {
		if strings.Contains(string(stored)+string(wal)+string(body), secret) {
			t.Fatalf("%q is stored or shown to the admin page", secret)
		}
	}
	if !strings.Contains(string(body), `"enrollment_at":"20`) {
		t.Fatal("the admin snapshot does not say when the key was generated")
	}
}

// reinstallKey generates the reinstall key of one node the way the admin page does.
func reinstallKey(t *testing.T, s *Service, id string, cookie *http.Cookie, csrf string) string {
	t.Helper()
	response := adminRequest(t, s, "POST", "/api/admin/v1/nodes/"+id+"/reinstall", "", cookie, csrf, nil)
	expectStatus(t, response, 200)
	var answer struct {
		ID        string    `json:"id"`
		Token     string    `json:"token"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	if err := json.NewDecoder(response.Body).Decode(&answer); err != nil || answer.ID != id || len(answer.Token) != 43 {
		t.Fatal("no reinstall key:", answer, err)
	}
	if left := time.Until(answer.ExpiresAt); left <= 0 || left > reinstallKeyLifetime {
		t.Fatal("unexpected lifetime:", left)
	}
	return answer.Token
}

func TestReinstallKeyRegistersTheSameNodeOnce(t *testing.T) {
	s, agent, admin := testAdmin(t)
	cookie, session := login(t, s, admin)
	ctx := context.Background()
	expectStatus(t, adminRequest(t, s, "POST", "/api/admin/v1/nodes/1/reinstall", "", cookie, "", nil), 403)
	expectStatus(t, adminRequest(t, s, "GET", "/api/admin/v1/nodes/1/reinstall", "", cookie, "", nil), 405)
	expectStatus(t, adminRequest(t, s, "POST", "/api/admin/v1/nodes/9/reinstall", "", cookie, session.CSRF, nil), 404)

	before, err := s.control.Get(ctx, "1")
	if err != nil {
		t.Fatal(err)
	}
	config := before.NodeConfig
	config.Name, config.PrivateNote, config.IsPublic = "renamed", "kept", false
	if _, err = s.control.UpdateNode(ctx, "1", config, nil, false, before.ConfigRevision); err != nil {
		t.Fatal(err)
	}

	// Generating a command disturbs nothing, and a newer one replaces it.
	running := dial(t, s, agent)
	replaced := reinstallKey(t, s, "1", cookie, session.CSRF)
	key := reinstallKey(t, s, "1", cookie, session.CSRF)
	form := url.Values{"name": {"another-host"}}.Encode()
	if status, _ := enroll(t, s, replaced, form); status != 401 {
		t.Fatalf("the replaced key still registers: %d", status)
	}
	if !refused(s, key) {
		t.Fatal("the reinstall key opened an agent session")
	}
	// A request the monitor turns down does not spend the key.
	if status, _ := enroll(t, s, key, "name="); status != 400 {
		t.Fatalf("invalid name: %d", status)
	}
	s.mu.Lock()
	connected := s.nodes["1"].conn != nil
	s.mu.Unlock()
	if !connected {
		t.Fatal("the running node lost its session before the reinstall")
	}

	status, again := enroll(t, s, key, form)
	if status != 201 || again["id"] != "1" || again["client_id"] != "node-1" || again["frp_port"] != "21000" || again["frp_token"] != s.cfg.Regions[0].Token || len(again["token"]) != 43 {
		t.Fatalf("reinstall: %d %v", status, again)
	}
	// The previous installation is out, the new one is in.
	running.SetReadDeadline(time.Now().Add(time.Second))
	if _, _, err = running.ReadMessage(); err == nil || !refused(s, agent) {
		t.Fatal("the previous installation still has access")
	}
	dial(t, s, again["token"])
	nodes, err := s.control.Nodes(ctx)
	if err != nil || len(nodes) != 1 || nodes[0].ID != "1" || nodes[0].Name != "renamed" || nodes[0].PrivateNote != "kept" || nodes[0].IsPublic {
		t.Fatal("the node did not keep its settings:", nodes, err)
	}
	if status, _ = enroll(t, s, key, form); status != 401 {
		t.Fatalf("the key registered twice: %d", status)
	}

	// Rotating the token, removing the node and the end of its lifetime each
	// end a pending key.
	key = reinstallKey(t, s, "1", cookie, session.CSRF)
	expectStatus(t, adminRequest(t, s, "POST", "/api/admin/v1/nodes/1/rotate", "", cookie, session.CSRF, nil), 200)
	if status, _ = enroll(t, s, key, form); status != 401 {
		t.Fatalf("the key outlived a token rotation: %d", status)
	}
	key = reinstallKey(t, s, "1", cookie, session.CSRF)
	s.mu.Lock()
	s.nodes["1"].reinstallUntil = time.Now()
	s.mu.Unlock()
	if status, _ = enroll(t, s, key, form); status != 401 {
		t.Fatalf("an expired key registers: %d", status)
	}
	key = reinstallKey(t, s, "1", cookie, session.CSRF)
	expectStatus(t, adminRequest(t, s, "DELETE", "/api/admin/v1/nodes/1", "", cookie, session.CSRF, nil), 204)
	if status, _ = enroll(t, s, key, form); status != 401 {
		t.Fatalf("the key outlived its node: %d", status)
	}
	s.invalidateCredentials()
	expectStatus(t, adminRequest(t, s, "POST", "/api/admin/v1/nodes/1/reinstall", "", cookie, session.CSRF, nil), 503)
}

// Of several machines running the same reinstall command at once, one becomes
// the node. The others get nothing, not even a node of their own.
func TestReinstallKeyIsSpentByOneOfManyMachines(t *testing.T) {
	s, _, admin := testAdmin(t)
	cookie, session := login(t, s, admin)
	key := reinstallKey(t, s, "1", cookie, session.CSRF)
	statuses := make(chan int, 8)
	for range cap(statuses) {
		go func() {
			r, _ := http.NewRequest(http.MethodPost, "http://"+s.Address()+"/agent/v1/enroll", strings.NewReader("name=host"))
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			r.Header.Set("Authorization", "Bearer "+key)
			response, err := (&http.Client{Timeout: 3 * time.Second}).Do(r)
			if err != nil {
				statuses <- 0
				return
			}
			response.Body.Close()
			statuses <- response.StatusCode
		}()
	}
	count := map[int]int{}
	for range cap(statuses) {
		count[<-statuses]++
	}
	nodes, err := s.control.Nodes(context.Background())
	if count[201] != 1 || count[401] != cap(statuses)-1 || err != nil || len(nodes) != 1 {
		t.Fatal("unexpected outcome:", count, len(nodes), err)
	}
}

func TestEnrollmentRefusesWhatItCannotComplete(t *testing.T) {
	s, _, admin := testAdmin(t)
	cookie, session := login(t, s, admin)
	key := installationKey(t, s, "hk", cookie, session.CSRF)
	form := url.Values{"name": {"host"}}.Encode()
	count := func() int {
		nodes, err := s.control.Nodes(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		return len(nodes)
	}

	for _, body := range []string{"", `{}`, `{"region":"mars"}`} {
		if r := adminRequest(t, s, "POST", "/api/admin/v1/enrollment", body, cookie, session.CSRF, nil); r.StatusCode != 400 {
			t.Fatalf("a key without a region: %d", r.StatusCode)
		}
	}
	// Without the address and token of its frps the answer would be useless to
	// the node, so no node is created for it.
	regions := s.cfg.Regions
	s.cfg.Regions = regions[1:]
	if status, _ := enroll(t, s, key, form); status != 503 {
		t.Fatalf("registered in a region that is not configured: %d", status)
	}
	s.cfg.Regions = regions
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

// A relay belongs to no region: it learns of no frps, visitors do not see it
// and it is in no figure about tunnels.
func TestRelayHasNoRegion(t *testing.T) {
	s, _, admin := testAdmin(t)
	cookie, session := login(t, s, admin)
	form := url.Values{"name": {"front"}}.Encode()
	if s.adminSnapshot().RelayEnrollmentAt != nil {
		t.Fatal("a key before one was generated")
	}
	key := installationKey(t, s, shared.RelayRegion, cookie, session.CSRF)
	status, answer := enroll(t, s, key, form)
	if status != 201 || len(answer) != 2 || answer["id"] != "2" || len(answer["token"]) != 43 {
		t.Fatalf("registration of a relay: %d %v", status, answer)
	}
	c := dial(t, s, answer["token"])
	send(t, c, "frp.status", "", &shared.FRPStatus{Tunnels: []shared.Tunnel{}, Forwards: []shared.Forward{{Port: 21018, Target: "192.0.2.20", RXBytes: 7}}})
	send(t, c, "report", "", fixture(t, "report-first").Report)
	eventually(t, func() bool { frp := s.adminSnapshot().Nodes[1].FRP; return frp != nil && frp.Live })

	view := s.adminSnapshot()
	if view.RelayEnrollmentAt == nil || len(view.Regions) != 2 || view.Totals.Nodes != 1 {
		t.Fatalf("%+v", view)
	}
	// After the nodes of all regions.
	row := view.Nodes[1]
	if row.ID != "2" || row.Region != (shared.Region{ID: shared.RelayRegion, Name: "转发机"}) || len(row.FRP.Forwards) != 1 || row.Settings.IsPublic {
		t.Fatalf("%+v", row)
	}
	if public := s.snapshot(time.Now()); len(public.Nodes) != 1 || public.Nodes[0].ID != "1" {
		t.Fatalf("visitors see the relay: %+v", public.Nodes)
	}
	// It is no relay that lost its frps.
	if err := s.control.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	if page, err := s.control.Events(context.Background(), "", "2", "", 10); err != nil || len(page.Items) != 1 || page.Items[0].Kind != control.EventNode {
		t.Fatal("events of a relay:", page, err)
	}
}

func TestReinstalledRelayStaysOne(t *testing.T) {
	s, _, admin := testAdmin(t)
	cookie, session := login(t, s, admin)
	form := url.Values{"name": {"front"}}.Encode()
	if status, answer := enroll(t, s, installationKey(t, s, shared.RelayRegion, cookie, session.CSRF), form); status != 201 {
		t.Fatal(status, answer)
	}
	status, answer := enroll(t, s, reinstallKey(t, s, "2", cookie, session.CSRF), form)
	if status != 201 || len(answer) != 2 || answer["id"] != "2" {
		t.Fatalf("reinstall of a relay: %d %v", status, answer)
	}
}
