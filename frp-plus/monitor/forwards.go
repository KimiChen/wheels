package monitor

import (
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/fatedier/frp/extension/frpmonitor/shared"
	"github.com/gorilla/websocket"
)

// belongs tells whether a line to this region can carry the port.
func belongs(port int, region shared.RegionConfig) bool {
	return shared.PortRegion(port) == region.Number && port != region.ServerPort
}

// carried is what the line has of the chosen ports. Those that do not belong to
// its region were chosen before the configuration gave it another end. They
// lead nowhere now, and stay in the store until an administrator deletes them.
func carried(l shared.LineConfig, region shared.RegionConfig, chosen map[string][]int) []int {
	ports := []int{}
	for _, port := range chosen[l.Name] {
		if belongs(port, region) {
			ports = append(ports, port)
		}
	}
	return ports
}

// forwardsOf is everything the machine id has to pass on: for every line
// through it the ports chosen on the admin page and, behind the first hop, the
// control port of the frps, which the hops in front watch the line with. A line
// is watched even while it carries nothing, so its state is known beforehand.
//
// One port of a machine leads to one place. Should two lines disagree after a
// change of the configuration, the first of them has it, and the page shows
// what the other one misses. Caller holds mu.
func (s *Service) forwardsOf(id string, chosen map[string][]int) shared.ForwardList {
	list, taken := shared.ForwardList{}, map[int]bool{}
	for _, l := range s.cfg.Lines {
		region, _ := s.regionConfig(l.Region)
		for i, h := range l.Hops {
			if strconv.FormatInt(h.Node, 10) != id {
				continue
			}
			target := l.Next(i, region)
			at := slices.IndexFunc(list, func(f shared.ForwardConfig) bool { return f.Target == target && f.Check == region.ServerPort })
			if at < 0 {
				at = len(list)
				list = append(list, shared.ForwardConfig{Target: target, Ports: []int{}, Check: region.ServerPort})
			}
			ports := carried(l, region, chosen)
			if i > 0 {
				ports = append([]int{region.ServerPort}, ports...)
			}
			for _, port := range ports {
				if !taken[port] {
					taken[port] = true
					list[at].Ports = append(list[at].Ports, port)
				}
			}
		}
	}
	return list
}

// overloaded tells whether the machine id would have to pass on more than it
// takes, which the page does not allow, but a change of the configuration can
// bring about. The machine then refuses the whole list and goes on with the one
// it has. Caller holds mu.
func (s *Service) overloaded(id string) bool {
	return s.forwardsOf(id, s.forwards).Validate() != nil
}

// checkForwards tells why the ports cannot be put on the line, given all that
// is chosen, them included. Caller holds mu.
func (s *Service) checkForwards(l shared.LineConfig, chosen map[string][]int) error {
	end, _ := s.regionConfig(l.Region)
	for i, h := range l.Hops {
		if err := s.forwardsOf(strconv.FormatInt(h.Node, 10), chosen).Validate(); err != nil {
			return fmt.Errorf("node %d: %w", h.Node, err)
		}
		for _, other := range s.cfg.Lines {
			// A port belongs to one region, so only lines to the same one can
			// both have it.
			j := slices.IndexFunc(other.Hops, func(o shared.HopConfig) bool { return o.Node == h.Node })
			if j < 0 || other.Region != l.Region || other.Next(j, end) == l.Next(i, end) {
				continue
			}
			for _, port := range carried(l, end, chosen) {
				if slices.Contains(chosen[other.Name], port) {
					return fmt.Errorf("node %d passes port %d on for line %s already", h.Node, port, other.Name)
				}
			}
		}
	}
	return nil
}

// adminForwardRow is one port chosen for a line. The line may be gone from the
// configuration: then nothing is forwarded, and the page offers to delete it.
type adminForwardRow struct {
	Line string `json:"line"`
	Port int    `json:"port"`
}

// forwardRows lists what is chosen, the lines in the order of the configuration
// and those that are not in it last. Caller holds mu.
func (s *Service) forwardRows() []adminForwardRow {
	rows, known := []adminForwardRow{}, map[string]bool{}
	add := func(line string) {
		for _, port := range s.forwards[line] {
			rows = append(rows, adminForwardRow{line, port})
		}
	}
	for _, l := range s.cfg.Lines {
		known[l.Name] = true
		add(l.Name)
	}
	var lost []string
	for line := range s.forwards {
		if !known[line] {
			lost = append(lost, line)
		}
	}
	slices.Sort(lost)
	for _, line := range lost {
		add(line)
	}
	return rows
}

// changeForwards puts ports on a line (POST) or takes them off it (DELETE). The
// machines of the line are told before the answer is sent, or as soon as they
// are connected again.
func (s *Service) changeForwards(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost && r.Method != http.MethodDelete {
		methodNotAllowed(w, http.MethodPost, http.MethodDelete)
		return
	}
	var input struct {
		Line  string `json:"line"`
		Ports []int  `json:"ports"`
	}
	if !decodeAdmin(w, r, &input) {
		return
	}
	on := r.Method == http.MethodPost
	at := slices.IndexFunc(s.cfg.Lines, func(l shared.LineConfig) bool { return l.Name == input.Line })
	if len(input.Ports) == 0 || len(input.Ports) > shared.MaxForwards || on && at < 0 {
		http.Error(w, "unknown line or no ports", http.StatusBadRequest)
		return
	}
	if on {
		region, _ := s.regionConfig(s.cfg.Lines[at].Region)
		for _, port := range input.Ports {
			if !belongs(port, region) {
				http.Error(w, "a port does not belong to the region of the line", http.StatusBadRequest)
				return
			}
		}
	}
	var refused error
	err := func() error {
		s.configMu.Lock()
		defer s.configMu.Unlock()
		if on {
			s.mu.Lock()
			chosen := make(map[string][]int, len(s.forwards)+1)
			for line, ports := range s.forwards {
				chosen[line] = ports
			}
			chosen[input.Line] = slices.Compact(slices.Sorted(slices.Values(slices.Concat(chosen[input.Line], input.Ports))))
			refused = s.checkForwards(s.cfg.Lines[at], chosen)
			s.mu.Unlock()
			if refused != nil {
				return nil
			}
		}
		if err := s.control.ChangeForwards(s.ctx, input.Line, input.Ports, on); err != nil {
			return err
		}
		s.refreshCommitted()
		return nil
	}()
	if refused != nil {
		http.Error(w, refused.Error(), http.StatusConflict)
		return
	}
	if err != nil {
		controlError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// announce tells the machine of one connection about its forwards whenever they
// differ from what it was told last. It is the only writer of data frames after
// the answer to hello.
func (s *Service) announce(c *websocket.Conn, id string, told shared.ForwardList) (shared.ForwardList, error) {
	s.mu.Lock()
	list := s.forwardsOf(id, s.forwards)
	s.mu.Unlock()
	if slices.EqualFunc(list, told, func(a, b shared.ForwardConfig) bool {
		return a.Target == b.Target && a.Check == b.Check && slices.Equal(a.Ports, b.Ports)
	}) {
		return told, nil
	}
	_ = c.SetWriteDeadline(time.Now().Add(5 * time.Second))
	return list, c.WriteJSON(struct {
		JSONRPC string             `json:"jsonrpc"`
		Method  string             `json:"method"`
		Params  shared.ForwardList `json:"params"`
	}{"2.0", shared.ForwardsMethod, list})
}
