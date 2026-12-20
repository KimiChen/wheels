package monitor

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fatedier/frp/extension/frpmonitor/monitor/store"
	"github.com/fatedier/frp/extension/frpmonitor/shared"
)

func p2Config(t *testing.T) (shared.MonitorConfig, string) {
	t.Helper()
	token := base64.RawURLEncoding.EncodeToString(make([]byte, 32))
	cfg := testControlConfig(t, "Public node", token)
	cfg.HistoryDataPath = filepath.Join(filepath.Dir(cfg.DatabaseFile), "history")
	cfg.RetentionDays = 7
	return cfg, token
}
func historyResponse(t *testing.T, s *Service) publicHistory {
	t.Helper()
	res, err := http.Get("http://" + s.Address() + "/api/public/v1/nodes/1/history?window=1h")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var h publicHistory
	if res.StatusCode != 200 || json.NewDecoder(res.Body).Decode(&h) != nil {
		t.Fatal("invalid history response")
	}
	return h
}
func flushStore(t *testing.T, s *Service) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if s.store == nil {
		t.Fatal("store unavailable")
	}
	if err := s.store.Flush(ctx); err != nil {
		t.Fatal(err)
	}
}

// reportSamples counts the reports a history response covers.
func reportSamples(h publicHistory) int {
	total := 0
	for _, p := range h.Points {
		total += p.Samples
	}
	return total
}

// Sizes and rates leave as whole numbers in strings, a metric without samples
// stays null, and a load value never appears without the other two.
func TestProjectPointShapesTheMeansOfABucket(t *testing.T) {
	p := projectPoint(store.Point{Samples: 3, Fields: map[string]*store.Field{
		"cpu": {Value: 12.5, Samples: 2}, "mem_used": {Value: 166.67, Samples: 3}, "load1": {Value: 1}, "load2": {Value: 2},
	}})
	if p.Samples != 3 || *p.CPU != 12.5 || *p.MemUsed != "166" || p.MemTotal != nil || p.NetRX != nil || p.Load != nil {
		t.Fatalf("%+v", p)
	}
	if empty := projectPoint(store.Point{}); empty.CPU != nil || empty.MemUsed != nil || empty.Load != nil {
		t.Fatalf("%+v", empty)
	}
}

func TestHistoryTrafficPrecisionAndRestart(t *testing.T) {
	cfg, token := p2Config(t)
	s, err := Start(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	c := dial(t, s, token)
	r := fixture(t, "report-first").Report
	rx, tx := uint64(9007199254741000), uint64(9007199254742000)
	r.Metrics.NetRXTotal = shared.Field[uint64]{Value: &rx, Quality: shared.QualityOK}
	r.Metrics.NetTXTotal = shared.Field[uint64]{Value: &tx, Quality: shared.QualityOK}
	deliver(t, s, c, "report", r)
	rx2, tx2 := rx+17, tx+23
	r.Metrics.NetRXTotal.Value = &rx2
	r.Metrics.NetTXTotal.Value = &tx2
	deliver(t, s, c, "report", r)
	flushStore(t, s)
	h := historyResponse(t, s)
	if h.Storage.State != "ready" || reportSamples(h) != 2 {
		t.Fatalf("history summary: %+v", h)
	}
	if err := s.control.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := s.refreshNodes(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := s.snapshot(time.Now()).Nodes[0]; n.TrafficToday.RXBytes != "17" || n.TrafficToday.TXBytes != "23" {
		t.Fatalf("traffic precision: %+v", n.TrafficToday)
	}
	encoded, _ := json.Marshal(h)
	for _, secret := range []string{"hostname", "boot_id", "iface", "raw_client_id", "token", "local_target"} {
		if strings.Contains(string(encoded), secret) {
			t.Errorf("public history leaks %s", secret)
		}
	}
	c.Close()
	s.Close()
	restarted, err := Start(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Close()
	if restarted.snapshot(time.Now()).Nodes[0].Session != "waiting" {
		t.Fatal("persisted history became online")
	}
	if got := historyResponse(t, restarted); reportSamples(got) != 2 || restarted.snapshot(time.Now()).Nodes[0].TrafficToday.RXBytes != "17" {
		t.Fatal("history did not survive restart")
	}
}
func TestHistoryRoutesAndStoreFailureIsolation(t *testing.T) {
	cfg, _ := p2Config(t)
	publicDir := filepath.Join(filepath.Dir(cfg.DatabaseFile), "public")
	os.Mkdir(publicDir, 0755)
	cfg.HistoryDataPath = filepath.Join(publicDir, "invalid-history")
	if err := os.Mkdir(cfg.HistoryDataPath, 0755); err != nil {
		t.Fatal(err)
	}
	s, err := Start(context.Background(), cfg)
	if err != nil {
		t.Fatalf("DB failure stopped listener: %v", err)
	}
	defer s.Close()
	if historyResponse(t, s).Storage.State != "degraded" {
		t.Fatal("database failure hidden")
	}
	for _, tc := range []struct {
		method, path string
		status       int
	}{{"GET", "unknown-node/history", 404}, {"GET", "1/history?window=forever", 400}, {"GET", "1/history?window=1h&window=7d", 400}, {"GET", "1/history?range=7d", 400}, {"GET", "1/history?window=1h&range=7d", 400}, {"POST", "1/history", 405}} {
		req, _ := http.NewRequest(tc.method, "http://"+s.Address()+"/api/public/v1/nodes/"+tc.path, nil)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != tc.status {
			t.Errorf("%s: %d", tc.path, res.StatusCode)
		}
	}
	for i := 0; i < cap(s.queries); i++ {
		s.queries <- struct{}{}
	}
	res, err := http.Get("http://" + s.Address() + "/api/public/v1/nodes/1/history")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != 503 {
		t.Fatal("history query concurrency unbounded")
	}
	for i := 0; i < cap(s.queries); i++ {
		<-s.queries
	}
}
