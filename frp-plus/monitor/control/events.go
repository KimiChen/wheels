package control

import (
	"context"
	"database/sql"
	"time"
)

// MaxEvents bounds the stored node events, and eventRetention their age.
const (
	MaxEvents      = 100000
	eventRetention = 30 * 24 * time.Hour
)

// The two sessions whose ups and downs are recorded.
const (
	EventNode = "node" // the node's agent with this monitor
	EventFRP  = "frp"  // the node's frpc with the frps of its region
)

type Event struct {
	ID           string `json:"id"`
	NodeID       string `json:"node_id"`
	Kind         string `json:"kind"`
	Online       bool   `json:"online"`
	OccurredAtMS int64  `json:"occurred_at_ms"`
}

type EventPage struct {
	Items      []Event `json:"items"`
	NextCursor string  `json:"next_cursor"`
}

type eventSample struct {
	node, kind string
	online     bool
	at         int64
}

// AcceptEvent records that a session of a node went up or down. Like Accept it
// only buffers. The caller may repeat a state it is not sure was recorded, for
// example after a restart: only a change is written.
func (s *Store) AcceptEvent(node, kind string, online bool, at time.Time) bool {
	return s.buffer(sample{event: &eventSample{node, kind, online, at.UnixMilli()}})
}

func saveEvent(tx *sql.Tx, v eventSample) error {
	// A node without a record counts as down, so its first record is an "up".
	// A node deleted while its event was buffered no longer has a row.
	_, err := tx.Exec(`INSERT INTO node_events(node_id,kind,online,occurred_at_ms)
SELECT id,?,?,? FROM nodes WHERE id=? AND ? <> COALESCE((SELECT online FROM node_events WHERE node_id=? AND kind=? ORDER BY event_id DESC LIMIT 1),0)`,
		v.kind, v.online, v.at, v.node, v.online, v.node, v.kind)
	return err
}

// PruneEvents deletes the records beyond the count and a bounded batch of those
// beyond the age. The latest record of every session stays, whatever its age: it
// is the state the next one is compared with, and a node that has been up for
// longer than the retention would otherwise count as down already.
func (s *Store) PruneEvents(ctx context.Context) error {
	return s.call(ctx, func(tx *sql.Tx) error { return s.pruneEvents(tx, MaxEvents) })
}

func (s *Store) pruneEvents(tx *sql.Tx, limit int) error {
	const superseded = ` AND event_id NOT IN (SELECT max(event_id) FROM node_events GROUP BY node_id,kind)`
	// Deleted nodes leave gaps in the sequence, so max(event_id) - limit would
	// remove too much.
	if _, err := tx.Exec(`DELETE FROM node_events WHERE event_id <= (SELECT event_id FROM node_events ORDER BY event_id DESC LIMIT 1 OFFSET ?)`+superseded, limit); err != nil {
		return err
	}
	_, err := tx.Exec(`DELETE FROM node_events WHERE event_id IN (SELECT event_id FROM node_events WHERE occurred_at_ms<?`+superseded+` ORDER BY event_id LIMIT 512)`,
		s.cfg.Now().Add(-eventRetention).UnixMilli())
	return err
}

// Events returns one page, newest first, of all nodes of a region, of one node,
// or of everything. The cursor is the last key of the previous page: rows
// written later have larger keys, so they cannot appear on a following page.
// The admin API validates the parameters before they reach the store.
func (s *Store) Events(ctx context.Context, region, node, cursor string, limit int) (*EventPage, error) {
	p := &EventPage{Items: []Event{}}
	err := s.call(ctx, func(tx *sql.Tx) error {
		query, args := `SELECT event_id,node_id,kind,online,occurred_at_ms FROM node_events WHERE 1`, []any{}
		if region != "" {
			query += " AND node_id IN (SELECT id FROM nodes WHERE region=?)"
			args = append(args, region)
		}
		if node != "" {
			query += " AND node_id=?"
			args = append(args, node)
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
		for rows.Next() {
			var v Event
			if err = rows.Scan(&v.ID, &v.NodeID, &v.Kind, &v.Online, &v.OccurredAtMS); err != nil {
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
