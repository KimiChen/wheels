package shared

import (
	"encoding/json"
	"strings"
	"testing"
)

func validTunnelSnapshot() TunnelSnapshot {
	s := EmptyTunnelSnapshot("server", "ready")
	s.ProcessEpoch = "11111111-1111-4111-8111-111111111111"
	s.CollectedAtMS = 1790989200000
	s.Objects = []TunnelObject{{InstanceID: "22222222-2222-4222-8222-222222222222", Identity: TunnelIdentity{ServerID: "server", User: "team", RawClientID: detailPtr("client"), RawName: "private-tunnel", Kind: "proxy", Protocol: "tcp", Quality: "stable"}, State: TunnelState{Status: "running", LocalState: "unknown", RemoteState: "unknown", P2PState: "unknown", FallbackState: "unknown"}, Counters: TunnelCounters{Quality: "unsupported", ConnectionsQuality: "unsupported", Accounting: "not_observed", ByteScope: "not_observed"}, CreatedAtMS: s.CollectedAtMS}}
	s.Events = []TunnelEvent{{Sequence: "9007199254740993", TimeBasis: "native", OccurredAtMS: s.CollectedAtMS, Code: "created", Object: s.Objects[0]}}
	s.FirstSequence = s.Events[0].Sequence
	s.LastSequence = s.FirstSequence
	return s
}

func detailPtr[T any](value T) *T { return &value }

func TestPrivateManagementAndTunnelMethodsAreRetired(t *testing.T) {
	for _, method := range []string{"frp.detail", "frp.tunnel", "config.command", "config.result", "config.restore.command", "config.restore.result"} {
		if _, err := DecodeFrame(encodeFrame(t, method, validTunnelSnapshot())); err == nil || err.Error() != "unsupported method" {
			t.Fatalf("%s: %v", method, err)
		}
	}
}

func TestTunnelRejectsAmbiguousIncompleteAndInvalidObservations(t *testing.T) {
	for name, mutate := range map[string]func(*TunnelSnapshot){
		"missing_epoch":       func(s *TunnelSnapshot) { s.ProcessEpoch = "" },
		"partial_inventory":   func(s *TunnelSnapshot) { s.State = "truncated" },
		"duplicate_instance":  func(s *TunnelSnapshot) { s.Objects = append(s.Objects, s.Objects[0]) },
		"unstable_identity":   func(s *TunnelSnapshot) { s.Objects[0].Identity.RawClientID = nil },
		"changed_event_owner": func(s *TunnelSnapshot) { s.Events[0].Object.Identity.RawName = "other" },
		"unknown_kind":        func(s *TunnelSnapshot) { s.Objects[0].Identity.Kind = "native" },
		"native_error":        func(s *TunnelSnapshot) { s.Objects[0].State.ErrorCode = "dial secret.example.invalid failed" },
		"fake_counter":        func(s *TunnelSnapshot) { s.Objects[0].Counters.RXBytes = detailPtr("0") },

		"event_gap": func(s *TunnelSnapshot) {
			e := s.Events[0]
			e.Sequence = "9007199254740995"
			s.Events = append(s.Events, e)
			s.LastSequence = e.Sequence
		},
		"numeric_padding": func(s *TunnelSnapshot) { s.DroppedEvents = "00" },

		"null_array": func(s *TunnelSnapshot) { s.Events = nil },
	} {
		t.Run(name, func(t *testing.T) {
			s := validTunnelSnapshot()
			mutate(&s)
			if s.Validate() == nil {
				t.Fatal("invalid observation accepted")
			}
		})
	}
	s := validTunnelSnapshot()
	s.State = "truncated"
	s.Objects = []TunnelObject{}
	if err := s.Validate(); err != nil {
		t.Fatal("bounded event window lost with unavailable inventory")
	}
	if EmptyTunnelSnapshot("server", "unavailable").Validate() != nil {
		t.Fatal("unavailable observation rejected")
	}
	s = validTunnelSnapshot()
	s.Source = "server"
	s.Objects[0].Counters = TunnelCounters{Quality: "ok", ConnectionsQuality: "ok", Epoch: s.Objects[0].InstanceID, Accounting: "stream_io", ByteScope: "forwarded_stream", Connections: detailPtr("1"), RXBytes: detailPtr("18446744073709551615"), TXBytes: detailPtr("9007199254740993")}
	s.Events = []TunnelEvent{}
	s.FirstSequence = "0"
	s.LastSequence = "0"
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(s)
	if !strings.Contains(string(data), `"18446744073709551615"`) {
		t.Fatal("uint64 lost precision")
	}
	s.Objects[0].Counters.RXBytes = detailPtr("18446744073709551616")
	if s.Validate() == nil {
		t.Fatal("overflow accepted")
	}
}

func TestLocalSnapshotCloneDetachesInventoryAndReplay(t *testing.T) {
	s := validTunnelSnapshot()
	s.Objects[0].ClosedAtMS = detailPtr(s.CollectedAtMS)
	c := &s.Objects[0].Counters
	c.RXBytes, c.TXBytes, c.Connections = detailPtr("1"), detailPtr("2"), detailPtr("3")
	s.Events[0].Object = s.Objects[0]
	copy := s.Clone()
	*s.Objects[0].Identity.RawClientID = "new"
	*s.Objects[0].ClosedAtMS = 0
	*c.RXBytes, *c.TXBytes, *c.Connections = "4", "5", "6"
	s.Events[0].Code = "closed"
	s.Objects[0].Identity.RawName = "other"
	for _, obj := range []TunnelObject{copy.Objects[0], copy.Events[0].Object} {
		if *obj.Identity.RawClientID != "client" || obj.Identity.RawName != "private-tunnel" || *obj.ClosedAtMS != copy.CollectedAtMS ||
			*obj.Counters.RXBytes != "1" || *obj.Counters.TXBytes != "2" || *obj.Counters.Connections != "3" || copy.Events[0].Code != "created" {
			t.Fatal("local snapshot retained mutable provider state")
		}
	}
}
