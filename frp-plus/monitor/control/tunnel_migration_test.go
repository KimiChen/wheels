package control

import (
	"context"
	"database/sql"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fatedier/frp/extension/frpmonitor/shared"
)

//go:embed testdata/v12.sql
var legacySchema string

func TestUpgradeArchivesRetiredStateAndPreservesCounters(t *testing.T) {
	for _, version := range []int{4, 5, 6, 7, 8, 9, 10, 11, 12} {
		t.Run(fmt.Sprint(version), func(t *testing.T) {
			directory, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if err = os.Chmod(directory, 0700); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(directory, "control.sqlite")
			db, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			source := legacySchema
			markers := map[int]string{4: "-- Node groups", 5: "-- Configuration operations", 6: "-- Configuration operations", 7: "-- Configuration observations", 8: "-- Configuration restoration", 9: "-- Configuration audit", 10: "-- Tunnel history", 11: "-- Database identity"}
			if version < 12 {
				source, _, _ = strings.Cut(source, markers[version])
				if version <= 5 {
					source += "ALTER TABLE nodes ADD COLUMN counter_scope TEXT;\n"
				}
				source += fmt.Sprintf("PRAGMA application_id=1179798836;PRAGMA user_version=%d;", version)
			}
			if _, err = db.Exec(source + `PRAGMA journal_mode=WAL;PRAGMA wal_autocheckpoint=0;`); err != nil {
				t.Fatal(err)
			}
			if err = os.Chmod(path, 0600); err != nil {
				t.Fatal(err)
			}
			if _, err = db.Exec(`INSERT INTO nodes(name,token_sha256,created_at_ms,updated_at_ms,traffic_period_rx_bytes)VALUES('old',?,1791000000000,1791000000000,'9007199254740993')`, strings.Repeat("a", 64)); err != nil {
				t.Fatal(err)
			}
			s, err := Open(Config{Path: path})
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			defer db.Close()
			if s.MigrationBackupPath() == "" {
				t.Fatal("missing consistent backup")
			}
			saved, err := sql.Open("sqlite", s.MigrationBackupPath())
			if err != nil {
				t.Fatal(err)
			}
			defer saved.Close()
			var before, current int
			var bytes string
			if err = saved.QueryRow(`PRAGMA user_version`).Scan(&before); err != nil || before != version {
				t.Fatal(before, err)
			}
			if err = saved.QueryRow(`SELECT traffic_period_rx_bytes FROM nodes WHERE id=1`).Scan(&bytes); err != nil || bytes != "9007199254740993" {
				t.Fatal("backup missed committed WAL", bytes, err)
			}
			if err = s.db.QueryRow(`PRAGMA user_version`).Scan(&current); err != nil || current != 13 {
				t.Fatal(current, err)
			}
			var retained string
			if err = s.db.QueryRow(`SELECT traffic_period_rx_bytes FROM nodes WHERE id=1`).Scan(&retained); err != nil || retained != "9007199254740993" {
				t.Fatal("migration changed persisted counters", retained, err)
			}
			var count int
			if err = s.db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE name GLOB 'config_*' OR name GLOB 'node_group*' OR name LIKE '%binding%'`).Scan(&count); err != nil || count != 0 {
				t.Fatal("retired schema remains", count, err)
			}
			if err = saved.QueryRow(`SELECT count(*) FROM pragma_table_info('nodes') WHERE name='frp_binding'`).Scan(&count); err != nil || count != 1 {
				t.Fatal("incomplete archive", err)
			}
			if st, err := os.Stat(s.MigrationBackupPath()); err != nil || st.Mode().Perm() != 0600 {
				t.Fatal("backup permissions", err)
			}
		})
	}
}
func TestTunnelMigrationFailureLeavesVersionTenUntouched(t *testing.T) {
	directory, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	os.Chmod(directory, 0700)
	path := filepath.Join(directory, "control.sqlite")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	source, _, _ := strings.Cut(legacySchema, "-- Tunnel history")
	if _, err = db.Exec(source + "PRAGMA application_id=1179798836;PRAGMA user_version=10;"); err != nil {
		t.Fatal(err)
	}
	os.Chmod(path, 0600)
	expected := errors.New("backup unavailable")
	_, err = openWithMigrationBackup(Config{Path: path}, func(context.Context, *sql.DB, string, int) (string, error) { return "", expected })
	if !errors.Is(err, expected) {
		t.Fatal(err)
	}
	var version, tables int
	db.QueryRow(`PRAGMA user_version`).Scan(&version)
	db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE name='tunnels'`).Scan(&tables)
	if version != 10 || tables != 0 {
		t.Fatal("failed backup mutated schema", version, tables)
	}
}

func versionTwelve(t *testing.T) (string, *sql.DB) {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "control.sqlite")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err = db.Exec(legacySchema); err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`INSERT INTO nodes(name,token_sha256,created_at_ms,updated_at_ms,frp_binding)
        VALUES('host',?,1791000000000,1791000000000,'{"server_id":"server","user":"other","raw_client_id":"other"}')`, strings.Repeat("b", 64)); err != nil {
		t.Fatal(err)
	}
	return path, db
}

func TestUpgradeRetainsFRPSSeriesAndArchivesAuditAndAgentData(t *testing.T) {
	path, db := versionTwelve(t)
	obj := testTunnelObject("11111111-1111-4111-8111-111111111111")
	data, err := json.Marshal(obj)
	if err != nil {
		t.Fatal(err)
	}
	run := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	run(`INSERT INTO node_groups(id,name) VALUES(2,'old');
       INSERT INTO node_group_members(group_id,node_id) VALUES(2,1);
       INSERT INTO config_audit_entries(recorded_at_ms,kind,actor_kind,actor,code,object_count,field_count,changes_json,origin_kind,origin_id)
       VALUES(1791000000000,'state','github','operator','confirmed',0,0,'[]','event','1');
       INSERT INTO tunnels VALUES(7,'legacy',1,2,'server','tenant','client','proxy','web','stable',1791000000000);
       INSERT INTO tunnel_generations VALUES(7,'server',3),(7,'client',1);`)
	for i, source := range []string{"server", "client"} {
		key, generation := source, 3
		if source == "client" {
			key = "client:1:2"
			generation = 1
		}
		run(`INSERT INTO tunnel_instances VALUES(?,7,?,?,?,?,?,?,?,?,1791000000000,NULL,1791000001000)`,
			91+i, key, source, tunnelTestEpoch, obj.InstanceID, generation, string(data), string(data), "state")
		run(`INSERT INTO tunnel_events(tunnel_id,instance_id,source_key,process_epoch,native_sequence,code,time_basis,occurred_at_ms,received_at_ms)
             VALUES(7,?,?,?,'1','registered','native',1791000000000,1791000001000)`, 91+i, key, tunnelTestEpoch)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	store, err := Open(Config{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	saved, err := sql.Open("sqlite", store.MigrationBackupPath())
	if err != nil {
		t.Fatal(err)
	}
	defer saved.Close()
	for table, count := range map[string]int{"config_audit_entries": 1, "node_group_members": 1, "tunnel_instances": 2, "tunnel_events": 2} {
		var n int
		if err = saved.QueryRow("SELECT count(*) FROM " + table).Scan(&n); err != nil || n != count {
			t.Fatal("incomplete archive", table, n, err)
		}
	}
	ctx := context.Background()
	page, err := store.ListTunnels(ctx, TunnelFilter{ClientKey: shared.ClientKey("server", "tenant", "client", false)}, "", 50)
	if err != nil || len(page.Items) != 1 || page.Items[0].TunnelID != "7" {
		t.Fatal("missing native client", page, err)
	}
	other, err := store.ListTunnels(ctx, TunnelFilter{ClientKey: shared.ClientKey("server", "other", "other", false)}, "", 50)
	if err != nil || len(other.Items) != 0 {
		t.Fatal("host binding affected native identity", other, err)
	}
	instances, err := store.ListTunnelInstances(ctx, "7", TunnelFilter{}, "", 50)
	if err != nil || len(instances.Items) != 1 || instances.Items[0].InstanceID != "91" || instances.Items[0].Generation != "3" ||
		*instances.Items[0].Counters.RXBytes != "9007199254740993" {
		t.Fatal("server series changed", instances, err)
	}
	events, err := store.ListTunnelEvents(ctx, "7", TunnelFilter{InstanceID: "91"}, "", 50)
	if err != nil || len(events.Items) != 1 || events.Items[0].Code != "registered" {
		t.Fatal("server lifecycle changed", events, err)
	}
	if tunnelCount(t, store, "tunnel_events") != 1 {
		t.Fatal("client-only data must stay in the archived database")
	}
	batch := testTunnelBatch(testTunnelObject("22222222-2222-4222-8222-222222222222"))
	batch.Snapshot.ProcessEpoch = "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
	mappings, err := store.IngestTunnels(ctx, batch)
	if err != nil || len(mappings) != 1 || mappings[0].InstanceID != "93" {
		t.Fatal("old TSDB keys must not be reused", mappings, err)
	}
}

func TestUpgradeRejectsUnfinishedLegacyWritesWithoutChangingSchema(t *testing.T) {
	for _, kind := range []string{"operation", "pending", "acknowledged", "server-restore"} {
		t.Run(kind, func(t *testing.T) {
			path, db := versionTwelve(t)
			hash := strings.Repeat("b", 64)
			var err error
			switch kind {
			case "operation":
				_, err = db.Exec(`INSERT INTO config_operations(operation_id,node_id,service_id,base_revision,candidate_digest,creator,deadline_at_ms,idempotency_key,request_digest,state,version,created_at_ms,updated_at_ms)
                    VALUES('1',1,'s',?,'','operator',1,'k',?,'outcome_unknown',1,1,1)`, hash, hash)
			case "server-restore":
				err = os.WriteFile(path+".restore-gate.json", []byte("{}"), 0600)
			default:
				_, err = db.Exec(`INSERT INTO config_restores VALUES('1',1,?,'s','epoch','backup','',?,?,?,?,'operator',1,1,1)`, hash, hash, hash, hash, kind)
			}
			if err != nil {
				t.Fatal(err)
			}
			if s, err := Open(Config{Path: path}); err == nil {
				s.Close()
				t.Fatal("upgrade ignored unfinished recovery")
			}
			var version int
			if err = db.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != 12 {
				t.Fatal("schema changed", version, err)
			}
			if files, _ := filepath.Glob(path + ".pre-v13-*"); len(files) > 0 {
				t.Fatal("created a backup before checking legacy state")
			}
		})
	}
}
