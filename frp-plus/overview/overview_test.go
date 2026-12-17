package overview

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeMonitor stands in for a regional frp-plus-server: it repeats one public
// snapshot on /events/public and answers history through a replaceable handler.
type fakeMonitor struct {
	server *httptest.Server
	stop   chan struct{}

	mu       sync.Mutex
	snapshot string
	paused   bool
	frozen   bool
	history  http.HandlerFunc
	requests []string
}

func newFakeMonitor(t *testing.T, snapshot string) *fakeMonitor {
	t.Helper()
	m := &fakeMonitor{stop: make(chan struct{}), snapshot: snapshot}
	mux := http.NewServeMux()
	mux.HandleFunc("/events/public", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		flusher := w.(http.Flusher)
		flusher.Flush()
		ticker := time.NewTicker(10 * time.Millisecond)
		defer ticker.Stop()
		for {
			m.mu.Lock()
			current, paused, frozen := m.snapshot, m.paused, m.frozen
			m.mu.Unlock()
			if !paused {
				if !frozen {
					current = strings.Replace(current, "2026-01-02T03:04:05.123456789Z", time.Now().UTC().Format(time.RFC3339Nano), 1)
				}
				if _, err := fmt.Fprintf(w, "event: snapshot\ndata: %s\n\n", current); err != nil {
					return
				}
				flusher.Flush()
			}
			select {
			case <-r.Context().Done():
				return
			case <-m.stop:
				return
			case <-ticker.C:
			}
		}
	})
	mux.HandleFunc("/api/public/v1/nodes/", func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		m.requests = append(m.requests, r.URL.RequestURI())
		handler := m.history
		m.mu.Unlock()
		if handler == nil {
			http.NotFound(w, r)
			return
		}
		handler(w, r)
	})
	m.server = httptest.NewServer(mux)
	// Cleanups run last-in first-out: the service is closed before its
	// monitors, and stop ends any handler still parked in the loop above.
	t.Cleanup(func() { close(m.stop); m.server.Close() })
	return m
}

func (m *fakeMonitor) set(change func(*fakeMonitor)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	change(m)
}

func nodeJSON(id, name, session, freshness string) string {
	return fmt.Sprintf(`{"id":%q,"name":%q,"groups":[{"id":"9","name":"local"}],"session":%q,"freshness":%q,`+
		`"metrics":{"net_rx_total":{"value":"18446744073709551615","quality":"ok"}},"future_field":{"kept":true}}`, id, name, session, freshness)
}

func snapshotJSON(nodes ...string) string {
	return `{"nodes":[` + strings.Join(nodes, ",") + `],"generated_at":"2026-01-02T03:04:05.123456789Z"}`
}

func startService(t *testing.T, regions ...RegionConfig) *Service {
	t.Helper()
	cfg := Config{Regions: regions}
	if err := cfg.normalize(); err != nil {
		t.Fatal(err)
	}
	cfg.BindPort = 0
	s, err := start(context.Background(), cfg, nil, tuning{push: 20 * time.Millisecond, staleAfter: 400 * time.Millisecond, retry: 20 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

func fetch(t *testing.T, s *Service, method, path string) (int, http.Header, []byte) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, method, "http://"+s.Address()+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response.StatusCode, response.Header, body
}

type mergedNode struct {
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Session   string          `json:"session"`
	Freshness string          `json:"freshness"`
	Groups    []groupRef      `json:"groups"`
	Metrics   json.RawMessage `json:"metrics"`
	Future    json.RawMessage `json:"future_field"`
}

type mergedSnapshot struct {
	Nodes       []mergedNode `json:"nodes"`
	GeneratedAt *time.Time   `json:"generated_at"`
}

func merged(t *testing.T, s *Service) mergedSnapshot {
	t.Helper()
	status, header, body := fetch(t, s, http.MethodGet, "/api/public/v1/nodes")
	if status != http.StatusOK || header.Get("Cache-Control") != "no-store" {
		t.Fatalf("nodes: status %d, cache %q", status, header.Get("Cache-Control"))
	}
	var out mergedSnapshot
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("nodes: %v in %s", err, body)
	}
	if out.Nodes == nil || out.GeneratedAt == nil {
		t.Fatalf("nodes: incomplete snapshot %s", body)
	}
	return out
}

func (m mergedSnapshot) node(id string) *mergedNode {
	for i := range m.Nodes {
		if m.Nodes[i].ID == id {
			return &m.Nodes[i]
		}
	}
	return nil
}

func regionStates(t *testing.T, s *Service) map[int]regionStatus {
	t.Helper()
	status, _, body := fetch(t, s, http.MethodGet, "/api/overview/v1/regions")
	var doc struct {
		Regions []regionStatus `json:"regions"`
	}
	if status != http.StatusOK || json.Unmarshal(body, &doc) != nil {
		t.Fatalf("regions: status %d body %s", status, body)
	}
	out := make(map[int]regionStatus, len(doc.Regions))
	for _, region := range doc.Regions {
		out[region.ID] = region
	}
	return out
}

func waitFor(t *testing.T, what string, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !condition() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestGlobalIDRoundTrip(t *testing.T) {
	for _, c := range []struct {
		region int
		local  string
		global string
	}{{1, "1", "1000000001"}, {3, "42", "3000000042"}, {999, "999999999", "999999999999"}} {
		global, ok := globalID(c.region, c.local)
		if !ok || global != c.global {
			t.Fatalf("globalID(%d, %q) = %q, %v", c.region, c.local, global, ok)
		}
		region, local, ok := splitID(global)
		if !ok || region != c.region || local != c.local {
			t.Fatalf("splitID(%q) = %d, %q, %v", global, region, local, ok)
		}
	}
	for _, local := range []string{"", "0", "01", "-1", "1.0", "abc", "1000000000", "99999999999999999999"} {
		if _, ok := globalID(1, local); ok {
			t.Errorf("globalID accepted %q", local)
		}
	}
	// IDs without a region prefix, with an unconfigurable prefix, or without
	// a node part never reach a monitor.
	for _, global := range []string{"", "42", "999999999", "1000000000", "1000000000000", "01000000001", "1000000001/", "9223372036854775808"} {
		if _, _, ok := splitID(global); ok {
			t.Errorf("splitID accepted %q", global)
		}
	}
}

func TestParseConfig(t *testing.T) {
	cfg, err := ParseConfig([]byte(`{"regions":[{"id":3,"name":" 香港 ","endpoint":"https://Monitor.Example.invalid/","adminURL":"https://monitor.example.invalid/admin/"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	region := cfg.Regions[0]
	if cfg.BindAddr != "127.0.0.1" || cfg.BindPort != 7402 || cfg.PushIntervalSeconds != 2 || cfg.StaleAfterSeconds != 10 ||
		region.Name != "香港" || region.Endpoint != "https://monitor.example.invalid" || region.AdminURL != "https://monitor.example.invalid/admin/" {
		t.Fatalf("unexpected normalized configuration: %+v", cfg)
	}
	if err := cfg.normalize(); err != nil {
		t.Fatalf("normalize must be idempotent: %v", err)
	}

	valid := `{"id":1,"name":"a","endpoint":"https://a.example.invalid"}`
	for _, c := range []struct{ name, document string }{
		{"unknown field", `{"regions":[` + valid + `],"surprise":1}`},
		{"trailing data", `{"regions":[` + valid + `]} {}`},
		{"no regions", `{"regions":[]}`},
		{"duplicate id", `{"regions":[` + valid + `,{"id":1,"name":"b","endpoint":"https://b.example.invalid"}]}`},
		{"duplicate name", `{"regions":[` + valid + `,{"id":2,"name":"a","endpoint":"https://b.example.invalid"}]}`},
		{"duplicate endpoint", `{"regions":[` + valid + `,{"id":2,"name":"b","endpoint":"https://A.example.invalid/"}]}`},
		{"id out of range", `{"regions":[{"id":1000,"name":"a","endpoint":"https://a.example.invalid"}]}`},
		{"empty name", `{"regions":[{"id":1,"name":"  ","endpoint":"https://a.example.invalid"}]}`},
		{"control character", `{"regions":[{"id":1,"name":"a\u0007","endpoint":"https://a.example.invalid"}]}`},
		{"plain http", `{"regions":[{"id":1,"name":"a","endpoint":"http://a.example.invalid"}]}`},
		{"http localhost name", `{"regions":[{"id":1,"name":"a","endpoint":"http://localhost:7401"}]}`},
		{"endpoint path", `{"regions":[{"id":1,"name":"a","endpoint":"https://a.example.invalid/monitor"}]}`},
		{"endpoint credentials", `{"regions":[{"id":1,"name":"a","endpoint":"https://user:secret@a.example.invalid"}]}`},
		{"endpoint query", `{"regions":[{"id":1,"name":"a","endpoint":"https://a.example.invalid?x=1"}]}`},
		{"admin url scheme", `{"regions":[{"id":1,"name":"a","endpoint":"https://a.example.invalid","adminURL":"javascript:alert(1)"}]}`},
		{"public bind plain", `{"bindAddr":"0.0.0.0","regions":[` + valid + `]}`},
		{"certificate half", `{"certFile":"/tmp/overview.crt","regions":[` + valid + `]}`},
		{"bind host name", `{"bindAddr":"localhost","regions":[` + valid + `]}`},
		{"push beyond watchdog", `{"pushIntervalSeconds":9,"regions":[` + valid + `]}`},
		{"stale not above push", `{"pushIntervalSeconds":5,"staleAfterSeconds":5,"regions":[` + valid + `]}`},
		{"stale below minimum", `{"staleAfterSeconds":4,"regions":[` + valid + `]}`},
		{"not an object", `[]`},
		{"wrong type for region", `{"regions":[{"id":"1","name":"a","endpoint":"https://a.example.invalid"}]}`},
	} {
		if _, err := ParseConfig([]byte(c.document)); err == nil {
			t.Errorf("%s: configuration was accepted", c.name)
		}
	}
	// A monitor on the same host may be reached without TLS.
	if _, err := ParseConfig([]byte(`{"regions":[{"id":1,"name":"a","endpoint":"http://127.0.0.1:7401"},{"id":2,"name":"b","endpoint":"http://[::1]:7401"}]}`)); err != nil {
		t.Fatalf("literal loopback http endpoints must be accepted: %v", err)
	}
}

func TestTransform(t *testing.T) {
	snapshot, err := transform(3, "香港", []byte(snapshotJSON(nodeJSON("42", "edge <a>", "online", "fresh"), nodeJSON("43", "edge-b", "waiting", "waiting"))))
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.count != 2 {
		t.Fatalf("count = %d", snapshot.count)
	}
	var live, stale []mergedNode
	if err := json.Unmarshal([]byte("["+string(snapshot.live)+"]"), &live); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte("["+string(snapshot.stale)+"]"), &stale); err != nil {
		t.Fatal(err)
	}
	if live[0].ID != "3000000042" || live[0].Name != "edge <a>" || live[0].Freshness != "fresh" || len(live[0].Groups) != 1 || live[0].Groups[0] != (groupRef{"3", "香港"}) {
		t.Fatalf("live node: %+v", live[0])
	}
	// Decimal counters keep all digits. Fields without a public contract stop here.
	if !strings.Contains(string(live[0].Metrics), `"18446744073709551615"`) || live[0].Future != nil {
		t.Fatalf("public projection: %s %s", live[0].Metrics, live[0].Future)
	}
	if stale[0].Freshness != "stale" || stale[0].Session != "online" || stale[0].Groups[0].Name != "香港"+staleSuffix || stale[1].Freshness != "waiting" {
		t.Fatalf("stale nodes: %+v", stale)
	}
	// An event stream carries one snapshot per data line.
	if strings.ContainsAny(string(snapshot.live)+string(snapshot.stale), "\r\n") {
		t.Fatal("encoded nodes contain a line break")
	}

	empty, err := transform(3, "香港", []byte(snapshotJSON()))
	if err != nil || empty.count != 0 || len(empty.live) != 0 {
		t.Fatalf("empty snapshot: %+v, %v", empty, err)
	}

	stamp := `,"generated_at":"2026-01-02T03:04:05Z"}`
	for _, c := range []struct{ name, body string }{
		{"not json", `{`},
		{"nodes missing", `{"generated_at":"2026-01-02T03:04:05Z"}`},
		{"nodes null", `{"nodes":null` + stamp},
		{"timestamp missing", `{"nodes":[]}`},
		{"timestamp invalid", `{"nodes":[],"generated_at":"yesterday"}`},
		{"node null", `{"nodes":[null]` + stamp},
		{"id missing", `{"nodes":[{"name":"a","session":"online","freshness":"fresh"}]` + stamp},
		{"id numeric", `{"nodes":[{"id":7,"name":"a","session":"online","freshness":"fresh"}]` + stamp},
		{"id leading zero", `{"nodes":[{"id":"07","name":"a","session":"online","freshness":"fresh"}]` + stamp},
		{"id beyond span", `{"nodes":[{"id":"1000000000","name":"a","session":"online","freshness":"fresh"}]` + stamp},
		{"id duplicated", snapshotJSON(nodeJSON("7", "a", "online", "fresh"), nodeJSON("7", "b", "online", "fresh"))},
		{"name null", `{"nodes":[{"id":"7","name":null,"session":"online","freshness":"fresh"}]` + stamp},
		{"session unknown", snapshotJSON(nodeJSON("7", "a", "sleeping", "fresh"))},
		{"freshness unknown", snapshotJSON(nodeJSON("7", "a", "online", "warm"))},
		{"freshness missing", `{"nodes":[{"id":"7","name":"a","session":"online"}]` + stamp},
		{"too many nodes", snapshotJSON(manyNodes(maxRegionNodes + 1)...)},
		{"nodes not an array", `{"nodes":{}` + stamp},
	} {
		if _, err := transform(3, "香港", []byte(c.body)); !errors.Is(err, errInvalidSnapshot) {
			t.Errorf("%s: err = %v", c.name, err)
		}
	}
}

func manyNodes(n int) []string {
	nodes := make([]string, n)
	for i := range nodes {
		nodes[i] = nodeJSON(fmt.Sprint(i+1), "n", "online", "fresh")
	}
	return nodes
}

func TestReadLine(t *testing.T) {
	long := strings.Repeat("x", 100)
	reader := bufio.NewReaderSize(strings.NewReader("short\r\n\n"+long+"\n"+long+long+"\ntail"), 16)
	for _, want := range []string{"short", "", long} {
		line, err := readLine(reader, 150)
		if err != nil || string(line) != want {
			t.Fatalf("line = %q, %v; want %q", line, err, want)
		}
	}
	if _, err := readLine(reader, 150); !errors.Is(err, errTooLarge) {
		t.Fatalf("oversized line: %v", err)
	}
	// An unterminated tail is not a line: a truncated event must not be used.
	reader = bufio.NewReaderSize(strings.NewReader("tail"), 16)
	if _, err := readLine(reader, 150); !errors.Is(err, io.EOF) {
		t.Fatalf("unterminated tail: %v", err)
	}
}

func TestMergesRegionsWithUniqueIDsAndRegionGroups(t *testing.T) {
	shanghai := newFakeMonitor(t, snapshotJSON(nodeJSON("7", "device-a", "online", "fresh"), nodeJSON("8", "device-b", "offline", "stale")))
	hongkong := newFakeMonitor(t, snapshotJSON(nodeJSON("7", "device-a", "online", "fresh")))
	// Listed out of order on purpose: publication follows the region ID.
	s := startService(t,
		RegionConfig{ID: 3, Name: "香港", Endpoint: hongkong.server.URL},
		RegionConfig{ID: 1, Name: "上海", Endpoint: shanghai.server.URL})
	waitFor(t, "both regions", func() bool { return len(merged(t, s).Nodes) == 3 })

	snapshot := merged(t, s)
	var ids []string
	for _, node := range snapshot.Nodes {
		ids = append(ids, node.ID)
	}
	if strings.Join(ids, ",") != "1000000007,1000000008,3000000007" {
		t.Fatalf("ids = %v", ids)
	}
	// The same regional ID and name in two regions stay two separate nodes.
	first, second := snapshot.node("1000000007"), snapshot.node("3000000007")
	if first.Groups[0] != (groupRef{"1", "上海"}) || second.Groups[0] != (groupRef{"3", "香港"}) || len(first.Groups) != 1 {
		t.Fatalf("groups: %+v %+v", first.Groups, second.Groups)
	}
	if offline := snapshot.node("1000000008"); offline.Session != "offline" || offline.Freshness != "stale" {
		t.Fatalf("regional state must pass through: %+v", offline)
	}
	if time.Since(*snapshot.GeneratedAt) > time.Minute {
		t.Fatalf("generated_at must be this service's clock, got %v", snapshot.GeneratedAt)
	}
	states := regionStates(t, s)
	if states[1].State != stateLive || states[1].Nodes != 2 || states[3].State != stateLive || states[3].Error != nil || states[3].LastSnapshotAt == nil {
		t.Fatalf("states: %+v", states)
	}
}

func TestUnreachableMonitorMarksItsNodesStaleNotOffline(t *testing.T) {
	shanghai := newFakeMonitor(t, snapshotJSON(nodeJSON("7", "device-a", "online", "fresh")))
	hongkong := newFakeMonitor(t, snapshotJSON(nodeJSON("7", "device-b", "online", "fresh")))
	s := startService(t,
		RegionConfig{ID: 1, Name: "上海", Endpoint: shanghai.server.URL},
		RegionConfig{ID: 3, Name: "香港", Endpoint: hongkong.server.URL})
	waitFor(t, "both regions", func() bool { return len(merged(t, s).Nodes) == 2 })

	shanghai.set(func(m *fakeMonitor) { m.paused = true })
	waitFor(t, "stale label", func() bool {
		node := merged(t, s).node("1000000007")
		return node != nil && node.Freshness == "stale" && node.Groups[0].Name == "上海"+staleSuffix
	})
	snapshot := merged(t, s)
	if node := snapshot.node("1000000007"); node.Session != "online" {
		t.Fatalf("a lost monitor must not turn its devices offline: %+v", node)
	}
	if node := snapshot.node("3000000007"); node.Freshness != "fresh" || node.Groups[0].Name != "香港" {
		t.Fatalf("a healthy region must be unaffected: %+v", node)
	}
	waitFor(t, "stale status", func() bool {
		states := regionStates(t, s)
		return states[1].State == stateStale && states[1].Error != nil && states[1].Nodes == 1 && states[3].State == stateLive
	})

	shanghai.set(func(m *fakeMonitor) { m.paused = false })
	waitFor(t, "recovery", func() bool {
		node := merged(t, s).node("1000000007")
		return node != nil && node.Freshness == "fresh" && node.Groups[0].Name == "上海" && regionStates(t, s)[1].Error == nil
	})
}

func TestInvalidSnapshotKeepsTheLastValidOne(t *testing.T) {
	monitor := newFakeMonitor(t, snapshotJSON(nodeJSON("7", "device-a", "online", "fresh")))
	s := startService(t, RegionConfig{ID: 1, Name: "上海", Endpoint: monitor.server.URL})
	waitFor(t, "first snapshot", func() bool { return len(merged(t, s).Nodes) == 1 })

	monitor.set(func(m *fakeMonitor) {
		m.snapshot = snapshotJSON(nodeJSON("not-a-number", "device-a", "online", "fresh"))
	})
	waitFor(t, "invalid snapshot status", func() bool {
		state := regionStates(t, s)[1]
		return state.Error != nil && *state.Error == failInvalid && state.State == stateStale
	})
	if node := merged(t, s).node("1000000007"); node == nil || node.Freshness != "stale" {
		t.Fatalf("last valid snapshot must remain published as stale: %+v", node)
	}
}

func TestRegionThatNeverAnswers(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	endpoint := "http://" + listener.Addr().String()
	listener.Close()
	s := startService(t, RegionConfig{ID: 2, Name: "广州", Endpoint: endpoint})
	// The page must load and stay connected with no data at all.
	if snapshot := merged(t, s); len(snapshot.Nodes) != 0 {
		t.Fatalf("nodes = %+v", snapshot.Nodes)
	}
	waitFor(t, "connection failure status", func() bool {
		state := regionStates(t, s)[2]
		return state.State == stateConnecting && state.Error != nil && *state.Error == failConnect && state.LastSnapshotAt == nil
	})
}

func TestEventStreamKeepsSendingSnapshots(t *testing.T) {
	monitor := newFakeMonitor(t, snapshotJSON(nodeJSON("7", "device-a", "online", "fresh")))
	s := startService(t, RegionConfig{ID: 1, Name: "上海", Endpoint: monitor.server.URL})
	waitFor(t, "first snapshot", func() bool { return len(merged(t, s).Nodes) == 1 })

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	request, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+s.Address()+"/events/public", nil)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if !strings.HasPrefix(response.Header.Get("Content-Type"), "text/event-stream") || response.Header.Get("X-Accel-Buffering") != "no" {
		t.Fatalf("headers: %v", response.Header)
	}
	reader := bufio.NewReader(response.Body)
	var stamps []time.Time
	for len(stamps) < 3 {
		event, err := reader.ReadString('\n')
		if err != nil || event != "event: snapshot\n" {
			t.Fatalf("event line %q, %v", event, err)
		}
		data, err := reader.ReadString('\n')
		if err != nil || !strings.HasPrefix(data, "data: ") {
			t.Fatalf("data line %q, %v", data, err)
		}
		var snapshot mergedSnapshot
		if err := json.Unmarshal([]byte(strings.TrimPrefix(data, "data: ")), &snapshot); err != nil || len(snapshot.Nodes) != 1 || snapshot.GeneratedAt == nil {
			t.Fatalf("snapshot %q: %v", data, err)
		}
		if blank, err := reader.ReadString('\n'); err != nil || blank != "\n" {
			t.Fatalf("terminator %q, %v", blank, err)
		}
		stamps = append(stamps, *snapshot.GeneratedAt)
	}
	if !stamps[2].After(stamps[0]) {
		t.Fatalf("snapshots must be republished: %v", stamps)
	}
}

func TestHistoryIsForwardedToTheOwningMonitor(t *testing.T) {
	shanghai := newFakeMonitor(t, snapshotJSON())
	hongkong := newFakeMonitor(t, snapshotJSON(nodeJSON("7", "visible", "online", "fresh")))
	answer := func(nodeID string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			fmt.Fprintf(w, `{"node_id":%q,"generated_at":"2026-01-02T03:04:05Z","window":%q,"step_seconds":60,"storage":{"state":"ready"},"probes_state":"disabled","points":[{"at":"2026-01-02T03:00:00Z","samples":3,"fields":{"private":{"value":"secret"},"tcp":{"value":"2","samples":3}}}],"probes":[],"private_note":"secret"}`, nodeID, r.URL.Query().Get("window"))
		}
	}
	hongkong.set(func(m *fakeMonitor) { m.history = answer("7") })
	s := startService(t,
		RegionConfig{ID: 1, Name: "上海", Endpoint: shanghai.server.URL},
		RegionConfig{ID: 3, Name: "香港", Endpoint: hongkong.server.URL})

	waitFor(t, "public region ID", func() bool { return merged(t, s).node("3000000007") != nil })
	if status, _, _ := fetch(t, s, http.MethodGet, "/api/public/v1/nodes/3000000008/history"); status != http.StatusNotFound {
		t.Fatalf("hidden node history %d", status)
	}
	status, header, body := fetch(t, s, http.MethodGet, "/api/public/v1/nodes/3000000007/history?window=6h")
	var document struct {
		NodeID string            `json:"node_id"`
		Window string            `json:"window"`
		Points []json.RawMessage `json:"points"`
	}
	if status != http.StatusOK || json.Unmarshal(body, &document) != nil || header.Get("Cache-Control") != "no-store" {
		t.Fatalf("history: %d %s", status, body)
	}
	// The browser compares node_id with the ID it requested.
	if strings.Contains(string(body), "secret") || !strings.Contains(string(body), `"value":"2"`) || document.NodeID != "3000000007" || document.Window != "6h" || len(document.Points) != 1 {
		t.Fatalf("history document: %+v", document)
	}
	hongkong.set(func(m *fakeMonitor) {
		if len(m.requests) != 1 || m.requests[0] != "/api/public/v1/nodes/7/history?window=6h" {
			t.Errorf("upstream requests: %v", m.requests)
		}
	})
	shanghai.set(func(m *fakeMonitor) {
		if len(m.requests) != 0 {
			t.Errorf("history reached the wrong region: %v", m.requests)
		}
	})

	// The default window is filled in before forwarding.
	if status, _, body := fetch(t, s, http.MethodGet, "/api/public/v1/nodes/3000000007/history"); status != http.StatusOK || !strings.Contains(string(body), `"window":"1h"`) {
		t.Fatalf("default window: %d %s", status, body)
	}
	// Region 2 is not configured, a bare regional ID has no prefix, and the
	// Shanghai monitor does not know node 7.
	for _, c := range []struct {
		path string
		want int
	}{
		{"/api/public/v1/nodes/3000000007/history?window=30d", http.StatusBadRequest},
		{"/api/public/v1/nodes/3000000007/history?window=1h&x=1", http.StatusBadRequest},
		{"/api/public/v1/nodes/3000000007/history?x=1", http.StatusBadRequest},
		{"/api/public/v1/nodes/3000000007/history?window=1h&window=6h", http.StatusBadRequest},
		{"/api/public/v1/nodes/2000000007/history?window=1h", http.StatusNotFound},
		{"/api/public/v1/nodes/7/history?window=1h", http.StatusNotFound},
		{"/api/public/v1/nodes/3000000007/metrics", http.StatusNotFound},
		{"/api/public/v1/nodes/3000000007/history/extra", http.StatusNotFound},
		{"/api/public/v1/nodes/1000000007/history?window=1h", http.StatusNotFound},
	} {
		if status, _, body := fetch(t, s, http.MethodGet, c.path); status != c.want {
			t.Errorf("%s: status %d (%s), want %d", c.path, status, strings.TrimSpace(string(body)), c.want)
		}
	}

	// An answer for another node must never be relabelled as the requested one.
	hongkong.set(func(m *fakeMonitor) { m.history = answer("8") })
	if status, _, _ := fetch(t, s, http.MethodGet, "/api/public/v1/nodes/3000000007/history?window=1h"); status != http.StatusBadGateway {
		t.Fatalf("mismatched node_id: status %d", status)
	}
	hongkong.set(func(m *fakeMonitor) {
		m.history = func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "try later", http.StatusServiceUnavailable)
		}
	})
	if status, _, _ := fetch(t, s, http.MethodGet, "/api/public/v1/nodes/3000000007/history?window=1h"); status != http.StatusServiceUnavailable {
		t.Fatalf("busy monitor: status %d", status)
	}
	// The regional reverse proxy answers 429 when it rate-limits this service.
	hongkong.set(func(m *fakeMonitor) {
		m.history = func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "too many requests", http.StatusTooManyRequests)
		}
	})
	if status, _, _ := fetch(t, s, http.MethodGet, "/api/public/v1/nodes/3000000007/history?window=1h"); status != http.StatusServiceUnavailable {
		t.Fatalf("rate-limited monitor: status %d", status)
	}
}

func TestHistoryTimeoutCoversHeadersAndBody(t *testing.T) {
	monitor := newFakeMonitor(t, snapshotJSON(nodeJSON("7", "visible", "online", "fresh")))
	cfg := Config{Regions: []RegionConfig{{ID: 3, Name: "香港", Endpoint: monitor.server.URL}}}
	if err := cfg.normalize(); err != nil {
		t.Fatal(err)
	}
	cfg.BindPort = 0
	s, err := start(context.Background(), cfg, nil, tuning{push: 20 * time.Millisecond, staleAfter: 400 * time.Millisecond, retry: 20 * time.Millisecond, history: 200 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	waitFor(t, "public node", func() bool { return merged(t, s).node("3000000007") != nil })

	// stall parks the handler until the forwarded request is abandoned.
	stall := func(r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-monitor.stop:
		}
	}
	for _, c := range []struct {
		name    string
		history http.HandlerFunc
	}{
		{"no headers", func(w http.ResponseWriter, r *http.Request) { stall(r) }},
		{"headers then a stalled body", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			fmt.Fprint(w, `{"node_id":"7",`)
			w.(http.Flusher).Flush()
			stall(r)
		}},
	} {
		monitor.set(func(m *fakeMonitor) { m.history = c.history })
		if status, _, _ := fetch(t, s, http.MethodGet, "/api/public/v1/nodes/3000000007/history?window=1h"); status != http.StatusGatewayTimeout {
			t.Errorf("%s: status %d, want %d", c.name, status, http.StatusGatewayTimeout)
		}
	}
}

func TestListenerFailureStopsTheService(t *testing.T) {
	monitor := newFakeMonitor(t, snapshotJSON())
	upstream := RegionConfig{ID: 1, Name: "上海", Endpoint: monitor.server.URL}
	stopped := func(s *Service) {
		t.Helper()
		select {
		case <-s.Done():
		case <-time.After(5 * time.Second):
			t.Fatal("service kept running")
		}
	}

	s := startService(t, upstream)
	if s.Err() != nil {
		t.Fatal("running service reports a failure:", s.Err())
	}
	// The listener dies underneath the server, as after a fatal accept error.
	s.listener.Close()
	stopped(s)
	if s.Err() == nil {
		t.Fatal("a failed listener was not reported")
	}

	s = startService(t, upstream)
	s.Close()
	stopped(s)
	if err := s.Err(); err != nil {
		t.Fatal("requested shutdown reported a failure:", err)
	}
}

func TestPagesComeFromTheMonitorWebApplication(t *testing.T) {
	monitor := newFakeMonitor(t, snapshotJSON(nodeJSON("7", "device-a", "online", "fresh")))
	s := startService(t, RegionConfig{ID: 3, Name: "香港 <hk>", Endpoint: monitor.server.URL, AdminURL: "https://monitor.example.invalid/admin/"},
		RegionConfig{ID: 4, Name: "日本", Endpoint: "http://127.0.0.1:1"})
	waitFor(t, "first snapshot", func() bool { return len(merged(t, s).Nodes) == 1 })

	for _, path := range []string{"/", "/node/3000000007", "/src/app.mjs", "/assets/style.css"} {
		status, header, body := fetch(t, s, http.MethodGet, path)
		if status != http.StatusOK || len(body) == 0 || header.Get("Content-Security-Policy") == "" {
			t.Errorf("%s: status %d, %d bytes", path, status, len(body))
		}
	}
	if status, _, _ := fetch(t, s, http.MethodGet, "/node/not-a-number"); status != http.StatusNotFound {
		t.Errorf("arbitrary node path: status %d", status)
	}

	status, header, body := fetch(t, s, http.MethodGet, "/admin/")
	page := string(body)
	if status != http.StatusOK || !strings.HasPrefix(header.Get("Content-Type"), "text/html") || !strings.Contains(header.Get("Content-Security-Policy"), "default-src 'none'") {
		t.Fatalf("admin page: status %d headers %v", status, header)
	}
	// Region names are configuration text and must be escaped; the admin
	// application of a monitor is linked, never embedded.
	if !strings.Contains(page, "香港 &lt;hk&gt;") || strings.Contains(page, "<hk>") || !strings.Contains(page, `href="https://monitor.example.invalid/admin/"`) ||
		!strings.Contains(page, "正常") || !strings.Contains(page, "等待首次连接") || !strings.Contains(page, "未配置") || strings.Contains(page, "admin.mjs") {
		t.Fatalf("admin page content: %s", page)
	}
	for path, want := range map[string]int{"/admin/anything": http.StatusNotFound, "/api/admin/v1/auth": http.StatusNotFound, "/api/admin/v1/nodes": http.StatusNotFound} {
		if status, _, _ := fetch(t, s, http.MethodGet, path); status != want {
			t.Errorf("%s: status %d, want %d", path, status, want)
		}
	}
	for _, path := range []string{"/api/public/v1/nodes", "/events/public", "/api/overview/v1/regions", "/api/public/v1/nodes/3000000007/history", "/admin/"} {
		if status, header, _ := fetch(t, s, http.MethodPost, path); status != http.StatusMethodNotAllowed || header.Get("Allow") != http.MethodGet {
			t.Errorf("POST %s: status %d, Allow %q", path, status, header.Get("Allow"))
		}
	}
}

func TestStartRejectsInvalidConfiguration(t *testing.T) {
	if _, err := Start(context.Background(), Config{}, nil); err == nil {
		t.Fatal("empty configuration was accepted")
	}
	missing := Config{Regions: []RegionConfig{{ID: 1, Name: "a", Endpoint: "https://a.example.invalid", CAFile: "/nonexistent/overview-ca.pem"}}}
	if _, err := Start(context.Background(), missing, nil); err == nil {
		t.Fatal("unreadable caFile was accepted")
	}
}

func TestPublicProjectionHidesPrivateFields(t *testing.T) {
	first := `{"id":"7","name":"public","session":"online","freshness":"fresh",
        "public_note":"visible","private_note":"secret","token":"secret",
        "hardware":{"hostname":"secret","ip":"secret"},
        "metrics":{"boot_id":"secret","net_rx_total":{"value":"9007199254740993","quality":"ok","private":"secret"}},
        "frp":{"control_state":"connected","proxies":[{"name":"secret"}]},
        "traffic_plan":{"mode":"sum","private":"secret"},"billing":{"currency":"USD","private":"secret"}}`
	second := `{"id":"8","name":"secret","session":"online","freshness":"fresh","is_public":false}`
	view, err := transform(2, "地域", []byte(snapshotJSON(second, first)))
	if err != nil || view.count != 1 {
		t.Fatalf("count=%d err=%v", view.count, err)
	}
	for _, b := range [][]byte{view.live, view.stale} {
		data := string(b)
		if !json.Valid(b) || strings.Contains(data, "secret") || !strings.Contains(data, "visible") ||
			!strings.Contains(data, "9007199254740993") || !strings.Contains(data, "USD") || !strings.Contains(data, `"mode":"sum"`) {
			t.Fatalf("unexpected public snapshot %s", data)
		}
	}
}

func TestFrozenSourceDoesNotRenewFreshnessOrRepublishAnOlderNode(t *testing.T) {
	monitor := newFakeMonitor(t, snapshotJSON(nodeJSON("7", "current", "online", "fresh")))
	s := startService(t, RegionConfig{ID: 1, Name: "地域", Endpoint: monitor.server.URL})
	waitFor(t, "active region", func() bool { return regionStates(t, s)[1].State == stateLive })
	generated := time.Now().UTC().Add(time.Millisecond)
	frozen := strings.Replace(snapshotJSON(nodeJSON("7", "frozen", "online", "fresh")), "2026-01-02T03:04:05.123456789Z", generated.Format(time.RFC3339Nano), 1)
	monitor.set(func(m *fakeMonitor) { m.frozen = true; m.snapshot = frozen })
	waitFor(t, "frozen snapshot", func() bool {
		row := merged(t, s).node("1000000007")
		return row != nil && row.Name == "frozen"
	})
	waitFor(t, "repeated frame is stale", func() bool { return regionStates(t, s)[1].State == stateStale })
	status := regionStates(t, s)[1]
	if status.SourceGeneratedAt == nil || !status.SourceGeneratedAt.Equal(generated) || status.LastSnapshotAt == nil {
		t.Fatalf("regional clocks: %+v", status)
	}
	monitor.set(func(m *fakeMonitor) { m.snapshot = snapshotJSON(nodeJSON("8", "old", "online", "fresh")) })
	time.Sleep(100 * time.Millisecond)
	if merged(t, s).node("1000000008") != nil || regionStates(t, s)[1].State != stateStale {
		t.Fatal("older snapshot replaced current data")
	}
	monitor.set(func(m *fakeMonitor) { m.frozen = false; m.snapshot = snapshotJSON() })
	waitFor(t, "advancing source", func() bool { return regionStates(t, s)[1].State == stateLive && len(merged(t, s).Nodes) == 0 })
}
