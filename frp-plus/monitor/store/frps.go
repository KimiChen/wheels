package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"time"

	"github.com/fatedier/frp/extension/frpmonitor/shared"
)

// Aggregate the same live registrations shown on the overview. Keep one
// coverage interval per tick, regardless of how many proxies were measured.
// The client key already includes server, user and the temporary-ID flag.
type frpsSample struct {
	scope                        string
	at                           int64
	seconds, rx, tx, connections float64
	partial, partialConnections  bool
}

func frpsScope(server, key string) string {
	hash := sha256.Sum256([]byte(server + "\x00" + key))
	return hex.EncodeToString(hash[:])
}

func (s *Store) AcceptFRPSTotals(server, key string, at time.Time, elapsed time.Duration, t shared.ServerTotals, previous int) bool {
	v := &frpsSample{scope: frpsScope(server, key), at: at.UnixMilli(), connections: -1, partial: t.Rated < t.Proxies || t.Rated < previous, partialConnections: t.Counted < t.Proxies}
	if t.Connections != nil {
		v.connections, _ = strconv.ParseFloat(*t.Connections, 64)
	}
	// Totals use per-instance deltas. Never difference two sums across reloads.
	if elapsed >= 250*time.Millisecond && elapsed <= 5*time.Second {
		if t.RXRate != nil && t.TXRate != nil && (t.Rated > 0 || t.Proxies == 0 && previous == 0) {
			v.seconds = elapsed.Seconds()
			v.rx, v.tx = *t.RXRate*v.seconds, *t.TXRate*v.seconds
		}
	}
	if v.seconds == 0 && v.connections < 0 {
		return true
	}
	return s.offer(event{frps: v})
}

func (s *Store) consumeFRPS(v frpsSample) {
	add := func(field string, value float64) {
		s.rows = append(s.rows, observationRow("frps_scope_id", v.scope, field, v.at, value))
	}
	if v.connections >= 0 {
		add("connections", v.connections)
		if v.partialConnections {
			add("partial_connections", 1)
		}
	}
	if v.seconds > 0 {
		add("rx", v.rx)
		add("tx", v.tx)
		add("samples", 1)
		add("coverage", v.seconds)
		if v.partial {
			add("partial", 1)
		}
	}
	if len(s.rows) >= 512 {
		_ = s.persist(false)
	}
}

func (s *Store) FRPSHistory(ctx context.Context, server, key string, from, to time.Time) (TunnelHistoryResult, error) {
	return s.observationHistory(ctx, "frps_scope_id", frpsScope(server, key), from, to, 0)
}
