package control

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/fatedier/frp/extension/frpmonitor/shared"
)

// TunnelPage is one page of a list ordered by descending primary key. The
// cursor is the last key of the previous page: rows written later have larger
// keys, so they cannot appear on a following page. The admin API validates the
// parameters before they reach the store.
type TunnelPage[T any] struct {
	Items          []T    `json:"items"`
	NextCursor     string `json:"next_cursor"`
	RetainedFromMS int64  `json:"retained_from_ms"`
	EventsPruned   bool   `json:"events_pruned"`
}

// queryPage appends the limit as the last argument and reads one extra row to
// learn whether another page exists.
func queryPage[T any](tx *sql.Tx, limit int, scan func(tunnelScanner) (T, error), id func(T) string, query string, args ...any) ([]T, string, error) {
	rows, err := tx.Query(query, append(args, limit+1)...)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	items := []T{}
	for rows.Next() {
		v, err := scan(rows)
		if err != nil {
			return nil, "", err
		}
		items = append(items, v)
	}
	if err = rows.Err(); err != nil {
		return nil, "", err
	}
	if len(items) > limit {
		return items[:limit], id(items[limit-1]), nil
	}
	return items, "", nil
}

// tunnelPage fills the retention summary shown with every tunnel list.
func tunnelPage[T any](tx *sql.Tx, items []T, next string) (*TunnelPage[T], error) {
	p := &TunnelPage[T]{Items: items, NextCursor: next}
	var pruned int64
	err := tx.QueryRow(`SELECT pruned_through_ms,pruned_events FROM tunnel_retention WHERE id=1`).Scan(&p.RetainedFromMS, &pruned)
	p.EventsPruned = pruned > 0
	return p, err
}

const tunnelInstanceColumns = `instance_id,tunnel_id,native_instance_id,source,process_epoch,generation,object_json,last_observed_at_ms`

type tunnelScanner interface{ Scan(...any) error }

func scanTunnelInstance(row tunnelScanner) (TunnelInstance, error) {
	var out TunnelInstance
	var data string
	err := row.Scan(&out.InstanceID, &out.TunnelID, &out.NativeInstanceID, &out.Source, &out.ProcessEpoch, &out.Generation, &data, &out.LastObservedAtMS)
	if err != nil {
		return out, err
	}
	var o shared.TunnelObject
	if json.Unmarshal([]byte(data), &o) != nil {
		return out, ErrInvalid
	}
	out.Protocol = o.Identity.Protocol
	out.State = o.State
	out.Counters = o.Counters
	out.Accounting = o.Counters.Accounting
	out.ByteScope = o.Counters.ByteScope
	out.CreatedAtMS = o.CreatedAtMS
	out.ClosedAtMS = o.ClosedAtMS
	out.Freshness = "stale"
	return out, nil
}

func (s *Store) ListTunnels(ctx context.Context, clientKey, nativeInstanceID, cursor string, limit int) (p *TunnelPage[Tunnel], err error) {
	err = s.call(ctx, func(tx *sql.Tx) error {
		where, args := "1", []any{}
		if cursor != "" {
			where += " AND tunnel_id<?"
			args = append(args, cursor)
		}
		if clientKey != "" {
			where += " AND client_key=?"
			args = append(args, clientKey)
		}
		if nativeInstanceID != "" {
			where += " AND tunnel_id IN(SELECT tunnel_id FROM tunnel_instances WHERE native_instance_id=?)"
			args = append(args, nativeInstanceID)
		}
		items, next, e := queryPage(tx, limit, func(row tunnelScanner) (t Tunnel, e error) {
			e = row.Scan(&t.TunnelID, &t.ClientKey, &t.ServerID, &t.User, &t.RawClientID, &t.Kind, &t.RawName, &t.IdentityQuality)
			return t, e
		}, func(t Tunnel) string { return t.TunnelID }, `SELECT tunnel_id,client_key,server_id,user_name,raw_client_id,kind,raw_name,identity_quality FROM tunnels WHERE `+where+` ORDER BY tunnel_id DESC LIMIT ?`, args...)
		if e != nil {
			return e
		}
		if p, e = tunnelPage(tx, items, next); e != nil {
			return e
		}
		for i := range p.Items {
			t := &p.Items[i]
			t.RetainedFromMS = p.RetainedFromMS
			// Only the newest generation is current; a tunnel has few instances, so no paging.
			t.CurrentInstances, _, e = queryPage(tx, MaxTunnelInstances, scanTunnelInstance, func(v TunnelInstance) string { return v.InstanceID }, `SELECT `+tunnelInstanceColumns+` FROM tunnel_instances i WHERE tunnel_id=? AND generation=(SELECT max(generation) FROM tunnel_instances newest WHERE newest.tunnel_id=i.tunnel_id AND newest.source=i.source) ORDER BY source LIMIT ?`, t.TunnelID)
			if e != nil {
				return e
			}
		}
		return nil
	})
	return p, err
}

func (s *Store) ListTunnelInstances(ctx context.Context, id, cursor string, limit int) (p *TunnelPage[TunnelInstance], err error) {
	err = s.call(ctx, func(tx *sql.Tx) error {
		if e := requireTunnel(tx, id); e != nil {
			return e
		}
		where, args := "tunnel_id=?", []any{id}
		if cursor != "" {
			where += " AND instance_id<?"
			args = append(args, cursor)
		}
		items, next, e := queryPage(tx, limit, scanTunnelInstance, func(v TunnelInstance) string { return v.InstanceID }, `SELECT `+tunnelInstanceColumns+` FROM tunnel_instances WHERE `+where+` ORDER BY instance_id DESC LIMIT ?`, args...)
		if e != nil {
			return e
		}
		p, e = tunnelPage(tx, items, next)
		return e
	})
	return p, err
}
func requireTunnel(tx *sql.Tx, id string) error {
	var n int
	err := tx.QueryRow(`SELECT 1 FROM tunnels WHERE tunnel_id=?`, id).Scan(&n)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	return err
}
func (s *Store) GetTunnelInstance(ctx context.Context, tid, id string) (out TunnelInstance, err error) {
	err = s.call(ctx, func(tx *sql.Tx) error {
		var e error
		out, e = scanTunnelInstance(tx.QueryRow(`SELECT `+tunnelInstanceColumns+` FROM tunnel_instances WHERE tunnel_id=? AND instance_id=?`, tid, id))
		if errors.Is(e, sql.ErrNoRows) {
			return ErrNotFound
		}
		return e
	})
	return out, err
}

func (s *Store) ListTunnelEvents(ctx context.Context, id, instanceID, cursor string, limit int) (p *TunnelPage[TunnelHistoryEvent], err error) {
	err = s.call(ctx, func(tx *sql.Tx) error {
		if e := requireTunnel(tx, id); e != nil {
			return e
		}
		// A source-wide gap is shown for any tunnel observed from that same source
		// and process. It is never expanded into hundreds of duplicate event rows.
		where := `(e.tunnel_id=? OR(e.tunnel_id IS NULL AND EXISTS(SELECT 1 FROM tunnel_instances x WHERE x.tunnel_id=? AND x.process_epoch=e.process_epoch AND (x.source_key=e.source_key OR x.source_key LIKE e.source_key||'::%'))))`
		args := []any{id, id}
		if cursor != "" {
			where += " AND e.event_id<?"
			args = append(args, cursor)
		}
		if instanceID != "" {
			where += ` AND (e.instance_id=? OR (e.instance_id IS NULL AND EXISTS(SELECT 1 FROM tunnel_instances x WHERE x.tunnel_id=? AND x.instance_id=? AND x.process_epoch=e.process_epoch AND(x.source_key=e.source_key OR x.source_key LIKE e.source_key||'::%'))))`
			args = append(args, instanceID, id, instanceID)
		}
		items, next, e := queryPage(tx, limit, func(row tunnelScanner) (v TunnelHistoryEvent, e error) {
			var state sql.NullString
			if e = row.Scan(&v.EventID, &v.InstanceID, &v.Generation, &v.Source, &v.Code, &state, &v.TimeBasis, &v.OccurredAtMS, &v.ReceivedAtMS); e == nil && state.Valid {
				e = json.Unmarshal([]byte(state.String), &v.State)
			}
			return v, e
		}, func(v TunnelHistoryEvent) string { return v.EventID }, `SELECT e.event_id,e.instance_id,i.generation,COALESCE(i.source,'server'),e.code,e.state_json,e.time_basis,e.occurred_at_ms,e.received_at_ms FROM tunnel_events e LEFT JOIN tunnel_instances i ON i.instance_id=e.instance_id WHERE `+where+` ORDER BY e.event_id DESC LIMIT ?`, args...)
		if e != nil {
			return e
		}
		p, e = tunnelPage(tx, items, next)
		return e
	})
	return p, err
}
