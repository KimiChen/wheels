package shared

import (
	"encoding/json"
	"math"
	"os"
	"strconv"
	"strings"
	"testing"
)

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile("testdata/" + name + ".json")
	if err != nil {
		t.Fatal(err)
	}
	return data
}
func fixtureFrame(t *testing.T, name string) *Frame {
	t.Helper()
	frame, err := DecodeFrame(fixture(t, name))
	if err != nil {
		t.Fatal(err)
	}
	return frame
}
func encodeFrame(t *testing.T, method string, params any) []byte {
	t.Helper()
	m := map[string]any{"jsonrpc": "2.0", "method": method, "params": params}
	if method == "hello" {
		m["id"] = "test-id"
	}
	data, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return data
}
func ok[T any](v T) Field[T]            { return Field[T]{Value: &v, Quality: QualityOK} }
func missing[T any](q Quality) Field[T] { return Field[T]{Quality: q} }

func TestGoldenFrames(t *testing.T) {
	for _, name := range []string{"hello", "report-first", "ping-tasks", "ping-result"} {
		t.Run(name, func(t *testing.T) { fixtureFrame(t, name) })
	}
	hello := fixtureFrame(t, "hello")
	if hello.ID != "hello-1" || !hello.Hello.Probe || hello.Hello.FRP.ProxyTotal != 2 {
		t.Fatalf("hello lost a field: %+v", hello.Hello)
	}
	report := fixtureFrame(t, "report-first").Report
	if report.Metrics.CPU.Value != nil || report.Metrics.CPU.Quality != QualityWarmingUp {
		t.Fatal("first CPU sample must be unknown")
	}
	if *report.Metrics.NetRXTotal.Value != math.MaxUint64 {
		t.Fatal("uint64 precision lost")
	}
	if *report.Metrics.NetTXTotal.Value != 9007199254740993 {
		t.Fatal("integer above JS safe limit changed")
	}
}

func TestEnvelopeRejection(t *testing.T) {
	hello := string(fixture(t, "hello"))
	report := string(fixture(t, "report-first"))
	tests := []struct{ name, data string }{
		{"empty", ""}, {"batch", "[" + hello + "]"}, {"trailing", hello + " {}"},
		{"wrong_rpc", strings.Replace(hello, `"2.0"`, `"1.0"`, 1)},
		{"numeric_id", strings.Replace(hello, `"id": "hello-1"`, `"id": 1`, 1)},
		{"long_id", strings.Replace(hello, `"id": "hello-1"`, `"id": "`+strings.Repeat("x", 65)+`"`, 1)},
		{"unknown_method", strings.Replace(hello, `"method": "hello"`, `"method": "exec"`, 1)},
		{"unknown_envelope", strings.Replace(hello, `"jsonrpc":`, `"extra":true,"jsonrpc":`, 1)},
		{"identity_in_body", strings.Replace(hello, `"schema": 1`, `"agent_id":"spoofed","schema":1`, 1)},
		{"other_revision", strings.Replace(hello, `"schema": 1`, `"session_id":"example","schema":1`, 1)},
		{"unsupported_schema", strings.Replace(hello, `"schema": 1`, `"schema": 2`, 1)},
		{"invalid_utf8", strings.Replace(hello, "example-node", string([]byte{255}), 1)},
		{"missing_params", `{"jsonrpc":"2.0","method":"hello","id":"x"}`},
		{"null_params", `{"jsonrpc":"2.0","method":"hello","id":"x","params":null}`},
		{"response", `{"jsonrpc":"2.0","id":"x","result":{}}`},
		{"missing_quality", strings.Replace(hello, `"quality": "ok"`, `"value": "x"`, 1)},
		{"negative_count", strings.Replace(hello, `"proxy_total": 2`, `"proxy_total": -1`, 1)},
		{"negative_uint", strings.Replace(report, `18446744073709551615`, `-1`, 1)},
		{"uint_overflow", strings.Replace(report, `18446744073709551615`, `18446744073709551616`, 1)},
		{"fractional_uint", strings.Replace(report, `18446744073709551615`, `0.5`, 1)},
		{"nonfinite_json", strings.Replace(report, `18446744073709551615`, `NaN`, 1)},
		{"long_string", strings.Replace(hello, "example-node", strings.Repeat("a", MaxStringBytes+1), 1)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := DecodeFrame([]byte(tt.data)); err == nil {
				t.Fatal("accepted invalid frame")
			}
		})
	}
	exact := strings.Replace(hello, "example-node", strings.Repeat("a", MaxStringBytes), 1)
	if _, err := DecodeFrame([]byte(exact)); err != nil {
		t.Fatalf("rejected a string at the limit: %v", err)
	}
}

func TestValidation(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*Report)
	}{
		{"negative_cpu", func(r *Report) { r.Metrics.CPU = ok(-1.0) }},
		{"cpu_over_100", func(r *Report) { r.Metrics.CPU = ok(100.001) }},
		{"cpu_nan", func(r *Report) { r.Metrics.CPU = ok(math.NaN()) }},
		{"load_inf", func(r *Report) { r.Metrics.Load = ok([]float64{0, 1, math.Inf(1)}) }},
		{"load_short", func(r *Report) { r.Metrics.Load = ok([]float64{0, 1}) }},
		{"load_negative", func(r *Report) { r.Metrics.Load = ok([]float64{0, -1, 0}) }},
		{"known_missing", func(r *Report) { r.Metrics.CPU = missing[float64](QualityOK) }},
		{"unknown_zero", func(r *Report) { r.Metrics.CPU = ok(0.0); r.Metrics.CPU.Quality = QualityWarmingUp }},
		{"unknown_quality", func(r *Report) { r.Metrics.CPU.Quality = "stale" }},
		{"used_exceeds_total", func(r *Report) { r.Metrics.MemUsed = ok(uint64(math.MaxUint64)) }},
		{"boot_id_missing", func(r *Report) { r.Metrics.BootID = missing[string](QualityUnavailable) }},
		{"invalid_frp_state", func(r *Report) { r.FRP = &FRP{ControlState: "happy"} }},
		{"running_exceeds_total", func(r *Report) { r.FRP = &FRP{ControlState: "connected", ProxyTotal: 1, ProxyRunning: 2} }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := fixtureFrame(t, "report-first").Report
			tt.mutate(r)
			if err := r.Validate(); err == nil {
				t.Fatal("accepted invalid report")
			}
		})
	}
	r := fixtureFrame(t, "report-first").Report
	r.Metrics.CPU = ok(0.0)
	r.Metrics.NetRX = ok(uint64(0))
	r.Metrics.NetTX = ok(uint64(0))
	r.FRP = &FRP{ControlState: "connected", ProxyTotal: 2, ProxyRunning: 2}
	if err := r.Validate(); err != nil {
		t.Fatalf("genuine zero must be valid: %v", err)
	}
	if _, err := DecodeFrame(encodeFrame(t, "report", r)); err != nil {
		t.Fatal(err)
	}
	r.Metrics.CPU = ok(100.0)
	if err := r.Validate(); err != nil {
		t.Fatalf("CPU 100 must be valid: %v", err)
	}
}

func TestProbeLimits(t *testing.T) {
	base := fixtureFrame(t, "ping-tasks").PingTasks
	tests := []struct {
		name   string
		mutate func(*PingTasks)
		valid  bool
	}{
		{"empty_complete_list", func(p *PingTasks) { p.Tasks = []PingTask{} }, true},
		{"null_list_is_empty", func(p *PingTasks) { p.Tasks = nil }, true},
		{"64_tasks", func(p *PingTasks) {
			task := p.Tasks[0]
			for i := 1; i < 64; i++ {
				task.ID = strconv.Itoa(i)
				p.Tasks = append(p.Tasks, task)
			}
		}, true},
		{"65_tasks", func(p *PingTasks) {
			task := p.Tasks[0]
			for i := 1; i < 65; i++ {
				task.ID = strconv.Itoa(i)
				p.Tasks = append(p.Tasks, task)
			}
		}, false},
		{"duplicate", func(p *PingTasks) { p.Tasks = append(p.Tasks, p.Tasks[0]) }, false},
		{"interval_4", func(p *PingTasks) { p.Tasks[0].Interval = 4 }, false},
		{"interval_3600", func(p *PingTasks) { p.Tasks[0].Interval = 3600 }, true},
		{"interval_3601", func(p *PingTasks) { p.Tasks[0].Interval = 3601 }, false},
		{"invalid_target", func(p *PingTasks) { p.Tasks[0].Target = "https://example.invalid" }, false},
		{"whitespace_host", func(p *PingTasks) { p.Tasks[0].Target = "bad host:443" }, false},
		{"ipv6_target", func(p *PingTasks) { p.Tasks[0].Target = "[2001:db8::1]:443" }, true},
		{"zero_port", func(p *PingTasks) { p.Tasks[0].Target = "example.invalid:0" }, false},
		{"large_port", func(p *PingTasks) { p.Tasks[0].Target = "example.invalid:65536" }, false},
		{"zero_version", func(p *PingTasks) { p.Version = 0 }, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := *base
			p.Tasks = append([]PingTask{}, base.Tasks...)
			tt.mutate(&p)
			_, err := DecodeFrame(encodeFrame(t, "ping.tasks", p))
			if (err == nil) != tt.valid {
				t.Fatalf("valid=%v error=%v", tt.valid, err)
			}
		})
	}
	for _, value := range []float64{-2, -0.5, 900.1, math.NaN(), math.Inf(1)} {
		p := fixtureFrame(t, "ping-result").PingResult
		p.LatencyMS = value
		if p.Validate() == nil {
			t.Errorf("accepted latency %v", value)
		}
	}
	for _, value := range []float64{-1, 0, 899.9, 900} {
		p := fixtureFrame(t, "ping-result").PingResult
		p.LatencyMS = value
		if err := p.Validate(); err != nil {
			t.Errorf("rejected latency %v: %v", value, err)
		}
	}
}

func TestHelloLimits(t *testing.T) {
	for _, test := range []struct {
		name   string
		mutate func(*Hello)
	}{
		{"invalid_ipv4", func(h *Hello) { h.Facts.IPv4 = ok("2001:db8::1") }},
		{"invalid_ipv6", func(h *Hello) { h.Facts.IPv6 = ok("192.0.2.1") }},
		{"zero_cores", func(h *Hello) { h.Facts.CPUCores = ok(uint32(0)) }},
		{"invalid_frp_state", func(h *Hello) { h.FRP.ControlState = "" }},
		{"running_exceeds_total", func(h *Hello) { h.FRP.ProxyRunning = h.FRP.ProxyTotal + 1 }},
	} {
		t.Run(test.name, func(t *testing.T) {
			h := fixtureFrame(t, "hello").Hello
			test.mutate(h)
			if h.Validate() == nil {
				t.Fatal("accepted invalid hello")
			}
		})
	}
	h := fixtureFrame(t, "hello").Hello
	h.FRP = nil
	if _, err := DecodeFrame(encodeFrame(t, "hello", h)); err != nil {
		t.Fatalf("a hello without an FRP summary must be valid: %v", err)
	}
}

func TestPublicPrecision(t *testing.T) {
	dto := fixtureFrame(t, "report-first").Report.Metrics.Public()
	if *dto.NetRXTotal.Value != "18446744073709551615" || *dto.NetTXTotal.Value != "9007199254740993" {
		t.Fatal("browser integer precision lost")
	}
	data, err := json.Marshal(dto)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"value":"18446744073709551615"`) {
		t.Fatal("browser counter must be JSON string")
	}
	if strings.Contains(string(data), "boot_id") || strings.Contains(string(data), "iface") {
		t.Fatal("public metrics exposed a private field")
	}
	if dto.CPU.Value != nil || dto.NetRX.Value != nil || dto.NetRX.Quality != QualityWarmingUp {
		t.Fatal("unknown value was coerced")
	}
}

func FuzzDecodeFrame(f *testing.F) {
	for _, name := range []string{"hello", "report-first", "ping-tasks", "ping-result"} {
		data, err := os.ReadFile("testdata/" + name + ".json")
		if err != nil {
			f.Fatal(err)
		}
		f.Add(data)
	}
	f.Fuzz(func(t *testing.T, data []byte) { _, _ = DecodeFrame(data) })
}
