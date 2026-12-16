package control

import (
	"context"
	"database/sql"

	"github.com/fatedier/frp/extension/frpmonitor/shared"
)

type ClientEventPage struct {
	Items      []shared.ClientEvent `json:"items"`
	NextCursor string               `json:"next_cursor"`
}

// SaveClientEvents drains a bounded native registry window. The cursor advances
// only after commit, so a delayed response can safely be retried.
func (s *Store) SaveClientEvents(ctx context.Context, server, collector string, after uint64, events []shared.ClientEvent) (uint64, error) {
	if len(events) == 0 || events[len(events)-1].Sequence <= after {
		return after, nil
	}
	if !shared.ValidInstanceID(collector) || len(events) > 256 || server == "" {
		return after, ErrInvalid
	}
	last := after
	err := s.maintenanceCall(ctx, func(tx *sql.Tx) error {
		stmt, err := tx.Prepare(`INSERT INTO frps_client_events(server_id,client_key,user_name,client_id,temporary,online,occurred_at_ms,missing,collector_epoch,native_sequence) VALUES(?,?,?,?,?,?,?,?,?,?) ON CONFLICT(collector_epoch,native_sequence) DO NOTHING`)
		if err != nil {
			return err
		}
		defer stmt.Close()
		for _, v := range events {
			if v.Sequence <= after {
				continue
			}
			if v.Sequence <= last || v.ClientID == "" || v.OccurredAtMS <= 0 {
				return ErrInvalid
			}
			key := shared.ClientKey(server, v.User, v.ClientID, v.Temporary)
			if _, err = stmt.Exec(server, key, v.User, v.ClientID, v.Temporary, v.Online, v.OccurredAtMS, v.Sequence-last-1, collector, v.Sequence); err != nil {
				return err
			}
			last = v.Sequence
		}
		// Busy clients can reconnect faster than the age-based janitor runs.
		// Keep the row bound in the same transaction as the new batch.
		return trimClientEvents(tx, MaxTunnelEvents)
	})
	if err != nil {
		return after, err
	}
	return last, nil
}

func trimClientEvents(tx *sql.Tx, limit int) error {
	// Sequence gaps and replayed inserts make max(event_id) - limit unsafe.
	_, err := tx.Exec(`DELETE FROM frps_client_events WHERE event_id <= (
        SELECT event_id FROM frps_client_events ORDER BY event_id DESC LIMIT 1 OFFSET ?)`, limit)
	return err
}

func (s *Store) ClientEvents(ctx context.Context, server, key, cursor string, limit int) (*ClientEventPage, error) {
	c, err := tunnelPageInput(TunnelFilter{ClientKey: key}, cursor, limit, "frps-events:"+server)
	if err != nil {
		return nil, err
	}
	p := &ClientEventPage{Items: []shared.ClientEvent{}}
	err = s.call(ctx, func(tx *sql.Tx) error {
		if err := tunnelWatermark(tx, "frps_client_events", "event_id", c); err != nil {
			return err
		}
		query := `SELECT event_id,client_key,user_name,client_id,temporary,online,occurred_at_ms,missing FROM frps_client_events WHERE server_id=? AND event_id<=?`
		args := []any{server, c.High}
		if key != "" {
			query += " AND client_key=?"
			args = append(args, key)
		}
		if c.Last != "" {
			query += " AND event_id<?"
			args = append(args, c.Last)
		}
		rows, err := tx.Query(query+" ORDER BY event_id DESC LIMIT ?", append(args, limit+1)...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var v shared.ClientEvent
			if err = rows.Scan(&v.ID, &v.ClientKey, &v.User, &v.ClientID, &v.Temporary, &v.Online, &v.OccurredAtMS, &v.Missing); err != nil {
				return err
			}
			if len(p.Items) == limit {
				p.NextCursor = tunnelNext(c, p.Items[limit-1].ID)
				break
			}
			p.Items = append(p.Items, v)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	return p, nil
}
