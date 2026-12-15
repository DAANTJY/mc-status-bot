package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"mc-status-bot/internal/status"
)

func (s *Store) KVGet(ctx context.Context, key string) (string, bool, error) {
	var v string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM kv WHERE key=?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return v, err == nil, err
}

func (s *Store) LoadEditionStates(ctx context.Context) (map[status.Edition]status.Persisted, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT edition, state, version, status_since, last_success_at FROM edition_state`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[status.Edition]status.Persisted{}
	for rows.Next() {
		var ed string
		var st int
		var ver sql.NullString
		var since, last sql.NullInt64
		if err := rows.Scan(&ed, &st, &ver, &since, &last); err != nil {
			return nil, err
		}
		e := status.Edition(ed)
		if !e.Valid() {
			continue
		}
		p := status.Persisted{State: status.Reachability(st), Version: ver.String}
		if since.Valid {
			t := fromMS(since.Int64)
			p.StatusSince = &t
		}
		if last.Valid {
			t := fromMS(last.Int64)
			p.LastSuccessAt = &t
		}
		out[e] = p
	}
	return out, rows.Err()
}

func (s *Store) scanEvents(rows *sql.Rows) ([]status.Event, error) {
	defer rows.Close()
	var out []status.Event
	for rows.Next() {
		var ev status.Event
		var ed, kind, details string
		var at int64
		if err := rows.Scan(&ev.ID, &ed, &kind, &at, &details); err != nil {
			return nil, err
		}
		ev.Edition, ev.Kind, ev.CreatedAt = status.Edition(ed), status.EventKind(kind), fromMS(at)
		_ = json.Unmarshal([]byte(details), &ev.Details)
		out = append(out, ev)
	}
	return out, rows.Err()
}

func (s *Store) PendingEvents(ctx context.Context, newerThan time.Time) ([]status.Event, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT event_id, edition, kind, created_at, details FROM events
		WHERE delivery='pending' AND created_at>=? ORDER BY created_at`, ms(newerThan))
	if err != nil {
		return nil, err
	}
	return s.scanEvents(rows)
}

func (s *Store) ExpirePendingEvents(ctx context.Context, olderThan time.Time) error {
	return s.ExecBatch(ctx, []Statement{{SQL: `UPDATE events SET delivery='expired' WHERE delivery='pending' AND created_at<?`,
		Args: []any{ms(olderThan)}}})
}

// RecentEvents returns newest first. edition "" = all. kinds empty = all.
func (s *Store) RecentEvents(ctx context.Context, edition status.Edition, kinds []status.EventKind, limit int) ([]status.Event, error) {
	q := `SELECT event_id, edition, kind, created_at, details FROM events WHERE 1=1`
	var args []any
	if edition != "" {
		q += ` AND edition=?`
		args = append(args, string(edition))
	}
	if len(kinds) > 0 {
		q += ` AND kind IN (?` + strings.Repeat(",?", len(kinds)-1) + `)`
		for _, k := range kinds {
			args = append(args, string(k))
		}
	}
	q += ` ORDER BY created_at DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	return s.scanEvents(rows)
}

// CheckError is a failed check (no raw error text is ever stored).
type CheckError struct {
	Edition  status.Edition       `json:"edition"`
	At       time.Time            `json:"at"`
	Category status.ErrorCategory `json:"category"`
	Message  string               `json:"message"`
}

func (s *Store) RecentErrors(ctx context.Context, limit int) ([]CheckError, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT edition, checked_at, error_category FROM snapshots
		WHERE online=0 ORDER BY checked_at DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CheckError
	for rows.Next() {
		var ed, cat string
		var at int64
		if err := rows.Scan(&ed, &at, &cat); err != nil {
			return nil, err
		}
		c := status.ErrorCategory(cat)
		out = append(out, CheckError{Edition: status.Edition(ed), At: fromMS(at), Category: c, Message: c.Describe()})
	}
	return out, rows.Err()
}
