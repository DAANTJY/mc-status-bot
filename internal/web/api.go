package web

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"runtime"
	"strconv"
	"time"

	"mc-status-bot/internal/discord"
	"mc-status-bot/internal/status"
	"mc-status-bot/internal/storage"
)

type ErrorInfo struct {
	Category string `json:"category"`
	Message  string `json:"message"`
}

type ServerView struct {
	Edition             string     `json:"edition"`
	Name                string     `json:"name"`
	Address             *string    `json:"address"`
	Availability        string     `json:"availability"`
	Online              *bool      `json:"online"`
	Version             string     `json:"version"`
	Protocol            int64      `json:"protocol"`
	MOTD                string     `json:"motd"`
	PlayersOnline       *int       `json:"players_online"`
	PlayersMax          *int       `json:"players_max"`
	PlayerNames         []string   `json:"player_names"`
	PlayerNamesSource   string     `json:"player_names_source"`
	PlayerNamesComplete bool       `json:"player_names_complete"`
	LatencyMS           *float64   `json:"latency_ms"`
	CheckedAt           *time.Time `json:"checked_at"`
	AgeSeconds          *float64   `json:"age_seconds"`
	LastSuccessAt       *time.Time `json:"last_success_at"`
	StatusSince         *time.Time `json:"status_since"`
	Error               *ErrorInfo `json:"error"`
}

type BotView struct {
	Healthy             bool                 `json:"healthy"`
	HealthReason        string               `json:"health_reason"`
	StartedAt           time.Time            `json:"started_at"`
	UptimeSeconds       int64                `json:"uptime_seconds"`
	Version             string               `json:"version"`
	Commit              string               `json:"commit"`
	GoVersion           string               `json:"go_version"`
	LastSuccessfulCheck *time.Time           `json:"last_successful_check"`
	Discord             *discord.GatewayInfo `json:"discord"`
}

type SystemView struct {
	HeapAllocBytes uint64     `json:"heap_alloc_bytes"`
	HeapSysBytes   uint64     `json:"heap_sys_bytes"`
	Goroutines     int        `json:"goroutines"`
	DBSizeBytes    int64      `json:"db_size_bytes"`
	DBLastWrite    *time.Time `json:"db_last_write"`
	StorageDropped int64      `json:"storage_dropped_writes"`
}

type StatusResponse struct {
	GeneratedAt time.Time    `json:"generated_at"`
	Bot         BotView      `json:"bot"`
	Servers     []ServerView `json:"servers"`
	System      SystemView   `json:"system"`
}

type StatsResponse struct {
	Range       string          `json:"range"`
	Since       time.Time       `json:"since"`
	GeneratedAt time.Time       `json:"generated_at"`
	Note        string          `json:"note"`
	Editions    []storage.Stats `json:"editions"`
}

type EventsResponse struct {
	Limit  int            `json:"limit"`
	Events []status.Event `json:"events"`
}

func (s *Server) statusData() StatusResponse {
	now := s.d.Now()
	ok, reason := s.d.Health.Healthy()
	started := s.d.Health.Started()
	resp := StatusResponse{
		GeneratedAt: now.UTC(),
		Bot: BotView{Healthy: ok, HealthReason: reason, StartedAt: started.UTC(),
			UptimeSeconds: int64(time.Since(started).Seconds()), Version: s.d.Version, Commit: s.d.Commit, GoVersion: goVersion},
		Servers: []ServerView{},
	}
	if s.d.Gateway != nil {
		resp.Bot.Discord = s.d.Gateway()
	}
	for _, n := range s.d.Names {
		sv := ServerView{Edition: string(n.Edition), Name: n.Name, Availability: string(status.AvailUnknown), PlayerNames: []string{}}
		if a, ok := s.d.Addresses[n.Edition]; ok {
			sv.Address = &a
		}
		if st := s.d.Tracker.Snapshot(n.Edition); st != nil {
			avail := st.Availability(now, s.d.StaleAfter)
			sv.Availability = string(avail)
			sv.Online = st.Online()
			sv.Version, sv.Protocol, sv.MOTD = st.Version, st.Protocol, st.MOTD
			sv.PlayersOnline, sv.PlayersMax = st.PlayersOnline, st.PlayersMax
			sv.PlayerNames = st.PlayerNames
			sv.PlayerNamesSource, sv.PlayerNamesComplete = st.PlayerNamesSource, st.PlayerNamesComplete
			sv.LatencyMS = st.LatencyMS()
			ca := st.CheckedAt
			sv.CheckedAt = &ca
			age := math.Round(now.Sub(st.CheckedAt).Seconds()*10) / 10
			sv.AgeSeconds = &age
			sv.LastSuccessAt, sv.StatusSince = st.LastSuccessAt, st.StatusSince
			if st.Error != status.ErrNone {
				sv.Error = &ErrorInfo{Category: string(st.Error), Message: st.Error.Describe()}
			}
			if avail != status.AvailOnline { // only show live numbers for a fresh, online measurement
				sv.PlayersOnline, sv.PlayersMax, sv.LatencyMS, sv.PlayerNames = nil, nil, nil, []string{}
			}
			if st.LastSuccessAt != nil && (resp.Bot.LastSuccessfulCheck == nil || st.LastSuccessAt.After(*resp.Bot.LastSuccessfulCheck)) {
				t := *st.LastSuccessAt
				resp.Bot.LastSuccessfulCheck = &t
			}
		}
		resp.Servers = append(resp.Servers, sv)
	}
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	resp.System = SystemView{HeapAllocBytes: ms.HeapAlloc, HeapSysBytes: ms.HeapSys, Goroutines: runtime.NumGoroutine(),
		DBSizeBytes: s.d.Store.SizeBytes(), DBLastWrite: s.d.Store.LastWrite()}
	if s.d.StorageDropped != nil {
		resp.System.StorageDropped = s.d.StorageDropped()
	}
	return resp
}

var statRanges = map[string]time.Duration{"24h": 24 * time.Hour, "7d": 7 * 24 * time.Hour}

func (s *Server) statsData(ctx context.Context, rng string) (StatsResponse, error) {
	d := statRanges[rng]
	since := s.d.Now().Add(-d).UTC()
	resp := StatsResponse{Range: rng, Since: since, GeneratedAt: s.d.Now().UTC(), Editions: []storage.Stats{},
		Note: "Availability and uptime are estimates from polling samples, not exact process uptime."}
	for _, n := range s.d.Names {
		st, err := s.d.Store.ComputeStats(ctx, n.Edition, rng, since, storage.GapTolerance(s.d.PollInterval))
		if err != nil {
			return resp, err
		}
		resp.Editions = append(resp.Editions, st)
	}
	return resp, nil
}

func (s *Server) healthz(w http.ResponseWriter, _ *http.Request) {
	ok, _ := s.d.Health.Healthy()
	if !ok {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "unhealthy"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) apiStatus(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.statusData())
}

func (s *Server) apiStats(w http.ResponseWriter, r *http.Request) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "malformed query string")
		return
	}
	rng := q.Get("range")
	if rng == "" {
		rng = "24h"
	}
	if _, ok := statRanges[rng]; !ok {
		writeJSONError(w, http.StatusBadRequest, "range must be one of: 24h, 7d")
		return
	}
	resp, err := s.statsData(r.Context(), rng)
	if err != nil {
		s.d.Log.Error("stats query failed", "error", err)
		writeJSONError(w, http.StatusInternalServerError, "statistics temporarily unavailable")
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

const (
	defaultEventLimit = 50
	maxEventLimit     = 200
)

func (s *Server) apiEvents(w http.ResponseWriter, r *http.Request) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "malformed query string")
		return
	}
	limit := defaultEventLimit
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > maxEventLimit {
			writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("limit must be an integer between 1 and %d", maxEventLimit))
			return
		}
		limit = n
	}
	var ed status.Edition
	if v := q.Get("edition"); v != "" {
		ed = status.Edition(v)
		if !ed.Valid() {
			writeJSONError(w, http.StatusBadRequest, "edition must be java or bedrock")
			return
		}
	}
	evs, err := s.d.Store.RecentEvents(r.Context(), ed, nil, limit)
	if err != nil {
		s.d.Log.Error("events query failed", "error", err)
		writeJSONError(w, http.StatusInternalServerError, "events temporarily unavailable")
		return
	}
	if evs == nil {
		evs = []status.Event{}
	}
	writeJSON(w, http.StatusOK, EventsResponse{Limit: limit, Events: evs})
}
