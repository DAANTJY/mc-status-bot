// Package status holds the normalized status model and the transition tracker / status cache.
package status

import (
	"bytes"
	"encoding/base64"
	"regexp"
	"strings"
	"time"
	"unicode"
)

type Edition string

const (
	Java    Edition = "java"
	Bedrock Edition = "bedrock"
)

func (e Edition) Valid() bool { return e == Java || e == Bedrock }

type ErrorCategory string

const (
	ErrNone     ErrorCategory = ""
	ErrTimeout  ErrorCategory = "timeout"
	ErrRefused  ErrorCategory = "connection_refused"
	ErrDNS      ErrorCategory = "dns"
	ErrNetwork  ErrorCategory = "network"
	ErrProtocol ErrorCategory = "protocol"
	ErrInternal ErrorCategory = "internal"
)

// Describe is a user-facing description without technical details.
func (c ErrorCategory) Describe() string {
	switch c {
	case ErrTimeout:
		return "timeout (no response)"
	case ErrRefused:
		return "connection refused"
	case ErrDNS:
		return "DNS error (host name not found)"
	case ErrNetwork:
		return "network error"
	case ErrProtocol:
		return "unexpected response from server"
	case ErrInternal:
		return "internal error"
	}
	return ""
}

// Reachability is the effective online state after the failure policy.
type Reachability int8

const (
	Unknown Reachability = iota
	Up
	Down
)

type Availability string

const (
	AvailOnline  Availability = "online"
	AvailOffline Availability = "offline"
	AvailStale   Availability = "stale"
	AvailUnknown Availability = "unknown"
)

type EventKind string

const (
	EventWentOffline     EventKind = "went_offline"
	EventCameOnline      EventKind = "came_online"
	EventVersionChanged  EventKind = "version_changed"
	EventPlayerThreshold EventKind = "player_threshold"
)

// Group: events in the same group share a cooldown and coalesce.
func (k EventKind) Group() string {
	if k == EventWentOffline || k == EventCameOnline {
		return "availability"
	}
	return string(k)
}

// CheckResult is the raw outcome of one protocol check. Checks never return errors; failures
// are expressed through Success=false and Error.
type CheckResult struct {
	Edition       Edition
	CheckedAt     time.Time // UTC
	Success       bool
	Version       string
	Protocol      int64
	MOTD          string
	MOTDFormatted string // MOTD with § colour codes, sanitized
	Favicon       []byte // server icon (PNG), Java only
	PlayersOnline *int
	PlayersMax    *int
	PlayerNames   []string
	Latency       time.Duration // 0 = unknown
	Error         ErrorCategory
}

func (r CheckResult) Failure() ErrorCategory { return r.Error }

// QueryResult is the optional Java UDP Query. It never decides online/offline.
type QueryResult struct {
	CheckedAt   time.Time
	Success     bool
	PlayerNames []string
	Error       ErrorCategory
}

func (r QueryResult) Failure() ErrorCategory { return r.Error }

// ServerStatus is the normalized status per edition.
type ServerStatus struct {
	Edition             Edition
	CheckedAt           time.Time
	State               Reachability
	Version             string
	Protocol            int64
	MOTD                string
	MOTDFormatted       string
	Favicon             []byte
	PlayersOnline       *int
	PlayersMax          *int
	PlayerNames         []string
	PlayerNamesSource   string // "sample" | "query"
	PlayerNamesComplete bool
	Latency             time.Duration
	LastSuccessAt       *time.Time
	StatusSince         *time.Time
	Error               ErrorCategory
}

// Online returns the tri-state as *bool (nil = unknown) for JSON.
func (s ServerStatus) Online() *bool {
	switch s.State {
	case Up:
		v := true
		return &v
	case Down:
		v := false
		return &v
	}
	return nil
}

// LatencyMS returns nil when unknown.
func (s ServerStatus) LatencyMS() *float64 {
	if s.Latency <= 0 {
		return nil
	}
	v := float64(s.Latency.Microseconds()) / 1000
	return &v
}

// Availability takes data age into account: old data is STALE, never ONLINE.
func (s ServerStatus) Availability(now time.Time, staleAfter time.Duration) Availability {
	if now.Sub(s.CheckedAt) > staleAfter {
		return AvailStale
	}
	switch s.State {
	case Up:
		return AvailOnline
	case Down:
		return AvailOffline
	}
	return AvailUnknown
}

type Event struct {
	ID        string            `json:"id"`
	Edition   Edition           `json:"edition"`
	Kind      EventKind         `json:"kind"`
	CreatedAt time.Time         `json:"created_at"`
	Details   map[string]string `json:"details,omitempty"`
}

// Persisted is the state kept across restarts for transition detection.
type Persisted struct {
	State         Reachability
	Version       string
	StatusSince   *time.Time
	LastSuccessAt *time.Time
}

var (
	sectionCode = regexp.MustCompile(`§.`)
	playerName  = regexp.MustCompile(`^[A-Za-z0-9_ .\-]{1,32}$`)
)

// SanitizeText strips Minecraft formatting/control chars, collapses whitespace and bounds length (runes).
func SanitizeText(s string, limit int) string {
	s = sectionCode.ReplaceAllString(s, "")
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == '\u200b' || r == '\u202e' { // zero-width space, right-to-left override
			return ' '
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > limit {
		s = string(r[:max(0, limit-1)]) + "…"
	}
	return s
}

// SanitizePlayerNames keeps plausible, unique names; servers sometimes put fake MOTD lines in the sample.
func SanitizePlayerNames(names []string, limit int) []string {
	out := make([]string, 0, min(len(names), limit))
	seen := map[string]bool{}
	for _, n := range names {
		n = SanitizeText(n, 32)
		if n == "" || !playerName.MatchString(n) || seen[n] {
			continue
		}
		seen[n] = true
		out = append(out, n)
		if len(out) >= limit {
			break
		}
	}
	return out
}

// SanitizeFormatted keeps Minecraft § colour codes and up to two lines, but removes control
// characters and bounds the length (runes). Used for the coloured MOTD in Discord.
func SanitizeFormatted(s string, limit int) string {
	lines := strings.Split(strings.ReplaceAll(s, "\r", ""), "\n")
	if len(lines) > 2 {
		lines = lines[:2]
	}
	for i, l := range lines {
		l = strings.Map(func(r rune) rune {
			if unicode.IsControl(r) || r == '​' || r == '‮' {
				return ' '
			}
			return r
		}, l)
		lines[i] = strings.TrimSpace(l)
	}
	s = strings.TrimSpace(strings.Join(lines, "\n"))
	if r := []rune(s); len(r) > limit {
		s = string(r[:max(0, limit-1)]) + "…"
	}
	return s
}

// maxFaviconBytes bounds the server icon; a normal 64x64 PNG is a few KiB.
const maxFaviconBytes = 64 << 10

var pngMagic = []byte("\x89PNG\r\n\x1a\n")

// DecodeFavicon turns a "data:image/png;base64,..." server icon into PNG bytes, or nil if invalid.
func DecodeFavicon(dataURL string) []byte {
	const prefix = "data:image/png;base64,"
	if !strings.HasPrefix(dataURL, prefix) || len(dataURL) > maxFaviconBytes*4/3+len(prefix)+4 {
		return nil
	}
	b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(strings.ReplaceAll(dataURL[len(prefix):], "\n", "")))
	if err != nil || len(b) > maxFaviconBytes || !bytes.HasPrefix(b, pngMagic) {
		return nil
	}
	return b
}
