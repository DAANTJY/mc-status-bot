package web

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mc-status-bot/internal/discord"
	"mc-status-bot/internal/monitor"
	"mc-status-bot/internal/security"
	"mc-status-bot/internal/status"
	"mc-status-bot/internal/storage"
)

const secretToken = "MTIzNDU2Nzg5MDEyMzQ1Njc4OQ.GabcdE.abcdefghijklmnopqrstuvwxyz0123456"

type env struct {
	srv     *Server
	tracker *status.Tracker
	store   *storage.Store
	dbPath  string
	now     time.Time
}

func setup(t *testing.T, auth *security.BasicAuth, basePath string) *env {
	t.Helper()
	security.RegisterSecret(secretToken)
	dbPath := filepath.Join(t.TempDir(), "secret-dir", "s.sqlite3")
	store, err := storage.Open(context.Background(), dbPath, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	tr := status.NewTracker(status.TrackerConfig{FailureThreshold: 1, VersionDebounce: 1, QueryMaxAge: time.Minute}, nil, slog.New(slog.DiscardHandler))
	h := monitor.NewHealth([]string{"java", "bedrock"}, time.Minute)
	h.Mark("java")
	h.Mark("bedrock")
	now := time.Now().UTC()
	s, err := New(Deps{
		Tracker: tr, Store: store, Health: h,
		Names:      []discord.EditionName{{Edition: status.Java, Name: "Java <Edition>"}, {Edition: status.Bedrock, Name: "Bedrock Edition"}},
		Gateway:    func() *discord.GatewayInfo { return &discord.GatewayInfo{Connected: false} },
		StaleAfter: 20 * time.Second, PollInterval: 5 * time.Second, BasePath: basePath, Version: "test", Commit: "abc",
		Now: func() time.Time { return now }, Log: slog.New(slog.DiscardHandler),
	}, auth)
	if err != nil {
		t.Fatal(err)
	}
	return &env{srv: s, tracker: tr, store: store, dbPath: dbPath, now: now}
}

func (e *env) get(t *testing.T, path string, mod ...func(*http.Request)) (*http.Response, string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	for _, m := range mod {
		m(req)
	}
	rec := httptest.NewRecorder()
	e.srv.Handler().ServeHTTP(rec, req)
	body, _ := io.ReadAll(rec.Result().Body)
	return rec.Result(), string(body)
}

func online(e status.Edition, at time.Time, names ...string) status.CheckResult {
	return status.CheckResult{Edition: e, CheckedAt: at, Success: true, Version: "1.21.4", Protocol: 769,
		PlayersOnline: new(len(names)), PlayersMax: new(20), PlayerNames: names, Latency: 12 * time.Millisecond}
}

func TestDashboardOnline(t *testing.T) {
	e := setup(t, nil, "/")
	e.tracker.Apply(online(status.Java, e.now, "Steve"))
	e.tracker.Apply(online(status.Bedrock, e.now))
	res, body := e.get(t, "/")
	if res.StatusCode != 200 || !strings.Contains(body, "Online") || !strings.Contains(body, "Steve") {
		t.Fatalf("status %d body %s", res.StatusCode, body)
	}
	if strings.Contains(body, "Java <Edition>") || !strings.Contains(body, "Java &lt;Edition&gt;") {
		t.Fatal("server-provided text not HTML-escaped")
	}
	if !strings.Contains(body, "Insufficient data") {
		t.Fatal("empty stats must say 'Insufficient data'")
	}
}

func TestDashboardOfflineUnknownStale(t *testing.T) {
	e := setup(t, nil, "/")
	e.tracker.Apply(status.CheckResult{Edition: status.Java, CheckedAt: e.now, Error: status.ErrRefused})
	_, body := e.get(t, "/")
	if !strings.Contains(body, "Offline") || !strings.Contains(body, "connection refused") || !strings.Contains(body, "Unknown") {
		t.Fatalf("offline/unknown not rendered: %s", body)
	}
	e2 := setup(t, nil, "/")
	e2.tracker.Apply(online(status.Java, e2.now.Add(-time.Minute)))
	_, body = e2.get(t, "/")
	if !strings.Contains(body, "avail-stale") || !strings.Contains(body, "Stale") {
		t.Fatal("stale not rendered")
	}
}

func TestAPIStatusReadsCacheOnly(t *testing.T) {
	e := setup(t, nil, "/")
	e.tracker.Apply(online(status.Java, e.now, "Alex"))
	before, _ := e.store.CountSnapshots(context.Background(), status.Java)
	res, body := e.get(t, "/api/v1/status")
	if res.StatusCode != 200 || res.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("status %d cache %q", res.StatusCode, res.Header.Get("Cache-Control"))
	}
	var sr StatusResponse
	if err := json.Unmarshal([]byte(body), &sr); err != nil {
		t.Fatal(err)
	}
	if len(sr.Servers) != 2 || sr.Servers[0].Availability != "online" || sr.Servers[1].Availability != "unknown" {
		t.Fatalf("got %+v", sr.Servers)
	}
	if sr.Servers[0].Address != nil {
		t.Fatal("addresses must be hidden by default")
	}
	after, _ := e.store.CountSnapshots(context.Background(), status.Java)
	if before != after {
		t.Fatal("API request caused a measurement")
	}
}

func TestStatsEmptyAndRangeValidation(t *testing.T) {
	e := setup(t, nil, "/")
	res, body := e.get(t, "/api/v1/stats?range=24h")
	var sr StatsResponse
	_ = json.Unmarshal([]byte(body), &sr)
	if res.StatusCode != 200 || len(sr.Editions) != 2 || sr.Editions[0].SufficientData || sr.Editions[0].AvailabilityPct != nil {
		t.Fatalf("empty stats wrong: %s", body)
	}
	for _, bad := range []string{"1h", "30d", "24h;DROP", "%00"} {
		if res, _ := e.get(t, "/api/v1/stats?range="+bad); res.StatusCode != 400 {
			t.Fatalf("range %q accepted", bad)
		}
	}
}

func TestStatsUseStoredMeasurements(t *testing.T) {
	e := setup(t, nil, "/")
	var stmts []storage.Statement
	for i := 0; i < 20; i++ {
		r := online(status.Java, e.now.Add(-time.Duration(i)*5*time.Second))
		stmts = append(stmts, storage.SnapshotStmt(r, false))
	}
	_ = e.store.ExecBatch(context.Background(), stmts)
	_, body := e.get(t, "/api/v1/stats?range=7d")
	var sr StatsResponse
	_ = json.Unmarshal([]byte(body), &sr)
	if sr.Editions[0].AvailabilityPct == nil || *sr.Editions[0].AvailabilityPct != 100 || sr.Editions[0].Samples != 20 {
		t.Fatalf("got %s", body)
	}
}

func TestEventsLimitValidation(t *testing.T) {
	e := setup(t, nil, "/")
	var stmts []storage.Statement
	for i := 0; i < 30; i++ {
		stmts = append(stmts, storage.InsertEventStmt(status.Event{ID: "e" + string(rune('a'+i)), Edition: status.Java,
			Kind: status.EventCameOnline, CreatedAt: e.now.Add(-time.Duration(i) * time.Minute)}))
	}
	_ = e.store.ExecBatch(context.Background(), stmts)
	for _, bad := range []string{"0", "201", "-1", "abc", "1e3"} {
		if res, _ := e.get(t, "/api/v1/events?limit="+bad); res.StatusCode != 400 {
			t.Fatalf("limit %q accepted", bad)
		}
	}
	if res, _ := e.get(t, "/api/v1/events?edition=nether"); res.StatusCode != 400 {
		t.Fatal("bad edition accepted")
	}
	_, body := e.get(t, "/api/v1/events?limit=5")
	var er EventsResponse
	_ = json.Unmarshal([]byte(body), &er)
	if len(er.Events) != 5 || er.Limit != 5 {
		t.Fatalf("got %d events", len(er.Events))
	}
}

func TestNoSecretsOrInternalsLeak(t *testing.T) {
	e := setup(t, nil, "/")
	e.tracker.Apply(online(status.Java, e.now))
	for _, p := range []string{"/", "/api/v1/status", "/api/v1/stats?range=24h", "/api/v1/events", "/healthz", "/nope"} {
		_, body := e.get(t, p)
		for _, leak := range []string{secretToken, e.dbPath, "secret-dir", "goroutine ", ".go:"} {
			if strings.Contains(body, leak) {
				t.Fatalf("%s leaks %q", p, leak)
			}
		}
	}
}

func TestSecurityHeadersAndReadOnly(t *testing.T) {
	e := setup(t, nil, "/")
	res, _ := e.get(t, "/")
	for k, want := range map[string]string{"X-Content-Type-Options": "nosniff", "X-Frame-Options": "DENY"} {
		if res.Header.Get(k) != want {
			t.Fatalf("%s = %q", k, res.Header.Get(k))
		}
	}
	if csp := res.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'none'") || !strings.Contains(csp, "frame-ancestors 'none'") {
		t.Fatalf("CSP = %q", csp)
	}
	if res.Header.Get("Access-Control-Allow-Origin") != "" {
		t.Fatal("no CORS expected")
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/status", strings.NewReader("x"))
	rec := httptest.NewRecorder()
	e.srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST got %d", rec.Code)
	}
}

func TestAuthProtectsAllButHealthz(t *testing.T) {
	hash, _ := security.HashPassword("a long test password")
	auth, _ := security.NewBasicAuth("admin", hash)
	e := setup(t, auth, "/mc-status-bot/")
	for _, p := range []string{"/mc-status-bot/", "/mc-status-bot/stats", "/mc-status-bot/activity", "/mc-status-bot/api/v1/status", "/mc-status-bot/api/v1/stats", "/mc-status-bot/api/v1/events", "/mc-status-bot/static/app.css"} {
		if res, _ := e.get(t, p); res.StatusCode != http.StatusUnauthorized || res.Header.Get("WWW-Authenticate") == "" {
			t.Fatalf("%s not protected: %d", p, res.StatusCode)
		}
		wrong := func(r *http.Request) { r.SetBasicAuth("admin", "nope") }
		if res, _ := e.get(t, p, wrong); res.StatusCode != http.StatusUnauthorized {
			t.Fatalf("%s accepted wrong password", p)
		}
		right := func(r *http.Request) { r.SetBasicAuth("admin", "a long test password") }
		if res, _ := e.get(t, p, right); res.StatusCode != http.StatusOK {
			t.Fatalf("%s rejected valid credentials: %d", p, res.StatusCode)
		}
	}
	if res, body := e.get(t, "/mc-status-bot/healthz"); res.StatusCode != 200 || strings.TrimSpace(body) != `{"status":"ok"}` {
		t.Fatalf("healthz: %d %s", res.StatusCode, body)
	}
	if res, _ := e.get(t, "/"); res.StatusCode != http.StatusUnauthorized && res.StatusCode != http.StatusNotFound {
		t.Fatal("paths outside base path must not be served")
	}
}

func TestHealthzUnhealthyWhenPollerStalls(t *testing.T) {
	e := setup(t, nil, "/")
	e.srv.d.Health = monitor.NewHealth([]string{"java"}, time.Nanosecond)
	time.Sleep(time.Millisecond)
	if res, _ := e.get(t, "/healthz"); res.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("got %d", res.StatusCode)
	}
}

func TestTimeoutsAndGracefulShutdown(t *testing.T) {
	e := setup(t, nil, "/")
	hs := e.srv.httpServer(context.Background(), "127.0.0.1:0")
	if hs.ReadHeaderTimeout == 0 || hs.ReadTimeout == 0 || hs.WriteTimeout == 0 || hs.IdleTimeout == 0 || hs.MaxHeaderBytes == 0 {
		t.Fatal("HTTP timeouts not configured")
	}
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	addr := ln.Addr().String()
	_ = ln.Close()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- e.srv.Run(ctx, addr) }()
	var res *http.Response
	var err error
	for i := 0; i < 50; i++ {
		if res, err = http.Get("http://" + addr + "/healthz"); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil || res.StatusCode != 200 {
		t.Fatalf("server not reachable: %v", err)
	}
	_ = res.Body.Close()
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("shutdown error: %v", err)
		}
	case <-time.After(6 * time.Second):
		t.Fatal("graceful shutdown hung")
	}
}

func TestSeriesBucketsStoredMeasurements(t *testing.T) {
	e := setup(t, nil, "/")
	var stmts []storage.Statement
	for i := 0; i < 12; i++ {
		stmts = append(stmts, storage.SnapshotStmt(online(status.Java, e.now.Add(-time.Duration(i)*5*time.Second)), false))
	}
	_ = e.store.ExecBatch(context.Background(), stmts)
	res, body := e.get(t, "/api/v1/series?range=1h")
	var sr SeriesResponse
	if err := json.Unmarshal([]byte(body), &sr); err != nil || res.StatusCode != 200 {
		t.Fatalf("status %d: %s", res.StatusCode, body)
	}
	var java EditionSeries
	for _, ed := range sr.Editions {
		if ed.Edition == "java" {
			java = ed
		}
	}
	total := 0
	for _, p := range java.Points {
		total += p.Samples
	}
	if len(java.Points) != 60 || total != 12 {
		t.Fatalf("got %d points, %d samples", len(java.Points), total)
	}
	last := java.Points[len(java.Points)-1]
	if last.Samples == 0 || last.OnlinePct == nil || *last.OnlinePct != 100 || last.PlayersMax == nil {
		t.Fatalf("latest bucket not filled: %+v", last)
	}
	for _, bad := range []string{"30d", "1h;DROP", "%zz"} {
		if res, _ := e.get(t, "/api/v1/series?range="+bad); res.StatusCode != 400 {
			t.Fatalf("range %q accepted", bad)
		}
	}
}

func TestDashboardLanguageSwitch(t *testing.T) {
	e := setup(t, nil, "/")
	_, en := e.get(t, "/")
	if !strings.Contains(en, `lang="en"`) || !strings.Contains(en, "Players online") {
		t.Fatal("default language is not English")
	}
	res, nl := e.get(t, "/?lang=nl")
	if !strings.Contains(nl, `lang="nl"`) || !strings.Contains(nl, "Spelers online") || strings.Contains(nl, "Players online") {
		t.Fatal("?lang=nl did not render Dutch")
	}
	var cookie *http.Cookie
	for _, c := range res.Cookies() {
		if c.Name == langCookie {
			cookie = c
		}
	}
	if cookie == nil || cookie.Value != "nl" || !cookie.HttpOnly || cookie.SameSite != http.SameSiteLaxMode {
		t.Fatalf("language cookie not set safely: %+v", cookie)
	}
	_, again := e.get(t, "/", func(r *http.Request) { r.AddCookie(&http.Cookie{Name: langCookie, Value: "nl"}) })
	if !strings.Contains(again, "Spelers online") {
		t.Fatal("language cookie not honoured")
	}
	_, bad := e.get(t, "/?lang=%3Cscript%3E", func(r *http.Request) { r.AddCookie(&http.Cookie{Name: langCookie, Value: "xx"}) })
	if !strings.Contains(bad, `lang="en"`) || strings.Contains(bad, "<script>") {
		t.Fatal("unknown language value not ignored")
	}
}

func TestSidebarPages(t *testing.T) {
	e := setup(t, nil, "/")
	e.tracker.Apply(online(status.Java, e.now, "Steve"))
	pages := []struct{ path, has, hasNot string }{
		{"/", "Player activity", "Recent errors"},
		{"/stats", "Uptime history", "Player activity"},
		{"/activity", "Recent errors", "Player activity"},
	}
	for _, p := range pages {
		res, body := e.get(t, p.path)
		if res.StatusCode != http.StatusOK || !strings.Contains(body, p.has) || strings.Contains(body, p.hasNot) {
			t.Fatalf("%s: status %d, want %q and not %q", p.path, res.StatusCode, p.has, p.hasNot)
		}
		if !strings.Contains(body, `href="/`+strings.TrimPrefix(p.path, "/")+`" class="on" aria-current="page"`) {
			t.Fatalf("%s: sidebar does not mark the current page", p.path)
		}
	}
	if res, _ := e.get(t, "/nope"); res.StatusCode != http.StatusNotFound {
		t.Fatal("unknown page must 404")
	}
}
