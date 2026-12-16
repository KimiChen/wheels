-- Host inventory and frps observations have independent identities.
CREATE TABLE nodes (
 id INTEGER PRIMARY KEY AUTOINCREMENT,
 name TEXT NOT NULL,
 public_note TEXT NOT NULL DEFAULT '',
 private_note TEXT NOT NULL DEFAULT '',
 is_public INTEGER NOT NULL DEFAULT 1 CHECK (is_public IN (0,1)),
 publish_billing INTEGER NOT NULL DEFAULT 0 CHECK (publish_billing IN (0,1)),
 publish_traffic_plan INTEGER NOT NULL DEFAULT 1 CHECK (publish_traffic_plan IN (0,1)),
 price_minor INTEGER CHECK (price_minor IS NULL OR price_minor >= 0),
 currency TEXT,
 billing_cycle TEXT,
 expires_at_ms INTEGER,
 renewal_note TEXT NOT NULL DEFAULT '',
 traffic_quota_bytes TEXT,
 traffic_mode TEXT NOT NULL DEFAULT 'max' CHECK (traffic_mode IN ('max','total','rx','tx')),
 traffic_reset_mode TEXT NOT NULL DEFAULT 'monthly' CHECK (traffic_reset_mode IN ('monthly','manual')),
 traffic_reset_day INTEGER NOT NULL DEFAULT 1 CHECK (traffic_reset_day BETWEEN 1 AND 31),
 traffic_reset_timezone TEXT NOT NULL DEFAULT 'UTC',
 traffic_period_start_at_ms INTEGER,
 traffic_period_end_at_ms INTEGER,
 traffic_period_rx_bytes TEXT NOT NULL DEFAULT '0',
 traffic_period_tx_bytes TEXT NOT NULL DEFAULT '0',
 traffic_adjustment_bytes TEXT NOT NULL DEFAULT '0',
 traffic_period_partial INTEGER NOT NULL DEFAULT 1 CHECK (traffic_period_partial IN (0,1)),
 traffic_day TEXT,
 traffic_today_rx_bytes TEXT NOT NULL DEFAULT '0',
 traffic_today_tx_bytes TEXT NOT NULL DEFAULT '0',
 traffic_today_partial INTEGER NOT NULL DEFAULT 1 CHECK (traffic_today_partial IN (0,1)),
 counter_boot_id TEXT,
 counter_interface TEXT,
 counter_rx_bytes TEXT,
 counter_tx_bytes TEXT,
 counter_received_at_ms INTEGER,
 config_revision INTEGER NOT NULL DEFAULT 1,
 created_at_ms INTEGER NOT NULL,
 updated_at_ms INTEGER NOT NULL,
 token_sha256 TEXT NOT NULL UNIQUE CHECK (length(token_sha256)=64 AND token_sha256 NOT GLOB '*[^0-9a-f]*')
);
CREATE TABLE settings (
 id INTEGER PRIMARY KEY CHECK (id=1),
 probe_json TEXT NOT NULL CHECK (json_valid(probe_json) AND json_type(probe_json)='object')
);
INSERT INTO settings(id,probe_json) VALUES (1,'{"version":1,"nodes":[]}');
-- Tunnel history.
CREATE TABLE tunnels (
 tunnel_id INTEGER PRIMARY KEY AUTOINCREMENT,
 logical_key TEXT NOT NULL UNIQUE,
 server_id TEXT NOT NULL,
 user_name TEXT NOT NULL,
 raw_client_id TEXT,
 client_key TEXT NOT NULL DEFAULT '',
 kind TEXT NOT NULL CHECK(kind='proxy'),
 raw_name TEXT NOT NULL,
 identity_quality TEXT NOT NULL CHECK(identity_quality IN ('stable','instance_only')),
 created_at_ms INTEGER NOT NULL
);
CREATE TABLE tunnel_generations (
 tunnel_id INTEGER NOT NULL REFERENCES tunnels(tunnel_id),
 source TEXT NOT NULL,
 generation INTEGER NOT NULL,
 PRIMARY KEY(tunnel_id,source)
);
CREATE TABLE tunnel_instances (
 instance_id INTEGER PRIMARY KEY AUTOINCREMENT,
 tunnel_id INTEGER NOT NULL REFERENCES tunnels(tunnel_id),
 source_key TEXT NOT NULL,
 source TEXT NOT NULL CHECK(source='server'),
 process_epoch TEXT NOT NULL,
 native_instance_id TEXT NOT NULL,
 generation INTEGER NOT NULL,
 origin_json TEXT NOT NULL,
 object_json TEXT NOT NULL,
 state_key TEXT NOT NULL,
 created_at_ms INTEGER NOT NULL,
 closed_at_ms INTEGER,
 last_observed_at_ms INTEGER NOT NULL,
 UNIQUE(source_key,process_epoch,native_instance_id),
 UNIQUE(tunnel_id,source,generation)
);
CREATE INDEX tunnel_instances_tunnel ON tunnel_instances(tunnel_id,instance_id);
CREATE TABLE tunnel_sources (
 source_key TEXT NOT NULL,
 process_epoch TEXT NOT NULL,
 collector_epoch TEXT NOT NULL,
 last_sequence TEXT NOT NULL,
 dropped_events TEXT NOT NULL,
 snapshot_state TEXT NOT NULL,
 updated_at_ms INTEGER NOT NULL,
 PRIMARY KEY(source_key,process_epoch)
);
CREATE TABLE tunnel_events (
 event_id INTEGER PRIMARY KEY AUTOINCREMENT,
 tunnel_id INTEGER REFERENCES tunnels(tunnel_id),
 instance_id INTEGER REFERENCES tunnel_instances(instance_id),
 source_key TEXT NOT NULL,
 process_epoch TEXT NOT NULL,
 native_sequence TEXT,
 code TEXT NOT NULL,
 state_json TEXT,
 time_basis TEXT NOT NULL,
 occurred_at_ms INTEGER,
 received_at_ms INTEGER NOT NULL,
 UNIQUE(source_key,process_epoch,native_sequence)
);
CREATE INDEX tunnel_events_tunnel ON tunnel_events(tunnel_id,event_id DESC);
CREATE INDEX tunnel_events_source ON tunnel_events(source_key,process_epoch,event_id DESC);
CREATE TABLE tunnel_retention (
 id INTEGER PRIMARY KEY CHECK(id=1),
 pruned_through_ms INTEGER NOT NULL DEFAULT 0,
 pruned_events INTEGER NOT NULL DEFAULT 0
);
INSERT INTO tunnel_retention(id) VALUES(1);
-- Client events.
CREATE INDEX tunnels_client ON tunnels(client_key,tunnel_id);
CREATE INDEX tunnel_instances_native ON tunnel_instances(native_instance_id);
CREATE TABLE frps_client_events (
 event_id INTEGER PRIMARY KEY AUTOINCREMENT,
 server_id TEXT NOT NULL,
 client_key TEXT NOT NULL,
 user_name TEXT NOT NULL,
 client_id TEXT NOT NULL,
 temporary INTEGER NOT NULL,
 online INTEGER NOT NULL,
 occurred_at_ms INTEGER NOT NULL,
 missing INTEGER NOT NULL DEFAULT 0,
 collector_epoch TEXT NOT NULL,
 native_sequence INTEGER NOT NULL,
 UNIQUE(collector_epoch,native_sequence)
);
CREATE INDEX frps_client_events_client ON frps_client_events(server_id,client_key,event_id DESC);
-- Database identity; must match the restore check in scripts/ops.py
-- and the startup check in monitor/control/store.go.
PRAGMA application_id=1179798836;
PRAGMA user_version=13;
