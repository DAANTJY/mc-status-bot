package discord

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"mc-status-bot/internal/status"
	"mc-status-bot/internal/storage"
)

// Target is everything the publisher needs from Discord (faked in tests).
type Target interface {
	Ready() bool
	FetchStatusMessage(id string) error
	SendStatus(m Message) (string, error)
	EditStatus(id string, m Message) error
	SendAlert(m Message) error
}

type PublisherConfig struct {
	StatusEnabled    bool
	AlertsEnabled    bool
	StatusChannelID  string
	MinEditInterval  time.Duration
	PriorityInterval time.Duration
	RefreshInterval  time.Duration
	LatencyThreshold time.Duration
	StaleAfter       time.Duration
	NamesLimit       int
	PollInterval     time.Duration
	RetryMax         time.Duration
	ForbiddenRetry   time.Duration
	AlertCooldown    time.Duration
	AlertBundle      time.Duration
}

// KVStore is the read side the publisher needs (message ID / fingerprint persistence).
type KVStore interface {
	KVGet(ctx context.Context, key string) (string, bool, error)
}

// Submitter queues writes (storage.Writer).
type Submitter interface{ Submit(storage.Statement) }

// Publisher is the only goroutine that sends Discord output. Rules:
//   - no edit when the visible fingerprint is unchanged;
//   - min spacing between edits (default 30s), shorter for online/offline transitions;
//   - the newest state always wins (rendered at send time, no queue of stale edits);
//   - 429 -> wait RetryAfter; 5xx/network -> bounded backoff with jitter;
//     403 -> stop and wait long; 404 on the status message -> verify, then recreate once.
type Publisher struct {
	cfg      PublisherConfig
	target   Target
	kv       KVStore
	writer   Submitter
	statuses func() map[status.Edition]*status.ServerStatus
	names    []EditionName
	now      func() time.Time
	log      *slog.Logger

	mu        sync.Mutex // guards coalescer (events arrive from poller goroutines)
	coalescer *Coalescer
	wake      chan struct{}

	backoff         Backoff
	blockedUntil    time.Time
	messageID       string
	loaded          bool
	verified        bool
	lastFP          string
	lastView        *StatusView
	lastEdit        time.Time
	lastRefresh     time.Time
	recreates       []time.Time
	forbiddenLogged bool
	noIcons         bool // Discord refused file uploads: send cards without server icons
	wasReady        bool
}

func NewPublisher(cfg PublisherConfig, target Target, kv KVStore, writer Submitter,
	statuses func() map[status.Edition]*status.ServerStatus, names []EditionName,
	now func() time.Time, log *slog.Logger) *Publisher {
	return &Publisher{
		cfg:       cfg,
		target:    target,
		kv:        kv,
		writer:    writer,
		statuses:  statuses,
		names:     names,
		now:       now,
		log:       log,
		coalescer: NewCoalescer(cfg.AlertCooldown, cfg.AlertBundle),
		wake:      make(chan struct{}, 1),
		backoff:   Backoff{Base: 2 * time.Second, Cap: cfg.RetryMax},
	}
}

// Notify is called after every Minecraft check. Never blocks, never does I/O.
func (p *Publisher) Notify() {
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

// AddEvent queues an alert (coalesced). Never blocks.
func (p *Publisher) AddEvent(ev status.Event) {
	if !p.cfg.AlertsEnabled {
		p.writer.Submit(storage.EventDeliveryStmt(ev.ID, "disabled"))
		return
	}
	p.mu.Lock()
	p.coalescer.Add(ev, p.now())
	p.mu.Unlock()
	p.Notify()
}

func (p *Publisher) kvMessageKey() string { return "status_message:" + p.cfg.StatusChannelID }
func (p *Publisher) kvFPKey() string      { return "status_fp:" + p.cfg.StatusChannelID }

// Run processes Discord output until ctx is cancelled.
func (p *Publisher) Run(ctx context.Context) error {
	p.log.Info("discord publisher started")
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	for {
		delay, has := p.Step(ctx)
		if has && delay <= 0 {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			continue
		}
		if !has {
			delay = time.Hour
		}
		timer.Reset(delay)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-p.wake:
		case <-timer.C:
		}
	}
}

// Step does at most one unit of Discord work and returns how long until work may be due again
// (has=false: only when notified).
func (p *Publisher) Step(ctx context.Context) (time.Duration, bool) {
	now := p.now()
	if now.Before(p.blockedUntil) {
		return p.blockedUntil.Sub(now), true
	}
	if !p.target.Ready() {
		if p.wasReady {
			p.log.Warn("discord not ready; output paused, monitoring continues")
			p.wasReady = false
		}
		return 5 * time.Second, true
	}
	if !p.wasReady {
		p.log.Info("discord ready; output active")
		p.wasReady = true
	}

	// Alerts go first, then the status message.
	p.mu.Lock()
	due := p.coalescer.PopDue(now)
	p.mu.Unlock()
	for _, id := range due.Dropped {
		p.writer.Submit(storage.EventDeliveryStmt(id, "suppressed"))
	}
	if len(due.Dropped) > 0 {
		p.log.Info("alerts coalesced", "dropped", len(due.Dropped))
	}
	if len(due.Send) > 0 {
		return p.sendAlerts(due.Send, now), true
	}

	var delay time.Duration
	has := false
	if p.cfg.StatusEnabled {
		delay, has = p.statusStep(ctx, now)
		if has && delay <= 0 {
			return 0, true
		}
	}
	p.mu.Lock()
	ad, aok := p.coalescer.NextDue(now)
	p.mu.Unlock()
	if aok && (!has || ad < delay) {
		return ad, true
	}
	return delay, has
}

func (p *Publisher) untilUnblocked() time.Duration { return max(0, p.blockedUntil.Sub(p.now())) }

func (p *Publisher) sendAlerts(evs []status.Event, now time.Time) time.Duration {
	if err := p.target.SendAlert(AlertMessage(evs, p.names)); err != nil {
		p.mu.Lock()
		p.coalescer.Requeue(evs, now)
		p.mu.Unlock()
		p.handleError(err, "send_alert")
		return p.untilUnblocked()
	}
	p.backoff.Reset()
	p.mu.Lock()
	p.coalescer.MarkSent(evs, now)
	p.mu.Unlock()
	kinds := make([]string, len(evs))
	for i, ev := range evs {
		p.writer.Submit(storage.EventDeliveryStmt(ev.ID, "delivered"))
		kinds[i] = string(ev.Kind)
	}
	p.log.Info("alert sent", "events", len(evs), "kinds", kinds)
	return 0
}
