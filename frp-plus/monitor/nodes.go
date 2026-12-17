package monitor

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/fatedier/frp/extension/frpmonitor/monitor/control"
	"github.com/fatedier/frp/extension/frpmonitor/shared"
)

type nodeConfigs map[string]*control.Node
type nodeBilling = shared.PublicBilling
type nodeToday = shared.PublicToday
type nodePlan = shared.PublicPlan

type nodeSettings struct {
	control.NodeConfig
	ConfigRevision int64 `json:"config_revision"`
}

func billingDTO(n *control.Node) *nodeBilling {
	return &nodeBilling{PriceMinor: n.PriceMinor, Currency: n.Currency, BillingCycle: n.BillingCycle, ExpiresAtMS: n.ExpiresAtMS, RenewalNote: n.RenewalNote}
}

// todayDTO formats the control store's daily counters; loc must be the same
// accounting location the control store uses, or the day boundary would drift.
func todayDTO(n *control.Node, now time.Time, loc *time.Location) *nodeToday {
	local := now.In(loc)
	day := local.Format("2006-01-02")
	v := &nodeToday{Day: day, Timezone: local.Format("MST"), RXBytes: "0", TXBytes: "0", Partial: true}
	if n.TrafficDay != nil && *n.TrafficDay == day {
		v.RXBytes = n.TrafficTodayRXBytes
		v.TXBytes = n.TrafficTodayTXBytes
		v.Partial = n.TrafficTodayPartial
	}
	return v
}
func planDTO(n *control.Node) *nodePlan {
	return &nodePlan{
		QuotaBytes: n.TrafficQuotaBytes, Mode: n.TrafficMode, ResetMode: n.TrafficResetMode,
		ResetDay: n.TrafficResetDay, ResetTimezone: n.TrafficResetTimezone,
		PeriodStartAtMS: n.TrafficPeriodStartAtMS, PeriodEndAtMS: n.TrafficPeriodEndAtMS,
		RXBytes: n.TrafficPeriodRXBytes, TXBytes: n.TrafficPeriodTXBytes,
		UsedBytes: n.UsedBytes(), Partial: n.TrafficPeriodPartial,
	}
}
func (s *Service) refreshNodes(ctx context.Context) error {
	nodes, err := s.control.Nodes(ctx)
	if err != nil {
		return err
	}
	s.applyNodes(nodes)
	return nil
}

// Caller holds configMu after validating that this database snapshot is current.
func (s *Service) applyNodes(nodes []*control.Node) {
	configs := make(nodeConfigs, len(nodes))
	creds := make([]credential, 0, len(nodes))
	for _, n := range nodes {
		configs[n.ID] = n
		creds = append(creds, credential{AgentID: n.ID, Name: n.Name, TokenSHA256: n.TokenSHA256})
	}
	s.configs.Store(&configs)
	s.applyCredentials(creds)
}
func controlError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, control.ErrNotFound):
		http.NotFound(w, r)
	case errors.Is(err, control.ErrConflict):
		http.Error(w, "configuration changed", 409)
	case errors.Is(err, control.ErrClosed), errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		http.Error(w, "control unavailable", 503)
	case errors.Is(err, control.ErrInvalid):
		http.Error(w, "invalid configuration", 400)
	default:
		http.Error(w, "control unavailable", 503)
	}
}

// settleTimeout bounds the reread that settles a management write.
const settleTimeout = 3 * time.Second

// A canceled or timed-out write may still have committed. Its outcome is read
// back from the database instead of being guessed: the control store serves
// requests from one serial queue, so a reread enqueued now runs after the
// uncertain transaction has either committed or rolled back.
// Caller holds configMu, just like the successful write/refresh path.
func (s *Service) controlWriteError(err error) {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		s.refreshCommitted()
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
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		defer cancel()
		if reset {
			n, err := s.control.Get(ctx, id)
			if err != nil {
				return nil, err
			}
			input.NodeConfig = n.NodeConfig
		}
		n, err := s.control.UpdateNode(ctx, id, input.NodeConfig, input.TrafficUsedBytes, reset, input.ConfigRevision)
		if err != nil {
			s.controlWriteError(err)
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

// refreshCommitted publishes the state a management write left in the
// database. The reread runs on the service context rather than the HTTP
// request's: a client that disconnects or times out must not decide whether
// every agent stays connected. Only when the reread itself fails is the
// outcome unknown, and then authorization fails closed, because a committed
// revocation must not wait for a later successful reread.
// Caller holds configMu.
func (s *Service) refreshCommitted() {
	ctx, cancel := context.WithTimeout(s.ctx, settleTimeout)
	defer cancel()
	if s.refreshNodes(ctx) == nil {
		return
	}
	s.invalidateCredentials()
}

func (s *Service) invalidateCredentials() {
	empty := nodeConfigs{}
	s.configs.Store(&empty)
	s.applyCredentials(nil)
	s.credentialError.Store(true)
	s.invalidateAdminSnapshot()
}
