-- Measurements: one row per check. Player names only when STORE_PLAYER_NAMES=true.
CREATE TABLE snapshots (
    id             INTEGER PRIMARY KEY,
    edition        TEXT    NOT NULL,
    checked_at     INTEGER NOT NULL, -- unix ms, UTC
    online         INTEGER NOT NULL,
    version        TEXT,
    players_online INTEGER,
    players_max    INTEGER,
    latency_ms     REAL,
    error_category TEXT    NOT NULL DEFAULT '',
    player_names   TEXT
);
CREATE INDEX ix_snapshots_edition_time ON snapshots(edition, checked_at);
CREATE INDEX ix_snapshots_time ON snapshots(checked_at);

-- Last known state per edition, for transition detection across restarts.
CREATE TABLE edition_state (
    edition         TEXT PRIMARY KEY,
    state           INTEGER NOT NULL,
    version         TEXT,
    status_since    INTEGER,
    last_success_at INTEGER,
    updated_at      INTEGER NOT NULL
);

-- Events double as alert outbox (delivery) and history.
CREATE TABLE events (
    event_id     TEXT PRIMARY KEY,
    edition      TEXT    NOT NULL,
    kind         TEXT    NOT NULL,
    created_at   INTEGER NOT NULL,
    details      TEXT    NOT NULL DEFAULT '{}',
    delivery     TEXT    NOT NULL DEFAULT 'pending',
    delivered_at INTEGER
);
CREATE INDEX ix_events_edition_time ON events(edition, created_at);
CREATE INDEX ix_events_time ON events(created_at);
CREATE INDEX ix_events_delivery ON events(delivery, created_at);

-- Small persistent state: Discord status message IDs, fingerprints, command hash.
CREATE TABLE kv (
    key        TEXT PRIMARY KEY,
    value      TEXT    NOT NULL,
    updated_at INTEGER NOT NULL
);
