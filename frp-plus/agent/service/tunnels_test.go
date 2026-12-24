package service

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fatedier/frp/extension/frpmonitor/agent/forward"
	"github.com/fatedier/frp/extension/frpmonitor/agent/tunnels"
	"github.com/fatedier/frp/extension/frpmonitor/shared"
	"github.com/gorilla/websocket"
)

// The monitor counts from one report to the next, so a changed status has to
// arrive ahead of the report it belongs to, and an unchanged one not at all. A
// new connection starts from nothing.
func TestTunnelStatusPrecedesItsReportAndIsNotRepeated(t *testing.T) {
	var state atomic.Pointer[string]
	set := func(v string) { state.Store(&v) }
	set("running")
	frames := make(chan string, 64)
	var drop atomic.Pointer[websocket.Conn]
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close()
		drop.Store(c)
		for {
			_, data, err := c.ReadMessage()
			if err != nil {
				return
			}
			switch frame, err := shared.DecodeFrame(data); {
			case err != nil:
				frames <- err.Error()
				return
			case frame.Hello != nil:
				frames <- "hello"
				_ = answerHello(c, frame, 1)
			case frame.FRP != nil:
				frames <- fmt.Sprintf("%s connected=%v", frame.FRP.Tunnels[0].State, frame.FRP.ConnectedAtMS != 0)
			case frame.Report != nil:
				frames <- "report"
			}
		}
	}))
	defer server.Close()
	cfg := testConfig(t)
	cfg.Endpoint = "ws" + strings.TrimPrefix(server.URL, "http") + "/agent/v1/ws"
	s, err := start(context.Background(), cfg, fixtures(t), func() (any, []tunnels.Proxy) {
		phase := *state.Load()
		if phase == "" {
			return nil, []tunnels.Proxy{{Name: "web", Type: "tcp"}}
		}
		return "session", []tunnels.Proxy{{Name: "web", Type: "tcp", Phase: phase}}
	})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	expect := func(want ...string) {
		t.Helper()
		for _, w := range want {
			select {
			case got := <-frames:
				if got != w {
					t.Fatalf("frame %q, want %q", got, w)
				}
			case <-time.After(5 * time.Second):
				t.Fatalf("no %q", w)
			}
		}
	}
	expect("hello", "running connected=true", "report", "report")
	set("")
	// A sample already under way may still carry the old state.
	for got := ""; got != "stopped connected=false"; {
		select {
		case got = <-frames:
			if got != "report" && got != "stopped connected=false" {
				t.Fatal(got)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("the lost session was not reported")
		}
	}
	expect("report", "report")
	drop.Load().Close()
	for got := ""; got != "hello"; {
		select {
		case got = <-frames:
		case <-time.After(5 * time.Second):
			t.Fatal("no new session")
		}
	}
	expect("stopped connected=false", "report")
}

func TestOversizedTunnelStatusIsCutToOneFrame(t *testing.T) {
	proxies := make([]tunnels.Proxy, shared.MaxTunnels)
	for i := range proxies {
		proxies[i] = tunnels.Proxy{Name: fmt.Sprintf("%03d", i) + strings.Repeat("名", 84), Type: "tcp", Phase: "start error", Error: strings.Repeat("\"", 512), RemoteAddr: strings.Repeat("<", 512)}
	}
	s := &Service{frpc: func() (any, []tunnels.Proxy) { return nil, proxies }}
	data := s.sampleFRP(time.Now())
	frame, err := shared.DecodeFrame(append(append([]byte(`{"jsonrpc":"2.0","method":"frp.status","params":`), data...), '}'))
	if err != nil || len(data) > maxFRPStatus {
		t.Fatal(len(data), err)
	}
	if n := len(frame.FRP.Tunnels); n == 0 || n+frame.FRP.Omitted != shared.MaxTunnels {
		t.Fatal(n, frame.FRP.Omitted)
	}
}

// The disk was full when the list came. It is written as soon as there is room,
// with the monitor away as well.
func TestForwardsAreKeptOnceTheDiskHasRoom(t *testing.T) {
	file := filepath.Join(t.TempDir(), "forwards.json")
	forward.Start(t.Context(), &shared.ForwardingConfig{File: file, Listen: "127.0.0.1"})
	defer forward.Apply(nil)
	// A directory in the way of the temporary file fails the write.
	if err := os.Mkdir(file+".new", 0o700); err != nil {
		t.Fatal(err)
	}
	forward.Apply(shared.ForwardList{{Target: "192.0.2.20", Ports: []int{}, Check: 24000}})
	cfg := testConfig(t)
	cfg.Endpoint = "ws://127.0.0.1:1/agent/v1/ws"
	s, err := start(context.Background(), cfg, fixtures(t), func() (any, []tunnels.Proxy) { return nil, nil })
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := os.Remove(file + ".new"); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if data, err := os.ReadFile(file); err == nil && strings.Contains(string(data), "192.0.2.20") {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the list is not kept")
		}
	}
}

// The monitor names the ports in its answer to hello and again whenever they
// change. The outcome comes back long before the next sample is due.
func TestForwardsFollowTheMonitor(t *testing.T) {
	forward.Start(t.Context(), &shared.ForwardingConfig{File: filepath.Join(t.TempDir(), "forwards.json"), Listen: "127.0.0.1"})
	defer forward.Apply(nil)
	list := func(ports ...int) shared.ForwardList {
		return shared.ForwardList{{Target: "ix.example.invalid", Ports: ports, Check: 24000}}
	}
	statuses, orders := make(chan *shared.FRPStatus, 64), make(chan shared.ForwardList)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close()
		_, data, err := c.ReadMessage()
		if err != nil {
			return
		}
		hello, err := shared.DecodeFrame(data)
		if err != nil {
			return
		}
		_ = c.WriteJSON(map[string]any{"jsonrpc": "2.0", "id": hello.ID, "result": shared.HelloResult{ReportInterval: 60, Forwards: list(24018)}})
		go func() {
			for order := range orders {
				_ = c.WriteJSON(map[string]any{"jsonrpc": "2.0", "method": shared.ForwardsMethod, "params": order})
			}
		}()
		for {
			_, data, err := c.ReadMessage()
			if err != nil {
				return
			}
			if frame, err := shared.DecodeFrame(data); err == nil && frame.FRP != nil {
				statuses <- frame.FRP
			}
		}
	}))
	defer server.Close()
	defer close(orders)
	cfg := testConfig(t)
	cfg.Endpoint = "ws" + strings.TrimPrefix(server.URL, "http") + "/agent/v1/ws"
	s, err := start(context.Background(), cfg, fixtures(t), func() (any, []tunnels.Proxy) { return nil, nil })
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	expect := func(ports ...int) {
		t.Helper()
		for deadline := time.After(5 * time.Second); ; {
			select {
			case status := <-statuses:
				var got []int
				for _, f := range status.Forwards {
					got = append(got, f.Port)
				}
				if slices.Equal(got, ports) {
					return
				}
			case <-deadline:
				t.Fatalf("no report of %v", ports)
			}
		}
	}
	expect(24018)
	orders <- list(24018, 24078)
	expect(24018, 24078)
	// A list that reaches beyond the ports of the scheme is refused as a whole.
	orders <- list(22)
	orders <- list(24078)
	expect(24078)
	if forwards, _ := forward.Report(); len(forwards) != 1 || forwards[0].Target != "ix.example.invalid" {
		t.Fatal(forwards)
	}
}
