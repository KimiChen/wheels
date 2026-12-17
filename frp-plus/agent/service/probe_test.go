package service

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/fatedier/frp/extension/frpmonitor/shared"
	"github.com/gorilla/websocket"
)

func TestProbeNegotiationAndSharedReportSequence(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go func() {
		for {
			c, err := listener.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	completed := make(chan error, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close()
		c.SetReadDeadline(time.Now().Add(4 * time.Second))
		_, data, err := c.ReadMessage()
		if err != nil {
			completed <- err
			return
		}
		hello, err := shared.DecodeFrame(data)
		if err != nil || hello.Hello == nil {
			completed <- fmt.Errorf("invalid hello: %v", err)
			return
		}
		if !hello.Hello.Probe {
			completed <- fmt.Errorf("enabled probe was not announced")
			return
		}
		if err = answerHello(c, hello, 1); err != nil {
			completed <- err
			return
		}
		list := shared.PingTasks{Version: 1, Tasks: []shared.PingTask{}}
		for i := 0; i < 4; i++ {
			list.Tasks = append(list.Tasks, shared.PingTask{ID: fmt.Sprintf("probe-%d", i), Target: listener.Addr().String(), Interval: 5})
		}
		if err = writeFrame(c, "ping.tasks", "", list); err != nil {
			completed <- err
			return
		}
		probes, reports, addresses := 0, 0, 0
		seen := map[string]bool{}
		for probes < 4 || reports < 2 || addresses < 1 {
			_, data, err = c.ReadMessage()
			if err != nil {
				completed <- err
				return
			}
			frame, err := shared.DecodeFrame(data)
			if err != nil {
				completed <- err
				return
			}
			if frame.Report != nil {
				reports++
			} else if frame.Network != nil {
				addresses++
			} else if frame.PingResult != nil {
				result := frame.PingResult
				if result.TaskVersion != 1 || result.LatencyMS < 0 || seen[result.TaskID] {
					completed <- fmt.Errorf("invalid probe result: %+v", result)
					return
				}
				seen[result.TaskID] = true
				probes++
			} else {
				completed <- fmt.Errorf("unexpected frame: %s", data)
				return
			}
		}
		completed <- nil
		for {
			if _, _, err = c.ReadMessage(); err != nil {
				return
			}
		}
	}))
	defer server.Close()
	cfg := testConfig(t)
	cfg.Endpoint = "ws" + strings.TrimPrefix(server.URL, "http") + "/agent/v1/ws"
	cfg.ProbeEnabled, cfg.ProbeAllowPrivate = true, true
	s, err := start(context.Background(), cfg, nil, fixtures(t))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	select {
	case err := <-completed:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("probe/report stream incomplete")
	}
}

func TestUnexpectedMonitorFramesCloseSession(t *testing.T) {
	for _, name := range []string{"probe-disabled", "wrong-method", "invalid-task"} {
		t.Run(name, func(t *testing.T) {
			closed := make(chan error, 8)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				c, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
				if err != nil {
					return
				}
				defer c.Close()
				c.SetReadDeadline(time.Now().Add(2 * time.Second))
				_, data, err := c.ReadMessage()
				if err != nil {
					return
				}
				hello, err := shared.DecodeFrame(data)
				if err != nil || hello.Hello == nil {
					return
				}
				if hello.Hello.Probe != (name != "probe-disabled") {
					closed <- fmt.Errorf("hello announced probe=%v", hello.Hello.Probe)
					return
				}
				_ = answerHello(c, hello, 1)
				list := shared.PingTasks{Version: 1, Tasks: []shared.PingTask{{ID: "probe", Target: "probe.example:443", Interval: 5}}}
				method := "ping.tasks"
				switch name {
				case "wrong-method":
					method = "report"
				case "invalid-task":
					list.Tasks[0].Interval = 1
				}
				_ = writeFrame(c, method, "", list)
				for {
					_, _, err = c.ReadMessage()
					if err != nil {
						if timeout, ok := err.(net.Error); ok && timeout.Timeout() {
							closed <- fmt.Errorf("unexpected frame did not close session")
							return
						}
						closed <- nil
						return
					}
				}
			}))
			defer server.Close()
			cfg := testConfig(t)
			cfg.Endpoint = "ws" + strings.TrimPrefix(server.URL, "http") + "/agent/v1/ws"
			cfg.ProbeEnabled = name != "probe-disabled"
			s, err := start(context.Background(), cfg, nil, fixtures(t))
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			select {
			case err := <-closed:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("invalid session remained open")
			}
		})
	}
}
