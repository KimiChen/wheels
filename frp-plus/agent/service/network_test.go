package service

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fatedier/frp/extension/frpmonitor/shared"
	"github.com/gorilla/websocket"
)

type testAddressWorker struct {
	mu    sync.Mutex
	value shared.NetworkSnapshot
	run   func(context.Context, func())
}

func (w *testAddressWorker) Snapshot() shared.NetworkSnapshot {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.value
}
func (w *testAddressWorker) Run(ctx context.Context, notify func()) {
	if w.run != nil {
		w.run(ctx, notify)
	}
}
func (w *testAddressWorker) set(value shared.NetworkSnapshot) {
	w.mu.Lock()
	w.value = value
	w.mu.Unlock()
}
func networkState(state string) shared.NetworkSnapshot {
	return shared.NetworkSnapshot{IPv4: shared.AddressObservation{State: state}, IPv6: shared.AddressObservation{State: state}, RefreshSeconds: 1800}
}
func networkReady(ip string) shared.NetworkSnapshot {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	value := networkState("warming_up")
	value.IPv4 = shared.AddressObservation{State: "fresh", Address: &ip, LastAttemptAt: &now, LastSuccessAt: &now, Source: "https"}
	return value
}

func TestNetworkCapabilityNegotiationPreservesLegacyFrames(t *testing.T) {
	for _, tt := range []struct {
		name, header                   string
		accept, wantOffer, wantNetwork bool
	}{
		{name: "old-server"},
		{name: "lookalike-header", header: shared.NetworkCapability + "0"},
		{name: "advertised-not-accepted", header: shared.NetworkCapability, wantOffer: true},
		{name: "negotiated-disabled", header: "unknown.v1, " + shared.NetworkCapability, accept: true, wantOffer: true, wantNetwork: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			completed := make(chan error, 1)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				header := http.Header{}
				header.Set(shared.CapabilitiesHeader, tt.header)
				c, err := (&websocket.Upgrader{}).Upgrade(w, r, header)
				if err != nil {
					completed <- err
					return
				}
				defer c.Close()
				_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
				_, data, err := c.ReadMessage()
				if err != nil {
					completed <- err
					return
				}
				frame, err := shared.DecodeFrame(data)
				if err != nil || frame.Hello == nil {
					completed <- fmt.Errorf("invalid hello: %v", err)
					return
				}
				offered := false
				for _, capability := range frame.Hello.Capabilities {
					offered = offered || capability == shared.NetworkCapability
				}
				if offered != tt.wantOffer || strings.Contains(string(data), `"snapshot"`) {
					completed <- fmt.Errorf("unexpected network offer/hello data")
					return
				}
				caps := []string{"metrics.v1", "frp.v1"}
				if tt.accept {
					caps = append(caps, shared.NetworkCapability)
				}
				_ = c.WriteJSON(map[string]any{"jsonrpc": "2.0", "id": frame.ID, "result": shared.HelloResult{Schema: 1, SessionID: frame.Hello.SessionID, Capabilities: caps, ReportInterval: 1}})
				reports, networks, sequence := 0, 0, uint64(1)
				for reports < 2 {
					_, data, err = c.ReadMessage()
					if err != nil {
						completed <- err
						return
					}
					frame, err = shared.DecodeFrame(data)
					if err != nil {
						completed <- err
						return
					}
					if frame.Report != nil {
						if frame.Report.Sequence <= sequence {
							completed <- fmt.Errorf("report sequence did not increase")
							return
						}
						sequence = frame.Report.Sequence
						reports++
					} else if frame.Network != nil {
						if !tt.wantNetwork || frame.Network.Sequence <= sequence || frame.Network.Snapshot.IPv4.State != "disabled" {
							completed <- fmt.Errorf("unexpected network report")
							return
						}
						sequence = frame.Network.Sequence
						networks++
					} else {
						completed <- fmt.Errorf("unexpected frame")
						return
					}
				}
				if (networks == 1) != tt.wantNetwork {
					completed <- fmt.Errorf("disabled snapshot was missing or repeated per metric")
					return
				}
				completed <- nil
			}))
			defer server.Close()
			cfg := testConfig(t)
			cfg.Endpoint = "ws" + strings.TrimPrefix(server.URL, "http") + "/agent/v1/ws"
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
			case <-time.After(4 * time.Second):
				t.Fatal("negotiation did not finish")
			}
		})
	}
}

func TestSlowAddressRequestDoesNotBlockMetricsAndCloseCancelsIt(t *testing.T) {
	requestStarted := make(chan struct{}, 1)
	requestCanceled := make(chan struct{}, 1)
	queryServer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestStarted <- struct{}{}
		<-r.Context().Done()
		requestCanceled <- struct{}{}
	}))
	defer queryServer.Close()
	worker := &testAddressWorker{value: networkState("warming_up")}
	worker.run = func(ctx context.Context, notify func()) {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, queryServer.URL, nil)
		res, _ := queryServer.Client().Do(req)
		if res != nil {
			res.Body.Close()
		}
	}
	reports := make(chan *shared.Report, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		header := http.Header{}
		header.Set(shared.CapabilitiesHeader, shared.NetworkCapability)
		c, err := (&websocket.Upgrader{}).Upgrade(w, r, header)
		if err != nil {
			return
		}
		defer c.Close()
		_ = c.SetReadDeadline(time.Now().Add(4 * time.Second))
		_, data, err := c.ReadMessage()
		if err != nil {
			return
		}
		hello, err := shared.DecodeFrame(data)
		if err != nil {
			return
		}
		_ = c.WriteJSON(map[string]any{"jsonrpc": "2.0", "id": hello.ID, "result": shared.HelloResult{Schema: 1, SessionID: hello.Hello.SessionID, Capabilities: []string{"metrics.v1", shared.NetworkCapability}, ReportInterval: 1}})
		for {
			_, data, err = c.ReadMessage()
			if err != nil {
				return
			}
			frame, err := shared.DecodeFrame(data)
			if err != nil {
				return
			}
			if frame.Report != nil {
				reports <- frame.Report
			}
		}
	}))
	defer server.Close()
	cfg := testConfig(t)
	cfg.Endpoint = "ws" + strings.TrimPrefix(server.URL, "http") + "/agent/v1/ws"
	cfg.PublicIP = &shared.PublicIPConfig{Enabled: true}
	s, err := startWithAllProviders(context.Background(), cfg, nil, fixtures(t), nil, nil, nil, nil, worker)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	select {
	case <-requestStarted:
	case <-time.After(time.Second):
		t.Fatal("HTTPS lookup never started")
	}
	for i := 0; i < 2; i++ {
		select {
		case <-reports:
		case <-time.After(1500 * time.Millisecond):
			t.Fatal("external lookup blocked metrics")
		}
	}
	begin := time.Now()
	s.Close()
	if time.Since(begin) > 500*time.Millisecond {
		t.Fatal("Close waited for query deadline")
	}
	select {
	case <-requestCanceled:
	case <-time.After(time.Second):
		t.Fatal("Close did not cancel HTTPS request")
	}
}

func TestNetworkRejectsCapabilityWithoutHTTPAdvertisement(t *testing.T) {
	rejected := make(chan bool, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close()
		_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
		_, data, err := c.ReadMessage()
		if err != nil {
			return
		}
		hello, err := shared.DecodeFrame(data)
		if err != nil {
			return
		}
		_ = c.WriteJSON(map[string]any{"jsonrpc": "2.0", "id": hello.ID, "result": shared.HelloResult{Schema: 1, SessionID: hello.Hello.SessionID, Capabilities: []string{"metrics.v1", shared.NetworkCapability}, ReportInterval: 1}})
		_, _, err = c.ReadMessage()
		rejected <- err != nil
	}))
	defer server.Close()
	cfg := testConfig(t)
	cfg.Endpoint = "ws" + strings.TrimPrefix(server.URL, "http") + "/agent/v1/ws"
	s, err := start(context.Background(), cfg, nil, fixtures(t))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	select {
	case yes := <-rejected:
		if !yes {
			t.Fatal("Agent sent data for unadvertised capability")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Agent did not reject unadvertised capability")
	}
}

func TestNetworkChangesShareWriterWithoutRefreshingMetrics(t *testing.T) {
	frames := make(chan *shared.Frame, 16)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		header := http.Header{}
		header.Set(shared.CapabilitiesHeader, shared.NetworkCapability)
		c, err := (&websocket.Upgrader{}).Upgrade(w, r, header)
		if err != nil {
			return
		}
		defer c.Close()
		_ = c.SetReadDeadline(time.Now().Add(4 * time.Second))
		_, data, err := c.ReadMessage()
		if err != nil {
			return
		}
		hello, err := shared.DecodeFrame(data)
		if err != nil {
			return
		}
		_ = c.WriteJSON(map[string]any{"jsonrpc": "2.0", "id": hello.ID, "result": shared.HelloResult{Schema: 1, SessionID: hello.Hello.SessionID, Capabilities: []string{"metrics.v1", shared.NetworkCapability}, ReportInterval: 3600}})
		for {
			_, data, err = c.ReadMessage()
			if err != nil {
				return
			}
			frame, err := shared.DecodeFrame(data)
			if err != nil {
				return
			}
			select {
			case frames <- frame:
			default:
			}
		}
	}))
	defer server.Close()
	worker := &testAddressWorker{value: networkState("warming_up")}
	cfg := testConfig(t)
	cfg.Endpoint = "ws" + strings.TrimPrefix(server.URL, "http") + "/agent/v1/ws"
	cfg.IntervalSeconds = 3600
	s, err := startWithAllProviders(context.Background(), cfg, nil, fixtures(t), nil, nil, nil, nil, worker)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	take := func() *shared.Frame {
		select {
		case f := <-frames:
			return f
		case <-time.After(time.Second):
			t.Fatal("missing telemetry frame")
			return nil
		}
	}
	report, initial := take(), take()
	if report.Report == nil || initial.Network == nil || report.Report.Sequence != 2 || initial.Network.Sequence != 3 {
		t.Fatal("initial report/network order broke shared sequence")
	}
	collected := s.current().at
	worker.set(networkReady("8.8.8.8"))
	s.publishNetwork()
	changed := take()
	if changed.Network == nil || changed.Network.Sequence != 4 || *changed.Network.Snapshot.IPv4.Address != "8.8.8.8" || s.current().at != collected {
		t.Fatal("network update sampled/refreshed metrics or broke writer")
	}
	select {
	case f := <-frames:
		t.Fatalf("network update emitted duplicate metric frame: %+v", f)
	case <-time.After(100 * time.Millisecond):
	}
	for i := 0; i < 100; i++ {
		worker.set(networkReady("1.1.1.1"))
		s.publishNetwork()
	}
	if len(s.notify) > 1 {
		t.Fatal("address notification queue grew")
	}
}

func TestReconnectSendsLatestAddressWithoutOfflineQueue(t *testing.T) {
	connections := atomic.Int32{}
	firstDone := make(chan struct{}, 1)
	latest := make(chan shared.NetworkReport, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		header := http.Header{}
		header.Set(shared.CapabilitiesHeader, shared.NetworkCapability)
		c, err := (&websocket.Upgrader{}).Upgrade(w, r, header)
		if err != nil {
			return
		}
		defer c.Close()
		_ = c.SetReadDeadline(time.Now().Add(6 * time.Second))
		_, data, err := c.ReadMessage()
		if err != nil {
			return
		}
		hello, err := shared.DecodeFrame(data)
		if err != nil {
			return
		}
		_ = c.WriteJSON(map[string]any{"jsonrpc": "2.0", "id": hello.ID, "result": shared.HelloResult{Schema: 1, SessionID: hello.Hello.SessionID, Capabilities: []string{"metrics.v1", shared.NetworkCapability}, ReportInterval: 3600}})
		connection := connections.Add(1)
		for {
			_, data, err = c.ReadMessage()
			if err != nil {
				return
			}
			frame, err := shared.DecodeFrame(data)
			if err != nil {
				return
			}
			if frame.Network != nil {
				if connection == 1 {
					firstDone <- struct{}{}
					return
				}
				latest <- *frame.Network
				return
			}
		}
	}))
	defer server.Close()
	worker := &testAddressWorker{value: networkReady("1.1.1.1")}
	cfg := testConfig(t)
	cfg.Endpoint = "ws" + strings.TrimPrefix(server.URL, "http") + "/agent/v1/ws"
	cfg.IntervalSeconds = 3600
	s, err := startWithAllProviders(context.Background(), cfg, nil, fixtures(t), nil, nil, nil, nil, worker)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	select {
	case <-firstDone:
	case <-time.After(time.Second):
		t.Fatal("first connection missing")
	}
	for i := 0; i < 100; i++ {
		worker.set(networkReady("8.8.8.8"))
		s.publishNetwork()
	}
	select {
	case report := <-latest:
		if report.Sequence != 3 || *report.Snapshot.IPv4.Address != "8.8.8.8" {
			t.Fatal("reconnect replayed old address or queued frames")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("reconnect did not send cache")
	}
}

type scriptedAddressWorker struct{ snapshot func() shared.NetworkSnapshot }

func (w scriptedAddressWorker) Snapshot() shared.NetworkSnapshot { return w.snapshot() }
func (scriptedAddressWorker) Run(context.Context, func())        {}

func TestConcurrentFamilyPublicationDoesNotRegressCache(t *testing.T) {
	firstRead, releaseFirst, secondRead := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var reads atomic.Int32
	worker := scriptedAddressWorker{snapshot: func() shared.NetworkSnapshot {
		if reads.Add(1) == 1 {
			old := networkReady("1.1.1.1")
			close(firstRead)
			<-releaseFirst
			return old
		}
		close(secondRead)
		return networkReady("8.8.8.8")
	}}
	s := &Service{addresses: worker, notify: make(chan struct{}, 1)}
	done := make(chan struct{}, 2)
	go func() { s.publishNetwork(); done <- struct{}{} }()
	<-firstRead
	go func() { s.publishNetwork(); done <- struct{}{} }()
	// With an unlocked detached read, the second callback publishes the new
	// result while the first still holds the old one, which then regresses it.
	select {
	case <-secondRead:
	case <-time.After(50 * time.Millisecond):
	}
	close(releaseFirst)
	for i := 0; i < 2; i++ {
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Fatal("family publication deadlocked")
		}
	}
	if *s.currentNetwork().snapshot.IPv4.Address != "8.8.8.8" {
		t.Fatal("older callback overwrote the latest family result")
	}
}
