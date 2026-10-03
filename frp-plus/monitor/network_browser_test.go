package monitor

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"testing"
	"time"

	"github.com/fatedier/frp/extension/frpmonitor/shared"
)

// Actual Handler, admin authentication, SQLite and negotiated network reports.
// Egress discovery itself is exercised separately by the address collector;
// this fixture sends typed observations over the real authenticated WebSocket.
func TestNetworkBrowserEndToEnd(t *testing.T) {
	helper, node := os.Getenv("FRP_NETWORK_BROWSER_HELPER"), os.Getenv("FRP_CONFIG_E2E_NODE")
	if helper == "" || node == "" {
		t.Skip("network browser requires FRP_NETWORK_BROWSER_HELPER and FRP_CONFIG_E2E_NODE")
	}
	for _, path := range []string{helper, node} {
		info, err := os.Stat(path)
		if !filepath.IsAbs(path) || err != nil || !info.Mode().IsRegular() {
			t.Fatal("network browser inputs must be absolute regular files")
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	s, token, admin := testAdmin(t)
	cookie, _ := login(t, s, admin)
	n, err := s.control.Get(ctx, "1")
	if err != nil {
		t.Fatal("cannot read network browser node settings")
	}
	cfg := n.NodeConfig
	cfg.Name, cfg.IsPublic = "Network private node", false
	if _, err = s.control.UpdateNode(ctx, "1", cfg, nil, false, n.ConfigRevision); err != nil || s.refreshNodes(ctx) != nil {
		t.Fatal("cannot configure private network browser node")
	}
	const session = "network-browser-session"
	c := dialNetwork(t, s, token, session)
	metrics := *fixture(t, "report-first").Report
	metrics.SessionID, metrics.Sequence = session, 2
	metrics.CollectedAt = time.Now().UTC().Format(time.RFC3339Nano)
	facts := fixture(t, "hello").Hello.Facts
	localIP := "10.0.2.2"
	facts.IPv4 = shared.Field[string]{Value: &localIP, Quality: shared.QualityOK}
	facts.IPv6 = shared.Field[string]{Quality: shared.QualityUnavailable, Reason: "read_error"}
	metrics.Facts = &facts
	send(t, c, "report", "", metrics)
	now := time.Now()
	addresses := shared.NetworkReport{Meta: shared.Meta{Schema: shared.SchemaVersion, SessionID: session, Sequence: 3, CollectedAt: now.UTC().Format(time.RFC3339Nano)}, Snapshot: freshNetwork(now)}
	send(t, c, "network.addresses", "", addresses)
	eventually(t, func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.nodes["1"].sequence == 3 && s.nodes["1"].network != nil
	})
	// Consume server control frames so Gorilla's ping handler answers the real
	// heartbeat. A single data writer owns the shared observation sequence.
	if err = c.SetReadDeadline(time.Time{}); err != nil {
		t.Fatal("cannot start network browser heartbeat reader")
	}
	writerCtx, stopWriter := context.WithCancel(ctx)
	writerDone, readerDone := make(chan struct{}), make(chan struct{})
	writerFailed, readerFailed := make(chan struct{}, 1), make(chan struct{}, 1)
	go func() {
		defer close(readerDone)
		for {
			if _, _, err := c.ReadMessage(); err != nil {
				if writerCtx.Err() == nil {
					readerFailed <- struct{}{}
				}
				return
			}
		}
	}()
	go func() {
		defer close(writerDone)
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		sequence := uint64(3)
		for {
			select {
			case <-writerCtx.Done():
				return
			case now := <-ticker.C:
				sequence++
				metrics.Sequence, metrics.CollectedAt = sequence, now.UTC().Format(time.RFC3339Nano)
				if err := c.SetWriteDeadline(time.Now().Add(3 * time.Second)); err != nil {
					writerFailed <- struct{}{}
					return
				}
				if err := c.WriteJSON(struct {
					JSONRPC string        `json:"jsonrpc"`
					Method  string        `json:"method"`
					Params  shared.Report `json:"params"`
				}{"2.0", "report", metrics}); err != nil {
					if writerCtx.Err() == nil {
						writerFailed <- struct{}{}
					}
					return
				}
			}
		}
	}()
	defer func() {
		stopWriter()
		c.Close()
		select {
		case <-writerDone:
		case <-time.After(4 * time.Second):
			t.Error("network browser writer did not stop")
		}
		select {
		case <-readerDone:
		case <-time.After(4 * time.Second):
			t.Error("network browser reader did not stop")
		}
	}()
	root := t.TempDir()
	payload, err := json.Marshal(map[string]any{"url": "http://" + s.Address(), "cookie": map[string]string{"name": cookie.Name, "value": cookie.Value}})
	if err != nil {
		t.Fatal("cannot encode private network browser input")
	}
	command := exec.CommandContext(ctx, node, helper)
	command.Dir, command.Stdin = root, bytes.NewReader(payload)
	command.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + root, "TMPDIR=" + root, "LANG=C", "LC_ALL=C", "PLAYWRIGHT_MODULE=" + os.Getenv("PLAYWRIGHT_MODULE"), "BROWSER_EXECUTABLE=" + os.Getenv("BROWSER_EXECUTABLE")}
	output, runErr := command.CombinedOutput()
	var report struct {
		OK        bool     `json:"ok"`
		Stage     string   `json:"stage"`
		Completed []string `json:"completed"`
		Refreshes int      `json:"refreshes"`
	}
	if len(output) > 2048 || json.Unmarshal(output, &report) != nil || !regexp.MustCompile(`^[a-z_]{1,64}$`).MatchString(report.Stage) {
		t.Fatal("network browser did not return a bounded safe report")
	}
	if runErr != nil || !report.OK || report.Stage != "complete" {
		t.Fatalf("network browser failed at safe stage %q", report.Stage)
	}
	want := []string{"directory_public_egress", "independent_family_fallback", "address_detail_sources", "admin_address_search", "refresh_preserves_focus", "editor_draft_preserved", "desktop_layout", "mobile_layout", "logout_clears_addresses"}
	if len(report.Completed) != len(want) || report.Refreshes != 2 {
		t.Fatal("network browser did not complete the required checks and two real refreshes")
	}
	for i, step := range want {
		if report.Completed[i] != step {
			t.Fatal("network browser completed checks differ from the required contract")
		}
	}
	select {
	case <-writerFailed:
		t.Fatal("network browser metrics writer failed")
	default:
	}
	select {
	case <-readerFailed:
		t.Fatal("network browser heartbeat reader failed")
	default:
	}
	s.mu.Lock()
	live := s.nodes["1"]
	stillFresh := live.conn != nil && live.sessionID == session && live.sequence >= 20 && time.Since(live.metricsAt) < 3*time.Second
	s.mu.Unlock()
	if !stillFresh {
		t.Fatal("network browser did not retain a live fresh reporting session through both refreshes")
	}
	n, err = s.control.Get(ctx, "1")
	if err != nil || n.Name != cfg.Name || n.ConfigRevision != 2 {
		t.Fatal("network browser changed the unsubmitted node settings")
	}
	t.Log("actual network UI/auth/WS passed: public egress, private NIC and connection source, independent family status, address search, two real refreshes with focus and draft preservation, desktop/mobile layout and logout clearing")
}
