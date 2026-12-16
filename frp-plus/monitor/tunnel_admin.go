package monitor

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/fatedier/frp/extension/frpmonitor/monitor/control"
	"github.com/fatedier/frp/extension/frpmonitor/monitor/store"
	"github.com/fatedier/frp/extension/frpmonitor/shared"
)

type tunnelStorage struct {
	State         string `json:"state"`
	RetentionDays int    `json:"retention_days"`
	MaxEvents     int    `json:"max_events,omitempty"`
}

func (s *Service) tunnelResponse(value any) map[string]any {
	data, _ := json.Marshal(value)
	out := map[string]any{}
	_ = json.Unmarshal(data, &out)
	// Typed IDs/counters remain strings. JSON conversion never receives a native
	// configuration, credential, endpoint, or error object.
	event := tunnelStorage{State: "ready", RetentionDays: 30, MaxEvents: control.MaxTunnelEvents}
	if s.tunnelHistory != nil {
		s.tunnelHistory.mu.RLock()
		event.State = s.tunnelHistory.status
		s.tunnelHistory.mu.RUnlock()
	}
	metric := tunnelStorage{State: "disabled", RetentionDays: s.cfg.RetentionDays}
	if metric.RetentionDays == 0 {
		metric.RetentionDays = 7
	}
	if s.storeFailed {
		metric.State = "degraded"
	}
	if s.store != nil {
		metric.State = "ready"
		if s.store.Status().Degraded {
			metric.State = "degraded"
		}
	}
	out["code"] = "ok"
	out["generated_at_ms"] = time.Now().UnixMilli()
	out["event_storage"] = event
	out["metric_storage"] = metric
	return out
}
func tunnelHTTPError(w http.ResponseWriter, err error) {
	status, code := 503, "unavailable"
	if errors.Is(err, control.ErrInvalid) {
		status, code = 400, "invalid_request"
	}
	if errors.Is(err, control.ErrNotFound) {
		status, code = 404, "tunnel_not_found"
	}
	adminJSON(w, status, map[string]string{"code": code})
}
func tunnelQuery(r *http.Request, allowed string) (control.TunnelFilter, string, int, string, error) {
	f := control.TunnelFilter{}
	cursor, window := "", "1h"
	limit := 50
	if len(r.URL.RawQuery) > 4096 {
		return f, "", 0, "", control.ErrInvalid
	}
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return f, "", 0, "", control.ErrInvalid
	}
	allowedKeys := strings.Split(allowed, ",")
	for key, entries := range q {
		if len(entries) != 1 || !slices.Contains(allowedKeys, key) {
			return f, "", 0, "", control.ErrInvalid
		}
		v := entries[0]
		switch key {
		case "client_key":
			f.ClientKey = v
		case "native_instance_id":
			f.NativeInstanceID = v
		case "kind":
			f.Kind = v
		case "source":
			f.Source = v
		case "instance_id":
			f.InstanceID = v
		case "cursor":
			cursor = v
		case "window":
			window = v
		case "limit":
			n, e := strconv.Atoi(v)
			if e != nil || n < 1 || n > 200 || strconv.Itoa(n) != v {
				return f, "", 0, "", control.ErrInvalid
			}
			limit = n
		case "from_ms", "to_ms":
			n, e := strconv.ParseInt(v, 10, 64)
			if e != nil || n < 1 || strconv.FormatInt(n, 10) != v {
				return f, "", 0, "", control.ErrInvalid
			}
			if key == "from_ms" {
				f.FromMS = n
			} else {
				f.ToMS = n
			}
		}
	}
	return f, cursor, limit, window, nil
}
func frpsWindow(window string) (time.Duration, bool) {
	duration, ok := map[string]time.Duration{"1h": time.Hour, "6h": 6 * time.Hour, "24h": 24 * time.Hour, "7d": 7 * 24 * time.Hour}[window]
	return duration, ok
}
func emptyTunnelHistory() store.TunnelHistoryResult {
	return store.TunnelHistoryResult{StepSeconds: 60, Precision: "approximate", Points: []store.TunnelPoint{}, GapIntervals: []store.TunnelGap{}}
}

func (s *Service) handleTunnelAdmin(w http.ResponseWriter, r *http.Request, path string) bool {
	if path != "frp/history" && path != "frp/events" && path != "tunnels" && !strings.HasPrefix(path, "tunnels/") {
		return false
	}
	if r.Method != http.MethodGet {
		methodNotAllowed(w, http.MethodGet)
		return true
	}
	if s.control == nil {
		tunnelHTTPError(w, control.ErrClosed)
		return true
	}
	select {
	case s.queries <- struct{}{}:
		defer func() { <-s.queries }()
	default:
		tunnelHTTPError(w, control.ErrTunnelBusy)
		return true
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	now := time.Now()
	if path == "frp/history" {
		f, _, _, window, err := tunnelQuery(r, "client_key,window")
		duration, ok := frpsWindow(window)
		if err != nil || !ok || f.ClientKey != "" && !shared.ValidClientKey(f.ClientKey) {
			tunnelHTTPError(w, control.ErrInvalid)
			return true
		}
		history := emptyTunnelHistory()
		if s.store != nil {
			history, err = s.store.FRPSHistory(ctx, s.cfg.ServerID, f.ClientKey, now.Add(-duration), now)
			if err != nil {
				tunnelHTTPError(w, err)
				return true
			}
		}
		out := s.tunnelResponse(history)
		out["client_key"] = f.ClientKey
		adminJSON(w, 200, out)
		return true
	}
	if path == "frp/events" {
		f, c, limit, _, err := tunnelQuery(r, "client_key,limit,cursor")
		if err != nil {
			tunnelHTTPError(w, err)
			return true
		}
		page, err := s.control.ClientEvents(ctx, s.cfg.ServerID, f.ClientKey, c, limit)
		if err != nil {
			tunnelHTTPError(w, err)
			return true
		}
		out := s.tunnelResponse(page)
		if s.clientEventsFailed.Load() {
			out["event_storage"] = tunnelStorage{State: "degraded", RetentionDays: 30, MaxEvents: control.MaxTunnelEvents}
		}
		adminJSON(w, 200, out)
		return true
	}
	if path == "tunnels" {
		f, c, limit, _, err := tunnelQuery(r, "client_key,native_instance_id,kind,limit,cursor")
		if err != nil {
			tunnelHTTPError(w, err)
			return true
		}
		page, err := s.control.ListTunnels(ctx, f, c, limit)
		if err != nil {
			tunnelHTTPError(w, err)
			return true
		}
		for i := range page.Items {
			for j := range page.Items[i].CurrentInstances {
				s.overlayTunnelInstance(&page.Items[i].CurrentInstances[j], now)
			}
		}
		adminJSON(w, 200, s.tunnelResponse(page))
		return true
	}
	parts := strings.Split(path, "/")
	if len(parts) != 3 || !validNodeID(parts[1]) {
		tunnelHTTPError(w, control.ErrInvalid)
		return true
	}
	id := parts[1]
	switch parts[2] {
	case "instances":
		f, c, limit, _, err := tunnelQuery(r, "source,limit,cursor")
		if err != nil {
			tunnelHTTPError(w, err)
			break
		}
		page, err := s.control.ListTunnelInstances(ctx, id, f, c, limit)
		if err != nil {
			tunnelHTTPError(w, err)
			break
		}
		for i := range page.Items {
			s.overlayTunnelInstance(&page.Items[i], now)
		}
		adminJSON(w, 200, s.tunnelResponse(page))
	case "events":
		f, c, limit, _, err := tunnelQuery(r, "instance_id,from_ms,to_ms,limit,cursor")
		if err != nil {
			tunnelHTTPError(w, err)
			break
		}
		// Explicit paired bounds make every cursor page use the same range.
		if (f.FromMS == 0) != (f.ToMS == 0) {
			tunnelHTTPError(w, control.ErrInvalid)
			break
		}
		page, err := s.control.ListTunnelEvents(ctx, id, f, c, limit)
		if err != nil {
			tunnelHTTPError(w, err)
			break
		}
		adminJSON(w, 200, s.tunnelResponse(page))
	case "history":
		f, _, _, window, err := tunnelQuery(r, "instance_id,window")
		if err != nil || !validNodeID(f.InstanceID) {
			tunnelHTTPError(w, control.ErrInvalid)
			break
		}
		duration, ok := frpsWindow(window)
		if !ok {
			tunnelHTTPError(w, control.ErrInvalid)
			break
		}
		instance, err := s.control.GetTunnelInstance(ctx, id, f.InstanceID)
		if err != nil {
			tunnelHTTPError(w, err)
			break
		}
		history := emptyTunnelHistory()
		if s.store != nil {
			history, err = s.store.TunnelHistory(ctx, instance.InstanceID, now.Add(-duration), now, 0)
			if err != nil {
				tunnelHTTPError(w, err)
				break
			}
		}
		for i := range history.Points {
			if instance.Counters.Quality == "unsupported" {
				history.Points[i].Quality = "unsupported"
			}
			if instance.Counters.ConnectionsQuality == "unsupported" {
				history.Points[i].ConnectionsQuality = "unsupported"
			}
		}
		out := s.tunnelResponse(history)
		out["instance_id"] = instance.InstanceID
		out["generation"] = instance.Generation
		out["accounting"] = instance.Accounting
		out["byte_scope"] = instance.ByteScope
		adminJSON(w, 200, out)
	default:
		tunnelHTTPError(w, control.ErrInvalid)
	}
	return true
}
