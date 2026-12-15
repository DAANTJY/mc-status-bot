// Package storage is the only persistence layer: SQLite (pure Go driver, no CGO).
//
//   - WAL + busy_timeout(5000) + synchronous=NORMAL; at most 4 connections (WAL allows
//     concurrent readers; every write goes through the single Writer goroutine).
//   - Migrations in migrations/ are applied at startup, each in its own transaction.
//   - Parameterized queries only. Timestamps are unix milliseconds in UTC.
package storage

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	"mc-status-bot/internal/status"

	_ "modernc.org/sqlite"
)

type Store struct {
	db        *sql.DB
	path      string
	log       *slog.Logger
	lastWrite atomic.Int64 // unix ms of last successful write transaction
}

func ms(t time.Time) int64 { return t.UTC().UnixMilli() }

func msPtr(t *time.Time) any {
	if t == nil {
		return nil
	}
	return ms(*t)
}

func fromMS(v int64) time.Time { return time.UnixMilli(v).UTC() }

func Open(ctx context.Context, path string, log *slog.Logger) (*Store, error) {
	if path != ":memory:" {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return nil, fmt.Errorf("create database directory: %w", err)
		}
	}
	dsn := "file:" + path + "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)" +
		"&_pragma=synchronous(NORMAL)&_pragma=foreign_keys(ON)&_txlock=immediate"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(4)
	db.SetMaxIdleConns(4)
	db.SetConnMaxIdleTime(0)
	s := &Store{db: db, path: path, log: log}
	if err := s.migrate(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

// ExecBatch runs statements in one short transaction.
func (s *Store) ExecBatch(ctx context.Context, stmts []Statement) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	for _, st := range stmts {
		if st.SQL == "" {
			continue
		}
		if _, err := tx.ExecContext(ctx, st.SQL, st.Args...); err != nil {
			_ = tx.Rollback()
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.lastWrite.Store(ms(time.Now()))
	return nil
}

func (s *Store) LastWrite() *time.Time {
	v := s.lastWrite.Load()
	if v == 0 {
		return nil
	}
	t := fromMS(v)
	return &t
}

// Close checkpoints the WAL into the main file and closes the pool.
func (s *Store) Close() error {
	if _, err := s.db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		s.log.Warn("wal checkpoint failed", "error", err)
	}
	return s.db.Close()
}

func (s *Store) IntegrityOK(ctx context.Context) bool {
	var res string
	return s.db.QueryRowContext(ctx, `PRAGMA integrity_check`).Scan(&res) == nil && res == "ok"
}

// SizeBytes returns database + WAL size on disk.
func (s *Store) SizeBytes() int64 {
	var total int64
	for _, p := range []string{s.path, s.path + "-wal"} {
		if fi, err := os.Stat(p); err == nil {
			total += fi.Size()
		}
	}
	return total
}

func (s *Store) CountSnapshots(ctx context.Context, e status.Edition) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM snapshots WHERE edition=?`, string(e)).Scan(&n)
	return n, err
}

// Cleanup removes history older than the retention period (run periodically, not per write).
func (s *Store) Cleanup(ctx context.Context, retentionDays int) (int64, error) {
	cutoff := ms(time.Now().AddDate(0, 0, -retentionDays))
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	r1, err := tx.ExecContext(ctx, `DELETE FROM snapshots WHERE checked_at<?`, cutoff)
	if err != nil {
		_ = tx.Rollback()
		return 0, err
	}
	r2, err := tx.ExecContext(ctx, `DELETE FROM events WHERE created_at<?`, cutoff)
	if err != nil {
		_ = tx.Rollback()
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	n1, _ := r1.RowsAffected()
	n2, _ := r2.RowsAffected()
	_, _ = s.db.ExecContext(ctx, `PRAGMA wal_checkpoint(PASSIVE)`)
	s.lastWrite.Store(ms(time.Now()))
	return n1 + n2, nil
}
