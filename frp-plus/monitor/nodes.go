package monitor

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/fatedier/frp/extension/frpmonitor/monitor/control"
	"github.com/fatedier/frp/extension/frpmonitor/shared"
)

type nodeBilling = shared.PublicBilling
type nodeToday = shared.PublicToday
type nodePlan = shared.PublicPlan

type nodeSettings struct {
	control.NodeConfig
	ConfigRevision int64 `json:"config_revision"`
}

// billingDTO is nil until the administrator has filled something in, so a node
// without billing shows no empty block on its public page.
func billingDTO(n *control.Node) *nodeBilling {
	if n.Price == "" && n.ExpiresAtMS == nil && n.RenewalNote == "" {
		return nil
	}
	return &nodeBilling{Price: n.Price, ExpiresAtMS: n.ExpiresAtMS, RenewalNote: n.RenewalNote}
}

// todayDTO formats the control store's daily counters; loc must be the same
// accounting location the control store uses, or the day boundary would drift.
func todayDTO(n *control.Node, now time.Time, loc *time.Location) *nodeToday {
	local := now.In(loc)
	day := local.Format("2006-01-02")
	v := &nodeToday{Day: day, Timezone: local.Format("MST"), RXBytes: "0", TXBytes: "0"}
	if n.TrafficDay != nil && *n.TrafficDay == day {
		v.RXBytes = n.TrafficTodayRXBytes
		v.TXBytes = n.TrafficTodayTXBytes
	}
	return v
}
func planDTO(n *control.Node) *nodePlan {
	return &nodePlan{
		QuotaBytes: n.TrafficQuotaBytes, Mode: n.TrafficMode, ResetDay: n.TrafficResetDay,
		PeriodStartAtMS: n.TrafficPeriodStartAtMS, PeriodEndAtMS: n.TrafficPeriodEndAtMS,
		RXBytes: n.TrafficPeriodRXBytes, TXBytes: n.TrafficPeriodTXBytes,
		UsedBytes: n.UsedBytes(),
	}
}
func (s *Service) refreshNodes(ctx context.Context) error {
	nodes, err := s.control.Nodes(ctx)
	if err != nil {
		return err
	}
	enrollment, err := s.control.Enrollments(ctx)
	if err != nil {
		return err
	}
	forwards, err := s.control.Forwards(ctx)
	if err != nil {
		return err
	}
	s.applyNodes(nodes, enrollment, forwards)
	return nil
}

// Caller holds configMu across the database read that produced nodes, so the
// published state never goes back behind a committed management write. A node
// whose token is unchanged keeps what its agent last reported. A rotated or
// removed token starts the node over and closes every socket the old one
// authorized, pending hellos included.
func (s *Service) applyNodes(nodes []*control.Node, enrollment map[string]control.Enrollment, forwards map[string][]int) {
	s.mu.Lock()
	s.enrollment, s.forwards = enrollment, forwards
	next := make(map[string]*node, len(nodes))
	for _, config := range nodes {
		n := s.nodes[config.ID]
		if n == nil || n.config.TokenSHA256 != config.TokenSHA256 {
			if n != nil && n.conn != nil {
				// The session ends below, no longer as that of the node.
				s.control.AcceptEvent(config.ID, control.EventNode, false, time.Now())
			}
			n = &node{}
		}
		n.config = config
		next[config.ID] = n
	}
	for conn, grant := range s.connections {
		if n := next[grant.AgentID]; n == nil || n.config.TokenSHA256 != grant.TokenSHA256 {
			_ = conn.Close()
		}
	}
	s.nodes = next
	for _, n := range next {
		// The writer compares, most changes are none for it.
		select {
		case n.changed <- struct{}{}:
		default:
		}
	}
	s.mu.Unlock()
	s.credentialError.Store(false)
	// Remove stale cached public rows immediately when authorization is revoked.
	s.publishSnapshot(time.Now())
}
func controlError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, control.ErrNotFound):
		http.NotFound(w, r)
	case errors.Is(err, control.ErrConflict):
		http.Error(w, "configuration changed", 409)
	case errors.Is(err, control.ErrInvalid):
		http.Error(w, "invalid configuration", 400)
	default:
		http.Error(w, "control unavailable", 503)
	}
}

func (s *Service) updateSettings(w http.ResponseWriter, r *http.Request, id string, reset bool) {
	var input struct {
		control.NodeConfig
		ConfigRevision   int64   `json:"config_revision"`
		TrafficUsedBytes *string `json:"traffic_used_bytes"`
	}
	if reset {
		if r.Method != http.MethodPost {
			methodNotAllowed(w, http.MethodPost)
			return
		}
		var body struct {
			ConfigRevision int64 `json:"config_revision"`
		}
		if !decodeAdmin(w, r, &body) {
			return
		}
		input.ConfigRevision = body.ConfigRevision
	} else {
		if r.Method != http.MethodPatch {
			methodNotAllowed(w, http.MethodPatch)
			return
		}
		if !decodeAdmin(w, r, &input) {
			return
		}
	}
	if input.ConfigRevision <= 0 {
		http.Error(w, "config_revision required", 400)
		return
	}
	n, err := func() (*control.Node, error) {
		s.configMu.Lock()
		defer s.configMu.Unlock()
		if reset {
			n, err := s.control.Get(s.ctx, id)
			if err != nil {
				return nil, err
			}
			input.NodeConfig = n.NodeConfig
		}
		n, err := s.control.UpdateNode(s.ctx, id, input.NodeConfig, input.TrafficUsedBytes, reset, input.ConfigRevision)
		if err != nil {
			return nil, err
		}
		s.refreshCommitted()
		return n, nil
	}()
	if err != nil {
		controlError(w, r, err)
		return
	}
	adminJSON(w, 200, nodeSettings{n.NodeConfig, n.ConfigRevision})
}

// Management writes run on the service context, without a deadline and never
// on the HTTP request's context. The control store returns as soon as its
// caller's context ends, while the transaction may still commit afterwards;
// waiting for the store's own answer keeps every outcome known, committed or
// not, even after the browser has gone. Only shutdown interrupts the wait, and
// shutdown closes every agent connection anyway.
//
// refreshCommitted then publishes the committed state before the response is
// sent. If the reread fails, authorization fails closed, because a committed
// revocation must not wait for a later successful reread.
// Caller holds configMu.
func (s *Service) refreshCommitted() {
	if s.refreshNodes(s.ctx) != nil {
		s.invalidateCredentials()
	}
}

func (s *Service) invalidateCredentials() {
	s.applyNodes(nil, nil, nil)
	s.credentialError.Store(true)
}
