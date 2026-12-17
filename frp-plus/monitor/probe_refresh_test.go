package monitor

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fatedier/frp/extension/frpmonitor/monitor/control"
	"github.com/fatedier/frp/extension/frpmonitor/shared"
)

func testConfigurationRefresh(t *testing.T) *Service {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	db, err := control.Open(control.Config{Path: filepath.Join(dir, "control.sqlite"), Location: time.UTC})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	if _, err := db.CreateNode(context.Background(), control.DefaultNodeConfig("before"), tokenHash(strings.Repeat("a", 43))); err != nil {
		t.Fatal(err)
	}
	// No listener or background refresh: the two phases can be interleaved
	// deterministically with real committed database mutations.
	s := &Service{ctx: context.Background(), cfg: shared.MonitorConfig{ReportIntervalSeconds: 1}, location: time.UTC, control: db, nodes: map[string]*node{}}
	s.tasks.Store(&probeBook{Nodes: map[string][]configuredProbe{}})
	s.refreshConfiguration()
	if s.configs.Load() == nil || s.tasks.Load().Version != 1 || s.credentialError.Load() || s.taskError.Load() {
		t.Fatal("initial refresh failed")
	}
	return s
}

func refreshTokenID(s *Service, token string) string {
	r := httptest.NewRequest("GET", "http://example.invalid/agent/v1/ws", nil)
	r.Header.Set("Authorization", "Bearer "+token)
	return s.authenticateCredential(r).AgentID
}

const updatedProbeConfig = `{"version":2,"nodes":[{"agent_id":"1","tasks":[{"id":"tcp","name":"new target","target":"example.invalid:443","interval":5}]}]}`

// A refresh that starts while a management write is in progress waits for it
// and reads the database afterwards. Applying a read taken before the write
// would restore a revoked credential or mark the new task list as a conflict.
func TestConfigurationRefreshWaitsForManagementWrite(t *testing.T) {
	oldToken, newToken := strings.Repeat("a", 43), strings.Repeat("b", 43)
	for _, mutation := range []string{"delete", "rotate", "probes"} {
		t.Run(mutation, func(t *testing.T) {
			s := testConfigurationRefresh(t)
			s.configMu.Lock()
			refreshed := make(chan struct{})
			go func() { s.refreshConfiguration(); close(refreshed) }()
			select {
			case <-refreshed:
				t.Fatal("refresh ran during a management write")
			case <-time.After(30 * time.Millisecond):
			}
			var err error
			switch mutation {
			case "delete":
				err = s.control.DeleteNode(context.Background(), "1")
			case "rotate":
				err = s.control.RotateToken(context.Background(), "1", tokenHash(newToken))
			case "probes":
				err = s.control.WriteProbes(context.Background(), []byte(updatedProbeConfig))
			}
			if err == nil {
				s.refreshCommitted()
				s.reloadTasks()
			}
			s.configMu.Unlock()
			if err != nil {
				t.Fatal(err)
			}
			<-refreshed
			if s.credentialError.Load() || s.taskError.Load() {
				t.Fatal("refresh degraded the configuration a write just published")
			}
			switch mutation {
			case "delete":
				if refreshTokenID(s, oldToken) != "" || len(s.public.Load().Nodes) != 0 {
					t.Fatal("refresh restored a deleted node")
				}
			case "rotate":
				if refreshTokenID(s, oldToken) != "" || refreshTokenID(s, newToken) != "1" {
					t.Fatal("refresh restored the rotated-out token")
				}
			case "probes":
				if s.tasks.Load().Version != 2 {
					t.Fatal("refresh replaced the new task list")
				}
			}
		})
	}
}

func TestConfigurationRefreshAppliesCurrentDatabaseRead(t *testing.T) {
	s := testConfigurationRefresh(t)
	n, err := s.control.Get(context.Background(), "1")
	if err != nil {
		t.Fatal(err)
	}
	n.Name = "after"
	if _, err := s.control.UpdateNode(context.Background(), "1", n.NodeConfig, nil, false, n.ConfigRevision); err != nil {
		t.Fatal(err)
	}
	if err := s.control.WriteProbes(context.Background(), []byte(updatedProbeConfig)); err != nil {
		t.Fatal(err)
	}
	s.credentialError.Store(true)
	s.taskError.Store(true)
	s.refreshConfiguration()
	if s.credentialError.Load() || s.taskError.Load() || s.tasks.Load().Version != 2 {
		t.Fatal("current refresh did not recover healthy configuration")
	}
	if nodes := s.public.Load().Nodes; len(nodes) != 1 || nodes[0].Name != "after" || refreshTokenID(s, strings.Repeat("a", 43)) != "1" {
		t.Fatal("current node configuration was not published")
	}
}
