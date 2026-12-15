// Package security holds secret redaction, logging setup and web credential checks.
package security

import (
	"fmt"
	"io"
	"log/slog"
	"regexp"
	"strings"
	"sync"
)

var (
	secretsMu sync.RWMutex
	secrets   []string

	// Discord bot tokens: <base64 id>.<timestamp>.<hmac>. Redact anything shaped like one.
	tokenShape = regexp.MustCompile(`[A-Za-z0-9_\-]{23,28}\.[A-Za-z0-9_\-]{6,7}\.[A-Za-z0-9_\-]{27,}`)
	authHeader = regexp.MustCompile(`(?i)(authorization["']?\s*[:=]\s*["']?)(bot\s+|basic\s+|bearer\s+)?[^\s"',}]+`)
	bcryptHash = regexp.MustCompile(`\$2[abxy]?\$\d{2}\$[./A-Za-z0-9]{53}`)
)

// RegisterSecret makes sure value never appears in log output.
func RegisterSecret(value string) {
	if len(value) < 4 {
		return
	}
	secretsMu.Lock()
	defer secretsMu.Unlock()
	for _, s := range secrets {
		if s == value {
			return
		}
	}
	secrets = append(secrets, value)
}

// Redact removes registered secrets and anything that looks like a token, auth header or password hash.
func Redact(text string) string {
	secretsMu.RLock()
	for _, s := range secrets {
		text = strings.ReplaceAll(text, s, "***")
	}
	secretsMu.RUnlock()
	text = tokenShape.ReplaceAllString(text, "***")
	text = bcryptHash.ReplaceAllString(text, "***")
	return authHeader.ReplaceAllString(text, "${1}***")
}

func redactAttr(_ []string, a slog.Attr) slog.Attr {
	switch a.Value.Kind() {
	case slog.KindString:
		return slog.String(a.Key, Redact(a.Value.String()))
	case slog.KindAny:
		v := a.Value.Any()
		if err, ok := v.(error); ok {
			return slog.String(a.Key, Redact(err.Error()))
		}
		if s, ok := v.(fmt.Stringer); ok {
			return slog.String(a.Key, Redact(s.String()))
		}
		return slog.String(a.Key, Redact(fmt.Sprint(v)))
	}
	return a
}

// NewLogger returns a key=value logger whose every string value (including the message) is redacted.
func NewLogger(w io.Writer, level slog.Level) *slog.Logger {
	return slog.New(slog.NewTextHandler(w, &slog.HandlerOptions{Level: level, ReplaceAttr: redactAttr}))
}

// ParseLevel maps LOG_LEVEL values to slog levels.
func ParseLevel(s string) (slog.Level, error) {
	switch strings.ToUpper(s) {
	case "DEBUG":
		return slog.LevelDebug, nil
	case "INFO", "":
		return slog.LevelInfo, nil
	case "WARN", "WARNING":
		return slog.LevelWarn, nil
	case "ERROR":
		return slog.LevelError, nil
	}
	return slog.LevelInfo, fmt.Errorf("unknown log level")
}
