package discord

import (
	"fmt"
	"strings"
	"time"

	"mc-status-bot/internal/status"

	"github.com/bwmarrin/discordgo"
)

// EditionName describes a monitored edition, in display order.
type EditionName struct {
	Edition status.Edition
	Name    string
	Address string // public address shown to players; empty = hidden
}

// NameMap indexes display names by edition.
func NameMap(names []EditionName) map[status.Edition]string {
	m := make(map[status.Edition]string, len(names))
	for _, n := range names {
		m[n.Edition] = n.Name
	}
	return m
}

var (
	icon  = map[status.Availability]string{status.AvailOnline: "🟢", status.AvailOffline: "🔴", status.AvailStale: "🟡", status.AvailUnknown: "⚪"}
	label = map[status.Availability]string{status.AvailOnline: "Online", status.AvailOffline: "Offline",
		status.AvailStale: "Stale", status.AvailUnknown: "Unknown"}
	editionLabel = map[status.Edition]string{status.Java: "Java", status.Bedrock: "Bedrock"}
	color        = map[status.Availability]int{status.AvailOnline: 0x2ECC71, status.AvailOffline: 0xE74C3C,
		status.AvailStale: 0xF1C40F, status.AvailUnknown: 0x95A5A6}
	mdReplacer = strings.NewReplacer(
		`\`, `\\`, `*`, `\*`, `_`, `\_`, `~`, `\~`, "`", "\\`", `|`, `\|`, `>`, `\>`, `<`, `\<`,
		`#`, `\#`, `-`, `\-`, `[`, `\[`, `]`, `\]`, `(`, `\(`, `)`, `\)`, `:`, `\:`,
		"@", "@\u200b", // zero-width space breaks mentions
	)
	// An empty Parse list makes Discord parse no mentions at all.
	AllowNoMentions = &discordgo.MessageAllowedMentions{Parse: []discordgo.AllowedMentionType{}}
)

// Esc escapes server/user-provided text for Discord Markdown, neutralizes mentions and bounds length.
func Esc(s string, limit int) string {
	if s == "" {
		return "—"
	}
	if r := []rune(s); len(r) > limit {
		s = string(r[:limit-1]) + "…"
	}
	return mdReplacer.Replace(s)
}

// TS renders a Discord timestamp (rendered client-side, in each viewer's timezone).
func TS(t *time.Time, style string) string {
	if t == nil || t.IsZero() {
		return "—"
	}
	return fmt.Sprintf("<t:%d:%s>", t.Unix(), style)
}
