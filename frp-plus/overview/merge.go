package overview

import (
	"bytes"
	"encoding/json"
	"errors"
	"strconv"
	"time"
)

const (
	// Every regional monitor numbers its nodes from 1, while the browser needs
	// one unique decimal ID. A global ID is regionID*idSpan + localID, which
	// keeps the regional ID readable in the trailing digits.
	idSpan = 1_000_000_000

	// A monitor holds at most 1,024 nodes; the margin tolerates a raised limit
	// without letting one upstream exhaust memory.
	maxRegionNodes   = 4096
	maxSnapshotBytes = 16 << 20

	// Appended to the group name while a monitor is unreachable. The public
	// pages have no notion of a lost data source, so the label is the only
	// place that tells a monitor outage apart from device outages.
	staleSuffix = "（主控失联）"
)

var errInvalidSnapshot = errors.New("invalid regional snapshot")

// validID mirrors the browser's node ID rule: a positive decimal without
// leading zeros, at most 19 digits.
func validID(id string) bool {
	if len(id) == 0 || len(id) > 19 || id[0] < '1' || id[0] > '9' {
		return false
	}
	for i := 1; i < len(id); i++ {
		if id[i] < '0' || id[i] > '9' {
			return false
		}
	}
	return true
}

// globalID maps a regional node ID into the merged ID space.
func globalID(region int, local string) (string, bool) {
	if !validID(local) {
		return "", false
	}
	n, err := strconv.ParseUint(local, 10, 64)
	if err != nil || n >= idSpan {
		return "", false
	}
	return strconv.FormatUint(uint64(region)*idSpan+n, 10), true
}

// splitID is the inverse of globalID; it only checks the shape, not whether
// the region or node exists.
func splitID(global string) (region int, local string, ok bool) {
	if !validID(global) {
		return 0, "", false
	}
	n, err := strconv.ParseUint(global, 10, 64)
	if err != nil {
		return 0, "", false
	}
	prefix, rest := n/idSpan, n%idSpan
	if prefix < 1 || prefix > maxRegionID || rest < 1 {
		return 0, "", false
	}
	return int(prefix), strconv.FormatUint(rest, 10), true
}

// regionalSnapshot holds one monitor's nodes already encoded for publication,
// so the periodic merge only concatenates bytes.
type regionalSnapshot struct {
	live  []byte // comma-separated node objects while the monitor answers
	stale []byte // the same nodes relabelled once the monitor stopped answering
	count int
}

type groupRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

func stringField(node map[string]json.RawMessage, key string) (string, bool) {
	raw := node[key]
	if len(raw) == 0 || raw[0] != '"' {
		return "", false
	}
	var value string
	if json.Unmarshal(raw, &value) != nil {
		return "", false
	}
	return value, true
}

// transform validates a monitor's public snapshot and rewrites what must be
// globally unique. The browser discards a whole snapshot when a single node is
// malformed, so anything it would reject is refused here and the previous
// regional snapshot stays in place. Fields this service does not interpret are
// passed through untouched, which keeps newer monitors compatible.
func transform(regionID int, name string, body []byte) (regionalSnapshot, error) {
	var doc struct {
		Nodes       *[]map[string]json.RawMessage `json:"nodes"`
		GeneratedAt *string                       `json:"generated_at"`
	}
	if json.Unmarshal(body, &doc) != nil || doc.Nodes == nil || doc.GeneratedAt == nil {
		return regionalSnapshot{}, errInvalidSnapshot
	}
	if _, err := time.Parse(time.RFC3339Nano, *doc.GeneratedAt); err != nil {
		return regionalSnapshot{}, errInvalidSnapshot
	}
	nodes := *doc.Nodes
	if len(nodes) > maxRegionNodes {
		return regionalSnapshot{}, errInvalidSnapshot
	}
	// The region replaces the monitor's own groups: in the merged view the
	// group filter is the region filter.
	group := strconv.Itoa(regionID)
	liveGroups, _ := json.Marshal([]groupRef{{ID: group, Name: name}})
	staleGroups, _ := json.Marshal([]groupRef{{ID: group, Name: name + staleSuffix}})

	seen := make(map[string]struct{}, len(nodes))
	var live, stale bytes.Buffer
	for i, node := range nodes {
		if node == nil {
			return regionalSnapshot{}, errInvalidSnapshot
		}
		local, ok := stringField(node, "id")
		if !ok {
			return regionalSnapshot{}, errInvalidSnapshot
		}
		id, ok := globalID(regionID, local)
		if !ok {
			return regionalSnapshot{}, errInvalidSnapshot
		}
		if _, duplicate := seen[id]; duplicate {
			return regionalSnapshot{}, errInvalidSnapshot
		}
		seen[id] = struct{}{}
		if _, ok := stringField(node, "name"); !ok {
			return regionalSnapshot{}, errInvalidSnapshot
		}
		session, ok := stringField(node, "session")
		if !ok || (session != "online" && session != "offline" && session != "waiting") {
			return regionalSnapshot{}, errInvalidSnapshot
		}
		freshness, ok := stringField(node, "freshness")
		if !ok || (freshness != "fresh" && freshness != "stale" && freshness != "waiting") {
			return regionalSnapshot{}, errInvalidSnapshot
		}

		node["id"] = json.RawMessage(strconv.Quote(id))
		node["groups"] = liveGroups
		current, err := json.Marshal(node)
		if err != nil {
			return regionalSnapshot{}, errInvalidSnapshot
		}
		// The last known session is kept: an unreachable monitor says nothing
		// about its devices, so they must not be reported offline.
		node["groups"] = staleGroups
		if freshness == "fresh" {
			node["freshness"] = json.RawMessage(`"stale"`)
		}
		outdated, err := json.Marshal(node)
		if err != nil {
			return regionalSnapshot{}, errInvalidSnapshot
		}
		if i > 0 {
			live.WriteByte(',')
			stale.WriteByte(',')
		}
		live.Write(current)
		stale.Write(outdated)
	}
	return regionalSnapshot{live: live.Bytes(), stale: stale.Bytes(), count: len(nodes)}, nil
}
