package control

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/fatedier/frp/extension/frpmonitor/shared"
)

func TestClientEventIdentityReplayAndPagination(t *testing.T) {
	f := setup(t, time.Now(), time.UTC)
	ctx := context.Background()
	at := time.Now().UnixMilli()
	events := []shared.ClientEvent{{Sequence: 2, User: "u", ClientID: "id", Online: true, OccurredAtMS: at}, {Sequence: 3, User: "u", ClientID: "id", Online: false, OccurredAtMS: at + 1}, {Sequence: 4, User: "u", ClientID: "id", Temporary: true, Online: true, OccurredAtMS: at + 2}}
	for range 2 {
		last, err := f.s.SaveClientEvents(ctx, "s", tunnelTestCollector, 0, events)
		if err != nil || last != 4 {
			t.Fatal("save", last, err)
		}
	}
	key := shared.ClientKey("s", "u", "id", false)
	page, err := f.s.ClientEvents(ctx, "s", key, "", 1)
	if err != nil || len(page.Items) != 1 || page.Items[0].Online || page.NextCursor == "" {
		t.Fatal(page, err)
	}
	next, err := f.s.ClientEvents(ctx, "s", key, page.NextCursor, 1)
	if err != nil || len(next.Items) != 1 || !next.Items[0].Online || next.Items[0].Missing != 1 || next.NextCursor != "" {
		t.Fatal(next, err)
	}
	if _, err = f.s.ClientEvents(ctx, "s", "", page.NextCursor, 1); err == nil {
		t.Fatal("cursor crossed client filter")
	}
	for _, server := range []string{"s", "other"} {
		page, err := f.s.ClientEvents(ctx, server, "", "", 100)
		if err != nil || server == "s" && len(page.Items) != 3 || server == "other" && len(page.Items) != 0 {
			t.Fatal(page, err)
		}
	}
}

func TestClientEventRetentionKeepsNewestEvenWithGaps(t *testing.T) {
	now := time.Now()
	f := setup(t, now, time.UTC)
	ctx := context.Background()
	event := shared.ClientEvent{Sequence: 1, ClientID: "first", OccurredAtMS: now.Add(-31 * 24 * time.Hour).UnixMilli()}
	for range 3 {
		if _, err := f.s.SaveClientEvents(ctx, "s", tunnelTestCollector, 0, []shared.ClientEvent{event}); err != nil {
			t.Fatal(err)
		}
	}
	event.Sequence, event.ClientID, event.OccurredAtMS = 2, "second", now.Add(-31*24*time.Hour).UnixMilli()
	next := shared.ClientEvent{Sequence: 3, ClientID: "newest", OccurredAtMS: now.UnixMilli()}
	if _, err := f.s.SaveClientEvents(ctx, "s", tunnelTestCollector, 1, []shared.ClientEvent{event, next}); err != nil {
		t.Fatal(err)
	}
	if err := f.s.call(ctx, func(tx *sql.Tx) error { return trimClientEvents(tx, 2) }); err != nil {
		t.Fatal(err)
	}
	page, err := f.s.ClientEvents(ctx, "s", "", "", 10)
	if err != nil || len(page.Items) != 2 || page.Items[0].ClientID != "newest" || page.Items[1].ClientID != "second" {
		t.Fatal(page, err)
	}
	if err := f.s.PruneTunnels(ctx); err != nil {
		t.Fatal(err)
	}
	page, err = f.s.ClientEvents(ctx, "s", "", "", 10)
	if err != nil || len(page.Items) != 1 || page.Items[0].ClientID != "newest" {
		t.Fatal(page, err)
	}
}
