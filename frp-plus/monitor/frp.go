package monitor

import (
	"math/big"
	"sort"
	"strconv"
	"time"

	"github.com/fatedier/frp/extension/frpmonitor/shared"
)

// FRP counters are unsigned decimal strings. Subtract before converting to
// float64, so a single new byte is visible even on a long-running connection.
func byteRate(prev, current *string, elapsed time.Duration) *float64 {
	if prev == nil || current == nil || elapsed < 250*time.Millisecond || elapsed > 5*time.Second {
		return nil
	}
	a, err := strconv.ParseUint(*prev, 10, 64)
	b, err2 := strconv.ParseUint(*current, 10, 64)
	if err != nil || err2 != nil || b < a {
		return nil
	}
	rate := float64(b-a) / elapsed.Seconds()
	return &rate
}

type serverSum struct {
	shared.ServerTotals
	rx, tx, connections big.Int
	in, out             float64
}

func (a *serverSum) add(p shared.ServerProxy) {
	a.Proxies++
	c := p.Counters
	var n big.Int
	if c.ConnectionsQuality == "ok" && c.Connections != nil {
		if _, ok := n.SetString(*c.Connections, 10); ok && n.Sign() >= 0 {
			a.connections.Add(&a.connections, &n)
			a.Counted++
		}
	}
	if c.Quality != "ok" || c.RXBytes == nil || c.TXBytes == nil {
		return
	}
	rx, e := strconv.ParseUint(*c.RXBytes, 10, 64)
	tx, f := strconv.ParseUint(*c.TXBytes, 10, 64)
	if e != nil || f != nil {
		return
	}
	a.rx.Add(&a.rx, n.SetUint64(rx))
	a.tx.Add(&a.tx, n.SetUint64(tx))
	a.Metered++
	if p.RXRate != nil && p.TXRate != nil {
		a.Rated++
		a.in += *p.RXRate
		a.out += *p.TXRate
	}
}

func (a *serverSum) totals(idle bool) shared.ServerTotals {
	t := a.ServerTotals
	if t.Proxies == 0 || t.Counted > 0 {
		value := a.connections.String()
		t.Connections = &value
	}
	if t.Proxies == 0 || t.Metered > 0 {
		rx, tx := a.rx.String(), a.tx.String()
		t.RXBytes = &rx
		t.TXBytes = &tx
	}
	if t.Rated > 0 {
		in, out := a.in, a.out
		t.RXRate = &in
		t.TXRate = &out
	} else if idle && t.Proxies == 0 {
		// Two consecutive empty registrations are an observed zero. A first
		// sample, unsupported counters or a just-removed proxy are not.
		t.RXRate, t.TXRate = new(float64), new(float64)
	}
	return t
}

func summarizeServer(v shared.ServerSnapshot, prev *shared.ServerSnapshot) shared.ServerSnapshot {
	if v.State != "ready" {
		v.Proxies = nil
		v.Clients = nil
		v.Totals = shared.ServerTotals{}
		return v
	}
	// The provider may reuse its slices. Only write to copies owned by this cache.
	v.Clients = append([]shared.ServerClient{}, v.Clients...)
	v.Proxies = append([]shared.ServerProxy{}, v.Proxies...)
	prior := map[string]shared.ServerProxy{}
	idleSince := map[string]int64{}
	var elapsed time.Duration
	if prev != nil && prev.State == "ready" && prev.ServerID == v.ServerID {
		elapsed = v.GeneratedAt.Sub(prev.GeneratedAt)
		for _, c := range prev.Clients {
			if c.Online && c.Totals.Proxies == 0 {
				idleSince[c.Key] = c.ConnectedAtMS
			}
		}
		for _, p := range prev.Proxies {
			if p.InstanceID != "" {
				prior[p.InstanceID] = p
			}
		}
	}
	byClient := make(map[string]*serverSum, len(v.Clients))
	var all serverSum
	for i := range v.Clients {
		c := &v.Clients[i]
		c.Key = shared.ClientKey(v.ServerID, c.User, c.ClientID, c.RawClientID == nil)
		byClient[c.Key] = &serverSum{}
	}
	for i := range v.Proxies {
		p := &v.Proxies[i]
		p.RXRate, p.TXRate = nil, nil
		p.ClientKey = shared.ClientKey(v.ServerID, p.User, p.ClientID, p.Temporary)
		old, ok := prior[p.InstanceID]
		c := p.Counters
		if ok && old.ClientKey == p.ClientKey && old.Name == p.Name && old.Type == p.Type && c.Epoch != "" && old.Counters.Epoch == c.Epoch && old.Counters.Quality == "ok" && c.Quality == "ok" {
			p.RXRate = byteRate(old.Counters.RXBytes, c.RXBytes, elapsed)
			p.TXRate = byteRate(old.Counters.TXBytes, c.TXBytes, elapsed)
			if p.RXRate == nil || p.TXRate == nil {
				p.RXRate, p.TXRate = nil, nil
			}
		}
		all.add(*p)
		if a := byClient[p.ClientKey]; a != nil {
			a.add(*p)
		}
	}
	intervalOK := prev != nil && elapsed >= 250*time.Millisecond && elapsed <= 5*time.Second
	v.Totals = all.totals(intervalOK && prev.Totals.Proxies == 0)
	for i := range v.Clients {
		c := &v.Clients[i]
		since, idle := idleSince[c.Key]
		c.Totals = byClient[c.Key].totals(intervalOK && c.Online && idle && since == c.ConnectedAtMS)
	}
	sort.Slice(v.Clients, func(i, j int) bool {
		a, b := v.Clients[i], v.Clients[j]
		if a.Online != b.Online {
			return a.Online
		}
		if a.User != b.User {
			return a.User < b.User
		}
		return a.ClientID < b.ClientID
	})
	sort.Slice(v.Proxies, func(i, j int) bool { return v.Proxies[i].Name < v.Proxies[j].Name })
	return v
}

func (s *Service) recordFRPSTotals(v shared.ServerSnapshot, prev *shared.ServerSnapshot) {
	if s.store == nil || v.State != "ready" || v.ServerID != s.cfg.ServerID {
		return
	}
	var elapsed time.Duration
	previous := -1
	counts := map[string]int{}
	if prev != nil && prev.State == "ready" && prev.ServerID == v.ServerID {
		elapsed = v.GeneratedAt.Sub(prev.GeneratedAt)
		if elapsed <= 0 {
			return
		}
		previous = prev.Totals.Proxies
		for _, c := range prev.Clients {
			counts[c.Key] = c.Totals.Proxies
		}
	}
	s.store.AcceptFRPSTotals(v.ServerID, "", v.GeneratedAt, elapsed, v.Totals, previous)
	for _, c := range v.Clients {
		if !c.Online {
			continue
		}
		s.store.AcceptFRPSTotals(v.ServerID, c.Key, v.GeneratedAt, elapsed, c.Totals, counts[c.Key])
	}
}
