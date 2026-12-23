package control

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"
)

func TestEventsRecordChangesOnceAndPage(t *testing.T) {
	now := time.Now()
	f := setup(t, now, time.UTC)
	ctx := context.Background()
	a, b := f.create(DefaultNodeConfig("a")), f.create(DefaultNodeConfig("b"))
	other, err := f.s.CreateNode(ctx, "tyo", DefaultNodeConfig("c"), strings.Repeat("c", 64))
	if err != nil {
		t.Fatal(err)
	}
	for i, v := range []struct {
		node, kind string
		online     bool
	}{
		// A node starts out as down, so this first state is no change.
		{a.ID, EventFRP, false},
		{a.ID, EventNode, true}, {a.ID, EventNode, true}, {a.ID, EventFRP, true},
		{b.ID, EventNode, true}, {a.ID, EventNode, false}, {a.ID, EventNode, false},
		{other.ID, EventNode, true}, {"999", EventNode, true},
	} {
		if !f.s.AcceptEvent(v.node, v.kind, v.online, now.Add(time.Duration(i)*time.Second)) {
			t.Fatal("event refused")
		}
	}
	if err := f.s.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	read := func(region, node, cursor string, limit int) *EventPage {
		t.Helper()
		p, err := f.s.Events(ctx, region, node, cursor, limit)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	if all := read("", "", "", 100); len(all.Items) != 5 || all.NextCursor != "" || all.Items[0].NodeID != other.ID {
		t.Fatal("repeated states were recorded or a change was lost:", all)
	}
	if hk := read("hk", "", "", 100); len(hk.Items) != 4 {
		t.Fatal("region filter:", hk)
	}
	first := read("", a.ID, "", 2)
	if len(first.Items) != 2 || first.Items[0].Kind != EventNode || first.Items[0].Online || first.Items[1].Kind != EventFRP || !first.Items[1].Online || first.NextCursor == "" {
		t.Fatal(first)
	}
	if rest := read("", a.ID, first.NextCursor, 2); len(rest.Items) != 1 || rest.Items[0].Kind != EventNode || !rest.Items[0].Online || rest.NextCursor != "" {
		t.Fatal(rest)
	}
	if err := f.s.DeleteNode(ctx, a.ID); err != nil {
		t.Fatal(err)
	}
	if left := read("", "", "", 100); len(left.Items) != 2 {
		t.Fatal("events outlived their node:", left)
	}
	if !f.s.Healthy() {
		t.Fatal("an event of an unknown node degraded the store")
	}
}

func TestEventRetentionByCountAndAge(t *testing.T) {
	now := time.Now()
	f := setup(t, now, time.UTC)
	ctx := context.Background()
	n := f.create(DefaultNodeConfig("node"))
	old := now.Add(-31 * 24 * time.Hour)
	for i := range 4 {
		f.s.AcceptEvent(n.ID, EventNode, i%2 == 0, old.Add(time.Duration(i)*time.Second))
	}
	f.s.AcceptEvent(n.ID, EventNode, true, now)
	if err := f.s.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	count := func(want int) {
		t.Helper()
		if p, err := f.s.Events(ctx, "", "", "", 100); err != nil || len(p.Items) != want || p.Items[0].OccurredAtMS != now.UnixMilli() {
			t.Fatal(p, err)
		}
	}
	// By age everything but the newest goes.
	if err := f.s.PruneEvents(ctx); err != nil {
		t.Fatal(err)
	}
	count(1)
	for i := range 4 {
		f.s.AcceptEvent(n.ID, EventNode, i%2 != 0, now)
	}
	if err := f.s.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	count(5)
	if err := f.s.call(ctx, func(tx *sql.Tx) error { return f.s.pruneEvents(tx, 2) }); err != nil {
		t.Fatal(err)
	}
	count(2)
}
