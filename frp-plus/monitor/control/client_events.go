package control

import (
	"context"
	"database/sql"
	"time"

	"github.com/fatedier/frp/extension/frpmonitor/shared"
)

// MaxClientEvents bounds the stored frpc sign-in and sign-out records.
const MaxClientEvents = 100000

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
	last := after
	err := s.call(ctx, func(tx *sql.Tx) error {
		stmt, err := tx.Prepare(`INSERT INTO frps_client_events(server_id,client_key,user_name,client_id,temporary,online,occurred_at_ms,missing,collector_epoch,native_sequence) VALUES(?,?,?,?,?,?,?,?,?,?) ON CONFLICT(collector_epoch,native_sequence) DO NOTHING`)
		if err != nil {
			return err
		}
		defer stmt.Close()
		for _, v := range events {
			if v.Sequence <= after {
				continue
			}
			key := shared.ClientKey(server, v.User, v.ClientID, v.Temporary)
			if _, err = stmt.Exec(server, key, v.User, v.ClientID, v.Temporary, v.Online, v.OccurredAtMS, v.Sequence-last-1, collector, v.Sequence); err != nil {
				return err
			}
			last = v.Sequence
		}
		// Busy clients can reconnect faster than the age-based janitor runs.
		// Keep the row bound in the same transaction as the new batch.
		return trimClientEvents(tx, MaxClientEvents)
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

// PruneClientEvents deletes a bounded batch of records older than 30 days.
func (s *Store) PruneClientEvents(ctx context.Context) error {
	return s.call(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec(`DELETE FROM frps_client_events WHERE event_id IN(
    SELECT event_id FROM frps_client_events WHERE occurred_at_ms<? ORDER BY event_id LIMIT 512)`, s.cfg.Now().Add(-30*24*time.Hour).UnixMilli())
		return err
	})
}

// ClientEvents returns one page ordered by descending primary key. The cursor
// is the last key of the previous page: rows written later have larger keys,
// so they cannot appear on a following page. The admin API validates the
// parameters before they reach the store.
func (s *Store) ClientEvents(ctx context.Context, server, key, cursor string, limit int) (*ClientEventPage, error) {
	p := &ClientEventPage{}
	err := s.call(ctx, func(tx *sql.Tx) (err error) {
		query, args := `SELECT event_id,client_key,user_name,client_id,temporary,online,occurred_at_ms,missing FROM frps_client_events WHERE server_id=?`, []any{server}
		if key != "" {
			query += " AND client_key=?"
			args = append(args, key)
		}
		if cursor != "" {
			query += " AND event_id<?"
			args = append(args, cursor)
		}
		// One extra row tells whether another page exists.
		rows, err := tx.Query(query+" ORDER BY event_id DESC LIMIT ?", append(args, limit+1)...)
		if err != nil {
			return err
		}
		defer rows.Close()
		p.Items = []shared.ClientEvent{}
		for rows.Next() {
			var v shared.ClientEvent
			if err = rows.Scan(&v.ID, &v.ClientKey, &v.User, &v.ClientID, &v.Temporary, &v.Online, &v.OccurredAtMS, &v.Missing); err != nil {
				return err
			}
			p.Items = append(p.Items, v)
		}
		if len(p.Items) > limit {
			p.Items = p.Items[:limit]
			p.NextCursor = p.Items[limit-1].ID
		}
		return rows.Err()
	})
	return p, err
}
