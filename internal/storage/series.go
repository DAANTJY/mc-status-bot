package storage

import (
	"context"
	"time"

	"mc-status-bot/internal/status"
)

// SeriesPoint is one time bucket of measurements, for the dashboard charts.
// Fields are nil when the bucket holds no (online) samples, so gaps stay gaps.
type SeriesPoint struct {
	T          time.Time `json:"t"`
	Samples    int       `json:"samples"`
	PlayersMax *int      `json:"players_max"`
	LatencyMS  *float64  `json:"latency_ms"`
	OnlinePct  *float64  `json:"online_pct"`
}

// Series buckets the snapshots of one edition from since onward into n buckets of width bucket.
func (s *Store) Series(ctx context.Context, e status.Edition, since time.Time, bucket time.Duration, n int) ([]SeriesPoint, error) {
	start, width := ms(since), bucket.Milliseconds()
	out := make([]SeriesPoint, n)
	for i := range out {
		out[i].T = fromMS(start + int64(i)*width)
	}
	rows, err := s.db.QueryContext(ctx, `SELECT (checked_at-?)/? AS b, COUNT(*), SUM(online), MAX(players_online),
		AVG(CASE WHEN online=1 THEN latency_ms END)
		FROM snapshots WHERE edition=? AND checked_at>=? AND checked_at<? GROUP BY b ORDER BY b`,
		start, width, string(e), start, start+int64(n)*width)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var b int64
		var count, online int
		var players *int
		var latency *float64
		if err := rows.Scan(&b, &count, &online, &players, &latency); err != nil {
			return nil, err
		}
		if b < 0 || b >= int64(n) {
			continue
		}
		p := &out[b]
		p.Samples = count
		p.PlayersMax = players
		p.LatencyMS = latency
		pct := float64(online) / float64(count) * 100
		p.OnlinePct = &pct
	}
	return out, rows.Err()
}
