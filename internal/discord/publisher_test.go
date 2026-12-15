package discord

import (
	"context"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"

	"mc-status-bot/internal/status"
	"mc-status-bot/internal/storage"
)

type fakeTarget struct {
	ready    bool
	nextID   int
	messages map[string]Message
	alerts   []string
	calls    []string
	failNext []error
}

func newTarget() *fakeTarget {
	return &fakeTarget{ready: true, nextID: 1000, messages: map[string]Message{}}
}

func (f *fakeTarget) Ready() bool { return f.ready }
func (f *fakeTarget) fail() error {
	if len(f.failNext) > 0 {
		e := f.failNext[0]
		f.failNext = f.failNext[1:]
		return e
	}
	return nil
}
func (f *fakeTarget) FetchStatusMessage(id string) error {
	f.calls = append(f.calls, "fetch")
	if err := f.fail(); err != nil {
		return err
	}
	if _, ok := f.messages[id]; !ok {
		return restErr(404, discordgo.ErrCodeUnknownMessage)
	}
	return nil
}
func (f *fakeTarget) SendStatus(m Message) (string, error) {
	f.calls = append(f.calls, "send")
	if err := f.fail(); err != nil {
		return "", err
	}
	f.nextID++
	id := strconv.Itoa(f.nextID)
	f.messages[id] = m
	return id, nil
}
func (f *fakeTarget) EditStatus(id string, m Message) error {
	f.calls = append(f.calls, "edit")
	if err := f.fail(); err != nil {
		return err
	}
	if _, ok := f.messages[id]; !ok {
		return restErr(404, discordgo.ErrCodeUnknownMessage)
	}
	f.messages[id] = m
	return nil
}
func (f *fakeTarget) SendAlert(m Message) error {
	f.calls = append(f.calls, "alert")
	if err := f.fail(); err != nil {
		return err
	}
	f.alerts = append(f.alerts, m.Text())
	return nil
}

func restErr(code, apiCode int) error {
	return &discordgo.RESTError{Response: &http.Response{StatusCode: code, Status: strconv.Itoa(code)},
		Message: &discordgo.APIErrorMessage{Code: apiCode}}
}

func rateLimitErr(after time.Duration) error {
	return &discordgo.RateLimitError{RateLimit: &discordgo.RateLimit{
		TooManyRequests: &discordgo.TooManyRequests{RetryAfter: after}, URL: "/channels/x/messages"}}
}

// memKV is both KVStore and Submitter: KV writes are applied so "restarts" can be simulated.
type memKV struct {
	mu    sync.Mutex
	kv    map[string]string
	stmts []storage.Statement
}

func newKV() *memKV { return &memKV{kv: map[string]string{}} }
func (m *memKV) KVGet(_ context.Context, k string) (string, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok := m.kv[k]
	return v, ok, nil
}
func (m *memKV) Submit(st storage.Statement) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.stmts = append(m.stmts, st)
	switch {
	case strings.HasPrefix(st.SQL, "INSERT INTO kv"):
		m.kv[st.Args[0].(string)] = st.Args[1].(string)
	case strings.HasPrefix(st.SQL, "DELETE FROM kv"):
		delete(m.kv, st.Args[0].(string))
	}
}
func (m *memKV) deliveries(kind string) int {
	n := 0
	for _, st := range m.stmts {
		if strings.HasPrefix(st.SQL, "UPDATE events SET delivery") && st.Args[0] == kind {
			n++
		}
	}
	return n
}

type world struct {
	now      time.Time
	statuses map[status.Edition]*status.ServerStatus
}

func (w *world) clock() time.Time { return w.now }
func (w *world) snap() map[status.Edition]*status.ServerStatus {
	out := map[status.Edition]*status.ServerStatus{}
	for e, s := range w.statuses {
		cp := *s
		out[e] = &cp
	}
	return out
}

func online(e status.Edition, at time.Time, latency time.Duration) *status.ServerStatus {
	since := at.Add(-time.Hour)
	return &status.ServerStatus{Edition: e, CheckedAt: at, State: status.Up, Version: "1.21.4",
		PlayersOnline: new(0), PlayersMax: new(20), PlayerNames: []string{},
		Latency: latency, StatusSince: &since, LastSuccessAt: &at}
}

var testCfg = PublisherConfig{
	StatusEnabled: true, AlertsEnabled: true, StatusChannelID: "222", MinEditInterval: 30 * time.Second,
	PriorityInterval: 5 * time.Second, RefreshInterval: 300 * time.Second, LatencyThreshold: 50 * time.Millisecond,
	StaleAfter: 20 * time.Second, NamesLimit: 20, PollInterval: 5 * time.Second, RetryMax: 300 * time.Second,
	ForbiddenRetry: time.Hour, AlertCooldown: 60 * time.Second, AlertBundle: 3 * time.Second,
}

var names = []EditionName{{Edition: status.Java, Name: "Java Edition"}, {Edition: status.Bedrock, Name: "Bedrock Edition", Address: "play.example.nl"}}

func setup(t *testing.T) (*Publisher, *fakeTarget, *memKV, *world) {
	t.Helper()
	w := &world{now: time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)}
	w.statuses = map[status.Edition]*status.ServerStatus{
		status.Java: online(status.Java, w.now, 20*time.Millisecond), status.Bedrock: online(status.Bedrock, w.now, 30*time.Millisecond)}
	tg, kv := newTarget(), newKV()
	p := NewPublisher(testCfg, tg, kv, kv, w.snap, names, w.clock, slog.New(slog.DiscardHandler))
	return p, tg, kv, w
}

// drain runs Step until it asks to wait (like Run would), returning the requested delay.
func drain(p *Publisher) time.Duration {
	for i := 0; i < 20; i++ {
		d, has := p.Step(context.Background())
		if !has {
			return time.Hour
		}
		if d > 0 {
			return d
		}
	}
	panic("publisher busy-looping")
}

// tick simulates one 5s poll cycle: time passes, both checks refresh, publisher is notified.
func tick(p *Publisher, w *world, latJava, latBedrock time.Duration) {
	w.now = w.now.Add(5 * time.Second)
	w.statuses[status.Java].CheckedAt, w.statuses[status.Java].Latency = w.now, latJava
	w.statuses[status.Bedrock].CheckedAt, w.statuses[status.Bedrock].Latency = w.now, latBedrock
	drain(p)
}

// Scenarios 3 and 15: stable servers with 5s polling cause no Discord edits after the initial message.
func TestStableServersMakeNoAPICalls(t *testing.T) {
	p, tg, _, w := setup(t)
	drain(p)
	if len(tg.calls) != 1 || tg.calls[0] != "send" {
		t.Fatalf("initial calls = %v", tg.calls)
	}
	for i := 0; i < 720; i++ { // one simulated hour of 5s polls
		tick(p, w, 20*time.Millisecond, 30*time.Millisecond)
	}
	if len(tg.calls) != 1 {
		t.Fatalf("stable hour caused %d extra API calls: %v", len(tg.calls)-1, tg.calls[1:])
	}
}

// Latency jitter below the threshold only shows up at the periodic refresh (<= 1 edit per 5 min).
func TestLatencyJitterOnlyAtRefresh(t *testing.T) {
	p, tg, _, w := setup(t)
	drain(p)
	for i := 0; i < 720; i++ {
		tick(p, w, time.Duration(20+i%7)*time.Millisecond, 30*time.Millisecond)
	}
	edits := len(tg.calls) - 1
	if edits > 12 {
		t.Fatalf("%d edits in one hour; expected at most 12 (refresh every 300s)", edits)
	}
	if edits == 0 {
		t.Fatal("expected the periodic refresh to publish changed latency")
	}
}

// Transitions are prioritized (5s gap, not 30s) and produce one edit, not one per poll.
func TestOfflineTransitionOneEdit(t *testing.T) {
	p, tg, _, w := setup(t)
	drain(p)
	tick(p, w, 20*time.Millisecond, 30*time.Millisecond)
	w.statuses[status.Java].State = status.Down
	w.statuses[status.Java].Error = status.ErrTimeout
	for i := 0; i < 24; i++ { // two minutes of failing polls
		tick(p, w, 0, 30*time.Millisecond)
	}
	edits := 0
	for _, c := range tg.calls {
		if c == "edit" {
			edits++
		}
	}
	if edits != 1 {
		t.Fatalf("expected exactly 1 edit for the transition, got %d (%v)", edits, tg.calls)
	}
}

// Many visible changes shortly after each other are coalesced into one edit per min interval.
func TestChangesCoalescedByMinInterval(t *testing.T) {
	p, tg, _, w := setup(t)
	drain(p)
	for i := 0; i < 12; i++ { // player count changes every poll for one minute
		w.statuses[status.Java].PlayersOnline = new(i + 1)
		tick(p, w, 20*time.Millisecond, 30*time.Millisecond)
	}
	edits := len(tg.calls) - 1
	if edits > 2 {
		t.Fatalf("%d edits in 60s with 30s min interval", edits)
	}
	last := tg.messages[strconv.Itoa(tg.nextID)]
	if !strings.Contains(last.Text(), "/ 20") {
		t.Fatal("embed malformed")
	}
}

// Scenario 9: Discord temporarily offline -> no calls, nothing blocks, resumes afterwards.
func TestDiscordOfflineNoCalls(t *testing.T) {
	p, tg, _, w := setup(t)
	tg.ready = false
	for i := 0; i < 50; i++ {
		tick(p, w, 20*time.Millisecond, 30*time.Millisecond)
	}
	if len(tg.calls) != 0 {
		t.Fatalf("calls while offline: %v", tg.calls)
	}
	tg.ready = true
	tick(p, w, 20*time.Millisecond, 30*time.Millisecond)
	if len(tg.calls) != 1 {
		t.Fatalf("expected initial send after reconnect, got %v", tg.calls)
	}
}

// Scenario 11: 429 -> wait exactly retry_after; no fast retry loop.
func TestRateLimitRespectsRetryAfter(t *testing.T) {
	p, tg, _, w := setup(t)
	tg.failNext = []error{rateLimitErr(12 * time.Second)}
	d := drain(p)
	if len(tg.calls) != 1 || d != 12*time.Second {
		t.Fatalf("calls=%v delay=%v", tg.calls, d)
	}
	for i := 0; i < 11; i++ { // 11s pass, notifications keep coming
		w.now = w.now.Add(time.Second)
		drain(p)
	}
	if len(tg.calls) != 1 {
		t.Fatalf("retried before retry_after: %v", tg.calls)
	}
	w.now = w.now.Add(time.Second)
	drain(p)
	if len(tg.calls) != 2 || tg.calls[1] != "send" {
		t.Fatalf("expected retry after 12s: %v", tg.calls)
	}
}

// Scenario 12: 403 -> no endless retries.
func TestForbiddenStopsRetrying(t *testing.T) {
	p, tg, _, w := setup(t)
	tg.failNext = []error{restErr(403, 50013)}
	drain(p)
	for i := 0; i < 600; i++ { // 50 minutes
		tick(p, w, 20*time.Millisecond, 30*time.Millisecond)
	}
	if len(tg.calls) != 1 {
		t.Fatalf("retried after 403: %d calls", len(tg.calls))
	}
	for i := 0; i < 130; i++ { // past the 1h forbidden wait: one controlled retry
		tick(p, w, 20*time.Millisecond, 30*time.Millisecond)
	}
	if len(tg.calls) != 2 {
		t.Fatalf("expected exactly one retry after the wait, got %v", tg.calls)
	}
}

// 5xx -> bounded exponential backoff (delays grow, never exceed RetryMax).
func TestServerErrorBackoff(t *testing.T) {
	p, tg, _, w := setup(t)
	var delays []time.Duration
	for i := 0; i < 12; i++ {
		tg.failNext = []error{restErr(503, 0)}
		d := drain(p)
		delays = append(delays, d)
		w.now = w.now.Add(d)
	}
	if delays[len(delays)-1] > testCfg.RetryMax || delays[0] >= delays[6] {
		t.Fatalf("backoff not bounded/exponential: %v", delays)
	}
}

// Scenario 14: deleted status message -> verify, create exactly one new message.
func TestDeletedMessageRecreatedOnce(t *testing.T) {
	p, tg, kv, w := setup(t)
	drain(p)
	first := kv.kv["status_message:222"]
	delete(tg.messages, first)
	w.statuses[status.Java].PlayersOnline = new(3) // visible change -> edit attempt
	for i := 0; i < 10; i++ {
		tick(p, w, 20*time.Millisecond, 30*time.Millisecond)
	}
	if got := strings.Join(tg.calls, ","); got != "send,edit,fetch,send" {
		t.Fatalf("calls = %s", got)
	}
	if kv.kv["status_message:222"] == first || len(tg.messages) != 1 {
		t.Fatal("new message id not persisted / duplicate messages")
	}
}

// Scenario 13: after a restart the stored message is reused (one fetch, no new message, no edit).
func TestRestartReusesMessage(t *testing.T) {
	p, tg, kv, w := setup(t)
	drain(p)
	p2 := NewPublisher(testCfg, tg, kv, kv, w.snap, names, w.clock, slog.New(slog.DiscardHandler))
	tg.calls = nil
	w.now = w.now.Add(time.Second)
	w.statuses[status.Java].CheckedAt, w.statuses[status.Bedrock].CheckedAt = w.now, w.now
	drain(p2)
	if strings.Join(tg.calls, ",") != "fetch" || len(tg.messages) != 1 {
		t.Fatalf("restart calls = %v, messages = %d", tg.calls, len(tg.messages))
	}
}

func TestStatusDisabledMakesNoStatusCalls(t *testing.T) {
	_, tg, kv, w := setup(t)
	cfg := testCfg
	cfg.StatusEnabled = false
	p := NewPublisher(cfg, tg, kv, kv, w.snap, names, w.clock, slog.New(slog.DiscardHandler))
	if d, has := p.Step(context.Background()); has && d == 0 || len(tg.calls) != 0 {
		t.Fatalf("calls = %v", tg.calls)
	}
}

// Alerts: one bundled alert; flapping inside the cooldown produces nothing extra.
func TestAlertsBundledAndFlappingSuppressed(t *testing.T) {
	p, tg, kv, w := setup(t)
	drain(p)
	mk := func(id string, e status.Edition, k status.EventKind) status.Event {
		return status.Event{ID: id, Edition: e, Kind: k, CreatedAt: w.now}
	}
	p.AddEvent(mk("1", status.Java, status.EventWentOffline))
	p.AddEvent(mk("2", status.Bedrock, status.EventWentOffline))
	w.now = w.now.Add(4 * time.Second)
	drain(p)
	if len(tg.alerts) != 1 || !strings.Contains(tg.alerts[0], "Java") || !strings.Contains(tg.alerts[0], "Bedrock") {
		t.Fatalf("expected 1 bundled alert, got %v", tg.alerts)
	}
	// Flap: online, offline again within the 60s cooldown -> users already know "offline".
	p.AddEvent(mk("3", status.Java, status.EventCameOnline))
	w.now = w.now.Add(10 * time.Second)
	drain(p)
	p.AddEvent(mk("4", status.Java, status.EventWentOffline))
	w.now = w.now.Add(70 * time.Second)
	drain(p)
	if len(tg.alerts) != 1 {
		t.Fatalf("flapping produced alerts: %v", tg.alerts)
	}
	if kv.deliveries("suppressed") != 2 || kv.deliveries("delivered") != 2 {
		t.Fatalf("delivery bookkeeping wrong: suppressed=%d delivered=%d", kv.deliveries("suppressed"), kv.deliveries("delivered"))
	}
}

func TestVersionAlertOnceAfterCooldown(t *testing.T) {
	p, tg, _, w := setup(t)
	drain(p)
	ev := status.Event{ID: "v1", Edition: status.Java, Kind: status.EventVersionChanged, CreatedAt: w.now,
		Details: map[string]string{"old": "1.21.3", "new": "1.21.4"}}
	p.AddEvent(ev)
	for i := 0; i < 30; i++ {
		tick(p, w, 20*time.Millisecond, 30*time.Millisecond)
	}
	if len(tg.alerts) != 1 || !strings.Contains(tg.alerts[0], "1.21.3") {
		t.Fatalf("alerts = %v", tg.alerts)
	}
}

func TestFailedAlertRequeuedNotLost(t *testing.T) {
	p, tg, _, w := setup(t)
	drain(p)
	tg.failNext = []error{restErr(502, 0)}
	p.AddEvent(status.Event{ID: "a", Edition: status.Java, Kind: status.EventWentOffline, CreatedAt: w.now})
	w.now = w.now.Add(4 * time.Second)
	d := drain(p)
	w.now = w.now.Add(d)
	drain(p)
	if len(tg.alerts) != 1 {
		t.Fatalf("alert lost after 5xx: %v", tg.calls)
	}
}

func TestNoMentionsAndEscaping(t *testing.T) {
	if len(AllowNoMentions.Parse) != 0 {
		t.Fatal("mentions must be disabled")
	}
	got := Esc("@everyone **bold** <@123>", 100)
	if strings.Contains(got, "@everyone") || strings.Contains(got, " **") || strings.Contains(got, "<@1") ||
		!strings.Contains(got, `\<`) {
		t.Fatalf("not escaped: %q", got)
	}
}

func TestStaleShownAsStaleNotOnline(t *testing.T) {
	_, _, _, w := setup(t)
	v := BuildView(w.snap(), names, ViewOptions{Now: w.now.Add(time.Minute), StaleAfter: 20 * time.Second, NamesLimit: 5})
	if v.Editions[0].Availability != status.AvailStale || v.Editions[0].PlayersOnline != nil {
		t.Fatalf("got %+v", v.Editions[0])
	}
}

// Without the Attach Files permission Discord refuses the icon upload (403): the bot continues
// without icons after one controlled retry instead of stalling the status message.
func TestIconRefusedFallsBackWithoutIcons(t *testing.T) {
	p, tg, _, w := setup(t)
	w.statuses[status.Java].Favicon = []byte("png")
	tg.failNext = []error{restErr(403, 50013)}
	if d := drain(p); d != testCfg.PriorityInterval {
		t.Fatalf("expected one short pause before the retry, got %v", d)
	}
	w.now = w.now.Add(testCfg.PriorityInterval)
	drain(p)
	if len(tg.messages) != 1 {
		t.Fatalf("status message not created: calls %v", tg.calls)
	}
	for _, m := range tg.messages {
		if len(m.Icons) != 0 || m.Embeds[0].Thumbnail != nil {
			t.Fatal("retry must not include icons")
		}
	}
	if strings.Count(strings.Join(tg.calls, ","), "send") != 2 {
		t.Fatalf("want exactly one retry, calls %v", tg.calls)
	}
}
