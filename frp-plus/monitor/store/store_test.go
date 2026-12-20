package store

import (
	"context"
	"errors"
	"flag"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/VictoriaMetrics/VictoriaMetrics/lib/storage"
	"github.com/fatedier/frp/extension/frpmonitor/shared"
)

func field[T any](v T) shared.Field[T] { return shared.Field[T]{Value: &v, Quality: shared.QualityOK} }
func metrics(t *testing.T) shared.Metrics {
	t.Helper()
	raw, err := os.ReadFile("../../shared/testdata/report-first.json")
	if err != nil {
		t.Fatal(err)
	}
	f, err := shared.DecodeFrame(raw)
	if err != nil {
		t.Fatal(err)
	}
	return *f.Report.Metrics
}
func privateDir(t *testing.T) string {
	t.Helper()
	p := t.TempDir()
	if err := os.Chmod(p, 0700); err != nil {
		t.Fatal(err)
	}
	return p
}
func openTest(t *testing.T) *Store { t.Helper(); return openPath(t, privateDir(t), 30) }
func openPath(t *testing.T, path string, retention int) *Store {
	t.Helper()
	s, err := Open(Config{Path: path, RetentionDays: retention})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := s.Close(ctx); err != nil {
			t.Error(err)
		}
	})
	return s
}
func flush(t *testing.T, s *Store) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := s.Flush(ctx); err != nil {
		t.Fatal(err)
	}
}
func minute() time.Time { return time.Now().UTC().Truncate(time.Minute).Add(-5 * time.Minute) }

func TestActualTSDBQualityMeansAndMissingBuckets(t *testing.T) {
	s := openTest(t)
	at := minute()
	m := metrics(t)
	m.CPU = field(10.0)
	m.MemUsed = field(uint64(100))
	m.MemTotal = field(uint64(1000))
	if !s.Accept("1", at, m) {
		t.Fatal("accept")
	}
	m.CPU = field(20.0)
	m.MemUsed = field(uint64(200))
	s.Accept("1", at.Add(time.Second), m)
	m.CPU = shared.Field[float64]{Quality: shared.QualityUnavailable}
	s.Accept("1", at.Add(2*time.Second), m)
	flush(t, s)
	h, err := s.History(context.Background(), "1", at, at.Add(3*time.Minute), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	p := h.Points[0]
	if len(h.Points) != 3 || p.Samples != 3 || p.Fields["cpu"].Samples != 2 || p.Fields["cpu"].Value != 15 || math.Floor(p.Fields["mem_used"].Value) != 166 {
		t.Fatalf("wrong aggregate: %+v / %+v", p, p.Fields)
	}
	if h.Points[1].Fields != nil || h.Points[1].Samples != 0 {
		t.Fatal("missing bucket filled")
	}
	if err = s.scan(context.Background(), "frpmonitor_", 64, at, at.Add(time.Minute), func(name string, _ int64, _ float64) error {
		if !slices.Contains([]string{"reports", "cpu", "load1", "load2", "load3", "mem_total", "mem_used", "disk_total", "disk_used", "net_rx", "net_tx"}, name) {
			t.Errorf("a metric no chart reads is stored in TSDB: %s", name)
		}
		return nil
	}, tag{name: "node_id", value: "1"}); err != nil {
		t.Fatal(err)
	}
	// Only the real VictoriaMetrics directory layout is created, no history SQLite.
	if _, err = os.Stat(filepath.Join(s.cfg.Path, "data")); err != nil {
		t.Fatal("missing TSDB data directory", err)
	}
}

// A window rarely starts on a whole minute, but its first bucket does. That
// bucket holds the window's samples and none from the seconds before it.
func TestHistoryReadsOnlyTheRequestedWindow(t *testing.T) {
	s := openTest(t)
	at := minute().Add(-7 * 24 * time.Hour)
	from := at.Add(40 * time.Second)
	m := metrics(t)
	rx, tx := 10.0, 20.0
	totals := shared.ServerTotals{Proxies: 1, Rated: 1, Counted: 1, RXRate: &rx, TXRate: &tx}
	for at, cpu := range map[time.Time]float64{at.Add(10 * time.Second): 99, from.Add(10 * time.Minute): 42} {
		m.CPU = field(cpu)
		if !s.Accept("1", at, m) || !s.AcceptFRPSTotals("server", "", "", at, time.Second, totals, 1) {
			t.Fatal("sample rejected")
		}
	}
	flush(t, s)
	h, err := s.History(context.Background(), "1", from, from.Add(7*24*time.Hour), 30*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if p := h.Points[0]; !p.At.Equal(at) || p.Samples != 1 || p.Fields["cpu"] == nil || p.Fields["cpu"].Value != 42 {
		t.Fatalf("first bucket: %+v", p)
	}
	trend, err := s.FRPSHistory(context.Background(), "server", "", "", from, from.Add(7*24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if p := trend.Points[0]; p.AtMS != at.UnixMilli() || p.Samples != 1 || *p.RXRecordedBytes != "10" {
		t.Fatalf("first trend bucket: %+v", p)
	}
}

// A directory keeps a series for its whole retention, also one that is no
// longer written. Such series fit under the cap and stay out of the charts.
func TestHistoryIgnoresSeriesThatAreNoLongerWritten(t *testing.T) {
	s := openTest(t)
	at := minute()
	if !s.offer(event{node: "1", at: at, values: map[string]float64{"cpu": 10, "uptime": 5, "tcp": 1, "udp": 1, "procs": 1}}) {
		t.Fatal("sample rejected")
	}
	flush(t, s)
	h, err := s.History(context.Background(), "1", at, at.Add(time.Minute), time.Minute)
	if err != nil || h.Points[0].Samples != 1 || h.Points[0].Fields["cpu"].Value != 10 {
		t.Fatal(h, err)
	}
}

func TestReopenKeepsHistoryAndOneActiveInstance(t *testing.T) {
	path := privateDir(t)
	s := openPath(t, path, 30)
	at := minute()
	s.Accept("8", at, metrics(t))
	flush(t, s)
	if _, err := Open(Config{Path: privateDir(t)}); err == nil {
		t.Fatal("multiple TSDB instances")
	}
	if err := s.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	next := openPath(t, path, 30)
	h, err := next.History(context.Background(), "8", at, at.Add(time.Minute), time.Minute)
	if err != nil || h.Points[0].Samples != 1 {
		t.Fatal(h, err)
	}
}
func TestRetentionRemovesOldPartitionOnReopen(t *testing.T) {
	path := privateDir(t)
	s := openPath(t, path, 90)
	old := time.Now().UTC().AddDate(0, -2, 0).Truncate(time.Minute)
	s.Accept("1", old, metrics(t))
	flush(t, s)
	h, err := s.History(context.Background(), "1", old, old.Add(time.Minute), time.Minute)
	if err != nil || h.Points[0].Samples != 1 {
		t.Fatal(h, err)
	}
	if err = s.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	next := openPath(t, path, 1)
	h, err = next.History(context.Background(), "1", old, old.Add(time.Minute), time.Minute)
	if err != nil || h.Points[0].Samples != 0 {
		t.Fatal("expired partition survived", h, err)
	}
}
func TestFastSamplesAndDownsampling(t *testing.T) {
	s := openTest(t)
	at := minute()
	m := metrics(t)
	for i := 0; i < 10; i++ {
		s.Accept("1", at.Add(time.Duration(i)*100*time.Millisecond), m)
	}
	flush(t, s)
	h, err := s.History(context.Background(), "1", at, at.Add(time.Minute), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if h.Points[0].Samples != 10 {
		t.Fatal(h.Points[0])
	}
	h, err = s.History(context.Background(), "1", at.Add(-7*24*time.Hour), at, time.Minute)
	if err != nil || len(h.Points) > 500 || h.StepSeconds <= 60 {
		t.Fatal(h, err)
	}
}
func TestQueueBackpressureCloseAndCancellation(t *testing.T) {
	s := &Store{queue: make(chan event, 1), stop: make(chan struct{}), done: make(chan struct{})}
	e := event{node: "1"}
	if !s.offer(e) || s.offer(e) || s.Status().Dropped != 1 || !s.Status().Degraded {
		t.Fatal(s.Status())
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := s.Flush(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	s.closed = true
	if s.offer(e) {
		t.Fatal("closed store accepted")
	}
}
func TestQueryCancellationDoesNotChangeStorageHealth(t *testing.T) {
	s := openTest(t)
	at := minute()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.History(ctx, "1", at, at.Add(time.Minute), time.Minute); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if s.Status().Degraded {
		t.Fatal(s.Status())
	}
	ctx, cancel = context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	if _, err := s.History(ctx, "1", at, at.Add(time.Minute), time.Minute); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	if s.Status().Degraded {
		t.Fatal("caller deadline changed storage health", s.Status())
	}
}

func TestQueryErrorsDistinguishCallerAndStorageFailures(t *testing.T) {
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	for _, tt := range []struct {
		name   string
		parent context.Context
		err    error
		failed bool
	}{
		{"caller cancellation", canceled, context.Canceled, false},
		{"caller VM deadline", canceled, storage.ErrDeadlineExceeded, false},
		{"internal context budget", context.Background(), context.DeadlineExceeded, true},
		{"internal VM budget", context.Background(), storage.ErrDeadlineExceeded, true},
		{"failure during cancellation", canceled, errors.New("invalid history block"), true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := &Store{}
			if err := s.queryError(tt.parent, tt.err); err == nil {
				t.Fatal("query error lost")
			}
			if status := s.Status(); status.Degraded != tt.failed {
				t.Fatal(status)
			}
		})
	}

	s := openTest(t)
	at := minute()
	if !s.Accept("1", at, metrics(t)) {
		t.Fatal("sample rejected")
	}
	flush(t, s)
	for _, reason := range []string{"write_failed", "query_failed"} {
		s.failure.Store(&reason)
		if _, err := s.History(context.Background(), "1", at, at.Add(time.Minute), time.Minute); err != nil {
			t.Fatal(err)
		}
		if _, err := s.History(canceled, "1", at, at.Add(time.Minute), time.Minute); !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		if status := s.Status(); !status.Degraded || status.LastError != reason {
			t.Fatal("successful or canceled query changed an existing failure", status)
		}
	}
}

// flushReadyContext holds Flush before its response select until the worker
// has made both the answer and shutdown notification ready.
type flushReadyContext struct {
	context.Context
	ready <-chan struct{}
	calls int
}

func (c *flushReadyContext) Done() <-chan struct{} {
	c.calls++
	if c.calls == 2 {
		<-c.ready
	}
	return c.Context.Done()
}

func TestFlushPreservesAnswerWhenShutdownAlsoCompletes(t *testing.T) {
	failure := errors.New("test flush failure")
	for _, answer := range []error{nil, failure} {
		for range 32 {
			s := &Store{queue: make(chan event, 1), stop: make(chan struct{}), done: make(chan struct{})}
			ready := make(chan struct{})
			ctx := &flushReadyContext{Context: context.Background(), ready: ready}
			go func() {
				e := <-s.queue
				e.flush <- answer
				close(s.done)
				close(ready)
			}()
			if err := s.Flush(ctx); !errors.Is(err, answer) {
				t.Fatal("shutdown replaced the completed flush result", err, answer)
			}
		}
	}
	s := &Store{queue: make(chan event, 1), stop: make(chan struct{}), done: make(chan struct{})}
	ready := make(chan struct{})
	go func() {
		<-s.queue // No response: shutdown interrupted the request.
		close(s.done)
		close(ready)
	}()
	if err := s.Flush(&flushReadyContext{Context: context.Background(), ready: ready}); !errors.Is(err, ErrClosed) {
		t.Fatal("unanswered flush did not report shutdown", err)
	}
}
func TestPrivatePathLimitsAndMaskedOpenError(t *testing.T) {
	for _, cfg := range []Config{{}, {Path: "bad\npath"}, {Path: privateDir(t), RetentionDays: 366}, {Path: privateDir(t), QueueCapacity: 65537}} {
		if _, err := Open(cfg); err == nil {
			t.Fatal(cfg)
		}
	}
	p := privateDir(t)
	if err := os.Chmod(p, 0755); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(Config{Path: p}); err == nil {
		t.Fatal("public directory accepted")
	}
	path := privateDir(t)
	if err := os.WriteFile(filepath.Join(path, "flock.lock"), []byte{}, 0600); err != nil {
		t.Fatal(err)
	}
	// Invalid control paths are never included in exported status text.
	s := openTest(t)
	s.failure.Store(&[]string{"write_failed"}[0])
	if strings.Contains(s.Status().LastError, s.cfg.Path) {
		t.Fatal("path leaked")
	}
}
func TestConcurrentAcceptQueryClose(t *testing.T) {
	s := openTest(t)
	at := minute()
	m := metrics(t)
	var wg sync.WaitGroup
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				s.Accept("1", at.Add(time.Duration(j)*time.Second), m)
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 3; i++ {
			_, _ = s.History(context.Background(), "1", at, at.Add(time.Minute), time.Minute)
		}
	}()
	wg.Wait()
	if err := s.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s.Accept("1", at, m) {
		t.Fatal("closed store accepted")
	}
	if err := s.Flush(context.Background()); !errors.Is(err, ErrClosed) {
		t.Fatal(err)
	}
}
func TestExtremeFiniteValueDoesNotOverflowMean(t *testing.T) {
	s := openTest(t)
	at := minute()
	m := metrics(t)
	m.Load = field([]float64{math.MaxFloat64, 1, 1})
	s.Accept("1", at, m)
	s.Accept("1", at.Add(time.Second), m)
	flush(t, s)
	h, err := s.History(context.Background(), "1", at, at.Add(time.Minute), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if f := h.Points[0].Fields["load1"]; f == nil || math.IsInf(f.Value, 0) {
		t.Fatal(h.Points[0])
	}
}

// The native FRP executable uses Cobra rather than flag.Parse. Exercise that
// initialization state in a fresh process, before VM's process-global once runs.
func TestOpenWithUnparsedStandardFlagsAndCacheBudget(t *testing.T) {
	if os.Getenv("FRP_MONITOR_TSDB_UNPARSED") != "1" {
		cmd := exec.Command(os.Args[0], "-test.run=^TestOpenWithUnparsedStandardFlagsAndCacheBudget$")
		cmd.Env = append(os.Environ(), "FRP_MONITOR_TSDB_UNPARSED=1")
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("unparsed-flag initialization: %v\n%s", err, output)
		}
		return
	}
	previous := flag.CommandLine
	flag.CommandLine = flag.NewFlagSet("frp-plus", flag.ContinueOnError)
	previous.VisitAll(func(f *flag.Flag) { flag.CommandLine.Var(f.Value, f.Name, f.Usage) })
	if flag.Parsed() {
		t.Fatal("fixture already parsed")
	}
	s := openTest(t)
	var stats storage.Metrics
	s.db.UpdateMetrics(&stats)
	if !flag.Parsed() || stats.MetricIDCacheSizeMaxBytes > 64<<20 || stats.MetricIDCacheSizeMaxBytes == 0 {
		t.Fatalf("unbounded metric ID cache: %d", stats.MetricIDCacheSizeMaxBytes)
	}
}

func TestDefaultRetentionIsOneWeek(t *testing.T) {
	s := openPath(t, privateDir(t), 0)
	if s.cfg.RetentionDays != 7 {
		t.Fatal(s.cfg.RetentionDays)
	}
}

func TestMemoryBudget(t *testing.T) {
	for _, tt := range []struct {
		limit uint64
		want  int
	}{
		{0, 0}, {63 << 20, 0}, {64 << 20, 8 << 20}, {128 << 20, 16 << 20},
		{512 << 20, 64 << 20}, {1 << 30, 128 << 20}, {16 << 30, 128 << 20},
	} {
		got, err := memoryBudget(tt.limit)
		if tt.want == 0 {
			if err == nil {
				t.Fatalf("unsafe budget for %d", tt.limit)
			}
			continue
		}
		if err != nil || got != tt.want || uint64(got) >= tt.limit {
			t.Fatalf("limit=%d budget=%d error=%v", tt.limit, got, err)
		}
	}
}
func TestLowMemoryOpenNeverExitsProcess(t *testing.T) {
	if mode := os.Getenv("FRP_MONITOR_TSDB_MEMORY_TEST"); mode != "" {
		readMemoryLimit = func() (uint64, error) {
			if mode == "unknown" {
				return 0, errors.New("unavailable")
			}
			if mode == "too-small" {
				return 32 << 20, nil
			}
			return 128 << 20, nil
		}
		s, err := Open(Config{Path: privateDir(t)})
		if mode != "small" {
			if err == nil {
				s.Close(context.Background())
				t.Fatal("unsafe memory limit accepted")
			}
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		if got := flag.Lookup("memory.allowedBytes").Value.String(); got != "16777216" && got != "16MiB" {
			t.Fatalf("small-memory budget: %s", got)
		}
		if err = s.Close(context.Background()); err != nil {
			t.Fatal(err)
		}
		return
	}
	for _, mode := range []string{"unknown", "too-small", "small"} {
		cmd := exec.Command(os.Args[0], "-test.run=^TestLowMemoryOpenNeverExitsProcess$")
		cmd.Env = append(os.Environ(), "FRP_MONITOR_TSDB_MEMORY_TEST="+mode)
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("memory=%s: %v\n%s", mode, err, output)
		}
	}
}
