package monitor

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/fatedier/frp/extension/frpmonitor/shared"
)

func TestFRPHistoryAndEventsArePrivateReadOnlyAndScoped(t *testing.T) {
	s, _, secret := testAdmin(t)
	cookie, session := login(t, s, secret)
	key := shared.ClientKey(s.cfg.ServerID, "demo", "edge", false)
	for _, path := range []string{"frp/events", "frp/history", "frp/history?proxy=web"} {
		url := "/api/admin/v1/" + path
		if strings.Contains(path, "?") {
			url += "&client_key=" + key
		} else {
			url += "?client_key=" + key
		}
		expectStatus(t, adminRequest(t, s, "GET", url, "", nil, "", nil), 401)
		expectStatus(t, adminRequest(t, s, "GET", url, "", cookie, "", http.Header{"Origin": []string{"https://other.invalid"}}), 403)
		expectStatus(t, adminRequest(t, s, "GET", url, "", cookie, "", nil), 200)
		for _, method := range []string{"POST", "PUT", "PATCH", "DELETE"} {
			expectStatus(t, adminRequest(t, s, method, url, "{}", cookie, session.CSRF, nil), 405)
		}
	}
	for _, path := range []string{"frp/history?client_key=bad", "frp/history?window=30d", "frp/history?window=1h&window=6h",
		"frp/history?client_key%2Cwindow=x", "frp/history?node_id=1", "frp/history?instance_id=1",
		// A proxy is only known under its client, by a bounded name.
		"frp/history?proxy=web", "frp/history?client_key=" + key + "&proxy=", "frp/history?client_key=" + key + "&proxy=" + strings.Repeat("n", 257),
		"frp/events?client_key=123", "frp/events?cursor=bad", "frp/events?limit=-1", "frp/events?proxy=web"} {
		expectStatus(t, adminRequest(t, s, "GET", "/api/admin/v1/"+path, "", cookie, "", nil), 400)
	}
	res := adminRequest(t, s, "GET", "/api/admin/v1/frp/history?window=6h&client_key="+key, "", cookie, "", nil)
	defer res.Body.Close()
	var out struct {
		ClientKey     string            `json:"client_key"`
		MetricStorage frpStorage        `json:"metric_storage"`
		Points        []json.RawMessage `json:"points"`
	}
	if res.StatusCode != 200 || json.NewDecoder(res.Body).Decode(&out) != nil || out.ClientKey != key ||
		out.MetricStorage.State != "disabled" || out.Points == nil || len(out.Points) != 0 {
		t.Fatalf("history when disabled: %d %+v", res.StatusCode, out)
	}
	// Both answers share the storage states; only a trend names its client.
	for path, want := range map[string][]string{
		"frp/history?window=1h": {"client_key", "code", "event_storage", "generated_at_ms", "metric_storage", "points", "precision", "step_seconds"},
		"frp/events":            {"code", "event_storage", "generated_at_ms", "items", "metric_storage", "next_cursor"},
	} {
		res := adminRequest(t, s, "GET", "/api/admin/v1/"+path, "", cookie, "", nil)
		var fields map[string]json.RawMessage
		err := json.NewDecoder(res.Body).Decode(&fields)
		res.Body.Close()
		if got := slices.Sorted(maps.Keys(fields)); err != nil || !slices.Equal(got, want) || string(fields["code"]) != `"ok"` {
			t.Fatalf("%s: %v %v", path, err, got)
		}
	}
}

// A proxy that registers again is a new instance with new counters. Its trend
// is kept under the proxy name, so both registrations land on one curve, while
// a namesake under another client stays apart.
func TestProxyTrendFollowsTheNameAcrossRegistrations(t *testing.T) {
	cfg, _ := p2Config(t)
	s, err := Start(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	str := func(v string) *string { return &v }
	id := "edge"
	at := time.Now().UTC().Truncate(time.Minute).Add(-5 * time.Minute)
	sample := func(offset time.Duration, instance, rx string) shared.ServerSnapshot {
		c := shared.ProxyCounters{Quality: "ok", ConnectionsQuality: "ok", Epoch: instance, Connections: str("1"), RXBytes: str(rx), TXBytes: str("0")}
		return shared.ServerSnapshot{State: "ready", ServerID: cfg.ServerID, GeneratedAt: at.Add(offset),
			Clients: []shared.ServerClient{{User: "demo", ClientID: id, RawClientID: &id, Online: true}},
			Proxies: []shared.ServerProxy{{User: "demo", ClientID: id, Name: "web", Type: "tcp", InstanceID: instance, Counters: c}}}
	}
	var prev *shared.ServerSnapshot
	for _, v := range []shared.ServerSnapshot{
		sample(0, "first", "100"), sample(time.Second, "first", "400"),
		// Registered again: the counters restart, and the first sample has no rate.
		sample(2*time.Second, "second", "0"), sample(3*time.Second, "second", "50"),
	} {
		v = summarizeServer(v, prev)
		s.recordFRPSTotals(v, prev)
		prev = &v
	}
	flushStore(t, s)
	key := shared.ClientKey(cfg.ServerID, "demo", id, false)
	for _, tt := range []struct {
		key, proxy, bytes string
	}{
		{key, "web", "350"}, {key, "", "350"}, {"", "", "350"},
		{key, "other", ""}, {shared.ClientKey(cfg.ServerID, "demo", "elsewhere", false), "web", ""},
	} {
		h, err := s.store.FRPSHistory(context.Background(), cfg.ServerID, tt.key, tt.proxy, at, at.Add(time.Minute))
		if err != nil || len(h.Points) != 1 {
			t.Fatal(h, err)
		}
		p := h.Points[0]
		if tt.bytes == "" {
			if p.RXRecordedBytes != nil || p.Connections != nil {
				t.Fatal("trend leaked into another scope", tt, p)
			}
		} else if p.RXRecordedBytes == nil || *p.RXRecordedBytes != tt.bytes || p.Samples != 2 || p.CoverageSeconds != 2 || p.Connections == nil || *p.Connections != 1 {
			t.Fatal("registrations did not share one trend", tt, p)
		}
	}
}

func TestProxyTrendsAreBoundedPerTick(t *testing.T) {
	cfg, _ := p2Config(t)
	s, err := Start(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	n := "0"
	at := time.Now().UTC().Truncate(time.Minute).Add(-5 * time.Minute)
	v := shared.ServerSnapshot{State: "ready", ServerID: cfg.ServerID, GeneratedAt: at}
	for i := 0; i < shared.MaxProxyTrends+2; i++ {
		name := fmt.Sprintf("p%05d", i)
		v.Proxies = append(v.Proxies, shared.ServerProxy{ClientID: "edge", Temporary: true, Name: name, Type: "tcp", InstanceID: name, Counters: shared.ProxyCounters{Quality: "ok", ConnectionsQuality: "ok", Epoch: name, Connections: &n, RXBytes: &n, TXBytes: &n}})
	}
	// One name is too long to be tracked; it does not use up a place.
	v.Proxies[0].Name = strings.Repeat("a", 257)
	v = summarizeServer(v, nil)
	s.recordFRPSTotals(v, nil)
	flushStore(t, s)
	key := shared.ClientKey(cfg.ServerID, "", "edge", true)
	recorded := 0
	for _, p := range v.Proxies {
		h, err := s.store.FRPSHistory(context.Background(), cfg.ServerID, key, p.Name, at, at.Add(time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		if h.Points[0].Connections != nil {
			recorded++
		}
	}
	if recorded != shared.MaxProxyTrends {
		t.Fatal("unbounded or missing proxy trends", recorded)
	}
}
