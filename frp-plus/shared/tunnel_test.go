package shared

import (
	"encoding/json"
	"strings"
	"testing"
)

func validTunnelObject() TunnelObject {
	return TunnelObject{InstanceID: "22222222-2222-4222-8222-222222222222", Identity: TunnelIdentity{ServerID: "server", User: "team", RawClientID: detailPtr("client"), RawName: "private-tunnel", Kind: "proxy", Protocol: "tcp", Quality: "stable"}, State: TunnelState{Status: "running", LocalState: "unknown", RemoteState: "unknown", P2PState: "unknown", FallbackState: "unknown"}, Counters: TunnelCounters{Quality: "unsupported", ConnectionsQuality: "unsupported", Accounting: "not_observed", ByteScope: "not_observed"}, CreatedAtMS: 1790989200000}
}

func detailPtr[T any](value T) *T { return &value }

func TestPrivateManagementAndTunnelMethodsAreRetired(t *testing.T) {
	for _, method := range []string{"frp.detail", "frp.tunnel", "config.command", "config.result", "config.restore.command", "config.restore.result"} {
		if _, err := DecodeFrame(encodeFrame(t, method, validTunnelObject())); err == nil || err.Error() != "unsupported method" {
			t.Fatalf("%s: %v", method, err)
		}
	}
}

func TestTunnelObjectRejectsIdentitiesAndCountersItCannotShow(t *testing.T) {
	for name, mutate := range map[string]func(*TunnelObject){
		"unstable_identity": func(o *TunnelObject) { o.Identity.RawClientID = nil },
		"unknown_kind":      func(o *TunnelObject) { o.Identity.Kind = "native" },
		"control_text":      func(o *TunnelObject) { o.Identity.RawName = "line\nbreak" },
		"long_name":         func(o *TunnelObject) { o.Identity.RawName = strings.Repeat("n", 257) },
		"native_error":      func(o *TunnelObject) { o.State.ErrorCode = "dial secret.example.invalid failed" },
		"fake_counter":      func(o *TunnelObject) { o.Counters.RXBytes = detailPtr("0") },
	} {
		t.Run(name, func(t *testing.T) {
			o := validTunnelObject()
			mutate(&o)
			if o.Validate("server") == nil {
				t.Fatal("invalid observation accepted")
			}
		})
	}
	o := validTunnelObject()
	o.Counters = TunnelCounters{Quality: "ok", ConnectionsQuality: "ok", Epoch: o.InstanceID, Accounting: "stream_io", ByteScope: "forwarded_stream", Connections: detailPtr("1"), RXBytes: detailPtr("18446744073709551615"), TXBytes: detailPtr("9007199254740993")}
	if err := o.Validate("server"); err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(o)
	if !strings.Contains(string(data), `"18446744073709551615"`) {
		t.Fatal("uint64 lost precision")
	}
	o.Counters.RXBytes = detailPtr("18446744073709551616")
	if o.Validate("server") == nil {
		t.Fatal("overflow accepted")
	}
}

func TestTunnelObjectCloneDetachesPointers(t *testing.T) {
	o := validTunnelObject()
	o.ClosedAtMS = detailPtr(o.CreatedAtMS)
	c := &o.Counters
	c.RXBytes, c.TXBytes, c.Connections = detailPtr("1"), detailPtr("2"), detailPtr("3")
	copy := o.Clone()
	*o.Identity.RawClientID = "new"
	*o.ClosedAtMS = 0
	*c.RXBytes, *c.TXBytes, *c.Connections = "4", "5", "6"
	if *copy.Identity.RawClientID != "client" || *copy.ClosedAtMS != copy.CreatedAtMS || *copy.Counters.RXBytes != "1" || *copy.Counters.TXBytes != "2" || *copy.Counters.Connections != "3" {
		t.Fatal("clone retained the original's pointers")
	}
}
