package storage

import (
	"encoding/json"
	"time"

	"mc-status-bot/internal/status"
)

// Statement is a single parameterized write.
type Statement struct {
	SQL    string
	Args   []any
	notify chan struct{} // barrier: closed once everything before it is written
}

func SnapshotStmt(r status.CheckResult, storeNames bool) Statement {
	var names any
	if storeNames && len(r.PlayerNames) > 0 {
		b, _ := json.Marshal(r.PlayerNames)
		names = string(b)
	}
	var lat any
	if r.Success && r.Latency > 0 {
		lat = float64(r.Latency.Microseconds()) / 1000
	}
	online := 0
	if r.Success {
		online = 1
	}
	var po, pm any
	if r.PlayersOnline != nil {
		po = *r.PlayersOnline
	}
	if r.PlayersMax != nil {
		pm = *r.PlayersMax
	}
	return Statement{SQL: `INSERT INTO snapshots(edition, checked_at, online, version, players_online, players_max,
		latency_ms, error_category, player_names) VALUES (?,?,?,?,?,?,?,?,?)`,
		Args: []any{string(r.Edition), ms(r.CheckedAt), online, nullStr(r.Version), po, pm, lat, string(r.Error), names}}
}

func EditionStateStmt(e status.Edition, p status.Persisted) Statement {
	return Statement{SQL: `INSERT INTO edition_state(edition, state, version, status_since, last_success_at, updated_at)
		VALUES (?,?,?,?,?,?) ON CONFLICT(edition) DO UPDATE SET state=excluded.state, version=excluded.version,
		status_since=excluded.status_since, last_success_at=excluded.last_success_at, updated_at=excluded.updated_at`,
		Args: []any{string(e), int(p.State), nullStr(p.Version), msPtr(p.StatusSince), msPtr(p.LastSuccessAt), ms(time.Now())}}
}

func InsertEventStmt(ev status.Event) Statement {
	d, _ := json.Marshal(ev.Details)
	return Statement{SQL: `INSERT OR IGNORE INTO events(event_id, edition, kind, created_at, details, delivery)
		VALUES (?,?,?,?,?,'pending')`, Args: []any{ev.ID, string(ev.Edition), string(ev.Kind), ms(ev.CreatedAt), string(d)}}
}

// EventDeliveryStmt marks an event delivered / suppressed / expired (only from pending: no double delivery).
func EventDeliveryStmt(id, delivery string) Statement {
	return Statement{SQL: `UPDATE events SET delivery=?, delivered_at=? WHERE event_id=? AND delivery='pending'`,
		Args: []any{delivery, ms(time.Now()), id}}
}

func KVSetStmt(key, value string) Statement {
	return Statement{SQL: `INSERT INTO kv(key, value, updated_at) VALUES (?,?,?)
		ON CONFLICT(key) DO UPDATE SET value=excluded.value, updated_at=excluded.updated_at`,
		Args: []any{key, value, ms(time.Now())}}
}

func KVDeleteStmt(key string) Statement {
	return Statement{SQL: `DELETE FROM kv WHERE key=?`, Args: []any{key}}
}

func nullStr(s string) any {
	if s == "" {
		return nil
	}
	return s
}
