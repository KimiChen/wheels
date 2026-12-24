package monitor

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"testing"
	"time"

	"github.com/fatedier/frp/extension/frpmonitor/agent/forward"
	"github.com/fatedier/frp/extension/frpmonitor/agent/service"
	"github.com/fatedier/frp/extension/frpmonitor/agent/tunnels"
	"github.com/fatedier/frp/extension/frpmonitor/shared"
	"github.com/gorilla/websocket"
)

// lineAdmin is a monitor whose administrator has signed in, with these lines.
func lineAdmin(t *testing.T, lines ...shared.LineConfig) (s *Service, change func(method, line string, ports ...int) int) {
	t.Helper()
	s, _, admin := testAdmin(t)
	s.mu.Lock()
	s.cfg.Lines = lines
	err := s.cfg.Validate()
	s.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	cookie, session := login(t, s, admin)
	return s, func(method, line string, ports ...int) int {
		t.Helper()
		body, _ := json.Marshal(map[string]any{"line": line, "ports": ports})
		return adminRequest(t, s, method, "/api/admin/v1/forwards", string(body), cookie, session.CSRF, nil).StatusCode
	}
}

func hop(node int64, addr string) shared.HopConfig { return shared.HopConfig{Node: node, Addr: addr} }

// next reads the list a machine is sent after a change.
func next(t *testing.T, c *websocket.Conn) shared.ForwardList {
	t.Helper()
	_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
	_, data, err := c.ReadMessage()
	if err != nil {
		t.Fatal(err)
	}
	list, err := shared.DecodeForwards(data)
	if err != nil {
		t.Fatal(err)
	}
	return list
}

func expectList(t *testing.T, got shared.ForwardList, want ...shared.ForwardConfig) {
	t.Helper()
	if err := got.Validate(); err != nil {
		t.Fatal("a list the machine refuses:", err)
	}
	if !reflect.DeepEqual(got, append(shared.ForwardList{}, want...)) {
		t.Fatalf("%+v", got)
	}
}

func TestEveryMachineOfALineIsToldItsPart(t *testing.T) {
	// Two entries share the exchange, and the line to region hk goes on from
	// there through one more machine.
	s, change := lineAdmin(t,
		shared.LineConfig{Name: "沪日", Region: "tyo", Hops: []shared.HopConfig{hop(2, "192.0.2.10"), hop(3, "192.0.2.20")}},
		shared.LineConfig{Name: "沪港", Region: "hk", Hops: []shared.HopConfig{hop(2, "192.0.2.10"), hop(3, "192.0.2.20"), hop(1, "192.0.2.30")}},
		shared.LineConfig{Name: "穗日", Region: "tyo", Hops: []shared.HopConfig{hop(4, "192.0.2.40"), hop(3, "192.0.2.20")}},
	)
	tokens := map[string]string{}
	for _, name := range []string{"shanghai", "exchange", "guangzhou"} {
		id, token, err := s.addNode(shared.RelayRegion, name)
		if err != nil {
			t.Fatal(err)
		}
		tokens[id] = token
	}
	const tyo, hk = "192.0.2.2", "hk.example.invalid"
	front, hello := greet(t, s, tokens["2"])
	// Watched before there is anything to carry.
	expectList(t, hello.Forwards, shared.ForwardConfig{Target: "192.0.2.20", Ports: []int{}, Check: 22000}, shared.ForwardConfig{Target: "192.0.2.20", Ports: []int{}, Check: 21000})

	if status := change("POST", "沪日", 22018, 22012); status != 204 {
		t.Fatal(status)
	}
	expectList(t, next(t, front), shared.ForwardConfig{Target: "192.0.2.20", Ports: []int{22012, 22018}, Check: 22000}, shared.ForwardConfig{Target: "192.0.2.20", Ports: []int{}, Check: 21000})
	// Whoever comes later learns it with the answer to hello.
	exchange, hello := greet(t, s, tokens["3"])
	expectList(t, hello.Forwards, shared.ForwardConfig{Target: tyo, Ports: []int{22000, 22012, 22018}, Check: 22000}, shared.ForwardConfig{Target: "192.0.2.30", Ports: []int{21000}, Check: 21000})

	// The same port from the other entry changes nothing at the exchange, so
	// the next list it gets is the one after.
	other, _ := greet(t, s, tokens["4"])
	if status := change("POST", "穗日", 22018); status != 204 {
		t.Fatal(status)
	}
	expectList(t, next(t, other), shared.ForwardConfig{Target: "192.0.2.20", Ports: []int{22018}, Check: 22000})
	if status := change("POST", "沪港", 21018); status != 204 {
		t.Fatal(status)
	}
	expectList(t, next(t, exchange), shared.ForwardConfig{Target: tyo, Ports: []int{22000, 22012, 22018}, Check: 22000}, shared.ForwardConfig{Target: "192.0.2.30", Ports: []int{21000, 21018}, Check: 21000})
	expectList(t, next(t, front), shared.ForwardConfig{Target: "192.0.2.20", Ports: []int{22012, 22018}, Check: 22000}, shared.ForwardConfig{Target: "192.0.2.20", Ports: []int{21018}, Check: 21000})

	// Taken off one line, the port is still needed for the other one.
	if status := change("DELETE", "沪日", 22018, 22012); status != 204 {
		t.Fatal(status)
	}
	expectList(t, next(t, exchange), shared.ForwardConfig{Target: tyo, Ports: []int{22000, 22018}, Check: 22000}, shared.ForwardConfig{Target: "192.0.2.30", Ports: []int{21000, 21018}, Check: 21000})
	if rows := s.adminSnapshot().Forwards; !reflect.DeepEqual(rows, []adminForwardRow{{"沪港", 21018}, {"穗日", 22018}}) {
		t.Fatal(rows)
	}

	// Another change of the configuration is none for the machines.
	if _, _, err := s.addNode("hk", "bystander"); err != nil {
		t.Fatal(err)
	}
	_ = exchange.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
	if _, data, err := exchange.ReadMessage(); err == nil {
		t.Fatalf("told again: %s", data)
	}
	// It is the last hop before region hk, and a node of a region otherwise.
	s.mu.Lock()
	expectList(t, s.forwardsOf("1", s.forwards), shared.ForwardConfig{Target: hk, Ports: []int{21000, 21018}, Check: 21000})
	expectList(t, s.forwardsOf("5", s.forwards))
	s.mu.Unlock()
}

func TestForwardsThatCannotWorkAreRefused(t *testing.T) {
	// Both lines start at one machine and end in one region, by another way.
	s, change := lineAdmin(t,
		shared.LineConfig{Name: "a", Region: "tyo", Hops: []shared.HopConfig{hop(2, "192.0.2.10"), hop(3, "192.0.2.20")}},
		shared.LineConfig{Name: "b", Region: "tyo", Hops: []shared.HopConfig{hop(2, "192.0.2.10"), hop(4, "192.0.2.21")}},
	)
	if status := change("POST", "a", 22018); status != 204 {
		t.Fatal(status)
	}
	many := make([]int, shared.MaxForwards)
	for i := range many {
		many[i] = 22100 + i
	}
	for name, test := range map[string]struct {
		method, line string
		ports        []int
		status       int
	}{
		"unknown line":       {"POST", "c", []int{22018}, 400},
		"no port":            {"POST", "a", nil, 400},
		"another region":     {"POST", "a", []int{21018}, 400},
		"one of them":        {"POST", "b", []int{22019, 22}, 400},
		"the control port":   {"POST", "a", []int{22000}, 400},
		"port of line a":     {"POST", "b", []int{22019, 22018}, 409},
		"more than possible": {"POST", "a", many, 409},
		"other method":       {"PUT", "a", []int{22019}, 405},
	} {
		if status := change(test.method, test.line, test.ports...); status != test.status {
			t.Errorf("%s: %d", name, status)
		}
	}
	if rows := s.adminSnapshot().Forwards; !reflect.DeepEqual(rows, []adminForwardRow{{"a", 22018}}) {
		t.Fatal(rows)
	}
	// Whichever line comes first in the configuration, the one that has the
	// port keeps it.
	for _, step := range []struct {
		method, line string
		status       int
	}{{"POST", "b", 204}, {"POST", "a", 409}, {"DELETE", "b", 204}, {"POST", "a", 204}, {"DELETE", "a", 204}} {
		if status := change(step.method, step.line, 22028); status != step.status {
			t.Fatalf("%s %s: %d", step.method, step.line, status)
		}
	}
	if status := adminRequest(t, s, "POST", "/api/admin/v1/forwards", `{"line":"a","ports":[22019]}`, nil, "", nil).StatusCode; status != 401 {
		t.Fatal("a stranger may forward ports:", status)
	}

	// The configuration is changed under what was chosen: the first line has the
	// port, the list stays valid, and a line that is gone can be cleaned up.
	if err := s.control.ChangeForwards(context.Background(), "b", []int{22018}, true); err != nil {
		t.Fatal(err)
	}
	if err := s.control.ChangeForwards(context.Background(), "gone", []int{22018}, true); err != nil {
		t.Fatal(err)
	}
	s.configMu.Lock()
	s.refreshCommitted()
	s.configMu.Unlock()
	s.mu.Lock()
	expectList(t, s.forwardsOf("2", s.forwards), shared.ForwardConfig{Target: "192.0.2.20", Ports: []int{22018}, Check: 22000}, shared.ForwardConfig{Target: "192.0.2.21", Ports: []int{}, Check: 22000})
	s.mu.Unlock()
	if rows := s.adminSnapshot().Forwards; !reflect.DeepEqual(rows, []adminForwardRow{{"a", 22018}, {"b", 22018}, {"gone", 22018}}) {
		t.Fatal(rows)
	}
	if status := change("DELETE", "gone", 22018); status != 204 || len(s.adminSnapshot().Forwards) != 2 {
		t.Fatal(status)
	}
}

// The configuration gives a line another end, and puts two lines on one machine.
func TestChosenPortsFollowAChangedConfiguration(t *testing.T) {
	s, change := lineAdmin(t,
		shared.LineConfig{Name: "a", Region: "tyo", Hops: []shared.HopConfig{hop(2, "192.0.2.10")}},
		shared.LineConfig{Name: "b", Region: "tyo", Hops: []shared.HopConfig{hop(2, "192.0.2.10"), hop(3, "192.0.2.20")}},
		shared.LineConfig{Name: "c", Region: "hk", Hops: []shared.HopConfig{hop(4, "192.0.2.40")}},
	)
	const tyo, hk = "192.0.2.2", "hk.example.invalid"
	list := func(id string) shared.ForwardList {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.forwardsOf(id, s.forwards)
	}
	if status := change("POST", "a", 22018); status != 204 {
		t.Fatal(status)
	}
	s.mu.Lock()
	s.cfg.Lines[0].Region = "hk"
	s.mu.Unlock()
	// The port of the old end goes nowhere, and is still there to be deleted.
	expectList(t, list("2"), shared.ForwardConfig{Target: hk, Ports: []int{}, Check: 21000}, shared.ForwardConfig{Target: "192.0.2.20", Ports: []int{}, Check: 22000})
	if rows := s.adminSnapshot().Forwards; !reflect.DeepEqual(rows, []adminForwardRow{{"a", 22018}}) {
		t.Fatal(rows)
	}
	// Neither does it keep the port from a line that can carry it, nor the
	// line from ports of its new end.
	if first, second := change("POST", "b", 22018), change("POST", "a", 21018); first != 204 || second != 204 {
		t.Fatal(first, second)
	}
	expectList(t, list("2"), shared.ForwardConfig{Target: hk, Ports: []int{21018}, Check: 21000}, shared.ForwardConfig{Target: "192.0.2.20", Ports: []int{22018}, Check: 22000})
	expectList(t, list("3"), shared.ForwardConfig{Target: tyo, Ports: []int{22000, 22018}, Check: 22000})
	if status := change("DELETE", "a", 22018); status != 204 || len(s.adminSnapshot().Forwards) != 2 {
		t.Fatal(status)
	}

	// Each machine can take its part, one machine cannot take both.
	many := func(from int) (ports []int) {
		for i := range 70 {
			ports = append(ports, from+i)
		}
		return ports
	}
	if first, second := change("POST", "b", many(22100)...), change("POST", "c", many(21100)...); first != 204 || second != 204 {
		t.Fatal(first, second)
	}
	overloaded := func() (nodes []string) {
		for _, l := range s.adminSnapshot().Lines {
			for _, h := range l.Hops {
				if h.Overloaded {
					nodes = append(nodes, l.Name+h.NodeID)
				}
			}
		}
		return nodes
	}
	if nodes := overloaded(); nodes != nil {
		t.Fatal(nodes)
	}
	s.mu.Lock()
	s.cfg.Lines[2].Hops[0].Node = 2
	s.mu.Unlock()
	if nodes := overloaded(); !reflect.DeepEqual(nodes, []string{"a2", "b2", "c2"}) {
		t.Fatal(nodes)
	}
	if first, second := change("POST", "a", 21028), change("DELETE", "c", many(21100)[:20]...); first != 409 || second != 204 || overloaded() != nil {
		t.Fatal(first, second, overloaded())
	}
}

// From the request of the page to the open port, with the program of a node.
func TestForwardWorksAsSoonAsItIsAdded(t *testing.T) {
	entry, end := "127.0.0.1", "127.0.0.2"
	if runtime.GOOS == "darwin" {
		end = "::1"
	}
	// The end of the line stands for the frps and answers with what it gets.
	var target net.Listener
	number := 0
	for port := 22100; port < 23000 && target == nil; port++ {
		if free, err := net.Listen("tcp", net.JoinHostPort(entry, strconv.Itoa(port))); err == nil {
			free.Close()
			if target, err = net.Listen("tcp", net.JoinHostPort(end, strconv.Itoa(port))); err != nil {
				target = nil
			}
			number = port
		}
	}
	if target == nil {
		t.Fatal("no free port")
	}
	defer target.Close()
	go func() {
		for {
			c, err := target.Accept()
			if err != nil {
				return
			}
			go func() { defer c.Close(); _, _ = io.Copy(c, c) }()
		}
	}()
	works := func() bool {
		c, err := net.DialTimeout("tcp", net.JoinHostPort(entry, strconv.Itoa(number)), time.Second)
		if err != nil {
			return false
		}
		defer c.Close()
		_ = c.SetDeadline(time.Now().Add(time.Second))
		answer := make([]byte, 4)
		_, err = c.Write([]byte("ping"))
		if err == nil {
			_, err = io.ReadFull(c, answer)
		}
		return err == nil && string(answer) == "ping"
	}

	s, change := lineAdmin(t, shared.LineConfig{Name: "line", Region: "tyo", Addr: end, Hops: []shared.HopConfig{hop(2, entry)}})
	_, token, err := s.addNode(shared.RelayRegion, "front")
	if err != nil {
		t.Fatal(err)
	}
	forward.Start(t.Context(), &shared.ForwardingConfig{File: filepath.Join(t.TempDir(), "forwards.json"), Listen: entry})
	agent, err := service.Start(t.Context(), shared.AgentConfig{Enabled: true, Endpoint: fmt.Sprintf("ws://%s/agent/v1/ws", s.Address()), Token: token, AllowInsecureLoopback: true},
		func() (any, []tunnels.Proxy) { return nil, nil })
	if err != nil {
		t.Fatal(err)
	}
	defer agent.Close()
	reported := func(want int) func() bool {
		return func() bool {
			frp := s.adminSnapshot().Nodes[1].FRP
			return frp != nil && len(frp.Forwards) == want && len(frp.Checks) == 1
		}
	}
	eventually(t, reported(0))
	if works() {
		t.Fatal("the port was open before")
	}
	if status := change(http.MethodPost, "line", number); status != 204 {
		t.Fatal(status)
	}
	eventually(t, works)
	eventually(t, reported(1))
	if status := change(http.MethodDelete, "line", number); status != 204 {
		t.Fatal(status)
	}
	eventually(t, func() bool { return !works() })
	eventually(t, reported(0))
}
