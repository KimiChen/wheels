package monitor

import (
	"testing"
	"time"

	"github.com/fatedier/frp/extension/frpmonitor/shared"
)

func TestServerSummaryOnlyCountsActualRegistrationsAndMonotonicInstances(t *testing.T) {
	str := func(v string) *string { return &v }
	at := time.Now()
	id := "same"
	clients := []shared.ServerClient{{User: "one", ClientID: id, RawClientID: &id, Online: true}, {User: "two", ClientID: id, RawClientID: &id, Online: true}, {User: "none", ClientID: id, Online: true}}
	proxy := shared.ServerProxy{User: "one", ClientID: id, Name: "tcp", Type: "tcp", Online: true, InstanceID: "first", Counters: shared.TunnelCounters{Quality: "ok", Epoch: "counter", ConnectionsQuality: "ok", Connections: str("2"), RXBytes: str("18446744073709551610"), TXBytes: str("12")}}
	extra := proxy
	extra.Name = "udp"
	extra.Type = "udp"
	extra.InstanceID = "second"
	extra.Counters.ConnectionsQuality = "unsupported"
	extra.Counters.Connections = nil
	extra.Counters.RXBytes = str("10")
	extra.User = "two"
	snapshot := shared.ServerSnapshot{State: "ready", ServerID: "region", GeneratedAt: at, Clients: clients, Proxies: []shared.ServerProxy{proxy, extra}}
	a := summarizeServer(snapshot, nil)
	if a.Totals.RXRate != nil || *a.Totals.RXBytes != "18446744073709551620" || a.Totals.Counted != 1 || *a.Totals.Connections != "2" || a.Totals.Proxies != 2 || *a.Clients[0].Totals.RXBytes != "0" || *a.Clients[1].Totals.TXBytes != "12" || a.Clients[2].Totals.Connections != nil {
		t.Fatalf("bad partial totals %#v", a.Totals)
	}
	snapshot.GeneratedAt = at.Add(2 * time.Second)
	snapshot.Proxies[0].Counters.RXBytes = str("18446744073709551614")
	snapshot.Proxies[0].Counters.TXBytes = str("22")
	snapshot.Proxies[1].InstanceID = "replacement"
	b := summarizeServer(snapshot, &a)
	if b.Totals.Rated != 1 || *b.Totals.RXRate != 2 || *b.Totals.TXRate != 5 || b.Proxies[1].RXRate != nil {
		t.Fatal("rate crossed instances or lost precision")
	}
	snapshot.GeneratedAt = at.Add(3 * time.Second)
	snapshot.Proxies[0].Counters.RXBytes = str("1")
	c := summarizeServer(snapshot, &b)
	if c.Proxies[0].RXRate != nil || c.Proxies[0].TXRate != nil {
		t.Fatal("produced speed across counter reset")
	}
	snapshot.GeneratedAt = at.Add(time.Minute)
	if d := summarizeServer(snapshot, &c); d.Totals.Rated != 0 {
		t.Fatal("rate across stale sample")
	}
}

func TestIdleRegistrationsDistinguishZeroFromMissingRates(t *testing.T) {
	at := time.Now()
	input := shared.ServerSnapshot{
		State: "ready", ServerID: "test", GeneratedAt: at,
		Clients: []shared.ServerClient{{ClientID: "idle", Online: true, ConnectedAtMS: at.UnixMilli()}},
	}
	first := summarizeServer(input, nil)
	if first.Totals.RXRate != nil || first.Clients[0].Totals.RXRate != nil {
		t.Fatal("a single observation does not establish an idle interval")
	}
	input.GeneratedAt = at.Add(time.Second)
	second := summarizeServer(input, &first)
	for _, v := range []shared.ServerTotals{second.Totals, second.Clients[0].Totals} {
		if v.Proxies != 0 || v.RXRate == nil || *v.RXRate != 0 || v.TXRate == nil || *v.TXRate != 0 || *v.Connections != "0" {
			t.Fatal("missing observed zero", v)
		}
	}
	input.GeneratedAt = at.Add(2 * time.Second)
	input.Clients[0].ConnectedAtMS = input.GeneratedAt.UnixMilli()
	if got := summarizeServer(input, &second); got.Clients[0].Totals.RXRate != nil {
		t.Fatal("reconnect reused previous session")
	}
	input.Proxies = []shared.ServerProxy{{ClientID: "idle", Temporary: true, Counters: shared.TunnelCounters{Quality: "unsupported"}}}
	third := summarizeServer(input, &second)
	if third.Totals.RXRate != nil || third.Clients[0].Totals.TXRate != nil {
		t.Fatal("unsupported measurements became zero")
	}
	input.Proxies = nil
	input.GeneratedAt = at.Add(3 * time.Second)
	if got := summarizeServer(input, &third); got.Totals.RXRate != nil || got.Clients[0].Totals.RXRate != nil {
		t.Fatal("proxy removal does not establish a zero-volume interval")
	}
}
