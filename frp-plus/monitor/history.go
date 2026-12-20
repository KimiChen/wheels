package monitor

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/fatedier/frp/extension/frpmonitor/monitor/store"
	"github.com/fatedier/frp/extension/frpmonitor/shared"
)

type historyPoint = shared.HistoryPoint
type storageState = shared.StorageState
type publicHistory = shared.PublicHistory

func (s *Service) storageStatus() storageState {
	out := storageState{State: "disabled"}
	if s.storeFailed {
		out.State = "degraded"
	}
	if s.store != nil {
		status := s.store.Status()
		out.State = "ready"
		out.Dropped = status.Dropped
		if status.Degraded {
			out.State = "degraded"
		}
	}
	return out
}

// projectPoint turns the means of one bucket into the public shape. Sizes and
// rates are whole numbers sent as strings, and the three load values only
// appear together.
func projectPoint(p store.Point) historyPoint {
	number := func(name string) *float64 {
		if f := p.Fields[name]; f != nil {
			return &f.Value
		}
		return nil
	}
	whole := func(name string) *string {
		f := p.Fields[name]
		if f == nil {
			return nil
		}
		v := strconv.FormatFloat(math.Floor(f.Value), 'f', 0, 64)
		return &v
	}
	out := historyPoint{At: p.At, Samples: p.Samples, CPU: number("cpu"), MemUsed: whole("mem_used"), MemTotal: whole("mem_total"), DiskUsed: whole("disk_used"), DiskTotal: whole("disk_total"), NetRX: whole("net_rx"), NetTX: whole("net_tx")}
	if l1, l2, l3 := number("load1"), number("load2"), number("load3"); l1 != nil && l2 != nil && l3 != nil {
		out.Load = []float64{*l1, *l2, *l3}
	}
	return out
}
func (s *Service) handleHistory(w http.ResponseWriter, r *http.Request) {
	publicHeaders(w)
	if r.Method != http.MethodGet {
		methodNotAllowed(w, http.MethodGet)
		return
	}
	path := strings.TrimPrefix(r.URL.Path, "/api/public/v1/nodes/")
	parts := strings.Split(path, "/")
	if len(parts) != 2 || parts[1] != "history" || !validNodeID(parts[0]) {
		http.NotFound(w, r)
		return
	}
	id := parts[0]
	s.mu.Lock()
	_, exists := s.nodes[id]
	s.mu.Unlock()
	configs := s.configs.Load()
	if !exists || configs == nil || (*configs)[id] == nil || !(*configs)[id].IsPublic {
		http.NotFound(w, r)
		return
	}
	query := r.URL.Query()
	window := query.Get("window")
	if window == "" {
		window = "1h"
	}
	type bounds struct{ span, step time.Duration }
	b, valid := map[string]bounds{"1h": {time.Hour, time.Minute}, "6h": {6 * time.Hour, time.Minute}, "24h": {24 * time.Hour, 5 * time.Minute}, "7d": {7 * 24 * time.Hour, 30 * time.Minute}}[window]
	// window is the only parameter. Anything else is refused instead of being
	// silently ignored, so a mistyped name cannot pass for the default window.
	given := query["window"]
	if !valid || len(given) > 1 || len(query) != len(given) {
		http.Error(w, "invalid history window", http.StatusBadRequest)
		return
	}
	select {
	case s.queries <- struct{}{}:
		defer func() { <-s.queries }()
	default:
		http.Error(w, "try later", http.StatusServiceUnavailable)
		return
	}
	now := time.Now().UTC()
	out := publicHistory{NodeID: id, GeneratedAt: now, Window: window, StepSeconds: int64(b.step / time.Second), Storage: s.storageStatus(), Points: []historyPoint{}}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	if s.store != nil {
		h, err := s.store.History(ctx, id, now.Add(-b.span), now, b.step)
		if err != nil {
			out.Storage.State = "degraded"
		} else {
			out.StepSeconds = h.StepSeconds
			for _, p := range h.Points {
				out.Points = append(out.Points, projectPoint(p))
			}
		}
	}
	// A credential may be revoked while the bounded database queries run.
	s.mu.Lock()
	_, stillAuthorized := s.nodes[id]
	s.mu.Unlock()
	configs = s.configs.Load()
	if !stillAuthorized || configs == nil || (*configs)[id] == nil || !(*configs)[id].IsPublic {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(5 * time.Second))
	_ = json.NewEncoder(w).Encode(out)
}
