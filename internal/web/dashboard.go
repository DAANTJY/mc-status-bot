package web

import (
	"fmt"
	"html/template"
	"math"
	"net/http"
	"strconv"
	"time"

	"mc-status-bot/internal/discord"
	"mc-status-bot/internal/status"
	"mc-status-bot/internal/storage"
)

type dashboardData struct {
	BasePath string
	AssetVer string
	Status   StatusResponse
	Stats24  StatsResponse
	Stats7d  StatsResponse
	Activity []status.Event // all event kinds, newest first (activity page only)
	Errors   []storage.CheckError
	Names    map[status.Edition]string
	Interval time.Duration
	KPI      kpis
	Lang     lang
	Page     string // which sidebar page is rendered: pageDashboard, pageStats or pageActivity
}

const (
	pageDashboard = "dashboard"
	pageStats     = "stats"
	pageActivity  = "activity"
)

// page returns the handler for one sidebar page. All pages share one template and only read the cache and SQLite.
func (s *Server) page(name string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) { s.render(w, r, name) }
}

func (s *Server) render(w http.ResponseWriter, r *http.Request, page string) {
	ctx := r.Context()
	l := pickLang(w, r, s.d.BasePath)
	data := dashboardData{BasePath: s.d.BasePath, AssetVer: assetVersion, Lang: l, Status: s.statusData(), Names: discord.NameMap(s.d.Names),
		Interval: s.d.PollInterval, Page: page}
	var err error
	if data.Stats24, err = s.statsData(ctx, "24h"); err == nil {
		data.Stats7d, err = s.statsData(ctx, "7d")
	}
	if err == nil && page == pageActivity {
		data.Activity, err = s.d.Store.RecentEvents(ctx, "", nil, 50)
		if err == nil {
			data.Errors, err = s.d.Store.RecentErrors(ctx, 50)
		}
	}
	data.KPI = computeKPIs(data.Status.Servers, data.Stats24, data.Stats7d)
	if err != nil {
		s.d.Log.Error("dashboard data failed", "error", err)
		http.Error(w, l.t("Dashboard temporarily unavailable."), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if err := s.tmpl[l].ExecuteTemplate(w, "dashboard.html", data); err != nil {
		s.d.Log.Error("template render failed", "error", err)
	}
}

var funcs = template.FuncMap{
	// gauge clamps a percentage to 0..100 for an SVG arc (pathLength=100); nil means 0.
	"gauge": func(p *float64) string {
		if p == nil {
			return "0"
		}
		return strconv.FormatFloat(min(max(*p, 0), 100), 'f', 1, 64)
	},
	"since": func(t *time.Time) string {
		if t == nil {
			return "—"
		}
		return humanDuration(time.Since(*t))
	},
	"iso": func(t any) string {
		switch v := t.(type) {
		case time.Time:
			if v.IsZero() {
				return ""
			}
			return v.UTC().Format(time.RFC3339)
		case *time.Time:
			if v == nil || v.IsZero() {
				return ""
			}
			return v.UTC().Format(time.RFC3339)
		}
		return ""
	},
	"pct": func(p *float64) string {
		if p == nil {
			return "Onvoldoende gegevens"
		}
		return fmt.Sprintf("%.2f%%", math.Floor(*p*100)/100)
	},
	"ms": func(p *float64) string {
		if p == nil {
			return "—"
		}
		return fmt.Sprintf("%.0f ms", *p)
	},
	"dur": func(sec any) string {
		var d time.Duration
		switch v := sec.(type) {
		case int64:
			d = time.Duration(v) * time.Second
		case *int64:
			if v == nil {
				return "Onvoldoende gegevens"
			}
			d = time.Duration(*v) * time.Second
		case *float64:
			if v == nil {
				return "—"
			}
			d = time.Duration(*v * float64(time.Second))
		}
		return humanDuration(d)
	},
	"bytes": func(n any) string {
		var v float64
		switch x := n.(type) {
		case int64:
			v = float64(x)
		case uint64:
			v = float64(x)
		}
		units := []string{"B", "KiB", "MiB", "GiB"}
		i := 0
		for v >= 1024 && i < len(units)-1 {
			v /= 1024
			i++
		}
		return fmt.Sprintf("%.1f %s", v, units[i])
	},
	"players": func(sv ServerView) string {
		if sv.PlayersOnline == nil {
			return "—"
		}
		if sv.PlayersMax == nil {
			return fmt.Sprintf("%d / ?", *sv.PlayersOnline)
		}
		return fmt.Sprintf("%d / %d", *sv.PlayersOnline, *sv.PlayersMax)
	},
	"availLabel": func(a string) string {
		switch status.Availability(a) {
		case status.AvailOnline:
			return "Online"
		case status.AvailOffline:
			return "Offline"
		case status.AvailStale:
			return "Stale"
		}
		return "Unknown"
	},
	"eventLabel": func(k status.EventKind) string {
		switch k {
		case status.EventWentOffline:
			return "Offline"
		case status.EventCameOnline:
			return "Online"
		case status.EventVersionChanged:
			return "Version changed"
		case status.EventPlayerThreshold:
			return "Player threshold"
		}
		return string(k)
	},
	"edName": func(names map[status.Edition]string, e status.Edition) string {
		if n, ok := names[e]; ok {
			return n
		}
		return string(e)
	},
}

func humanDuration(d time.Duration) string {
	if d < time.Minute {
		return fmt.Sprintf("%ds", int(d.Seconds()))
	}
	days := int(d.Hours()) / 24
	h := int(d.Hours()) % 24
	m := int(d.Minutes()) % 60
	switch {
	case days > 0:
		return fmt.Sprintf("%dd %dh %dm", days, h, m)
	case h > 0:
		return fmt.Sprintf("%dh %dm", h, m)
	}
	return fmt.Sprintf("%dm", m)
}

// kpis are the headline numbers at the top of the dashboard, derived from the cache and stats.
type kpis struct {
	Players    *int
	Online     int
	Total      int
	LatencyMS  *float64
	Avail24    *float64
	PlayersMax *int
	Occupancy  *float64 // players / slots of online servers, percent
	Avail7d    *float64
}

func computeKPIs(servers []ServerView, s24, s7 StatsResponse) kpis {
	k := kpis{Total: len(servers)}
	var latSum float64
	var latN int
	for _, sv := range servers {
		if sv.Availability != string(status.AvailOnline) {
			continue
		}
		k.Online++
		if sv.PlayersOnline != nil {
			k.Players = new(*sv.PlayersOnline + deref(k.Players))
		}
		if sv.PlayersMax != nil {
			k.PlayersMax = new(*sv.PlayersMax + deref(k.PlayersMax))
		}
		if sv.LatencyMS != nil {
			latSum += *sv.LatencyMS
			latN++
		}
	}
	if latN > 0 {
		k.LatencyMS = new(latSum / float64(latN))
	}
	k.Avail24 = meanAvail(s24)
	k.Avail7d = meanAvail(s7)
	if k.Players != nil && k.PlayersMax != nil && *k.PlayersMax > 0 {
		k.Occupancy = new(float64(*k.Players) * 100 / float64(*k.PlayersMax))
	}
	return k
}

// meanAvail averages the per-edition availability of a stats range; nil when no edition has data.
func meanAvail(st StatsResponse) *float64 {
	var sum float64
	var n int
	for _, e := range st.Editions {
		if e.AvailabilityPct != nil {
			sum += *e.AvailabilityPct
			n++
		}
	}
	if n == 0 {
		return nil
	}
	return new(sum / float64(n))
}

func deref(p *int) int {
	if p == nil {
		return 0
	}
	return *p
}
