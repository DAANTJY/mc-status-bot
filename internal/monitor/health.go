package monitor

import (
	"encoding/json"
	"os"
	"sync"
	"time"
)

// Health tracks when each poller last completed a cycle. Discord is deliberately not part of it:
// a Discord outage must not make the container unhealthy.
type Health struct {
	mu        sync.RWMutex
	started   time.Time
	lastCycle map[string]time.Time
	names     []string
	maxAge    time.Duration
}

func NewHealth(names []string, maxAge time.Duration) *Health {
	return &Health{started: time.Now(), lastCycle: map[string]time.Time{},
		names: names, maxAge: maxAge}
}

func (h *Health) Mark(name string) {
	h.mu.Lock()
	h.lastCycle[name] = time.Now()
	h.mu.Unlock()
}

func (h *Health) Started() time.Time { return h.started }

// Ages returns time since the last completed cycle per poller (since start if none yet).
func (h *Health) Ages() map[string]time.Duration {
	h.mu.RLock()
	defer h.mu.RUnlock()
	out := make(map[string]time.Duration, len(h.names))
	for _, n := range h.names {
		t, ok := h.lastCycle[n]
		if !ok {
			t = h.started
		}
		out[n] = time.Since(t)
	}
	return out
}

// Healthy reports false (with a reason) if any poller is overdue.
func (h *Health) Healthy() (bool, string) {
	for name, age := range h.Ages() {
		if age > h.maxAge {
			return false, "poller " + name + " overdue"
		}
	}
	return true, "ok"
}

// HealthFile is what the healthcheck subcommand reads when the web UI is disabled.
type HealthFile struct {
	WrittenAt int64  `json:"written_at"`
	Healthy   bool   `json:"healthy"`
	Reason    string `json:"reason"`
}

func (h *Health) WriteFile(path string) error {
	ok, reason := h.Healthy()
	b, _ := json.Marshal(HealthFile{WrittenAt: time.Now().Unix(), Healthy: ok, Reason: reason})
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// CheckFile validates a health file written by a running process.
func CheckFile(path string, maxWriteAge time.Duration) (bool, string) {
	b, err := os.ReadFile(path)
	if err != nil {
		return false, "health file missing"
	}
	var f HealthFile
	if json.Unmarshal(b, &f) != nil {
		return false, "health file unreadable"
	}
	if age := time.Since(time.Unix(f.WrittenAt, 0)); age > maxWriteAge {
		return false, "process stalled: health file too old"
	}
	return f.Healthy, f.Reason
}
