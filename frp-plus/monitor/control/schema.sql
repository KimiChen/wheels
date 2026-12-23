CREATE TABLE nodes (
 id INTEGER PRIMARY KEY AUTOINCREMENT,
 name TEXT NOT NULL,
 -- The ID of a region in the configuration file. It names the frps this node
 -- was installed for; the regions themselves are not stored here.
 region TEXT NOT NULL,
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
-- The installation keys, at most one per region: a new machine presents it once
-- to register itself as a node of that region and receives a token of its own.
-- Generating another replaces it. Only the digest is stored.
CREATE TABLE enrollment (
 region TEXT PRIMARY KEY NOT NULL,
 token_sha256 TEXT NOT NULL UNIQUE CHECK (length(token_sha256)=64 AND token_sha256 NOT GLOB '*[^0-9a-f]*'),
 created_at_ms INTEGER NOT NULL
);
-- When a node went up or down: "node" is its session with this monitor, "frp"
-- the session of its frpc with the frps of its region.
CREATE TABLE node_events (
 event_id INTEGER PRIMARY KEY AUTOINCREMENT,
 node_id INTEGER NOT NULL REFERENCES nodes(id) ON DELETE CASCADE,
 kind TEXT NOT NULL CHECK (kind IN ('node','frp')),
 online INTEGER NOT NULL CHECK (online IN (0,1)),
 occurred_at_ms INTEGER NOT NULL
);
CREATE INDEX node_events_node ON node_events(node_id,kind,event_id DESC);
-- The ports passed on for each line. The lines themselves, with their machines
-- and addresses, are in the configuration file and known here by name only.
CREATE TABLE forwards (
 line TEXT NOT NULL,
 port INTEGER NOT NULL CHECK (port BETWEEN 1 AND 65535),
 PRIMARY KEY (line,port)
) WITHOUT ROWID;
-- Database identity; must match the restore check in scripts/ops.py
-- and the startup check in monitor/control/store.go. Every change to the
-- tables above takes a new user_version: the version is the only thing that
-- tells a database of this build from one whose columns mean something else.
PRAGMA application_id=1179798836;
PRAGMA user_version=17;
