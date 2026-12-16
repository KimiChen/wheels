package control

import (
	"context"
	"database/sql"
	"errors"
	"os"

	"github.com/fatedier/frp/extension/frpmonitor/shared"
)

// Refuse to discard an unresolved operation, including recovery of a previous
// server installation. Only the previous release can complete these workflows.
func checkRetiredState(ctx context.Context, db *sql.DB, path string, version int) error {
	if _, err := os.Lstat(path + ".restore-gate.json"); !errors.Is(err, os.ErrNotExist) {
		return errors.New("complete server recovery with the previous release before upgrading")
	}
	var queries []string
	if version >= 7 {
		queries = append(queries, `SELECT EXISTS(SELECT 1 FROM config_operations WHERE state NOT IN ('confirmed','rejected','conflict','failed','cancelled','rolled_back'))`)
	}
	if version >= 12 {
		queries = append(queries, `SELECT EXISTS(SELECT 1 FROM config_restores r WHERE r.state!='acknowledged' OR NOT EXISTS(SELECT 1 FROM config_restore_completions c WHERE c.receipt_id=r.id))`)
	} else if version >= 9 {
		queries = append(queries, `SELECT EXISTS(SELECT 1 FROM config_restores WHERE state='pending')`)
	}
	for _, query := range queries {
		var pending bool
		if err := db.QueryRowContext(ctx, query).Scan(&pending); err != nil {
			return err
		}
		if pending {
			return errors.New("finish pending operations and recovery with the previous release before upgrading")
		}
	}
	return nil
}

// The caller takes a durable, private VACUUM INTO backup before any DDL.
// Keep numeric instance IDs used as time-series keys. Historical server rows
// stay in their original intervals, even when a name has since been reused.
func migrateHostAndFRPS(version int) (string, error) {
	script := `
DROP TRIGGER IF EXISTS tunnel_binding_insert;
DROP TRIGGER IF EXISTS tunnel_binding_update;
DROP TRIGGER IF EXISTS tunnel_binding_delete;
DROP TABLE IF EXISTS tunnel_binding_epochs;
DROP TABLE IF EXISTS config_restore_completions;
DROP TABLE IF EXISTS config_operation_targets;
DROP TABLE IF EXISTS config_audit_observations;
DROP TABLE IF EXISTS config_audit_objects;
DROP TABLE IF EXISTS config_audit_entries;
DROP TABLE IF EXISTS config_operation_events;
DROP TABLE IF EXISTS config_operations;
DROP TABLE IF EXISTS config_restores;
DROP TABLE IF EXISTS config_audit_retention;
DROP TABLE IF EXISTS node_group_members;
DROP TABLE IF EXISTS node_groups;
DROP INDEX IF EXISTS nodes_frp_binding;
ALTER TABLE nodes DROP COLUMN frp_binding;
`
	if version <= 5 {
		script += "ALTER TABLE nodes DROP COLUMN counter_scope;\n"
	}
	if version < 11 {
		tables, err := schemaSection(tunnelSchemaMarker, identitySchemaMarker)
		if err != nil {
			return "", err
		}
		script += tables
	} else {
		script += `
DELETE FROM tunnel_events WHERE source_key!='server';
DELETE FROM tunnel_instances WHERE source!='server';
DELETE FROM tunnel_generations WHERE source!='server';
DELETE FROM tunnel_sources WHERE source_key!='server';
DELETE FROM tunnel_generations WHERE NOT EXISTS(SELECT 1 FROM tunnel_instances i WHERE i.tunnel_id=tunnel_generations.tunnel_id);
DELETE FROM tunnels WHERE NOT EXISTS(SELECT 1 FROM tunnel_instances i WHERE i.tunnel_id=tunnels.tunnel_id)
  AND NOT EXISTS(SELECT 1 FROM tunnel_events e WHERE e.tunnel_id=tunnels.tunnel_id);
DROP INDEX IF EXISTS tunnels_node;
ALTER TABLE tunnels DROP COLUMN node_id;
ALTER TABLE tunnels DROP COLUMN binding_epoch;
ALTER TABLE tunnels ADD COLUMN client_key TEXT NOT NULL DEFAULT '';
UPDATE tunnel_instances SET source_key='server::legacy-'||instance_id,
    object_json=json_remove(object_json,'$.service_id','$.operation_id','$.operation_relation'),
    origin_json=json_remove(origin_json,'$.service_id','$.operation_id','$.operation_relation');
`
		clients, err := schemaSection("-- Client events.\n", identitySchemaMarker)
		if err != nil {
			return "", err
		}
		script += clients
	}
	return script + "PRAGMA user_version=13;", nil
}

// Pre-existing server observations have a raw client ID only if the client
// supplied one. Never infer a missing ID from a host record or an address.
func indexHistoricClients(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx, `SELECT tunnel_id,server_id,user_name,raw_client_id FROM tunnels WHERE raw_client_id IS NOT NULL AND client_key=''`)
	if err != nil {
		return err
	}
	// Update by primary key so indexing many distinct clients stays linear.
	type entry struct {
		id  int64
		key string
	}
	var clients []entry
	for rows.Next() {
		var id int64
		var server, user, client string
		if err = rows.Scan(&id, &server, &user, &client); err != nil {
			rows.Close()
			return err
		}
		clients = append(clients, entry{id, shared.ClientKey(server, user, client, false)})
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, c := range clients {
		if _, err = tx.ExecContext(ctx, `UPDATE tunnels SET client_key=? WHERE tunnel_id=?`, c.key, c.id); err != nil {
			return err
		}
	}
	return nil
}
