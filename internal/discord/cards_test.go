package discord

import (
	"strings"
	"testing"
	"time"

	"mc-status-bot/internal/status"
)

func TestMOTDBlockColours(t *testing.T) {
	got := MOTDBlock("§aWelkom §lop`de server")
	if !strings.HasPrefix(got, "```ansi\n") || !strings.HasSuffix(got, "\n```") {
		t.Fatalf("not an ansi block: %q", got)
	}
	if !strings.Contains(got, "\x1b[0;32mWelkom") || !strings.Contains(got, "\x1b[1mop'de") {
		t.Fatalf("colours/escaping wrong: %q", got)
	}
	if MOTDBlock("  ") != "" {
		t.Fatal("empty MOTD must give no block")
	}
}

func cardWorld() (map[status.Edition]*status.ServerStatus, time.Time) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	java := online(status.Java, now, 24*time.Millisecond)
	java.Protocol, java.MOTDFormatted, java.Favicon = 769, "§aHallo", []byte("png-bytes")
	java.PlayersOnline, java.PlayerNames = new(2), []string{"Steve", "Alex"}
	bedrock := online(status.Bedrock, now, 30*time.Millisecond)
	bedrock.State, bedrock.Error = status.Down, status.ErrTimeout
	return map[status.Edition]*status.ServerStatus{status.Java: java, status.Bedrock: bedrock}, now
}

func TestStatusCards(t *testing.T) {
	statuses, now := cardWorld()
	v := BuildView(statuses, names, ViewOptions{Now: now, StaleAfter: 20 * time.Second, Refresh: true,
		NamesLimit: 5, Interval: 5 * time.Second})
	m := StatusMessage(v, now)
	if len(m.Embeds) != 2 {
		t.Fatalf("want one card per edition, got %d", len(m.Embeds))
	}

	java := m.Embeds[0]
	if java.Title != "🟢 Java Edition — Online" || java.Thumbnail == nil || java.Thumbnail.URL != "attachment://java.png" {
		t.Fatalf("java card header wrong: %q %+v", java.Title, java.Thumbnail)
	}
	text := m.Text()
	for _, want := range []string{"General", "**Protocol:** 769", "**Latency:** 24 ms", "MOTD", "```ansi", "**Online:** 2 / 20", "Steve, Alex"} {
		if !strings.Contains(text, want) {
			t.Errorf("card misses %q:\n%s", want, text)
		}
	}

	bedrock := m.Embeds[1]
	if bedrock.Title != "🔴 Bedrock Edition — Offline" || !strings.Contains(bedrock.Description, "timeout") {
		t.Fatalf("bedrock card wrong: %q %q", bedrock.Title, bedrock.Description)
	}
	if !strings.Contains(bedrock.Fields[0].Value, "`play.example.nl`") || len(bedrock.Fields) != 1 {
		t.Fatalf("offline card should show the address and no player data: %+v", bedrock.Fields)
	}

	files := m.Files()
	keep := attachmentsFor(files)
	if len(files) != 1 || files[0].Name != "java.png" || keep[0].ID != "0" || keep[0].Filename != "java.png" {
		t.Fatalf("icon upload wrong: %+v %+v", files, keep)
	}
}

func TestIconChangeChangesFingerprint(t *testing.T) {
	statuses, now := cardWorld()
	opts := ViewOptions{Now: now, StaleAfter: 20 * time.Second, Refresh: true, NamesLimit: 5}
	before := BuildView(statuses, names, opts).Fingerprint()
	if BuildView(statuses, names, opts).Fingerprint() != before {
		t.Fatal("fingerprint must be stable")
	}
	statuses[status.Java].Favicon = []byte("other-png")
	if BuildView(statuses, names, opts).Fingerprint() == before {
		t.Fatal("a new server icon must update the status message")
	}
}

func TestAlertCards(t *testing.T) {
	at := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	evs := []status.Event{
		{Edition: status.Bedrock, Kind: status.EventWentOffline, CreatedAt: at, Details: map[string]string{"error": "timeout"}},
		{Edition: status.Java, Kind: status.EventCameOnline, CreatedAt: at, Details: map[string]string{"version": "1.21.4", "players": "3/20"}},
		{Edition: status.Java, Kind: status.EventVersionChanged, CreatedAt: at, Details: map[string]string{"old": "1.21.3", "new": "1.21.4"}},
	}
	m := AlertMessage(evs, names)
	if len(m.Embeds) != 3 || m.Content != "" {
		t.Fatalf("want 3 cards, got %d", len(m.Embeds))
	}
	off, on, ver := m.Embeds[0], m.Embeds[1], m.Embeds[2]
	if off.Title != "🔴 Bedrock Edition is offline" || !strings.Contains(off.Description, "`play.example.nl`") ||
		off.Fields[0].Value != status.ErrTimeout.Describe() || off.Color != color[status.AvailOffline] {
		t.Fatalf("offline card wrong: %+v", off)
	}
	if on.Title != "🟢 Java Edition is back online" || len(on.Fields) != 2 || on.Fields[1].Value != "3/20" {
		t.Fatalf("online card wrong: %+v", on.Fields)
	}
	if !strings.Contains(ver.Description, "1.21.3") || !strings.Contains(ver.Description, "1.21.4") {
		t.Fatalf("version card wrong: %q", ver.Description)
	}
	if off.Timestamp != "2026-01-01T12:00:00Z" {
		t.Fatalf("timestamp = %q", off.Timestamp)
	}

	many := make([]status.Event, 15)
	for i := range many {
		many[i] = status.Event{Edition: status.Java, Kind: status.EventCameOnline, CreatedAt: at}
	}
	if n := len(AlertMessage(many, names).Embeds); n != maxEmbeds {
		t.Fatalf("Discord allows %d cards per message, got %d", maxEmbeds, n)
	}
}
