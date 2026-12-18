package monitor

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"time"

	"github.com/fatedier/frp/extension/frpmonitor/monitor/control"
	"github.com/fatedier/frp/extension/frpmonitor/monitor/store"
	"github.com/fatedier/frp/extension/frpmonitor/shared"
)

type frpStorage struct {
	State         string `json:"state"`
	RetentionDays int    `json:"retention_days"`
	MaxEvents     int    `json:"max_events,omitempty"`
}

// frpResponse adds the state of both stores, which the page shows next to a
// trend or an event list. The value is a trend or an event page: the JSON
// conversion never receives a native configuration, credential or error.
func (s *Service) frpResponse(value any) map[string]any {
	data, _ := json.Marshal(value)
	out := map[string]any{}
	_ = json.Unmarshal(data, &out)
	event := frpStorage{State: "ready", RetentionDays: 30, MaxEvents: control.MaxClientEvents}
	if s.clientEventsFailed.Load() {
		event.State = "degraded"
	}
	metric := frpStorage{State: "disabled", RetentionDays: s.cfg.RetentionDays}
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

func frpHTTPError(w http.ResponseWriter, err error) {
	status, code := 503, "unavailable"
	if errors.Is(err, control.ErrInvalid) {
		status, code = 400, "invalid_request"
	}
	adminJSON(w, status, map[string]string{"code": code})
}

type frpParams struct {
	clientKey, proxy, cursor, window string
	limit                            int
}

// frpQuery reads the query of one admin endpoint. Each endpoint names the keys
// it accepts, and every value is checked here, so the stores are handed clean
// input.
func frpQuery(r *http.Request, allowed ...string) (frpParams, error) {
	p := frpParams{window: "1h", limit: 50}
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return p, control.ErrInvalid
	}
	for key, entries := range q {
		if len(entries) != 1 || !slices.Contains(allowed, key) {
			return p, control.ErrInvalid
		}
		v, ok := entries[0], true
		switch key {
		case "client_key":
			p.clientKey, ok = v, shared.ValidClientKey(v)
		case "proxy":
			p.proxy, ok = v, shared.ValidProxyName(v)
		case "cursor":
			p.cursor, ok = v, validNodeID(v)
		case "window":
			p.window = v
		case "limit":
			p.limit, err = strconv.Atoi(v)
			ok = err == nil && p.limit >= 1 && p.limit <= 200
		}
		if !ok {
			return p, control.ErrInvalid
		}
	}
	return p, nil
}

// handleFRPAdmin serves the stored side of the FRP page: frpc sign-ins and
// sign-outs, and the trend of the frps, of one frpc or of one proxy.
func (s *Service) handleFRPAdmin(w http.ResponseWriter, r *http.Request, path string) bool {
	if path != "frp/history" && path != "frp/events" {
		return false
	}
	if r.Method != http.MethodGet {
		methodNotAllowed(w, http.MethodGet)
		return true
	}
	if s.control == nil {
		frpHTTPError(w, control.ErrClosed)
		return true
	}
	select {
	case s.queries <- struct{}{}:
		defer func() { <-s.queries }()
	default:
		frpHTTPError(w, control.ErrClosed)
		return true
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	if path == "frp/events" {
		q, err := frpQuery(r, "client_key", "limit", "cursor")
		if err != nil {
			frpHTTPError(w, err)
			return true
		}
		page, err := s.control.ClientEvents(ctx, s.cfg.ServerID, q.clientKey, q.cursor, q.limit)
		if err != nil {
			frpHTTPError(w, err)
			return true
		}
		adminJSON(w, 200, s.frpResponse(page))
		return true
	}
	q, err := frpQuery(r, "client_key", "proxy", "window")
	duration, ok := map[string]time.Duration{"1h": time.Hour, "6h": 6 * time.Hour, "24h": 24 * time.Hour, "7d": 7 * 24 * time.Hour}[q.window]
	// A proxy is only known under its client.
	if err != nil || !ok || q.proxy != "" && q.clientKey == "" {
		frpHTTPError(w, control.ErrInvalid)
		return true
	}
	history := store.FRPSTrend{StepSeconds: 60, Precision: "approximate", Points: []store.FRPSPoint{}}
	if s.store != nil {
		now := time.Now()
		history, err = s.store.FRPSHistory(ctx, s.cfg.ServerID, q.clientKey, q.proxy, now.Add(-duration), now)
		if err != nil {
			frpHTTPError(w, err)
			return true
		}
	}
	out := s.frpResponse(history)
	out["client_key"] = q.clientKey
	adminJSON(w, 200, out)
	return true
}
