package web

import (
	"net/http"
	"net/url"
	"time"

	"mc-status-bot/internal/storage"
)

// seriesRanges are the only accepted chart ranges: bucket width and bucket count.
var seriesRanges = map[string]struct {
	bucket time.Duration
	n      int
}{
	"1h":  {time.Minute, 60},
	"24h": {15 * time.Minute, 96},
	"7d":  {time.Hour, 168},
}

type SeriesResponse struct {
	Range         string          `json:"range"`
	BucketSeconds int64           `json:"bucket_seconds"`
	GeneratedAt   time.Time       `json:"generated_at"`
	Editions      []EditionSeries `json:"editions"`
}

type EditionSeries struct {
	Edition string                `json:"edition"`
	Name    string                `json:"name"`
	Points  []storage.SeriesPoint `json:"points"`
}

// apiSeries serves bucketed history for the charts. It only reads SQLite.
func (s *Server) apiSeries(w http.ResponseWriter, r *http.Request) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "malformed query string")
		return
	}
	rng := q.Get("range")
	if rng == "" {
		rng = "24h"
	}
	spec, ok := seriesRanges[rng]
	if !ok {
		writeJSONError(w, http.StatusBadRequest, "range must be one of: 1h, 24h, 7d")
		return
	}
	end := s.d.Now().UTC().Truncate(spec.bucket).Add(spec.bucket)
	since := end.Add(-time.Duration(spec.n) * spec.bucket)
	resp := SeriesResponse{Range: rng, BucketSeconds: int64(spec.bucket / time.Second), GeneratedAt: s.d.Now().UTC(),
		Editions: []EditionSeries{}}
	for _, n := range s.d.Names {
		pts, err := s.d.Store.Series(r.Context(), n.Edition, since, spec.bucket, spec.n)
		if err != nil {
			s.d.Log.Error("series query failed", "error", err)
			writeJSONError(w, http.StatusInternalServerError, "history temporarily unavailable")
			return
		}
		resp.Editions = append(resp.Editions, EditionSeries{Edition: string(n.Edition), Name: n.Name, Points: pts})
	}
	writeJSON(w, http.StatusOK, resp)
}
