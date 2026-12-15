package storage

import (
	"context"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"mc-status-bot/internal/status"
)

func open(t *testing.T, path string) *Store {
	t.Helper()
	s, err := Open(context.Background(), path, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func startWriter(t *testing.T, s *Store) (*Writer, func()) {
	w := NewWriter(s, slog.New(slog.DiscardHandler), 100)
	ctx, cancel := context.WithCancel(context.Background())
	go func() { _ = w.Run(ctx) }()
	return w, func() { cancel(); w.Wait(5 * time.Second) }
}

// Scenario 13: restart keeps status message ID, state and history.
func TestPersistsAcrossRestart(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "s.sqlite3")
	s := open(t, path)
	w, stop := startWriter(t, s)
	now := time.Now().UTC()
	w.Submit(KVSetStmt("status_message:1", "999"))
	w.Submit(EditionStateStmt(status.Java, status.Persisted{State: status.Up, Version: "1.21.4", StatusSince: &now}))
	w.Submit(SnapshotStmt(status.CheckResult{Edition: status.Java, CheckedAt: now, Success: true, Version: "1.21.4",
		PlayerNames: []string{"Steve"}}, false))
	ev := status.Event{ID: "java:went_offline:1:1", Edition: status.Java, Kind: status.EventWentOffline, CreatedAt: now}
	w.Submit(InsertEventStmt(ev))
	w.Submit(InsertEventStmt(ev)) // duplicate ID ignored
	stop()
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	s2 := open(t, path) // "container restart"
	defer s2.Close()
	if v, ok, _ := s2.KVGet(ctx, "status_message:1"); !ok || v != "999" {
		t.Fatalf("message id lost: %q", v)
	}
	st, _ := s2.LoadEditionStates(ctx)
	if st[status.Java].State != status.Up || st[status.Java].Version != "1.21.4" {
		t.Fatalf("state lost: %+v", st)
	}
	if n, _ := s2.CountSnapshots(ctx, status.Java); n != 1 {
		t.Fatalf("snapshots = %d", n)
	}
	evs, _ := s2.RecentEvents(ctx, "", nil, 10)
	if len(evs) != 1 {
		t.Fatalf("events = %d (dedupe failed?)", len(evs))
	}
	pend, _ := s2.PendingEvents(ctx, now.Add(-time.Minute))
	if len(pend) != 1 {
		t.Fatal("pending alert not restorable")
	}
	if !s2.IntegrityOK(ctx) {
		t.Fatal("integrity check failed")
	}
}

func TestPlayerNamesNotStoredByDefault(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "s.sqlite3"))
	defer s.Close()
	r := status.CheckResult{Edition: status.Java, CheckedAt: time.Now(), Success: true, PlayerNames: []string{"Steve"}}
	if err := s.ExecBatch(context.Background(), []Statement{SnapshotStmt(r, false)}); err != nil {
		t.Fatal(err)
	}
	var names *string
	_ = s.db.QueryRow(`SELECT player_names FROM snapshots`).Scan(&names)
	if names != nil {
		t.Fatal("player names stored although STORE_PLAYER_NAMES=false")
	}
}

func TestMigrationsIdempotent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.sqlite3")
	open(t, path).Close()
	s := open(t, path)
	defer s.Close()
	var n int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM schema_migrations`).Scan(&n)
	if n != 1 {
		t.Fatalf("migrations applied %d times", n)
	}
	var mode string
	_ = s.db.QueryRow(`PRAGMA journal_mode`).Scan(&mode)
	if mode != "wal" {
		t.Fatalf("journal mode %q", mode)
	}
}

func TestDeliveryOnlyFromPending(t *testing.T) {
	ctx := context.Background()
	s := open(t, filepath.Join(t.TempDir(), "s.sqlite3"))
	defer s.Close()
	ev := status.Event{ID: "x", Edition: status.Java, Kind: status.EventCameOnline, CreatedAt: time.Now()}
	_ = s.ExecBatch(ctx, []Statement{InsertEventStmt(ev), EventDeliveryStmt("x", "delivered"), EventDeliveryStmt("x", "suppressed")})
	var d string
	_ = s.db.QueryRow(`SELECT delivery FROM events WHERE event_id='x'`).Scan(&d)
	if d != "delivered" {
		t.Fatalf("delivery = %s", d)
	}
}

func TestStatsInsufficientAndReal(t *testing.T) {
	ctx := context.Background()
	s := open(t, filepath.Join(t.TempDir(), "s.sqlite3"))
	defer s.Close()
	since := time.Now().Add(-time.Hour)
	st, err := s.ComputeStats(ctx, status.Java, "24h", since, 20*time.Second)
	if err != nil || st.SufficientData || st.AvailabilityPct != nil || st.LongestUptimeSecond != nil {
		t.Fatalf("empty dataset must report insufficient data: %+v err=%v", st, err)
	}
	// 30 samples every 5s: 20 online, 5 offline, 5 online.
	base := time.Now().Add(-10 * time.Minute)
	var stmts []Statement
	for i := 0; i < 30; i++ {
		r := status.CheckResult{Edition: status.Java, CheckedAt: base.Add(time.Duration(i*5) * time.Second),
			Success: i < 20 || i >= 25, Latency: 10 * time.Millisecond}
		if !r.Success {
			r.Error = status.ErrTimeout
		}
		stmts = append(stmts, SnapshotStmt(r, false))
	}
	_ = s.ExecBatch(ctx, stmts)
	st, err = s.ComputeStats(ctx, status.Java, "24h", since, 20*time.Second)
	if err != nil || !st.SufficientData {
		t.Fatalf("err=%v %+v", err, st)
	}
	if *st.AvailabilityPct < 83.3 || *st.AvailabilityPct > 83.4 {
		t.Fatalf("availability %.2f", *st.AvailabilityPct)
	}
	if *st.LongestUptimeSecond != 95 { // samples 0..19 -> 19*5s
		t.Fatalf("longest uptime %d", *st.LongestUptimeSecond)
	}
	if st.LastError == nil || st.LastError.Category != status.ErrTimeout || *st.AvgLatencyMS != 10 {
		t.Fatalf("last error / latency wrong: %+v", st)
	}
}

func TestLongestUptimeBreaksOnMeasurementGap(t *testing.T) {
	ctx := context.Background()
	s := open(t, filepath.Join(t.TempDir(), "s.sqlite3"))
	defer s.Close()
	base := time.Now().Add(-2 * time.Hour)
	var stmts []Statement
	for i := 0; i < 12; i++ { // two online runs separated by a 1h gap where the bot was down
		at := base.Add(time.Duration(i*5) * time.Second)
		if i >= 6 {
			at = at.Add(time.Hour)
		}
		stmts = append(stmts, SnapshotStmt(status.CheckResult{Edition: status.Java, CheckedAt: at, Success: true}, false))
	}
	_ = s.ExecBatch(ctx, stmts)
	st, _ := s.ComputeStats(ctx, status.Java, "24h", base.Add(-time.Minute), 20*time.Second)
	if st.LongestUptimeSecond == nil || *st.LongestUptimeSecond != 25 {
		t.Fatalf("gap counted as uptime: %v", st.LongestUptimeSecond)
	}
}

func TestCleanupRetention(t *testing.T) {
	ctx := context.Background()
	s := open(t, filepath.Join(t.TempDir(), "s.sqlite3"))
	defer s.Close()
	old := status.CheckResult{Edition: status.Java, CheckedAt: time.Now().AddDate(0, 0, -40), Success: true}
	recent := status.CheckResult{Edition: status.Java, CheckedAt: time.Now(), Success: true}
	_ = s.ExecBatch(ctx, []Statement{SnapshotStmt(old, false), SnapshotStmt(recent, false)})
	n, err := s.Cleanup(ctx, 30)
	if err != nil || n != 1 {
		t.Fatalf("removed %d err=%v", n, err)
	}
}

func TestWriterKeepsOrderAndFlushes(t *testing.T) {
	ctx := context.Background()
	s := open(t, filepath.Join(t.TempDir(), "s.sqlite3"))
	defer s.Close()
	w, stop := startWriter(t, s)
	defer stop()
	ev := status.Event{ID: "e1", Edition: status.Java, Kind: status.EventCameOnline, CreatedAt: time.Now()}
	w.Submit(InsertEventStmt(ev))
	w.Submit(EventDeliveryStmt("e1", "delivered")) // must apply after the insert
	if !w.Flush(5 * time.Second) {
		t.Fatal("flush timed out")
	}
	var d string
	_ = s.db.QueryRowContext(ctx, `SELECT delivery FROM events WHERE event_id='e1'`).Scan(&d)
	if d != "delivered" {
		t.Fatalf("order not preserved: %s", d)
	}
}

func TestWriterNeverBlocks(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "s.sqlite3"))
	defer s.Close()
	w := NewWriter(s, slog.New(slog.DiscardHandler), 2) // not running: queue fills up
	start := time.Now()
	for i := 0; i < 100; i++ {
		w.Submit(KVSetStmt("k", "v"))
	}
	if time.Since(start) > 100*time.Millisecond || w.Dropped() != 98 {
		t.Fatalf("submit blocked or miscounted: dropped=%d", w.Dropped())
	}
}
