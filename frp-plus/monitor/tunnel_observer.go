package monitor

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sync"
	"time"

	"github.com/fatedier/frp/extension/frpmonitor/monitor/control"
	"github.com/fatedier/frp/extension/frpmonitor/shared"
)

// The only source is the local frps. A single low-priority worker persists
// lifecycle changes separately from the sampler and native socket handling.
type tunnelObserver struct {
	mu        sync.RWMutex
	collector string
	source    *tunnelSourceState
	live      map[string]tunnelLive
	status    string
}
type tunnelSourceState struct {
	complete     bool
	objectOffset int
	hash         string
	mappings     map[string]control.TunnelMapping
	seen         time.Time
	epoch        string
}
type tunnelLive struct {
	object shared.TunnelObject
	at     time.Time
}

func newTunnelObserver() *tunnelObserver {
	id, err := shared.NewInstanceID()
	if err != nil {
		return &tunnelObserver{status: "degraded"}
	}
	return &tunnelObserver{collector: id, live: map[string]tunnelLive{}, status: "ready"}
}
func tunnelInputHash(snapshot *shared.TunnelSnapshot) string {
	// Counters are deliberately excluded; persist only metadata/state/events.
	v := *snapshot
	v.CollectedAtMS = 0
	v.Objects = append([]shared.TunnelObject(nil), v.Objects...)
	for i := range v.Objects {
		v.Objects[i].Counters.Connections = nil
		v.Objects[i].Counters.RXBytes = nil
		v.Objects[i].Counters.TXBytes = nil
	}
	data, _ := json.Marshal(v)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
func (s *Service) tunnelObserveLoop() {
	defer s.wg.Done()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	gc := 0
	var lastClientEvent uint64
	for {
		select {
		case <-s.ctx.Done():
			return
		case now := <-ticker.C:
			if v := s.serverSnapshot.Load(); v != nil && len(v.Events) > 0 && v.Events[len(v.Events)-1].Sequence > lastClientEvent {
				ctx, cancel := context.WithTimeout(s.ctx, 100*time.Millisecond)
				next, err := s.control.SaveClientEvents(ctx, v.ServerID, s.tunnelHistory.collector, lastClientEvent, v.Events)
				cancel()
				if err == nil {
					lastClientEvent = next
				}
				s.clientEventsFailed.Store(err != nil)
			}
			s.observeTunnels(now)
			gc++
			if gc >= 30 {
				gc = 0
				ctx, cancel := context.WithTimeout(s.ctx, 50*time.Millisecond)
				_ = s.control.PruneTunnels(ctx)
				cancel()
			}
		}
	}
}
func (s *Service) observeTunnels(now time.Time) {
	h := s.tunnelHistory
	if h == nil || h.collector == "" {
		return
	}
	v := s.serverTunnelSnapshot.Load()
	h.mu.Lock()
	for id, live := range h.live {
		if v == nil || now.Sub(live.at) > time.Minute {
			delete(h.live, id)
		}
	}
	if v == nil || h.source != nil && now.Sub(h.source.seen) > 10*time.Minute {
		h.source = nil
	}
	prior := h.source
	h.mu.Unlock()
	if v == nil {
		return
	}
	at := time.UnixMilli(v.CollectedAtMS)
	// A busy registry supplies no timestamp. Record when the gap was seen,
	// without inventing a native close or advancing the last event sequence.
	if v.State != "ready" && v.CollectedAtMS == 0 {
		at = now
		if prior != nil && prior.epoch != "" {
			unavailable := *v
			unavailable.ProcessEpoch = prior.epoch
			unavailable.CollectedAtMS = at.UnixMilli()
			v = &unavailable
		}
	}
	if now.Sub(at) > s.tunnelTTL() || at.After(now.Add(10*time.Second)) {
		return
	}
	hash := tunnelInputHash(v)
	if prior == nil || prior.hash != hash || !prior.complete || now.Sub(prior.seen) >= time.Minute {
		offset := 0
		if prior != nil && prior.hash == hash && !prior.complete {
			offset = prior.objectOffset
		}
		ctx, cancel := context.WithTimeout(s.ctx, 50*time.Millisecond)
		batch, err := s.control.IngestTunnelSlice(ctx, control.TunnelBatch{CollectorEpoch: h.collector, ReceivedAtMS: at.UnixMilli(), Snapshot: *v}, offset, 64)
		cancel()
		if err != nil {
			h.mu.Lock()
			h.status = "degraded"
			if err == control.ErrTunnelCapacity {
				h.status = "capacity_limited"
			}
			h.mu.Unlock()
			return
		}
		state := &tunnelSourceState{hash: hash, mappings: map[string]control.TunnelMapping{}, seen: now, epoch: v.ProcessEpoch, complete: batch.Complete, objectOffset: batch.NextObject}
		if prior != nil && prior.hash == hash {
			for id, m := range prior.mappings {
				state.mappings[id] = m
			}
		}
		for _, m := range batch.Mappings {
			state.mappings[m.NativeInstanceID] = m
		}
		h.mu.Lock()
		h.source = state
		h.status = "ready"
		if v.State == "truncated" {
			h.status = "capacity_limited"
		}
		if v.State == "unavailable" {
			h.status = "degraded"
		}
		h.mu.Unlock()
		prior = state
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	if v.State != "ready" {
		for id, old := range h.live {
			delete(h.live, id)
			if s.store != nil {
				c := old.object.Counters
				c.Quality, c.ConnectionsQuality = "unknown", "unknown"
				c.RXBytes, c.TXBytes, c.Connections = nil, nil, nil
				s.store.AcceptTunnel(id, at, c)
			}
		}
		return
	}
	for _, o := range v.Objects {
		m, ok := prior.mappings[o.InstanceID]
		if !ok {
			continue
		}
		old, exists := h.live[m.InstanceID]
		if exists && !shared.SameTunnelOrigin(old.object, o) {
			h.status = "degraded"
			continue
		}
		if !exists && len(h.live) >= shared.MaxTunnelObjects {
			h.status = "capacity_limited"
			continue
		}
		h.live[m.InstanceID] = tunnelLive{object: o, at: at}
		if s.store != nil && (!exists || at.After(old.at)) {
			s.store.AcceptFRPSInstance(m.InstanceID, at, o)
		}
	}
}

func (s *Service) overlayTunnelInstance(v *control.TunnelInstance, now time.Time) {
	v.Freshness = "stale"
	if s.tunnelHistory == nil {
		return
	}
	s.tunnelHistory.mu.RLock()
	live, ok := s.tunnelHistory.live[v.InstanceID]
	s.tunnelHistory.mu.RUnlock()
	if ok && now.Sub(live.at) <= s.tunnelTTL() && !live.at.After(now.Add(10*time.Second)) {
		v.State = live.object.State
		v.Counters = live.object.Counters
		v.ClosedAtMS = live.object.ClosedAtMS
		v.LastObservedAtMS = live.at.UnixMilli()
		v.Freshness = "fresh"
	}
}

func (s *Service) tunnelTTL() time.Duration { return 5 * time.Second }

func (s *Service) sampleServerTunnels() {
	if s.tunnelProvider == nil {
		return
	}
	out := shared.EmptyTunnelSnapshot("server", "unavailable")
	defer func() { _ = recover(); s.serverTunnelSnapshot.Store(&out) }()
	v := s.tunnelProvider()
	if v.Source != "server" || v.Validate() != nil {
		return
	}
	out = v.Clone()
}
