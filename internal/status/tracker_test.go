package status

import (
	"encoding/base64"
	"log/slog"
	"strings"
	"testing"
	"time"
)

var t0 = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

func sec(n int) time.Duration { return time.Duration(n) * time.Second }

func ok(e Edition, at time.Time, version string, players int) CheckResult {
	return CheckResult{Edition: e, CheckedAt: at, Success: true, Version: version, PlayersOnline: new(players),
		PlayersMax: new(20), Latency: 20 * time.Millisecond}
}

func fail(e Edition, at time.Time) CheckResult {
	return CheckResult{Edition: e, CheckedAt: at, Error: ErrTimeout}
}

func newTracker(mod func(*TrackerConfig), persisted map[Edition]Persisted) *Tracker {
	cfg := TrackerConfig{FailureThreshold: 2, VersionDebounce: 2, QueryMaxAge: time.Minute}
	if mod != nil {
		mod(&cfg)
	}
	return NewTracker(cfg, persisted, slog.New(slog.DiscardHandler))
}

func apply(tr *Tracker, rs ...CheckResult) []Event {
	var evs []Event
	for _, r := range rs {
		evs = append(evs, tr.Apply(r).Events...)
	}
	return evs
}

func kinds(evs []Event) []EventKind {
	out := []EventKind{}
	for _, e := range evs {
		out = append(out, e.Kind)
	}
	return out
}

func eq(a []EventKind, b ...EventKind) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestZeroPlayersNoEvents(t *testing.T) {
	tr := newTracker(nil, nil)
	for i := 0; i < 200; i++ {
		if evs := apply(tr, ok(Java, t0.Add(sec(5*i)), "1.21.4", 0)); len(evs) != 0 {
			t.Fatalf("unexpected events %v", evs)
		}
	}
	if st := tr.Snapshot(Java); st.State != Up || *st.PlayersOnline != 0 {
		t.Fatal("expected online with 0 players")
	}
}

func TestOfflineOnceNotPerPoll(t *testing.T) {
	tr := newTracker(nil, nil)
	apply(tr, ok(Java, t0, "1", 0))
	var evs []Event
	for i := 1; i < 50; i++ {
		evs = append(evs, apply(tr, fail(Java, t0.Add(sec(5*i))))...)
	}
	if !eq(kinds(evs), EventWentOffline) {
		t.Fatalf("got %v", kinds(evs))
	}
}

func TestSingleBlipTolerated(t *testing.T) {
	tr := newTracker(nil, nil)
	evs := apply(tr, ok(Java, t0, "1", 0), fail(Java, t0.Add(sec(5))), ok(Java, t0.Add(sec(10)), "1", 0))
	if len(evs) != 0 || tr.Snapshot(Java).State != Up {
		t.Fatalf("blip caused %v", kinds(evs))
	}
}

func TestBackOnlineOnce(t *testing.T) {
	tr := newTracker(nil, nil)
	apply(tr, ok(Java, t0, "1", 0), fail(Java, t0.Add(sec(5))), fail(Java, t0.Add(sec(10))))
	var evs []Event
	for i := 0; i < 20; i++ {
		evs = append(evs, apply(tr, ok(Java, t0.Add(sec(15+5*i)), "1", 0))...)
	}
	if !eq(kinds(evs), EventCameOnline) {
		t.Fatalf("got %v", kinds(evs))
	}
}

func TestBedrockIndependent(t *testing.T) {
	tr := newTracker(nil, nil)
	apply(tr, ok(Java, t0, "1", 0), ok(Bedrock, t0, "1", 0))
	evs := apply(tr,
		fail(Bedrock, t0.Add(sec(5))), ok(Java, t0.Add(sec(5)), "1", 0),
		fail(Bedrock, t0.Add(sec(10))), ok(Java, t0.Add(sec(10)), "1", 0),
		ok(Bedrock, t0.Add(sec(15)), "1", 0))
	if len(evs) != 2 || evs[0].Edition != Bedrock || evs[0].Kind != EventWentOffline || evs[1].Kind != EventCameOnline {
		t.Fatalf("got %+v", evs)
	}
	if tr.Snapshot(Java).State != Up {
		t.Fatal("java affected by bedrock")
	}
}

func TestVersionChangeDebouncedOnce(t *testing.T) {
	tr := newTracker(nil, nil)
	apply(tr, ok(Java, t0, "1.21.3", 0))
	var evs []Event
	for i := 1; i < 10; i++ {
		evs = append(evs, apply(tr, ok(Java, t0.Add(sec(5*i)), "1.21.4", 0))...)
	}
	if !eq(kinds(evs), EventVersionChanged) || evs[0].Details["old"] != "1.21.3" || evs[0].Details["new"] != "1.21.4" {
		t.Fatalf("got %+v", evs)
	}
}

func TestVersionFlickerIgnored(t *testing.T) {
	tr := newTracker(nil, nil)
	evs := apply(tr, ok(Java, t0, "A", 0), ok(Java, t0.Add(sec(5)), "B", 0), ok(Java, t0.Add(sec(10)), "A", 0))
	if len(evs) != 0 {
		t.Fatalf("got %v", kinds(evs))
	}
}

func TestStartupNoBacklog(t *testing.T) {
	p := map[Edition]Persisted{Java: {State: Up, Version: "old", StatusSince: &t0, LastSuccessAt: &t0}}
	tr := newTracker(nil, p)
	var evs []Event
	for i := 0; i < 5; i++ {
		evs = append(evs, apply(tr, fail(Java, t0.Add(sec(i))))...)
	}
	evs = append(evs, apply(tr, ok(Java, t0.Add(sec(10)), "new", 0))...)
	// Baseline offline (silent) then a live recovery -> exactly one event; no silent version alert.
	if !eq(kinds(evs), EventCameOnline) {
		t.Fatalf("got %v", kinds(evs))
	}
}

func TestStartupOptionalSingleAlert(t *testing.T) {
	p := map[Edition]Persisted{Java: {State: Up, Version: "1", StatusSince: &t0}}
	tr := newTracker(func(c *TrackerConfig) { c.AlertOnStartup = true }, p)
	var evs []Event
	for i := 0; i < 5; i++ {
		evs = append(evs, apply(tr, fail(Java, t0.Add(sec(i))))...)
	}
	if !eq(kinds(evs), EventWentOffline) || evs[0].Details["detected_at_startup"] != "true" {
		t.Fatalf("got %+v", evs)
	}
}

func TestPersistedStatusSinceKept(t *testing.T) {
	since := t0.Add(-time.Hour)
	tr := newTracker(nil, map[Edition]Persisted{Java: {State: Up, Version: "1", StatusSince: &since}})
	apply(tr, ok(Java, t0, "1", 0))
	if got := tr.Snapshot(Java).StatusSince; got == nil || !got.Equal(since) {
		t.Fatalf("status_since = %v", got)
	}
}

func TestUnknownAndStale(t *testing.T) {
	tr := newTracker(func(c *TrackerConfig) { c.FailureThreshold = 3 }, nil)
	apply(tr, fail(Java, t0))
	if a := tr.Snapshot(Java).Availability(t0, sec(20)); a != AvailUnknown {
		t.Fatalf("got %s", a)
	}
	apply(tr, ok(Java, t0.Add(sec(1)), "1", 0))
	st := tr.Snapshot(Java)
	if st.Availability(t0.Add(sec(10)), sec(20)) != AvailOnline || st.Availability(t0.Add(sec(30)), sec(20)) != AvailStale {
		t.Fatal("stale detection wrong")
	}
}

func TestQueryFailureKeepsJavaOnline(t *testing.T) {
	tr := newTracker(nil, nil)
	r := ok(Java, t0, "1", 1)
	r.PlayerNames = []string{"Steve"}
	apply(tr, r)
	for i := 0; i < 10; i++ {
		tr.ApplyQuery(QueryResult{CheckedAt: t0.Add(sec(i)), Error: ErrTimeout})
	}
	r.CheckedAt = t0.Add(sec(30))
	evs := apply(tr, r)
	st := tr.Snapshot(Java)
	if len(evs) != 0 || st.State != Up || st.PlayerNamesComplete || st.PlayerNamesSource != "sample" {
		t.Fatalf("query failure affected java: %+v", st)
	}
}

func TestQueryProvidesCompleteNamesThenExpires(t *testing.T) {
	tr := newTracker(nil, nil)
	apply(tr, ok(Java, t0, "1", 3))
	tr.ApplyQuery(QueryResult{CheckedAt: t0, Success: true, PlayerNames: []string{"A", "B", "C"}})
	if st := tr.Snapshot(Java); !st.PlayerNamesComplete || len(st.PlayerNames) != 3 {
		t.Fatalf("got %+v", st)
	}
	apply(tr, ok(Java, t0.Add(2*time.Minute), "1", 3))
	if tr.Snapshot(Java).PlayerNamesComplete {
		t.Fatal("old query data must not be called complete")
	}
}

func TestPlayerThresholdRearm(t *testing.T) {
	tr := newTracker(func(c *TrackerConfig) { c.PlayerAlertThreshold = 5 }, nil)
	var evs []Event
	for i, p := range []int{1, 5, 6, 7, 2, 8} {
		evs = append(evs, apply(tr, ok(Java, t0.Add(sec(i)), "1", p))...)
	}
	if !eq(kinds(evs), EventPlayerThreshold, EventPlayerThreshold) {
		t.Fatalf("got %v", kinds(evs))
	}
}

func TestOfflineHidesOldPlayerData(t *testing.T) {
	tr := newTracker(nil, nil)
	apply(tr, ok(Java, t0, "1", 4), fail(Java, t0.Add(sec(5))), fail(Java, t0.Add(sec(10))))
	st := tr.Snapshot(Java)
	if st.State != Down || st.PlayersOnline != nil || st.Latency != 0 {
		t.Fatalf("got %+v", st)
	}
}

func TestSanitize(t *testing.T) {
	if got := SanitizeText("§aHi\x00 \n there", 50); got != "Hi there" {
		t.Fatalf("got %q", got)
	}
	if got := SanitizePlayerNames([]string{"Steve", "Steve", "<script>", "§cAlex"}, 10); len(got) != 2 {
		t.Fatalf("got %v", got)
	}
}

func TestSanitizeFormattedAndFavicon(t *testing.T) {
	if got := SanitizeFormatted("§aLine one\x07\n§bLine two\nLine three", 100); got != "§aLine one\n§bLine two" {
		t.Fatalf("got %q", got)
	}
	png := "data:image/png;base64," + base64.StdEncoding.EncodeToString([]byte("\x89PNG\r\n\x1a\nrest"))
	if DecodeFavicon(png) == nil {
		t.Fatal("valid PNG rejected")
	}
	for _, bad := range []string{"", "data:image/jpeg;base64,AAAA", "data:image/png;base64,!!!",
		"data:image/png;base64," + base64.StdEncoding.EncodeToString([]byte("not a png")),
		"data:image/png;base64," + strings.Repeat("A", 200000)} {
		if DecodeFavicon(bad) != nil {
			t.Errorf("accepted %.40q", bad)
		}
	}
}
