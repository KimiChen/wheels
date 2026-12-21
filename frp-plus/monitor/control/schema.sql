-- Host inventory and frps observations have independent identities.
CREATE TABLE nodes (
 id INTEGER PRIMARY KEY AUTOINCREMENT,
 name TEXT NOT NULL,
 public_note TEXT NOT NULL DEFAULT '',
 private_note TEXT NOT NULL DEFAULT '',
 is_public INTEGER NOT NULL DEFAULT 1 CHECK (is_public IN (0,1)),
 price TEXT NOT NULL DEFAULT '',
 expires_at_ms INTEGER,
 renewal_note TEXT NOT NULL DEFAULT '',
 traffic_quota_bytes TEXT,
 traffic_mode TEXT NOT NULL DEFAULT 'max' CHECK (traffic_mode IN ('max','total','rx','tx')),
 traffic_reset_day INTEGER NOT NULL DEFAULT 1 CHECK (traffic_reset_day BETWEEN 1 AND 31),
 traffic_period_start_at_ms INTEGER,
 traffic_period_end_at_ms INTEGER,
 traffic_period_rx_bytes TEXT NOT NULL DEFAULT '0',
 traffic_period_tx_bytes TEXT NOT NULL DEFAULT '0',
 traffic_adjustment_bytes TEXT NOT NULL DEFAULT '0',
 traffic_day TEXT,
 traffic_today_rx_bytes TEXT NOT NULL DEFAULT '0',
 traffic_today_tx_bytes TEXT NOT NULL DEFAULT '0',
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
-- The installation key: a new machine presents it once to register itself as
-- a node and receives a token of its own. At most one key exists; generating
-- another replaces it. Only the digest is stored.
CREATE TABLE enrollment (
 id INTEGER PRIMARY KEY CHECK (id=1),
 token_sha256 TEXT NOT NULL CHECK (length(token_sha256)=64 AND token_sha256 NOT GLOB '*[^0-9a-f]*'),
 created_at_ms INTEGER NOT NULL
);
-- Client events.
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
-- and the startup check in monitor/control/store.go. Every change to the
-- tables above takes a new user_version: the version is the only thing that
-- tells a database of this build from one whose columns mean something else.
PRAGMA application_id=1179798836;
PRAGMA user_version=15;
