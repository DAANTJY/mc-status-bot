package status

import (
	"fmt"
	"log/slog"
	"strconv"
	"sync"
	"time"
)

// TrackerConfig controls failure policy, debounce and optional alerts.
type TrackerConfig struct {
	FailureThreshold     int
	VersionDebounce      int
	PlayerAlertThreshold int
	AlertOnStartup       bool
	QueryMaxAge          time.Duration
}

type editionRuntime struct {
	state            Reachability
	version          string
	versionSeen      bool
	statusSince      *time.Time
	lastSuccessAt    *time.Time
	failures         int
	firstObservation bool
	persisted        *Persisted
	pendingVersion   string
	pendingCount     int
	playerAlertArmed bool
	lastSuccess      *CheckResult
	latest           *ServerStatus
	query            *QueryResult
	seq              int
}

// Outcome of applying one check result.
type Outcome struct {
	Status  ServerStatus
	Events  []Event
	Persist *Persisted // non-nil when the persisted state must be written
}

// Tracker detects transitions and caches the latest status. Safe for concurrent use:
// pollers write, Discord/web read.
type Tracker struct {
	mu  sync.RWMutex
	cfg TrackerConfig
	rt  map[Edition]*editionRuntime
	log *slog.Logger
}

func NewTracker(cfg TrackerConfig, persisted map[Edition]Persisted, log *slog.Logger) *Tracker {
	t := &Tracker{cfg: cfg, rt: map[Edition]*editionRuntime{}, log: log}
	for _, e := range []Edition{Java, Bedrock} {
		r := &editionRuntime{firstObservation: true, playerAlertArmed: true}
		if p, ok := persisted[e]; ok {
			pc := p
			r.persisted = &pc
			r.version = p.Version
			r.lastSuccessAt = p.LastSuccessAt
		}
		t.rt[e] = r
	}
	return t
}

// Snapshot returns a copy of the latest status (nil if no check has completed yet).
func (t *Tracker) Snapshot(e Edition) *ServerStatus {
	t.mu.RLock()
	defer t.mu.RUnlock()
	r, ok := t.rt[e]
	if !ok || r.latest == nil {
		return nil
	}
	cp := *r.latest
	cp.PlayerNames = append([]string(nil), r.latest.PlayerNames...)
	return &cp
}

func (t *Tracker) ApplyQuery(q QueryResult) {
	t.mu.Lock()
	defer t.mu.Unlock()
	r := t.rt[Java]
	if q.Success {
		qc := q
		r.query = &qc
	}
	// A failed Query never changes Java online state.
	if r.latest != nil {
		s := t.withNames(r, *r.latest)
		r.latest = &s
	}
}

func (t *Tracker) Apply(res CheckResult) Outcome {
	t.mu.Lock()
	defer t.mu.Unlock()
	r := t.rt[res.Edition]
	at := res.CheckedAt
	var events []Event
	persist := false
	prev := r.state
	startup := r.firstObservation
	r.firstObservation = false

	next := prev
	if res.Success {
		r.failures = 0
		a := at
		r.lastSuccessAt = &a
		rc := res
		r.lastSuccess = &rc
		next = Up
	} else {
		r.failures++
		if r.failures >= t.cfg.FailureThreshold {
			next = Down
		} // below threshold: keep previous state (tolerate a single blip)
	}

	if next != prev && next != Unknown {
		r.state = next
		persist = true
		if startup || prev == Unknown {
			// Baseline: no backlog of alerts. Optionally one alert if state differs from before restart.
			if r.persisted != nil && r.persisted.State == next && r.persisted.StatusSince != nil {
				r.statusSince = r.persisted.StatusSince
			} else {
				a := at
				r.statusSince = &a
				if t.cfg.AlertOnStartup && r.persisted != nil && r.persisted.State != Unknown && r.persisted.State != next {
					events = append(events, t.transitionEvent(r, res, next, true))
				}
			}
			t.log.Info("baseline established", "edition", res.Edition, "online", next == Up)
		} else {
			a := at
			r.statusSince = &a
			events = append(events, t.transitionEvent(r, res, next, false))
			t.log.Warn("status transition", "edition", res.Edition, "online", next == Up,
				"failures", r.failures, "error", string(res.Error))
		}
	}

	if res.Success {
		if ev := t.trackVersion(r, res, at); ev != nil {
			events = append(events, *ev)
			persist = true
		}
		if ev := t.trackPlayers(r, res, at); ev != nil {
			events = append(events, *ev)
		}
	}

	st := t.build(r, res)
	r.latest = &st
	out := Outcome{Status: st, Events: events}
	if persist {
		out.Persist = &Persisted{State: r.state, Version: r.version, StatusSince: r.statusSince, LastSuccessAt: r.lastSuccessAt}
	}
	return out
}

func (t *Tracker) newEvent(r *editionRuntime, e Edition, kind EventKind, at time.Time, details map[string]string) Event {
	r.seq++
	return Event{
		ID:        fmt.Sprintf("%s:%s:%d:%d", e, kind, at.UnixMilli(), r.seq),
		Edition:   e,
		Kind:      kind,
		CreatedAt: at,
		Details:   details,
	}
}

func (t *Tracker) transitionEvent(r *editionRuntime, res CheckResult, s Reachability, startup bool) Event {
	d := map[string]string{}
	if startup {
		d["detected_at_startup"] = "true"
	}
	kind := EventCameOnline
	if s == Down {
		kind = EventWentOffline
		d["failures"] = strconv.Itoa(r.failures)
		d["error"] = string(res.Error)
	} else {
		d["version"] = res.Version
		if res.PlayersOnline != nil && res.PlayersMax != nil {
			d["players"] = fmt.Sprintf("%d/%d", *res.PlayersOnline, *res.PlayersMax)
		}
	}
	return t.newEvent(r, res.Edition, kind, res.CheckedAt, d)
}

func (t *Tracker) trackVersion(r *editionRuntime, res CheckResult, at time.Time) *Event {
	v := res.Version
	if v == "" {
		return nil
	}
	firstSeen := !r.versionSeen
	r.versionSeen = true
	if r.version == "" || (firstSeen && !t.cfg.AlertOnStartup) {
		if r.version != "" && r.version != v {
			t.log.Info("version differs from persisted state; adopting silently", "edition", res.Edition, "old", r.version, "new", v)
		}
		r.version = v
		r.pendingVersion, r.pendingCount = "", 0
		return nil
	}
	if v == r.version {
		r.pendingVersion, r.pendingCount = "", 0
		return nil
	}
	if v != r.pendingVersion {
		r.pendingVersion, r.pendingCount = v, 0
	}
	r.pendingCount++
	if r.pendingCount < t.cfg.VersionDebounce {
		return nil
	}
	old := r.version
	r.version = v
	r.pendingVersion, r.pendingCount = "", 0
	t.log.Warn("version change", "edition", res.Edition, "old", old, "new", v)
	ev := t.newEvent(r, res.Edition, EventVersionChanged, at, map[string]string{"old": old, "new": v})
	return &ev
}

func (t *Tracker) trackPlayers(r *editionRuntime, res CheckResult, at time.Time) *Event {
	th := t.cfg.PlayerAlertThreshold
	if th <= 0 || res.PlayersOnline == nil {
		return nil
	}
	n := *res.PlayersOnline
	if n >= th && r.playerAlertArmed {
		r.playerAlertArmed = false
		ev := t.newEvent(r, res.Edition, EventPlayerThreshold, at,
			map[string]string{"players": strconv.Itoa(n), "threshold": strconv.Itoa(th)})
		return &ev
	}
	if n < th {
		r.playerAlertArmed = true
	}
	return nil
}

func (t *Tracker) build(r *editionRuntime, res CheckResult) ServerStatus {
	st := ServerStatus{
		Edition:       res.Edition,
		CheckedAt:     res.CheckedAt,
		State:         r.state,
		Version:       r.version,
		LastSuccessAt: r.lastSuccessAt,
		StatusSince:   r.statusSince,
		PlayerNames:   []string{},
	}
	if !res.Success {
		st.Error = res.Error
	}
	// While still "online" during tolerated failures, show the last good data.
	data := r.lastSuccess
	if res.Success {
		data = &res
	}
	if data != nil && (res.Success || r.state == Up) {
		if data.Version != "" {
			st.Version = data.Version
		}
		st.Protocol = data.Protocol
		st.MOTD = data.MOTD
		st.MOTDFormatted = data.MOTDFormatted
		st.Favicon = data.Favicon
		st.PlayersOnline = data.PlayersOnline
		st.PlayersMax = data.PlayersMax
		if len(data.PlayerNames) > 0 {
			st.PlayerNames = append([]string(nil), data.PlayerNames...)
			st.PlayerNamesSource = "sample"
		}
	}
	if res.Success {
		st.Latency = res.Latency
	}
	return t.withNames(r, st)
}

// withNames prefers a fresh Query player list (complete) over the status-ping sample (partial).
func (t *Tracker) withNames(r *editionRuntime, st ServerStatus) ServerStatus {
	q := r.query
	if st.Edition != Java || q == nil || st.State != Up || st.CheckedAt.Sub(q.CheckedAt) > t.cfg.QueryMaxAge {
		return st
	}
	st.PlayerNames = append([]string(nil), q.PlayerNames...)
	st.PlayerNamesSource = "query"
	st.PlayerNamesComplete = true
	return st
}
