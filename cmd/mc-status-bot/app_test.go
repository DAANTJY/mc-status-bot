package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"

	"mc-status-bot/internal/config"
	"mc-status-bot/internal/discord"
	"mc-status-bot/internal/minecraft/mctest"
	"mc-status-bot/internal/security"
	"mc-status-bot/internal/status"
	"mc-status-bot/internal/storage"
)

const testToken = "MTIzNDU2Nzg5MDEyMzQ1Njc4OQ.GabcdE.abcdefghijklmnopqrstuvwxyz0123456"

// fakeGateway stands in for DiscordGo (no network). Thread-safe: the publisher runs on its own goroutine.
type fakeGateway struct {
	mu     sync.Mutex
	ready  bool
	sent   int
	edits  int
	alerts []string
	msgs   map[string]bool
}

func (g *fakeGateway) Ready() bool     { g.mu.Lock(); defer g.mu.Unlock(); return g.ready }
func (g *fakeGateway) setReady(v bool) { g.mu.Lock(); g.ready = v; g.mu.Unlock() }
func (g *fakeGateway) FetchStatusMessage(id string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.msgs[id] {
		return &discordgo.RESTError{Response: &http.Response{StatusCode: 404}, Message: &discordgo.APIErrorMessage{Code: discordgo.ErrCodeUnknownMessage}}
	}
	return nil
}
func (g *fakeGateway) SendStatus(discord.Message) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.sent++
	id := strconv.Itoa(5000 + g.sent)
	g.msgs[id] = true
	return id, nil
}
func (g *fakeGateway) EditStatus(string, discord.Message) error {
	g.mu.Lock()
	g.edits++
	g.mu.Unlock()
	return nil
}
func (g *fakeGateway) SendAlert(m discord.Message) error {
	g.mu.Lock()
	g.alerts = append(g.alerts, m.Text())
	g.mu.Unlock()
	return nil
}
func (g *fakeGateway) Run(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }
func (g *fakeGateway) Info() discord.GatewayInfo     { return discord.GatewayInfo{Connected: g.Ready()} }
func (g *fakeGateway) snapshot() (int, int, []string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.sent, g.edits, append([]string(nil), g.alerts...)
}

func freeAddr(t *testing.T) string {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().String()
}

func waitFor(t *testing.T, what string, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for: %s", what)
}

func getStatus(t *testing.T, base string) map[string]string {
	t.Helper()
	res, err := http.Get(base + "api/v1/status")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var sr struct {
		Servers []struct{ Edition, Availability string } `json:"servers"`
	}
	_ = json.NewDecoder(res.Body).Decode(&sr)
	out := map[string]string{}
	for _, s := range sr.Servers {
		out[s.Edition] = s.Availability
	}
	return out
}

// End-to-end: scenarios 1, 2, 4, 8, 9, 10, 13, 17 with real pollers, SQLite and web server.
func TestAppEndToEnd(t *testing.T) {
	javaSrv, err := mctest.NewJavaServer("1.21.4", 0, 20)
	if err != nil {
		t.Fatal(err)
	}
	bedrockSrv, err := mctest.NewBedrockServer("1.21.40", 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	defer bedrockSrv.Close()
	queryPort, closeQuery := mctest.SilentUDPPort() // Query never answers
	defer closeQuery()

	dir := t.TempDir()
	dbPath := filepath.Join(dir, "data", "mc-status-bot.sqlite3")
	webAddr := freeAddr(t)
	envMap := map[string]string{
		"DISCORD_TOKEN": testToken, "DISCORD_GUILD_ID": "111111111111111111", "DISCORD_STATUS_CHANNEL_ID": "222222222222222222",
		"JAVA_HOST": "127.0.0.1", "JAVA_PORT": fmt.Sprint(javaSrv.Port()),
		"JAVA_QUERY_ENABLED": "true", "JAVA_QUERY_PORT": fmt.Sprint(queryPort), "JAVA_QUERY_INTERVAL_SECONDS": "1",
		"BEDROCK_HOST": "127.0.0.1", "BEDROCK_PORT": fmt.Sprint(bedrockSrv.Port()),
		"MONITOR_MIN_INTERVAL_SECONDS": "1", "MONITOR_INTERVAL_SECONDS": "1", "MONITOR_TIMEOUT_SECONDS": "0.5",
		"MONITOR_MAX_BACKOFF_SECONDS": "2", "STALE_AFTER_SECONDS": "5",
		"DISCORD_ALERT_BUNDLE_SECONDS": "0", "DISCORD_STATUS_PRIORITY_MIN_INTERVAL_SECONDS": "1",
		"DATABASE_PATH": dbPath, "HEALTH_FILE": filepath.Join(dir, "health.json"),
		"WEB_LISTEN_ADDRESS": webAddr, "LOG_LEVEL": "DEBUG",
	}
	cfg, err := config.LoadFrom(func(k string) (string, bool) { v, ok := envMap[k]; return v, ok })
	if err != nil {
		t.Fatal(err)
	}
	security.RegisterSecret(testToken)
	var logBuf syncBuffer
	gw := &fakeGateway{msgs: map[string]bool{}} // Discord starts OFFLINE
	app := &App{cfg: cfg, log: security.NewLogger(&logBuf, -4), version: "test", commit: "t", gw: gw}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- app.Run(ctx) }()
	base := "http://" + webAddr + "/"

	// Scenarios 1, 2, 9: zero players + Discord offline -> both editions keep being polled.
	waitFor(t, "polling while discord offline", 8*time.Second, func() bool {
		return javaSrv.Requests.Load() >= 3 && bedrockSrv.Requests.Load() >= 3
	})
	if s, _, _ := gw.snapshot(); s != 0 {
		t.Fatal("no Discord calls expected while offline")
	}
	// Scenario 8: Query fails, Java status works -> Java online.
	waitFor(t, "java online via web api", 5*time.Second, func() bool { return getStatus(t, base)["java"] == "online" })

	// Discord comes back: exactly one status message.
	gw.setReady(true)
	waitFor(t, "status message", 8*time.Second, func() bool { s, _, _ := gw.snapshot(); return s == 1 })

	// Scenarios 4 and 10: Java goes offline -> one alert; web still answers and shows offline.
	javaSrv.Close()
	waitFor(t, "offline alert", 10*time.Second, func() bool { _, _, a := gw.snapshot(); return len(a) == 1 })
	time.Sleep(3 * time.Second) // more failing polls must not produce more alerts
	if _, _, a := gw.snapshot(); len(a) != 1 || !strings.Contains(a[0], "offline") {
		t.Fatalf("alerts = %v", a)
	}
	if st := getStatus(t, base); st["java"] != "offline" || st["bedrock"] != "online" {
		t.Fatalf("web status = %v", st)
	}
	if res, err := http.Get(base + "healthz"); err != nil || res.StatusCode != 200 {
		t.Fatal("container must stay healthy while Minecraft is offline")
	}

	// Scenario 17: SIGTERM-equivalent -> graceful shutdown.
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("shutdown hung")
	}

	// Scenario 13 + 17: data survives, SQLite is consistent.
	store, err := storage.Open(context.Background(), dbPath, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if !store.IntegrityOK(context.Background()) {
		t.Fatal("sqlite integrity check failed after shutdown")
	}
	if id, ok, _ := store.KVGet(context.Background(), "status_message:222222222222222222"); !ok || id != "5001" {
		t.Fatalf("status message id not persisted: %q", id)
	}
	if n, _ := store.CountSnapshots(context.Background(), status.Bedrock); n < 5 {
		t.Fatalf("bedrock history too small: %d", n)
	}
	evs, _ := store.RecentEvents(context.Background(), status.Java, nil, 10)
	if len(evs) != 1 || evs[0].Kind != status.EventWentOffline {
		t.Fatalf("events = %+v", evs)
	}
	// Scenario 18 (logs): the token never appears in logs.
	logs := logBuf.String()
	if strings.Contains(logs, testToken) {
		t.Fatal("token leaked into logs")
	}
	if !strings.Contains(logs, "shutdown complete") || !strings.Contains(logs, "java query failed") {
		t.Fatal("expected lifecycle and query-failure log lines")
	}
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}
func (s *syncBuffer) String() string { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

func TestHashPasswordCommand(t *testing.T) {
	var out bytes.Buffer
	if code := hashPassword(strings.NewReader("a sufficiently long password\n"), &out); code != 0 {
		t.Fatal("hash-password failed")
	}
	if _, err := security.NewBasicAuth("admin", strings.TrimSpace(out.String())); err != nil {
		t.Fatal(err)
	}
}
