package control

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fatedier/frp/extension/frpmonitor/shared"
)

type fixture struct {
	t      *testing.T
	s      *Store
	clock  atomic.Int64
	cfg    Config
	serial int
}

func setup(t *testing.T, at time.Time, loc *time.Location) *fixture {
	t.Helper()
	f := &fixture{t: t}
	f.clock.Store(at.UnixMilli())
	// t.TempDir is readable by others; Open creates the private parent itself.
	f.cfg = Config{Path: filepath.Join(t.TempDir(), "private", "control.sqlite"), Location: loc, Now: func() time.Time { return time.UnixMilli(f.clock.Load()) }}
	var err error
	f.s, err = Open(f.cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := f.s.Close(); err != nil {
			t.Error(err)
		}
	})
	return f
}

// holdWrite parks a transaction until the returned function runs, so nothing
// else can be written meanwhile.
func holdWrite(t *testing.T, s *Store) func() {
	t.Helper()
	started, gate, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		done <- s.call(context.Background(), func(*sql.Tx) error { close(started); <-gate; return nil })
	}()
	<-started
	var once sync.Once
	release := func() {
		once.Do(func() {
			close(gate)
			if err := <-done; err != nil {
				t.Error(err)
			}
		})
	}
	t.Cleanup(release)
	return release
}

func (f *fixture) create(cfg NodeConfig) *Node {
	f.t.Helper()
	f.serial++
	n, err := f.s.CreateNode(context.Background(), cfg, fmt.Sprintf("%064x", f.serial))
	if err != nil {
		f.t.Fatal(err)
	}
	return n
}

func metrics(rx, tx uint64) shared.Metrics {
	return shared.Metrics{
		BootID:     shared.Field[string]{Value: ptr("boot-a"), Quality: shared.QualityOK},
		Iface:      shared.Field[string]{Value: ptr("eth0"), Quality: shared.QualityOK},
		NetRXTotal: shared.Field[uint64]{Value: &rx, Quality: shared.QualityOK},
		NetTXTotal: shared.Field[uint64]{Value: &tx, Quality: shared.QualityOK}}
}

func (f *fixture) sample(id string, at time.Time, rx, tx uint64) *Node {
	f.t.Helper()
	return f.report(id, at, metrics(rx, tx))
}

func (f *fixture) report(id string, at time.Time, m shared.Metrics) *Node {
	f.t.Helper()
	f.clock.Store(at.UnixMilli())
	if !f.s.Accept(id, at, m) {
		f.t.Fatal("sample rejected")
	}
	if err := f.s.Flush(context.Background()); err != nil {
		f.t.Fatal(err)
	}
	n, err := f.s.Get(context.Background(), id)
	if err != nil {
		f.t.Fatal(err)
	}
	return n
}

func utc(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return t
}

func TestAutoincrementDeletionAndProbeCleanup(t *testing.T) {
	f := setup(t, utc("2026-09-28T12:00:00Z"), time.UTC)
	n := f.create(DefaultNodeConfig("one"))
	if n.ID != "1" {
		t.Fatal(n.ID)
	}
	if err := f.s.WriteProbes(context.Background(), []byte(`{"version":2,"nodes":[{"agent_id":"1","tasks":[]}]}`)); err != nil {
		t.Fatal(err)
	}
	if err := f.s.DeleteNode(context.Background(), n.ID); err != nil {
		t.Fatal(err)
	}
	n = f.create(DefaultNodeConfig("two"))
	if n.ID != "2" {
		t.Fatal("deleted ID reused", n.ID)
	}
	data, err := f.s.ReadProbes(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var doc probeDocument
	if err = json.Unmarshal(data, &doc); err != nil || doc.Version != 3 || len(doc.Nodes) != 0 {
		t.Fatal(string(data), err)
	}
}

func TestWholePeriodMaxCalibrationAndModeChange(t *testing.T) {
	at := utc("2026-09-28T12:00:00Z")
	f := setup(t, at, time.UTC)
	n := f.create(DefaultNodeConfig("node"))
	f.sample(n.ID, at, 500, 500)
	n = f.sample(n.ID, at.Add(time.Second), 600, 580)
	if n.UsedBytes() != "100" {
		t.Fatal(n.UsedBytes())
	}
	var err error
	n, err = f.s.UpdateNode(context.Background(), n.ID, n.NodeConfig, ptr("150"), false, n.ConfigRevision)
	if err != nil || n.UsedBytes() != "150" || n.TrafficAdjustmentBytes != "50" {
		t.Fatal(n, err)
	}
	cfg := n.NodeConfig
	cfg.TrafficMode = "total"
	n, err = f.s.UpdateNode(context.Background(), n.ID, cfg, nil, false, n.ConfigRevision)
	if err != nil || n.UsedBytes() != "150" || n.TrafficAdjustmentBytes != "-30" {
		t.Fatal(n, err)
	}
	n = f.sample(n.ID, at.Add(2*time.Second), 610, 620)
	if n.UsedBytes() != "200" {
		t.Fatal(n.UsedBytes())
	}
	if _, err = f.s.UpdateNode(context.Background(), n.ID, cfg, nil, false, 1); !errors.Is(err, ErrConflict) {
		t.Fatal("stale config accepted", err)
	}
	if n.TrafficTodayRXBytes != "110" || n.TrafficTodayTXBytes != "120" {
		t.Fatal("calibration affected today", n)
	}
}

func TestMaxIsNotSumOfPerSampleMax(t *testing.T) {
	at := utc("2026-09-28T12:00:00Z")
	f := setup(t, at, time.UTC)
	n := f.create(DefaultNodeConfig("node"))
	f.sample(n.ID, at, 0, 0)
	f.sample(n.ID, at.Add(time.Second), 100, 0)
	n = f.sample(n.ID, at.Add(2*time.Second), 100, 100)
	if n.UsedBytes() != "100" {
		t.Fatal(n.UsedBytes())
	}
}

func TestAutomaticInterfaceSelectionPersistsAndTracksTopology(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "shared", "testdata", "report-first.json"))
	if err != nil {
		t.Fatal(err)
	}
	frame, err := shared.DecodeFrame(data)
	if err != nil {
		t.Fatal(err)
	}
	m := *frame.Report.Metrics
	if m.Iface.Quality != shared.QualityOK || m.Iface.Value == nil || *m.Iface.Value != "" {
		t.Fatal("fixture must use automatic interfaces")
	}
	at := utc("2026-09-28T12:00:00Z")
	f := setup(t, at, time.UTC)
	n := f.create(DefaultNodeConfig("node"))
	accept := func(offset time.Duration, rx, tx uint64) *Node {
		t.Helper()
		m.NetRXTotal.Value = ptr(rx)
		m.NetTXTotal.Value = ptr(tx)
		f.clock.Store(at.Add(offset).UnixMilli())
		if !f.s.Accept(n.ID, at.Add(offset), m) {
			t.Fatal("valid automatic interface report rejected")
		}
		if err := f.s.Flush(context.Background()); err != nil {
			t.Fatal(err)
		}
		out, err := f.s.Get(context.Background(), n.ID)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	accept(0, 100, 200)
	n = accept(time.Second, 175, 225)
	if n.TrafficTodayRXBytes != "75" || n.TrafficTodayTXBytes != "25" || n.UsedBytes() != "75" || n.CounterInterface == nil || *n.CounterInterface != "" {
		t.Fatal(n)
	}
	if err = f.s.Close(); err != nil {
		t.Fatal(err)
	}
	f.s, err = Open(f.cfg)
	if err != nil {
		t.Fatal(err)
	}
	n = accept(2*time.Second, 200, 250)
	if n.UsedBytes() != "100" {
		t.Fatal("empty interface baseline did not survive restart", n)
	}
	m.BootID.Value = ptr("same-boot/new-interface-set-hash")
	n = accept(3*time.Second, 10000, 10000)
	if n.UsedBytes() != "100" || !n.TrafficPeriodPartial {
		t.Fatal("topology change counted lifetime bytes", n)
	}
	m.Iface.Value = nil
	if f.s.Accept(n.ID, at.Add(4*time.Second), m) {
		t.Fatal("missing interface value accepted")
	}
}

func TestControllerDayUsesLocalTimezoneAndDST(t *testing.T) {
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 3, 8, 0, 0, 0, 0, loc)
	f := setup(t, start, loc)
	n := f.create(DefaultNodeConfig("node"))
	f.sample(n.ID, start, 0, 0)
	// This local day lasts 23 hours. Only the final 15 minutes belong to Mar 9.
	end := time.Date(2026, 3, 9, 0, 15, 0, 0, loc)
	n = f.sample(n.ID, end, 5580, 2790)
	if *n.TrafficDay != "2026-03-09" || n.TrafficTodayRXBytes != "60" || n.TrafficTodayTXBytes != "30" {
		t.Fatal(n)
	}
	if !n.TrafficTodayPartial {
		t.Fatal("crossing after a reporting gap not marked partial")
	}
	if n.TrafficPeriodRXBytes != "5580" {
		t.Fatal(n.TrafficPeriodRXBytes)
	}
	// Positive UTC offset crosses its date before UTC does.
	sh, _ := time.LoadLocation("Asia/Shanghai")
	g := setup(t, utc("2026-09-28T15:59:59Z"), sh)
	p := g.create(DefaultNodeConfig("node"))
	g.sample(p.ID, utc("2026-09-28T15:59:59Z"), 100, 100)
	p = g.sample(p.ID, utc("2026-09-28T16:00:01Z"), 200, 300)
	if *p.TrafficDay != "2026-09-29" || p.TrafficTodayRXBytes != "50" || p.TrafficTodayTXBytes != "100" {
		t.Fatal(p)
	}
}

func TestMonthEndAndManualResetKeepBaseline(t *testing.T) {
	at := utc("2026-01-31T00:00:00Z")
	f := setup(t, at, time.UTC)
	cfg := DefaultNodeConfig("node")
	cfg.TrafficResetDay = 31
	n := f.create(cfg)
	f.sample(n.ID, at, 0, 0)
	n = f.sample(n.ID, utc("2026-02-28T00:00:00Z"), 1000, 500)
	if n.UsedBytes() != "0" || *n.TrafficPeriodEndAtMS != utc("2026-03-31T00:00:00Z").UnixMilli() {
		t.Fatal(n)
	}
	f.clock.Store(utc("2026-03-01T12:00:00Z").UnixMilli())
	var err error
	cfg = n.NodeConfig
	cfg.TrafficResetMode = "manual"
	n, err = f.s.UpdateNode(context.Background(), n.ID, cfg, ptr("100"), false, n.ConfigRevision)
	if err != nil {
		t.Fatal(err)
	}
	if n.TrafficPeriodEndAtMS != nil || n.UsedBytes() != "100" {
		t.Fatal(n)
	}
	f.clock.Store(utc("2026-03-01T12:00:10Z").UnixMilli())
	n, err = f.s.UpdateNode(context.Background(), n.ID, n.NodeConfig, nil, true, n.ConfigRevision)
	if err != nil || n.UsedBytes() != "0" || n.CounterRXBytes == nil || *n.CounterRXBytes != "1000" {
		t.Fatal(n, err)
	}
	if *n.TrafficPeriodStartAtMS != f.clock.Load() {
		t.Fatal(n)
	}
}

func TestManualResetSplitsPendingCounterDelta(t *testing.T) {
	at := utc("2026-09-28T12:00:00Z")
	f := setup(t, at, time.UTC)
	cfg := DefaultNodeConfig("node")
	cfg.TrafficResetMode = "manual"
	n := f.create(cfg)
	n = f.sample(n.ID, at, 100, 100)
	f.clock.Store(at.Add(5 * time.Second).UnixMilli())
	var err error
	n, err = f.s.UpdateNode(context.Background(), n.ID, n.NodeConfig, nil, true, n.ConfigRevision)
	if err != nil {
		t.Fatal(err)
	}
	n = f.sample(n.ID, at.Add(10*time.Second), 200, 200)
	if n.UsedBytes() != "50" || n.TrafficTodayRXBytes != "100" {
		t.Fatal(n)
	}
}

func TestCounterResetInvalidReportsAndRestart(t *testing.T) {
	at := utc("2026-09-28T12:00:00Z")
	f := setup(t, at, time.UTC)
	n := f.create(DefaultNodeConfig("node"))
	f.sample(n.ID, at, 100, 100)
	n = f.sample(n.ID, at.Add(time.Second), 200, 150)
	if err := f.s.Close(); err != nil {
		t.Fatal(err)
	}
	var err error
	f.s, err = Open(f.cfg)
	if err != nil {
		t.Fatal(err)
	}
	n = f.sample(n.ID, at.Add(2*time.Second), 300, 200)
	if n.UsedBytes() != "200" {
		t.Fatal(n)
	}
	data, _ := json.Marshal(n)
	if strings.Contains(string(data), "online") || strings.Contains(string(data), "counter_boot") {
		t.Fatal("baseline leaked as live state")
	}
	m := metrics(10000, 10000)
	m.BootID.Value = ptr("new-boot")
	f.clock.Store(at.Add(3 * time.Second).UnixMilli())
	if !f.s.Accept(n.ID, at.Add(3*time.Second), m) {
		t.Fatal("rejected")
	}
	if err = f.s.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	n, err = f.s.Get(context.Background(), n.ID)
	if err != nil || n.UsedBytes() != "200" {
		t.Fatal(n, err)
	}
	if f.s.Accept(n.ID, at.Add(4*time.Second), shared.Metrics{}) {
		t.Fatal("invalid report accepted")
	}
	n = f.sample(n.ID, at.Add(5*time.Second), 1, 1)
	if n.UsedBytes() != "200" || !n.TrafficPeriodPartial {
		t.Fatal(n)
	}
	if *n.CounterRXBytes != "1" {
		t.Fatal(n)
	}
}

func TestRollbackKeepsCounterAndUsageAtomic(t *testing.T) {
	at := utc("2026-09-28T12:00:00Z")
	f := setup(t, at, time.UTC)
	n := f.create(DefaultNodeConfig("node"))
	f.sample(n.ID, at, 100, 100)
	err := f.s.call(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`CREATE TRIGGER reject_sample BEFORE UPDATE ON nodes WHEN NEW.counter_rx_bytes='200' BEGIN SELECT RAISE(ABORT,'test failure'); END`)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	f.clock.Store(at.Add(time.Second).UnixMilli())
	if !f.s.Accept(n.ID, at.Add(time.Second), metrics(200, 200)) {
		t.Fatal("rejected")
	}
	if err = f.s.Flush(context.Background()); err == nil {
		t.Fatal("failed transaction not reported")
	}
	if f.s.Healthy() {
		t.Fatal("failed accounting reported healthy")
	}
	n, err = f.s.Get(context.Background(), n.ID)
	if err != nil || *n.CounterRXBytes != "100" || n.UsedBytes() != "0" {
		t.Fatal(n, err)
	}
	err = f.s.call(context.Background(), func(tx *sql.Tx) error { _, err := tx.Exec("DROP TRIGGER reject_sample"); return err })
	if err != nil {
		t.Fatal(err)
	}
	n = f.sample(n.ID, at.Add(2*time.Second), 300, 300)
	if n.UsedBytes() != "200" {
		t.Fatal("retry duplicated/lost bytes", n)
	}
	if !f.s.Healthy() {
		t.Fatal("accounting did not recover")
	}
}

func TestValidationErrorsAreDistinctFromStorageFailures(t *testing.T) {
	f := setup(t, utc("2026-09-28T12:00:00Z"), time.UTC)
	cfg := DefaultNodeConfig("node")
	if _, err := f.s.CreateNode(context.Background(), cfg, "secret"); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	cfg.TrafficQuotaBytes = ptr("01")
	if _, err := f.s.CreateNode(context.Background(), cfg, strings.Repeat("a", 64)); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	if _, err := f.s.Get(context.Background(), "01"); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	if _, err := f.s.Get(context.Background(), "999"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	n := f.create(DefaultNodeConfig("node"))
	if _, err := f.s.CreateNode(context.Background(), n.NodeConfig, n.TokenSHA256); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	if !f.s.Healthy() {
		t.Fatal("bad administrator input degraded accounting")
	}
}

func TestNodeLimitIsTransactionalConflict(t *testing.T) {
	f := setup(t, utc("2026-09-28T12:00:00Z"), time.UTC)
	// Seed near the cap in one transaction; exercise the API for the boundary.
	err := f.s.call(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`WITH RECURSIVE ids(n) AS (
 SELECT 1 UNION ALL SELECT n+1 FROM ids WHERE n<1023
) INSERT INTO nodes(name,token_sha256,created_at_ms,updated_at_ms)
 SELECT 'fixture',printf('%064x',n),0,0 FROM ids`)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	n, err := f.s.CreateNode(context.Background(), DefaultNodeConfig("last"), strings.Repeat("a", 64))
	if err != nil || n.ID != "1024" {
		t.Fatal(n, err)
	}
	if _, err = f.s.CreateNode(context.Background(), n.NodeConfig, strings.Repeat("b", 64)); !errors.Is(err, ErrConflict) {
		t.Fatal("limit must map to HTTP 409", err)
	}
	if err = f.s.DeleteNode(context.Background(), n.ID); err != nil {
		t.Fatal(err)
	}
	n, err = f.s.CreateNode(context.Background(), n.NodeConfig, strings.Repeat("b", 64))
	if err != nil || n.ID != "1025" {
		t.Fatal("capacity did not recover without reusing an ID", n, err)
	}
}

func TestEndedContextNeverStartsATransaction(t *testing.T) {
	f := setup(t, utc("2026-09-28T12:00:00Z"), time.UTC)
	n := f.create(DefaultNodeConfig("node"))
	renamed := n.NodeConfig
	renamed.Name = "renamed"
	tests := []struct {
		name string
		run  func(context.Context) (bool, error)
	}{
		{"get", func(ctx context.Context) (bool, error) { v, e := f.s.Get(ctx, n.ID); return v == nil, e }},
		{"nodes", func(ctx context.Context) (bool, error) { v, e := f.s.Nodes(ctx); return v == nil, e }},
		{"probes", func(ctx context.Context) (bool, error) { v, e := f.s.ReadProbes(ctx); return v == nil, e }},
		{"create", func(ctx context.Context) (bool, error) {
			v, e := f.s.CreateNode(ctx, DefaultNodeConfig("unwanted"), strings.Repeat("c", 64))
			return v == nil, e
		}},
		{"update", func(ctx context.Context) (bool, error) {
			v, e := f.s.UpdateNode(ctx, n.ID, renamed, nil, false, n.ConfigRevision)
			return v == nil, e
		}},
		{"delete", func(ctx context.Context) (bool, error) { return true, f.s.DeleteNode(ctx, n.ID) }},
		{"prune", func(ctx context.Context) (bool, error) { return true, f.s.PruneTunnels(ctx) }},
		{"flush", func(ctx context.Context) (bool, error) { return true, f.s.Flush(ctx) }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			if empty, err := tc.run(ctx); !empty || !errors.Is(err, context.Canceled) {
				t.Fatal("a canceled call ran", empty, err)
			}
			// 写入被占用时，调用方等到自己的期限就放弃，而不是等事务轮到它。
			release := holdWrite(t, f.s)
			ctx, cancel = context.WithTimeout(context.Background(), 20*time.Millisecond)
			defer cancel()
			empty, err := tc.run(ctx)
			release()
			if !empty || !errors.Is(err, context.DeadlineExceeded) {
				t.Fatal("a call outlived its deadline while waiting", empty, err)
			}
		})
	}
	nodes, err := f.s.Nodes(context.Background())
	if err != nil || len(nodes) != 1 || nodes[0].Name != "node" || nodes[0].ConfigRevision != n.ConfigRevision {
		t.Fatal("a refused call still wrote", nodes, err)
	}
	if !f.s.Healthy() {
		t.Fatal("caller errors degraded accounting")
	}
}

func TestStartedTransactionReportsItsRealOutcome(t *testing.T) {
	at := utc("2026-09-28T12:00:00Z")
	// CreateNode reads the clock inside its transaction, so cancelling there
	// models a caller that gives up after the transaction has started.
	giveUp := func() {}
	s, err := Open(Config{Path: filepath.Join(t.TempDir(), "private", "control.sqlite"), Location: time.UTC, Now: func() time.Time { giveUp(); return at }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	create := func(name string) (*Node, error, bool) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		giveUp = cancel
		n, err := s.CreateNode(ctx, DefaultNodeConfig(name), strings.Repeat("a", 64))
		return n, err, ctx.Err() != nil
	}
	n, err, gaveUp := create("node")
	if err != nil || !gaveUp {
		t.Fatal("a committed transaction was not reported as committed", n, err, gaveUp)
	}
	if _, err, gaveUp = create("twin"); !errors.Is(err, ErrConflict) || !gaveUp {
		t.Fatal("a rolled back transaction did not report its own error", err, gaveUp)
	}
	giveUp = func() {}
	nodes, err := s.Nodes(context.Background())
	if err != nil || len(nodes) != 1 || nodes[0].ID != n.ID || nodes[0].Name != "node" {
		t.Fatal("stored nodes differ from the reported outcomes", nodes, err)
	}
}

func TestTrafficPartialTracksCurrentRanges(t *testing.T) {
	check := func(t *testing.T, n *Node, todayRX, todayTX, periodRX, periodTX string, todayPartial, periodPartial bool) {
		t.Helper()
		if n.TrafficTodayRXBytes != todayRX || n.TrafficTodayTXBytes != todayTX ||
			n.TrafficPeriodRXBytes != periodRX || n.TrafficPeriodTXBytes != periodTX ||
			n.TrafficTodayPartial != todayPartial || n.TrafficPeriodPartial != periodPartial {
			t.Fatalf("today=(%s,%s,partial=%t), period=(%s,%s,partial=%t); want today=(%s,%s,partial=%t), period=(%s,%s,partial=%t)",
				n.TrafficTodayRXBytes, n.TrafficTodayTXBytes, n.TrafficTodayPartial,
				n.TrafficPeriodRXBytes, n.TrafficPeriodTXBytes, n.TrafficPeriodPartial,
				todayRX, todayTX, todayPartial, periodRX, periodTX, periodPartial)
		}
	}

	t.Run("first connection and restart", func(t *testing.T) {
		at := utc("2026-09-28T12:00:00Z")
		f := setup(t, at, time.UTC)
		n := f.create(DefaultNodeConfig("node"))
		n = f.sample(n.ID, at, 1000000, 2000000)
		check(t, n, "0", "0", "0", "0", true, true)
		n = f.sample(n.ID, at.Add(time.Second), 1000100, 2000050)
		check(t, n, "100", "50", "100", "50", true, true)
		var err error
		n, err = f.s.UpdateNode(context.Background(), n.ID, n.NodeConfig, ptr("150"), false, n.ConfigRevision)
		if err != nil || n.UsedBytes() != "150" {
			t.Fatal(n, err)
		}
		check(t, n, "100", "50", "100", "50", true, true)
		if err := f.s.Close(); err != nil {
			t.Fatal(err)
		}
		f.s, err = Open(f.cfg)
		if err != nil {
			t.Fatal(err)
		}
		n = f.sample(n.ID, at.Add(2*time.Second), 1000200, 2000100)
		check(t, n, "200", "100", "200", "100", true, true)
		if n.UsedBytes() != "250" {
			t.Fatal("calibrated usage did not survive restart", n)
		}
	})

	for _, discontinuity := range []string{"boot change", "counter rollback", "reporting gap"} {
		t.Run(discontinuity, func(t *testing.T) {
			at := utc("2026-10-01T00:00:00Z")
			f := setup(t, at, time.UTC)
			n := f.create(DefaultNodeConfig("node"))
			n = f.sample(n.ID, at, 1000, 2000)
			check(t, n, "0", "0", "0", "0", false, false)
			n = f.sample(n.ID, at.Add(time.Second), 1100, 2050)
			check(t, n, "100", "50", "100", "50", false, false)

			offset := 2 * time.Second
			m := metrics(10, 20)
			wantRX, wantTX, finalRX, finalTX := "100", "50", "150", "75"
			if discontinuity == "boot change" {
				m.BootID.Value = ptr("boot-b")
			} else if discontinuity == "reporting gap" {
				offset = 30 * time.Second
				m = metrics(1200, 2100)
				wantRX, wantTX, finalRX, finalTX = "200", "100", "250", "125"
			}
			n = f.report(n.ID, at.Add(offset), m)
			check(t, n, wantRX, wantTX, wantRX, wantTX, true, true)
			m.NetRXTotal.Value = ptr(*m.NetRXTotal.Value + 50)
			m.NetTXTotal.Value = ptr(*m.NetTXTotal.Value + 25)
			n = f.report(n.ID, at.Add(offset+time.Second), m)
			check(t, n, finalRX, finalTX, finalRX, finalTX, true, true)
		})
	}

	t.Run("continuous day crossing starts a complete day", func(t *testing.T) {
		at := utc("2026-09-28T23:59:59Z")
		f := setup(t, at, time.UTC)
		cfg := DefaultNodeConfig("node")
		cfg.TrafficResetMode = "manual"
		n := f.create(cfg)
		n = f.sample(n.ID, at, 1000, 2000)
		check(t, n, "0", "0", "0", "0", true, false)
		n = f.sample(n.ID, at.Add(2*time.Second), 1200, 2100)
		check(t, n, "100", "50", "200", "100", false, false)
		n = f.sample(n.ID, at.Add(3*time.Second), 1300, 2150)
		check(t, n, "200", "100", "300", "150", false, false)
	})

	t.Run("continuous month crossing starts complete ranges", func(t *testing.T) {
		at := utc("2026-09-30T23:59:59Z")
		f := setup(t, at, time.UTC)
		n := f.create(DefaultNodeConfig("node"))
		n = f.sample(n.ID, at, 1000, 2000)
		check(t, n, "0", "0", "0", "0", true, true)
		n = f.sample(n.ID, at.Add(2*time.Second), 1200, 2100)
		check(t, n, "100", "50", "100", "50", false, false)
		n = f.sample(n.ID, at.Add(3*time.Second), 1300, 2150)
		check(t, n, "200", "100", "200", "100", false, false)
	})

	t.Run("crossing after a reporting gap stays partial", func(t *testing.T) {
		at := utc("2026-09-30T23:59:50Z")
		f := setup(t, at, time.UTC)
		n := f.create(DefaultNodeConfig("node"))
		f.sample(n.ID, at, 1000, 2000)
		// 30 s without a report: one third of the delta is before midnight.
		n = f.sample(n.ID, at.Add(30*time.Second), 1300, 2150)
		check(t, n, "200", "100", "200", "100", true, true)
		n = f.sample(n.ID, at.Add(31*time.Second), 1400, 2200)
		check(t, n, "300", "150", "300", "150", true, true)
	})

	t.Run("new day without a report stays partial", func(t *testing.T) {
		at := utc("2026-09-28T23:59:59Z")
		f := setup(t, at, time.UTC)
		n := f.create(DefaultNodeConfig("node"))
		f.sample(n.ID, at, 1000, 2000)
		// The node goes silent; only the clock crosses midnight.
		f.clock.Store(at.Add(time.Hour).UnixMilli())
		n, err := f.s.Get(context.Background(), n.ID)
		if err != nil {
			t.Fatal(err)
		}
		if *n.TrafficDay != "2026-09-29" {
			t.Fatal(*n.TrafficDay)
		}
		check(t, n, "0", "0", "0", "0", true, true)
	})

	t.Run("continuous manual reset keeps exact day", func(t *testing.T) {
		at := utc("2026-10-01T00:00:00Z")
		f := setup(t, at, time.UTC)
		cfg := DefaultNodeConfig("node")
		cfg.TrafficResetMode = "manual"
		n := f.create(cfg)
		n = f.sample(n.ID, at, 1000, 2000)
		f.clock.Store(at.Add(5 * time.Second).UnixMilli())
		var err error
		n, err = f.s.UpdateNode(context.Background(), n.ID, cfg, nil, true, n.ConfigRevision)
		if err != nil {
			t.Fatal(err)
		}
		// Pending until the first delta across the reset is seen.
		check(t, n, "0", "0", "0", "0", false, true)
		n = f.sample(n.ID, at.Add(10*time.Second), 1100, 2200)
		check(t, n, "100", "200", "50", "100", false, false)
		n = f.sample(n.ID, at.Add(11*time.Second), 1200, 2250)
		check(t, n, "200", "250", "150", "150", false, false)
	})

	for _, boundary := range []string{"day", "month", "month with boot change"} {
		t.Run("exact "+boundary+" boundary", func(t *testing.T) {
			at := utc("2026-09-28T23:59:59Z")
			cfg := DefaultNodeConfig("node")
			if boundary != "day" {
				// The plan resets at Shanghai midnight, inside the UTC day.
				at = utc("2026-09-30T15:59:59Z")
				cfg.TrafficResetTimezone = "Asia/Shanghai"
			}
			f := setup(t, at, time.UTC)
			n := f.create(cfg)
			n = f.sample(n.ID, at, 1000, 2000)
			check(t, n, "0", "0", "0", "0", true, true)
			m := metrics(1100, 2050)
			if boundary == "month with boot change" {
				m = metrics(10, 20)
				m.BootID.Value = ptr("boot-b")
			}
			n = f.report(n.ID, at.Add(time.Second), m)
			switch boundary {
			case "day":
				check(t, n, "0", "0", "100", "50", false, true)
			case "month":
				check(t, n, "100", "50", "0", "0", true, false)
			default:
				check(t, n, "0", "0", "0", "0", true, false)
			}
			m.NetRXTotal.Value = ptr(*m.NetRXTotal.Value + 100)
			m.NetTXTotal.Value = ptr(*m.NetTXTotal.Value + 50)
			n = f.report(n.ID, at.Add(2*time.Second), m)
			switch boundary {
			case "day":
				check(t, n, "100", "50", "200", "100", false, true)
			case "month":
				check(t, n, "200", "100", "100", "50", true, false)
			default:
				check(t, n, "100", "50", "100", "50", true, false)
			}
		})
	}

	t.Run("exact manual reset clears only period", func(t *testing.T) {
		at := utc("2026-09-28T12:00:00Z")
		f := setup(t, at, time.UTC)
		cfg := DefaultNodeConfig("node")
		cfg.TrafficResetMode = "manual"
		n := f.create(cfg)
		n = f.sample(n.ID, at.Add(time.Second), 1000, 2000)
		n = f.sample(n.ID, at.Add(2*time.Second), 1100, 2050)
		check(t, n, "100", "50", "100", "50", true, true)
		var err error
		n, err = f.s.UpdateNode(context.Background(), n.ID, cfg, nil, true, n.ConfigRevision)
		if err != nil {
			t.Fatal(err)
		}
		check(t, n, "100", "50", "0", "0", true, false)
		n = f.sample(n.ID, at.Add(3*time.Second), 1200, 2100)
		check(t, n, "200", "100", "100", "50", true, false)
	})
}

func TestStorageFailureDegradesAccountingUntilABatchSucceeds(t *testing.T) {
	at := utc("2026-09-28T12:00:00Z")
	f := setup(t, at, time.UTC)
	n := f.create(DefaultNodeConfig("node"))
	failure := errors.New("test database failure")
	if err := f.s.call(context.Background(), func(*sql.Tx) error { return failure }); !errors.Is(err, failure) || f.s.Healthy() {
		t.Fatal("storage failure not reflected in health", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := f.s.Nodes(ctx); !errors.Is(err, context.Canceled) || f.s.Healthy() {
		t.Fatal("cancellation cleared an existing storage failure", err)
	}
	f.sample(n.ID, at, 100, 100)
	if !f.s.Healthy() {
		t.Fatal("a successful batch did not restore health")
	}
}

func TestStaleIngestErrorFlushKeepsRecoveredHealth(t *testing.T) {
	at := utc("2026-09-28T12:00:00Z")
	f := setup(t, at, time.UTC)
	n := f.create(DefaultNodeConfig("node"))
	f.sample(n.ID, at, 100, 100)
	err := f.s.call(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`CREATE TRIGGER reject_sample BEFORE UPDATE ON nodes WHEN NEW.counter_rx_bytes='200' BEGIN SELECT RAISE(ABORT,'test failure'); END`)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	waitHealth := func(want bool) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for f.s.Healthy() != want && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}
		if f.s.Healthy() != want {
			t.Fatal("accounting health did not become", want)
		}
	}
	f.clock.Store(at.Add(time.Second).UnixMilli())
	if !f.s.Accept(n.ID, at.Add(time.Second), metrics(200, 200)) {
		t.Fatal("rejected")
	}
	waitHealth(false)
	err = f.s.call(context.Background(), func(tx *sql.Tx) error { _, err := tx.Exec("DROP TRIGGER reject_sample"); return err })
	if err != nil {
		t.Fatal(err)
	}
	// 下一个成功批次从持久基线恢复健康，但失败的批次仍由 Flush 转述一次。
	f.clock.Store(at.Add(2 * time.Second).UnixMilli())
	if !f.s.Accept(n.ID, at.Add(2*time.Second), metrics(300, 300)) {
		t.Fatal("rejected")
	}
	waitHealth(true)
	if err = f.s.Flush(context.Background()); err == nil {
		t.Fatal("stale ingest error not reported")
	}
	if !f.s.Healthy() {
		t.Fatal("stale ingest error degraded recovered accounting")
	}
	if err = f.s.Flush(context.Background()); err != nil {
		t.Fatal("ingest error was not cleared", err)
	}
}

func TestFullBufferDropsSamplesWithoutBlocking(t *testing.T) {
	at := utc("2026-09-28T12:00:00Z")
	s, err := Open(Config{Path: filepath.Join(t.TempDir(), "private", "control.sqlite"), QueueCapacity: 8, Location: time.UTC, Now: func() time.Time { return at }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	n, err := s.CreateNode(context.Background(), DefaultNodeConfig("node"), strings.Repeat("a", 64))
	if err != nil {
		t.Fatal(err)
	}
	// 写入被占用期间缓冲只进不出；Accept 若会阻塞，本测试将卡在这里。
	release := holdWrite(t, s)
	for i := 1; i <= 8; i++ {
		if !s.Accept(n.ID, at.Add(time.Duration(i)*time.Second), metrics(uint64(100*i), uint64(100*i))) {
			t.Fatal("sample rejected below capacity", i)
		}
	}
	if s.Accept(n.ID, at.Add(9*time.Second), metrics(900, 900)) {
		t.Fatal("sample accepted beyond capacity")
	}
	if s.Healthy() {
		t.Fatal("a dropped sample left accounting healthy")
	}
	release()
	if err = s.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	got, err := s.Get(context.Background(), n.ID)
	if err != nil || *got.CounterRXBytes != "800" || got.UsedBytes() != "700" {
		t.Fatal("buffered samples were not written in order", got, err)
	}
	if !s.Healthy() {
		t.Fatal("a successful batch did not restore health")
	}
}

// A panic while accounting must cost one batch, not the process that also
// carries native forwarding, and the background writer must keep running.
func TestIngestPanicCostsOneBatchAndKeepsTheWriter(t *testing.T) {
	at := utc("2026-09-28T12:00:00Z")
	var broken atomic.Bool
	cfg := Config{Path: filepath.Join(t.TempDir(), "private", "control.sqlite"), Location: time.UTC, Now: func() time.Time {
		if broken.Load() {
			panic("test accounting panic")
		}
		return at
	}}
	s, err := Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	n, err := s.CreateNode(context.Background(), DefaultNodeConfig("node"), strings.Repeat("a", 64))
	if err != nil {
		t.Fatal(err)
	}
	// Flush is not called while waiting, so only the background writer can
	// have produced each health change.
	waitHealth := func(want bool) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for s.Healthy() != want && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}
		if s.Healthy() != want {
			t.Fatal("accounting health did not become", want)
		}
	}
	broken.Store(true)
	if !s.Accept(n.ID, at.Add(time.Second), metrics(100, 100)) {
		t.Fatal("sample rejected")
	}
	waitHealth(false)
	broken.Store(false)
	if !s.Accept(n.ID, at.Add(2*time.Second), metrics(200, 200)) {
		t.Fatal("sample rejected after the panic")
	}
	waitHealth(true)
	if err = s.Flush(context.Background()); !errors.Is(err, errIngestPanic) {
		t.Fatal("panicked batch was not reported", err)
	}
	if err = s.Flush(context.Background()); err != nil {
		t.Fatal("panicked batch was reported twice", err)
	}
}

func TestCloseWritesAcceptedSamples(t *testing.T) {
	at := utc("2026-09-28T12:00:00Z")
	cfg := Config{Path: filepath.Join(t.TempDir(), "private", "control.sqlite"), Location: time.UTC, Now: func() time.Time { return at }}
	s, err := Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	n, err := s.CreateNode(context.Background(), DefaultNodeConfig("node"), strings.Repeat("a", 64))
	if err != nil {
		t.Fatal(err)
	}
	// 300 条超过单个事务的 256 条上限，且在 Close 开始时全部还在缓冲里。
	release := holdWrite(t, s)
	for i := 1; i <= 300; i++ {
		if !s.Accept(n.ID, at.Add(time.Duration(i)*time.Second), metrics(uint64(10*i), uint64(5*i))) {
			t.Fatal("sample rejected", i)
		}
	}
	closed := make(chan error, 1)
	go func() { closed <- s.Close() }()
	release()
	if err = <-closed; err != nil {
		t.Fatal(err)
	}
	if s.Accept(n.ID, at.Add(301*time.Second), metrics(3010, 1505)) {
		t.Fatal("a closed store accepted a sample")
	}
	if _, err = s.Get(context.Background(), n.ID); !errors.Is(err, ErrClosed) {
		t.Fatal("a closed store served a call", err)
	}
	s, err = Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	got, err := s.Get(context.Background(), n.ID)
	if err != nil || *got.CounterRXBytes != "3000" || got.TrafficPeriodRXBytes != "2990" || got.TrafficPeriodTXBytes != "1495" {
		t.Fatal("Close lost accepted samples", got, err)
	}
}

func TestInvalidStoredTimezoneFallsBackToUTC(t *testing.T) {
	at := utc("2026-09-28T12:00:00Z")
	f := setup(t, at, time.UTC)
	n := f.create(DefaultNodeConfig("node"))
	// validateConfig 不会放行非法时区；用一个不存在的名字模拟主机时区数据后来缺失。
	err := f.s.call(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec("UPDATE nodes SET traffic_reset_timezone='Bogus/Zone' WHERE id=?", n.ID)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := f.s.Get(context.Background(), n.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.TrafficPeriodEndAtMS == nil || *got.TrafficPeriodEndAtMS != utc("2026-10-01T00:00:00Z").UnixMilli() {
		t.Fatal("an invalid stored timezone must fall back to UTC", got)
	}
	// 采样路径同样回退，不因时区加载失败而中断记账。
	n = f.sample(n.ID, at, 100, 100)
	if n.UsedBytes() != "0" {
		t.Fatal(n)
	}
}

func TestLargeCountersAndCredentialUniqueness(t *testing.T) {
	at := utc("2026-09-28T12:00:00Z")
	f := setup(t, at, time.UTC)
	n := f.create(DefaultNodeConfig("node"))
	f.sample(n.ID, at, 0, 0)
	n = f.sample(n.ID, at.Add(time.Second), ^uint64(0), ^uint64(0))
	cfg := n.NodeConfig
	cfg.TrafficMode = "total"
	n, err := f.s.UpdateNode(context.Background(), n.ID, cfg, ptr("36893488147419103230"), false, n.ConfigRevision)
	if err != nil || n.UsedBytes() != "36893488147419103230" {
		t.Fatal(n, err)
	}
	if _, err = f.s.CreateNode(context.Background(), cfg, n.TokenSHA256); err == nil {
		t.Fatal("duplicate token allowed")
	}
	st, err := os.Stat(f.cfg.Path)
	if err != nil || st.Mode().Perm() != 0600 {
		t.Fatal(st, err)
	}
}

// There is no migration. Only a new empty file or a database this release
// wrote may open; anything else is refused without being changed.
func TestOpenRefusesDatabasesFromOtherReleases(t *testing.T) {
	for name, prepare := range map[string]string{
		"older schema":   Schema + "PRAGMA user_version=12;",
		"newer schema":   Schema + "PRAGMA user_version=14;",
		"another app":    "CREATE TABLE notes(id INTEGER PRIMARY KEY); PRAGMA application_id=7; PRAGMA user_version=13;",
		"unmarked table": "CREATE TABLE notes(id INTEGER PRIMARY KEY);",
	} {
		t.Run(name, func(t *testing.T) {
			path := privateDatabasePath(t)
			db, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = db.Exec(prepare); err != nil {
				t.Fatal(err)
			}
			if err = db.Close(); err != nil {
				t.Fatal(err)
			}
			if err = os.Chmod(path, 0600); err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			s, err := Open(Config{Path: path})
			if err == nil {
				s.Close()
				t.Fatal("opened a database this release did not write")
			}
			if text := err.Error(); !strings.Contains(text, "unsupported control database") && !strings.Contains(text, "new empty database") {
				t.Fatal("refused for another reason:", err)
			}
			after, err := os.ReadFile(path)
			if err != nil || string(after) != string(before) {
				t.Fatal("refused database was modified")
			}
		})
	}
	path := privateDatabasePath(t)
	for range 2 {
		s, err := Open(Config{Path: path})
		if err != nil {
			t.Fatal("new or current database refused:", err)
		}
		if err = s.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

// Open's deployment self-check wants a directory only the owner can enter.
func privateDatabasePath(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(dir, "control.sqlite")
}
