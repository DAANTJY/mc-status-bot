package storage

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"mc-status-bot/internal/status"
)

// MinSamples below which availability is reported as unknown / insufficient data.
const MinSamples = 10

type Stats struct {
	Edition             status.Edition `json:"edition"`
	Range               string         `json:"range"`
	Samples             int            `json:"samples"`
	OnlineSamples       int            `json:"online_samples"`
	SufficientData      bool           `json:"sufficient_data"`
	AvailabilityPct     *float64       `json:"availability_pct"`
	Transitions         int            `json:"transitions"`
	AvgLatencyMS        *float64       `json:"avg_latency_ms"`
	RecentLatencyMS     *float64       `json:"recent_latency_ms"`
	LongestUptimeSecond *int64         `json:"longest_uptime_seconds"`
	LongestUptimeStart  *time.Time     `json:"longest_uptime_start"`
	LastError           *CheckError    `json:"last_error"`
}

// GapTolerance is the longest gap between samples that still counts as continuous measuring.
func GapTolerance(pollInterval time.Duration) time.Duration { return 3*pollInterval + 5*time.Second }

// ComputeStats derives sample-based statistics. gapTolerance breaks an uptime run when the bot
// was not measuring (e.g. it was stopped), so downtime of the bot is never counted as uptime.
func (s *Store) ComputeStats(ctx context.Context, e status.Edition, rangeName string, since time.Time,
	gapTolerance time.Duration) (Stats, error) {
	st := Stats{Edition: e, Range: rangeName}
	var avg sql.NullFloat64
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(SUM(online),0), AVG(CASE WHEN online=1 THEN latency_ms END)
		FROM snapshots WHERE edition=? AND checked_at>=?`, string(e), ms(since)).Scan(&st.Samples, &st.OnlineSamples, &avg)
	if err != nil {
		return st, err
	}
	st.SufficientData = st.Samples >= MinSamples
	if st.SufficientData {
		pct := float64(st.OnlineSamples) / float64(st.Samples) * 100
		st.AvailabilityPct = &pct
		if avg.Valid {
			v := avg.Float64
			st.AvgLatencyMS = &v
		}
	}
	var recent sql.NullFloat64
	err = s.db.QueryRowContext(ctx, `SELECT latency_ms FROM snapshots WHERE edition=? AND online=1 AND checked_at>=?
		ORDER BY checked_at DESC LIMIT 1`, string(e), ms(since)).Scan(&recent)
	if err == nil && recent.Valid {
		v := recent.Float64
		st.RecentLatencyMS = &v
	} else if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return st, err
	}
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM events WHERE edition=? AND created_at>=?
		AND kind IN ('went_offline','came_online')`, string(e), ms(since)).Scan(&st.Transitions); err != nil {
		return st, err
	}
	var lastAt int64
	var lastCat string
	err = s.db.QueryRowContext(ctx, `SELECT checked_at, error_category FROM snapshots WHERE edition=? AND online=0
		ORDER BY checked_at DESC LIMIT 1`, string(e)).Scan(&lastAt, &lastCat)
	if err == nil {
		c := status.ErrorCategory(lastCat)
		st.LastError = &CheckError{Edition: e, At: fromMS(lastAt), Category: c, Message: c.Describe()}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return st, err
	}
	if st.SufficientData {
		longest, start, err := s.longestUptime(ctx, e, since, gapTolerance)
		if err != nil {
			return st, err
		}
		if longest > 0 {
			sec := int64(longest / time.Second)
			st.LongestUptimeSecond = &sec
			st.LongestUptimeStart = &start
		}
	}
	return st, nil
}

func (s *Store) longestUptime(ctx context.Context, e status.Edition, since time.Time, gap time.Duration) (time.Duration, time.Time, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT checked_at, online FROM snapshots WHERE edition=? AND checked_at>=?
		ORDER BY checked_at`, string(e), ms(since))
	if err != nil {
		return 0, time.Time{}, err
	}
	defer rows.Close()
	var best time.Duration
	var bestStart, runStart, prev time.Time
	inRun := false
	gapMS := gap.Milliseconds()
	for rows.Next() {
		var at int64
		var online int
		if err := rows.Scan(&at, &online); err != nil {
			return 0, time.Time{}, err
		}
		t := fromMS(at)
		if inRun && (online == 0 || at-ms(prev) > gapMS) {
			if d := prev.Sub(runStart); d > best {
				best, bestStart = d, runStart
			}
			inRun = false
		}
		if online == 1 && !inRun {
			inRun, runStart = true, t
		}
		prev = t
	}
	if inRun {
		if d := prev.Sub(runStart); d > best {
			best, bestStart = d, runStart
		}
	}
	return best, bestStart, rows.Err()
}
