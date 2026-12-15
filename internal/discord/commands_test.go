package discord

import (
	"context"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mc-status-bot/internal/monitor"
	"mc-status-bot/internal/status"
	"mc-status-bot/internal/storage"
)

func cmdCtx(t *testing.T, now time.Time) (*CommandContext, *status.Tracker) {
	t.Helper()
	store, err := storage.Open(context.Background(), filepath.Join(t.TempDir(), "s.sqlite3"), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	tr := status.NewTracker(status.TrackerConfig{FailureThreshold: 2, VersionDebounce: 2, QueryMaxAge: time.Minute}, nil, slog.New(slog.DiscardHandler))
	return &CommandContext{Tracker: tr, Store: store, Health: monitor.NewHealth([]string{"java", "bedrock"}, time.Minute),
		Names: names, StaleAfter: 20 * time.Second, NamesLimit: 2, Retention: 30, PollInterval: 5 * time.Second,
		Now: func() time.Time { return now }}, tr
}

func TestStatusCommandShowsStaleNotOnline(t *testing.T) {
	now := time.Now().UTC()
	c, tr := cmdCtx(t, now)
	tr.Apply(status.CheckResult{Edition: status.Java, CheckedAt: now.Add(-time.Minute), Success: true, Version: "1.21.4",
		PlayersOnline: new(1), PlayersMax: new(20)})
	out := c.StatusCards("java").Text()
	if !strings.Contains(out, "Stale") || strings.Contains(out, "— Online") {
		t.Fatalf("got %q", out)
	}
	if !strings.Contains(c.StatusCards("bedrock").Text(), "Unknown") {
		t.Fatal("bedrock without data must be UNKNOWN")
	}
}

func TestPlayersCommandLimitsAndEscapes(t *testing.T) {
	now := time.Now().UTC()
	c, tr := cmdCtx(t, now)
	tr.Apply(status.CheckResult{Edition: status.Java, CheckedAt: now, Success: true, PlayersOnline: new(3),
		PlayersMax: new(20), PlayerNames: []string{"A_b", "C", "D"}})
	out := c.PlayersText("java")
	if !strings.Contains(out, `A\_b`) || !strings.Contains(out, "(+1)") || !strings.Contains(out, "Sample") {
		t.Fatalf("got %q", out)
	}
	tr.Apply(status.CheckResult{Edition: status.Bedrock, CheckedAt: now, Success: true, PlayersOnline: new(2), PlayersMax: new(10)})
	if !strings.Contains(c.PlayersText("bedrock"), "does not report individual player names") {
		t.Fatal("bedrock names note missing")
	}
}

func TestUptimeUnknownWithoutData(t *testing.T) {
	c, _ := cmdCtx(t, time.Now())
	out := c.UptimeText(context.Background(), "java")
	if !strings.Contains(out, "unknown") || !strings.Contains(out, "estimate") {
		t.Fatalf("got %q", out)
	}
}

func TestDispatchAllCommandsReadOnly(t *testing.T) {
	c, _ := cmdCtx(t, time.Now())
	for _, cmd := range Commands() {
		m := c.Dispatch(context.Background(), cmd.Name, map[string]any{"edition": "java", "count": int64(99)}, 0)
		out := m.Text()
		if out == "" || len([]rune(m.Content)) > 2000 || len(m.Embeds) > maxEmbeds {
			t.Fatalf("%s: bad output %q", cmd.Name, out)
		}
	}
	if c.Dispatch(context.Background(), "status", map[string]any{"edition": "'; DROP TABLE"}, 0).Text() == "" {
		t.Fatal("invalid edition must fall back safely")
	}
}

func TestCommandsHaveNoAdminFeatures(t *testing.T) {
	allowed := map[string]bool{"status": true, "players": true, "version": true, "uptime": true, "history": true, "ping": true, "help": true}
	for _, c := range Commands() {
		if !allowed[c.Name] {
			t.Fatalf("unexpected command %s", c.Name)
		}
	}
}
