package monitor

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/fatedier/frp/extension/frpmonitor/monitor/control"
	"github.com/fatedier/frp/extension/frpmonitor/shared"
)

func monitorTunnelObject() shared.TunnelObject {
	return shared.TunnelObject{InstanceID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", Identity: shared.TunnelIdentity{ServerID: "example-server", User: "demo", RawClientID: nil, RawName: "private-tunnel-name", Protocol: "stcp", Quality: "instance_only"}, State: shared.TunnelState{Status: "registered"}, Counters: shared.TunnelCounters{Quality: "unsupported", ConnectionsQuality: "unsupported", Accounting: "not_observed", ByteScope: "not_observed"}, CreatedAtMS: time.Now().Add(-time.Second).UnixMilli()}
}
func TestTunnelAdminServerPrivateHistoryAuthenticationAndFreshness(t *testing.T) {
	s, _, secret := testAdmin(t)
	cookie, session := login(t, s, secret)
	o := monitorTunnelObject()
	snapshot := shared.TunnelSnapshot{State: "ready", ProcessEpoch: "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", CollectedAtMS: time.Now().UnixMilli(), FirstSequence: "1", LastSequence: "1", DroppedEvents: "0", Objects: []shared.TunnelObject{o}, Events: []shared.TunnelEvent{{Sequence: "1", OccurredAtMS: o.CreatedAtMS, Code: "created", Object: o}}}
	s.serverTunnelSnapshot.Store(&snapshot)
	var page control.TunnelPage[control.Tunnel]
	deadline := time.Now().Add(5 * time.Second)
	for {
		time.Sleep(75 * time.Millisecond)
		ready := func() bool {
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			p, e := s.control.ListTunnels(ctx, "", "", "", 50)
			if e != nil || len(p.Items) != 1 {
				return false
			}
			page = *p
			return true
		}()
		if ready {
			break
		}
		if time.Now().After(deadline) {
			in := s.serverTunnelSnapshot.Load()
			if in == nil {
				t.Fatal("no accepted input")
			}
			_, e := s.control.IngestTunnels(context.Background(), control.TunnelBatch{CollectorEpoch: s.tunnelHistory.collector, ReceivedAtMS: in.CollectedAtMS, Snapshot: *in})
			t.Fatal("observer did not persist", e)
		}
	}
	for _, tt := range []struct {
		cookie  *http.Cookie
		headers http.Header
		status  int
	}{{nil, nil, 401}, {cookie, http.Header{"Origin": []string{"https://other.invalid"}}, 403}, {cookie, nil, 200}} {
		res := adminRequest(t, s, "GET", "/api/admin/v1/tunnels", "", tt.cookie, "", tt.headers)
		body, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if res.StatusCode != tt.status {
			t.Fatal(res.StatusCode, string(body))
		}
		if tt.status == 200 {
			var data struct {
				control.TunnelPage[control.Tunnel]
				Code string `json:"code"`
			}
			if json.Unmarshal(body, &data) != nil || data.Code != "ok" || len(data.Items) != 1 || data.Items[0].RawName != o.Identity.RawName {
				t.Fatal(string(body))
			}
		}
	}
	id := page.Items[0].TunnelID
	instances, err := s.control.ListTunnelInstances(context.Background(), id, "", 50)
	if err != nil || len(instances.Items) != 1 {
		t.Fatal(instances, err)
	}
	instance := instances.Items[0].InstanceID
	var live struct {
		Items []control.TunnelInstance `json:"items"`
	}
	res := adminRequest(t, s, "GET", "/api/admin/v1/tunnels/"+id+"/instances", "", cookie, "", nil)
	if json.NewDecoder(res.Body).Decode(&live) != nil || len(live.Items) != 1 || live.Items[0].Freshness != "fresh" {
		t.Fatal("live instance is not fresh", live)
	}
	res.Body.Close()
	for _, path := range []string{"/tunnels/" + id + "/instances", "/tunnels/" + id + "/events", "/tunnels/" + id + "/history?instance_id=" + instance} {
		res := adminRequest(t, s, "GET", "/api/admin/v1"+path, "", cookie, "", nil)
		if res.StatusCode != 200 {
			t.Fatal(path, res.StatusCode)
		}
		res.Body.Close()
	}
	for _, path := range []string{"tunnels?node_id=1&node_id=2", "tunnels?limit=201", "tunnels?unknown=x", "tunnels/" + id + "/events?from_ms=1791000000000", "tunnels/" + id + "/events?to_ms=1791000000000", "tunnels/" + id + "/history?instance_id=" + instance + "&window=1000d", "tunnels/" + id + "/events?from_ms=1&to_ms=99999999999999"} {
		res := adminRequest(t, s, "GET", "/api/admin/v1/"+path, "", cookie, "", nil)
		if res.StatusCode != 400 {
			t.Fatal(path, res.StatusCode)
		}
		res.Body.Close()
	}
	res = adminRequest(t, s, "POST", "/api/admin/v1/tunnels", "{}", cookie, session.CSRF, nil)
	if res.StatusCode != 405 {
		t.Fatal(res.StatusCode)
	}
	res.Body.Close()
	for _, snapshot := range []any{s.snapshotFor(time.Now(), false), s.adminSnapshot()} {
		data, _ := json.Marshal(snapshot)
		if strings.Contains(string(data), o.Identity.RawName) || strings.Contains(string(data), o.InstanceID) {
			t.Fatal("history leaked into public/admin SSE")
		}
	}
}
func TestTunnelInputHashExcludesOnlyCounters(t *testing.T) {
	o := monitorTunnelObject()
	v := shared.TunnelSnapshot{State: "ready", Objects: []shared.TunnelObject{o}, Events: []shared.TunnelEvent{}}
	in := &v
	first := tunnelInputHash(in)
	v.CollectedAtMS++
	value := "7"
	v.Objects[0].Counters.RXBytes = &value
	if tunnelInputHash(in) != first {
		t.Fatal("ordinary counter causes database write")
	}
	v.Objects[0].State.Status = "closed"
	if tunnelInputHash(in) == first {
		t.Fatal("state transition hidden")
	}
}

func TestTunnelUnavailableServerProviderRecordsGapWithoutNativeTimestamp(t *testing.T) {
	s, _, _ := testAdmin(t)
	o := monitorTunnelObject()
	o.Identity.Protocol = "tcp"
	o.State.Status = "registered"
	snapshot := shared.TunnelSnapshot{State: "ready", ProcessEpoch: "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", CollectedAtMS: time.Now().UnixMilli(), FirstSequence: "0", LastSequence: "0", DroppedEvents: "0", Objects: []shared.TunnelObject{o}, Events: []shared.TunnelEvent{}}
	s.serverTunnelSnapshot.Store(&snapshot)
	var id string
	deadline := time.Now().Add(5 * time.Second)
	for {
		time.Sleep(75 * time.Millisecond)
		p, e := s.control.ListTunnels(context.Background(), "", "", "", 50)
		if e != nil {
			t.Fatal(e)
		}
		if len(p.Items) == 1 {
			id = p.Items[0].TunnelID
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("server inventory missing")
		}
	}
	unavailable := shared.EmptyTunnelSnapshot("unavailable")
	s.serverTunnelSnapshot.Store(&unavailable)
	deadline = time.Now().Add(5 * time.Second)
	for {
		time.Sleep(75 * time.Millisecond)
		p, e := s.control.ListTunnelEvents(context.Background(), id, "", "", 100)
		if e != nil {
			t.Fatal(e)
		}
		found := false
		for _, event := range p.Items {
			if event.Code == "source_unavailable" {
				if event.OccurredAtMS != nil || event.TimeBasis != "observed" {
					t.Fatal("invented native timestamp")
				}
				found = true
			}
		}
		if found {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("provider failure was silently omitted")
		}
	}
}

func TestFRPSAggregatesArePrivateReadOnlyAndScoped(t *testing.T) {
	s, _, secret := testAdmin(t)
	cookie, session := login(t, s, secret)
	key := shared.ClientKey(s.cfg.ServerID, "demo", "edge", false)
	for _, path := range []string{"frp/events", "frp/history", "tunnels"} {
		url := "/api/admin/v1/" + path + "?client_key=" + key
		expectStatus(t, adminRequest(t, s, "GET", url, "", nil, "", nil), 401)
		expectStatus(t, adminRequest(t, s, "GET", url, "", cookie, "", http.Header{"Origin": []string{"https://other.invalid"}}), 403)
		expectStatus(t, adminRequest(t, s, "GET", url, "", cookie, "", nil), 200)
		for _, method := range []string{"POST", "PUT", "PATCH", "DELETE"} {
			expectStatus(t, adminRequest(t, s, method, url, "{}", cookie, session.CSRF, nil), 405)
		}
	}
	for _, path := range []string{"frp/history?client_key=bad", "frp/history?window=30d", "frp/history?window=1h&window=6h",
		"frp/history?client_key%2Cwindow=x", "frp/history?node_id=1", "frp/events?client_key=123", "frp/events?cursor=bad",
		"frp/events?limit=-1", "tunnels?native_instance_id=123", "tunnels?node_id=1", "tunnels?kind=visitor"} {
		expectStatus(t, adminRequest(t, s, "GET", "/api/admin/v1/"+path, "", cookie, "", nil), 400)
	}
	res := adminRequest(t, s, "GET", "/api/admin/v1/frp/history?window=6h&client_key="+key, "", cookie, "", nil)
	defer res.Body.Close()
	var out struct {
		ClientKey     string            `json:"client_key"`
		MetricStorage tunnelStorage     `json:"metric_storage"`
		Points        []json.RawMessage `json:"points"`
	}
	if res.StatusCode != 200 || json.NewDecoder(res.Body).Decode(&out) != nil || out.ClientKey != key ||
		out.MetricStorage.State != "disabled" || out.Points == nil || len(out.Points) != 0 {
		t.Fatalf("history when disabled: %d %+v", res.StatusCode, out)
	}
}
