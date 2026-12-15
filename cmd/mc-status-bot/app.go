package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"sync"
	"time"

	"mc-status-bot/internal/config"
	"mc-status-bot/internal/discord"
	"mc-status-bot/internal/minecraft/bedrock"
	"mc-status-bot/internal/minecraft/java"
	"mc-status-bot/internal/monitor"
	"mc-status-bot/internal/security"
	"mc-status-bot/internal/status"
	"mc-status-bot/internal/storage"
	"mc-status-bot/internal/web"
)

const (
	cleanupInterval     = time.Hour
	healthWriteInterval = 5 * time.Second
	summaryInterval     = 5 * time.Minute
	shutdownTimeout     = 20 * time.Second
	writerQueueSize     = 5000
)

// App wires everything together. One process, independent goroutines:
// pollers -> tracker (cache) -> {SQLite writer queue, Discord publisher queue}; Discord and web read the cache.
type App struct {
	cfg     *config.Config
	log     *slog.Logger
	version string
	commit  string

	tracker   *status.Tracker
	store     *storage.Store
	writer    *storage.Writer
	publisher *discord.Publisher
	health    *monitor.Health
	names     []discord.EditionName

	statsMu     sync.Mutex
	stats       map[status.Edition][2]int // [ok, failed] since the last summary
	lastSummary time.Time
	queryFails  int

	// gw replaces the real DiscordGo gateway in integration tests; nil means the real bot.
	gw gatewayRunner
}

type gatewayRunner interface {
	discord.Target
	Run(ctx context.Context) error
	Info() discord.GatewayInfo
}

type task struct {
	name string
	run  func(context.Context) error
}

func (a *App) Run(ctx context.Context) error {
	stopStorage, err := a.openStorage()
	if err != nil {
		return err
	}
	defer stopStorage()

	if err := a.initState(ctx); err != nil {
		return err
	}
	gw, err := a.newGateway()
	if err != nil {
		return err
	}
	a.publisher = a.newPublisher(gw)
	a.restorePendingEvents(ctx)

	// Monitoring first: it never depends on Discord or the web UI.
	tasks := a.pollerTasks()
	tasks = append(tasks,
		task{"discord-publisher", a.publisher.Run},
		task{"discord-gateway", gw.Run},
		task{"health-file", a.healthLoop},
		task{"db-cleanup", a.cleanupLoop},
	)
	if a.cfg.WebEnabled {
		srv, err := a.newWebServer(gw)
		if err != nil {
			return err
		}
		tasks = append(tasks, task{"web", func(c context.Context) error { return srv.Run(c, a.cfg.WebListenAddress) }})
	}

	a.supervise(ctx, tasks)
	return nil
}

// openStorage opens SQLite and starts the single writer. The returned function drains the
// writer and closes the database; it runs after every other task has stopped.
func (a *App) openStorage() (func(), error) {
	openCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	store, err := storage.Open(openCtx, a.cfg.DatabasePath, a.log)
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	a.store = store
	a.writer = storage.NewWriter(store, a.log, writerQueueSize)
	writerCtx, stopWriter := context.WithCancel(context.Background())
	go func() { _ = a.writer.Run(writerCtx) }()

	return func() {
		stopWriter()
		if !a.writer.Wait(10 * time.Second) {
			a.log.Warn("storage writer did not drain in time")
		}
		if err := store.Close(); err != nil {
			a.log.Warn("database close", "error", err)
		}
		_ = os.Remove(a.cfg.HealthFile)
		a.log.Info("shutdown complete")
	}, nil
}

func (a *App) initState(ctx context.Context) error {
	cfg := a.cfg
	persisted, err := a.store.LoadEditionStates(ctx)
	if err != nil {
		return fmt.Errorf("load state: %w", err)
	}
	a.tracker = status.NewTracker(status.TrackerConfig{
		FailureThreshold:     cfg.FailureThreshold,
		VersionDebounce:      cfg.VersionDebounce,
		PlayerAlertThreshold: cfg.PlayerAlertThreshold,
		AlertOnStartup:       cfg.AlertOnStartup,
		QueryMaxAge:          max(2*cfg.JavaQuery.Interval, cfg.StaleAfter),
	}, persisted, a.log)

	var healthNames []string
	for _, ep := range a.endpoints() {
		a.names = append(a.names, discord.EditionName{Edition: ep.edition, Name: ep.cfg.DisplayName, Address: ep.cfg.PublicAddress})
		healthNames = append(healthNames, string(ep.edition))
	}
	if cfg.JavaQuery.Enabled {
		healthNames = append(healthNames, "java_query")
	}
	a.health = monitor.NewHealth(healthNames, cfg.EffectiveHealthMaxAge())
	a.stats = map[status.Edition][2]int{}
	a.lastSummary = time.Now()
	return nil
}

func (a *App) newGateway() (gatewayRunner, error) {
	if a.gw != nil {
		return a.gw, nil
	}
	cfg := a.cfg
	cmds := &discord.CommandContext{
		Tracker:      a.tracker,
		Store:        a.store,
		Health:       a.health,
		Names:        a.names,
		StaleAfter:   cfg.StaleAfter,
		NamesLimit:   cfg.PlayerNamesLimit,
		Retention:    cfg.RetentionDays,
		PollInterval: cfg.MonitorInterval,
		Now:          time.Now,
	}
	return discord.NewBot(cfg.DiscordToken.Value(), cfg.DiscordGuildID, cfg.DiscordStatusChannelID,
		cfg.DiscordAlertChannelID, cmds, a.store, a.writer, a.log.With("component", "discord"))
}

func (a *App) newPublisher(target discord.Target) *discord.Publisher {
	cfg := a.cfg
	return discord.NewPublisher(discord.PublisherConfig{
		StatusEnabled:    cfg.DiscordStatusEnabled,
		AlertsEnabled:    cfg.DiscordAlertsEnabled,
		StatusChannelID:  cfg.DiscordStatusChannelID,
		MinEditInterval:  cfg.StatusMinEditInterval,
		PriorityInterval: cfg.StatusPriorityInterval,
		RefreshInterval:  cfg.StatusRefreshInterval,
		LatencyThreshold: cfg.LatencyChangeThreshold,
		StaleAfter:       cfg.StaleAfter,
		NamesLimit:       cfg.PlayerNamesLimit,
		PollInterval:     cfg.MonitorInterval,
		RetryMax:         cfg.DiscordRetryMax,
		ForbiddenRetry:   cfg.DiscordForbiddenRetry,
		AlertCooldown:    cfg.AlertCooldown,
		AlertBundle:      cfg.AlertBundle,
	}, target, a.store, a.writer, a.snapshots, a.names, time.Now, a.log.With("component", "publisher"))
}

func (a *App) newWebServer(gw gatewayRunner) (*web.Server, error) {
	cfg := a.cfg
	var auth *security.BasicAuth
	if cfg.WebAuthEnabled {
		var err error
		if auth, err = security.NewBasicAuth(cfg.WebAuthUsername, cfg.WebAuthPasswordHash.Value()); err != nil {
			return nil, fmt.Errorf("web auth: %w", err)
		}
	}
	// The public address is meant to be seen; the internal host only when WEB_SHOW_ADDRESSES is on.
	addrs := map[status.Edition]string{}
	for _, ep := range a.endpoints() {
		switch {
		case ep.cfg.PublicAddress != "":
			addrs[ep.edition] = ep.cfg.PublicAddress
		case cfg.WebShowAddresses:
			addrs[ep.edition] = fmt.Sprintf("%s:%d", ep.cfg.Host, ep.cfg.Port)
		}
	}
	return web.New(web.Deps{
		Tracker:        a.tracker,
		Store:          a.store,
		Health:         a.health,
		Names:          a.names,
		Addresses:      addrs,
		Gateway:        func() *discord.GatewayInfo { gi := gw.Info(); return &gi },
		StaleAfter:     cfg.StaleAfter,
		PollInterval:   cfg.MonitorInterval,
		BasePath:       cfg.WebBasePath,
		Version:        a.version,
		Commit:         a.commit,
		StorageDropped: a.writer.Dropped,
		Now:            time.Now,
		Log:            a.log.With("component", "web"),
	}, auth)
}

// supervise runs every task with restart-on-failure until ctx ends, then waits for them.
func (a *App) supervise(ctx context.Context, tasks []task) {
	var wg sync.WaitGroup
	for _, t := range tasks {
		wg.Go(func() { monitor.Supervise(ctx, a.log, t.name, t.run) })
	}
	a.log.Info("mc-status-bot started", "editions", len(a.names), "query", a.cfg.JavaQuery.Enabled, "web", a.cfg.WebEnabled)

	<-ctx.Done()
	a.log.Info("shutdown started")
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(shutdownTimeout):
		a.log.Warn("some tasks did not stop in time")
	}
}

type endpoint struct {
	edition status.Edition
	cfg     config.Endpoint
	check   func(ctx context.Context, host string, port uint16, timeout time.Duration) status.CheckResult
}

// endpoints returns the enabled editions in display order.
func (a *App) endpoints() []endpoint {
	var out []endpoint
	for _, ep := range []endpoint{
		{status.Java, a.cfg.Java, java.Status},
		{status.Bedrock, a.cfg.Bedrock, bedrock.Status},
	} {
		if ep.cfg.Enabled {
			out = append(out, ep)
		}
	}
	return out
}

func (a *App) pollerTasks() []task {
	cfg := a.cfg
	sem := make(chan struct{}, cfg.MaxConcurrentChecks)
	log := a.log.With("component", "monitor")
	var tasks []task

	for _, ep := range a.endpoints() {
		p := &monitor.Poller[status.CheckResult]{
			Name: string(ep.edition),
			Check: func(c context.Context) status.CheckResult {
				return ep.check(c, ep.cfg.Host, ep.cfg.Port, cfg.MonitorTimeout)
			},
			OnResult: a.onCheck,
			OnTimeout: func() status.CheckResult {
				return status.CheckResult{Edition: ep.edition, CheckedAt: time.Now().UTC(), Error: status.ErrTimeout}
			},
			Interval: cfg.MonitorInterval, Timeout: cfg.MonitorTimeout, JitterPct: cfg.MonitorJitterPct,
			MaxBackoff: cfg.MonitorMaxBackoff, Sem: sem, Health: a.health, Log: log,
		}
		tasks = append(tasks, task{"poller-" + string(ep.edition), p.Run})
	}

	if q := cfg.JavaQuery; q.Enabled {
		p := &monitor.Poller[status.QueryResult]{
			Name:     "java_query",
			Check:    func(c context.Context) status.QueryResult { return java.Query(c, q.Host, q.Port, cfg.MonitorTimeout) },
			OnResult: a.onQuery,
			OnTimeout: func() status.QueryResult {
				return status.QueryResult{CheckedAt: time.Now().UTC(), Error: status.ErrTimeout}
			},
			Interval: q.Interval, Timeout: cfg.MonitorTimeout, JitterPct: cfg.MonitorJitterPct,
			MaxBackoff: cfg.MonitorMaxBackoff, Sem: sem, Health: a.health, Log: log,
		}
		tasks = append(tasks, task{"poller-java-query", p.Run})
	}
	return tasks
}

func (a *App) snapshots() map[status.Edition]*status.ServerStatus {
	return map[status.Edition]*status.ServerStatus{
		status.Java:    a.tracker.Snapshot(status.Java),
		status.Bedrock: a.tracker.Snapshot(status.Bedrock),
	}
}

// onCheck runs on poller goroutines. No I/O: only queue submissions.
func (a *App) onCheck(r status.CheckResult) {
	out := a.tracker.Apply(r)
	a.writer.Submit(storage.SnapshotStmt(r, a.cfg.StorePlayerNames))
	if out.Persist != nil {
		a.writer.Submit(storage.EditionStateStmt(r.Edition, *out.Persist))
	}
	for _, ev := range out.Events {
		a.writer.Submit(storage.InsertEventStmt(ev))
		a.publisher.AddEvent(ev)
	}
	a.publisher.Notify()
	a.summarize(r)
}

func (a *App) onQuery(q status.QueryResult) {
	a.tracker.ApplyQuery(q)
	a.statsMu.Lock()
	defer a.statsMu.Unlock()
	if q.Success {
		if a.queryFails > 0 {
			a.log.Info("java query recovered")
		}
		a.queryFails = 0
	} else {
		a.queryFails++
		if a.queryFails == 1 || a.queryFails == 10 || a.queryFails%100 == 0 {
			a.log.Warn("java query failed (status ping unaffected)", "error", string(q.Error), "consecutive", a.queryFails)
		}
	}
	a.publisher.Notify()
}

// summarize logs a compact INFO line every few minutes instead of one line per poll.
func (a *App) summarize(r status.CheckResult) {
	a.statsMu.Lock()
	defer a.statsMu.Unlock()
	s := a.stats[r.Edition]
	if r.Success {
		s[0]++
	} else {
		s[1]++
	}
	a.stats[r.Edition] = s
	if time.Since(a.lastSummary) < summaryInterval {
		return
	}
	a.lastSummary = time.Now()
	var attrs []any
	for e, c := range a.stats {
		st := a.tracker.Snapshot(e)
		online := "unknown"
		if st != nil && st.Online() != nil {
			online = fmt.Sprint(*st.Online())
		}
		attrs = append(attrs, string(e)+"_ok", c[0], string(e)+"_fail", c[1], string(e)+"_online", online)
		if st != nil && st.LatencyMS() != nil {
			attrs = append(attrs, string(e)+"_latency_ms", int(*st.LatencyMS()))
		}
	}
	a.log.Info("monitor summary", attrs...)
	a.stats = map[status.Edition][2]int{}
}

func (a *App) restorePendingEvents(ctx context.Context) {
	cutoff := time.Now().Add(-a.cfg.AlertMaxAge)
	if err := a.store.ExpirePendingEvents(ctx, cutoff); err != nil {
		a.log.Warn("expire pending alerts failed", "error", err)
	}
	evs, err := a.store.PendingEvents(ctx, cutoff)
	if err != nil {
		a.log.Warn("load pending alerts failed", "error", err)
		return
	}
	for _, ev := range evs {
		a.publisher.AddEvent(ev)
	}
	if len(evs) > 0 {
		a.log.Info("restored undelivered alerts", "count", len(evs))
	}
}

func (a *App) healthLoop(ctx context.Context) error {
	t := time.NewTicker(healthWriteInterval)
	defer t.Stop()
	lastOK := true
	for {
		if err := a.health.WriteFile(a.cfg.HealthFile); err != nil {
			a.log.Warn("health file write failed", "error", err)
		}
		if ok, reason := a.health.Healthy(); ok != lastOK {
			if ok {
				a.log.Info("health restored")
			} else {
				a.log.Error("health degraded", "reason", reason)
			}
			lastOK = ok
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
		}
	}
}

func (a *App) cleanupLoop(ctx context.Context) error {
	t := time.NewTicker(cleanupInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
		}
		start := time.Now()
		n, err := a.store.Cleanup(ctx, a.cfg.RetentionDays)
		if err != nil {
			a.log.Warn("database cleanup failed", "error", err)
			continue
		}
		_ = a.store.ExpirePendingEvents(ctx, time.Now().Add(-a.cfg.AlertMaxAge))
		a.log.Info("database cleanup", "removed", n, "duration", time.Since(start).Round(time.Millisecond))
	}
}
