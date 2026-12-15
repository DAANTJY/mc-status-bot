package discord

import (
	"context"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"

	"mc-status-bot/internal/monitor"
	"mc-status-bot/internal/status"
	"mc-status-bot/internal/storage"
)

// CommandContext gives slash commands read-only access to the cache and history.
// Commands never trigger a Minecraft check.
type CommandContext struct {
	Tracker      *status.Tracker
	Store        *storage.Store
	Health       *monitor.Health
	Names        []EditionName
	StaleAfter   time.Duration
	NamesLimit   int
	Retention    int
	PollInterval time.Duration
	Now          func() time.Time
}

func (c *CommandContext) name(e status.Edition) string {
	for _, n := range c.Names {
		if n.Edition == e {
			return n.Name
		}
	}
	return string(e)
}

func (c *CommandContext) editions(choice string) []status.Edition {
	var out []status.Edition
	for _, n := range c.Names {
		if choice == "both" || choice == "" || string(n.Edition) == choice {
			out = append(out, n.Edition)
		}
	}
	return out
}

func (c *CommandContext) header(e status.Edition, st *status.ServerStatus) (string, status.Availability) {
	a := status.AvailUnknown
	if st != nil {
		a = st.Availability(c.Now(), c.StaleAfter)
	}
	return fmt.Sprintf("%s **%s** — %s", icon[a], Esc(c.name(e), 64), label[a]), a
}

func (c *CommandContext) measured(st *status.ServerStatus) string {
	if st == nil {
		return "Not checked yet."
	}
	age := c.Now().Sub(st.CheckedAt).Round(time.Second)
	return fmt.Sprintf("Checked %s (%s ago)", TS(&st.CheckedAt, "R"), age)
}

const notMonitored = "This edition is not monitored."

// StatusCards shows the same cards as the status message, for the chosen edition(s).
func (c *CommandContext) StatusCards(choice string) Message {
	var names []EditionName
	statuses := map[status.Edition]*status.ServerStatus{}
	for _, n := range c.Names {
		if choice == "both" || choice == "" || string(n.Edition) == choice {
			names = append(names, n)
			statuses[n.Edition] = c.Tracker.Snapshot(n.Edition)
		}
	}
	if len(names) == 0 {
		return textMessage(notMonitored)
	}
	v := BuildView(statuses, names, ViewOptions{Now: c.Now(), StaleAfter: c.StaleAfter, Refresh: true,
		NamesLimit: c.NamesLimit, Interval: c.PollInterval})
	return StatusMessage(v, c.Now())
}

func (c *CommandContext) PlayersText(choice string) string {
	eds := c.editions(choice)
	if len(eds) == 0 || choice == "both" {
		return notMonitored
	}
	e := eds[0]
	st := c.Tracker.Snapshot(e)
	h, a := c.header(e, st)
	lines := []string{h}
	if st == nil || a != status.AvailOnline || st.PlayersOnline == nil {
		return strings.Join(append(lines, "No current player information (server not online or check is stale).", c.measured(st)), "\n")
	}
	maxP := "?"
	if st.PlayersMax != nil {
		maxP = fmt.Sprint(*st.PlayersMax)
	}
	lines = append(lines, fmt.Sprintf("Players online: **%d/%s**", *st.PlayersOnline, maxP))
	switch {
	case e == status.Bedrock:
		lines = append(lines, "_The Bedrock status ping does not report individual player names._")
	case len(st.PlayerNames) > 0 && c.NamesLimit > 0:
		n := min(len(st.PlayerNames), c.NamesLimit)
		esc := make([]string, n)
		for i := range n {
			esc[i] = Esc(st.PlayerNames[i], 32)
		}
		line := strings.Join(esc, ", ")
		if extra := len(st.PlayerNames) - n; extra > 0 {
			line += fmt.Sprintf(" … (+%d)", extra)
		}
		lines = append(lines, line)
		if st.PlayerNamesComplete {
			lines = append(lines, "_List from Query (complete at the time of the check)._")
		} else {
			lines = append(lines, "_Sample from the status ping; may be incomplete._")
		}
	case *st.PlayersOnline > 0:
		lines = append(lines, "_The server does not share player names._")
	}
	return strings.Join(append(lines, c.measured(st)), "\n")
}

func (c *CommandContext) VersionText(choice string) string {
	eds := c.editions(choice)
	if len(eds) == 0 {
		return notMonitored
	}
	var blocks []string
	for _, e := range eds {
		st := c.Tracker.Snapshot(e)
		h, _ := c.header(e, st)
		v := "unknown"
		if st != nil && st.Version != "" {
			v = Esc(st.Version, 64)
		}
		blocks = append(blocks, h+"\nVersion: "+v+"\n"+c.measured(st))
	}
	return strings.Join(blocks, "\n\n")
}

func (c *CommandContext) UptimeText(ctx context.Context, choice string) string {
	eds := c.editions(choice)
	if len(eds) == 0 || choice == "both" {
		return notMonitored
	}
	e := eds[0]
	type window struct {
		label string
		d     time.Duration
	}
	windows := []window{{"1 hour", time.Hour}, {"24 hours", 24 * time.Hour}, {"7 days", 7 * 24 * time.Hour}}
	if c.Retention >= 30 {
		windows = append(windows, window{"30 days", 30 * 24 * time.Hour})
	}
	lines := []string{fmt.Sprintf("**Availability %s** (estimate based on checks)", Esc(c.name(e), 64))}
	for _, w := range windows {
		st, err := c.Store.ComputeStats(ctx, e, w.label, c.Now().Add(-w.d), storage.GapTolerance(c.PollInterval))
		switch {
		case err != nil:
			lines = append(lines, w.label+": not available")
		case !st.SufficientData:
			lines = append(lines, fmt.Sprintf("%s: unknown (%d checks)", w.label, st.Samples))
		default:
			lines = append(lines, fmt.Sprintf("%s: %.2f%% (%d checks)", w.label, math.Floor(*st.AvailabilityPct*100)/100, st.Samples))
		}
	}
	lines = append(lines, "_Based on monitor samples; periods when the bot was not running are not counted. This is not exact process uptime._")
	return strings.Join(lines, "\n")
}

var eventLabel = map[status.EventKind]string{
	status.EventWentOffline: "🔴 offline", status.EventCameOnline: "🟢 online",
	status.EventVersionChanged: "🔄 version changed", status.EventPlayerThreshold: "👥 player threshold",
}

func (c *CommandContext) HistoryText(ctx context.Context, choice string, count int) string {
	count = min(max(count, 1), 25)
	var ed status.Edition
	if choice != "both" && choice != "" {
		eds := c.editions(choice)
		if len(eds) == 0 {
			return notMonitored
		}
		ed = eds[0]
	}
	evs, err := c.Store.RecentEvents(ctx, ed, nil, count)
	if err != nil {
		return "History is temporarily unavailable."
	}
	if len(evs) == 0 {
		return "No events recorded yet."
	}
	lines := []string{"**Recent events**"}
	for _, ev := range evs {
		what := eventLabel[ev.Kind]
		if ev.Kind == status.EventVersionChanged {
			what += fmt.Sprintf(": %s → %s", Esc(ev.Details["old"], 40), Esc(ev.Details["new"], 40))
		}
		lines = append(lines, fmt.Sprintf("%s — %s: %s", TS(&ev.CreatedAt, "f"), Esc(c.name(ev.Edition), 64), what))
	}
	text := strings.Join(lines, "\n")
	if r := []rune(text); len(r) > 1900 {
		text = string(r[:1899]) + "…"
	}
	return text
}

func (c *CommandContext) PingText(gateway time.Duration) string {
	gw := "unknown"
	if gateway > 0 {
		gw = fmt.Sprintf("%d ms", gateway.Milliseconds())
	}
	lines := []string{"🏓 Discord gateway: " + gw}
	ages := c.Health.Ages()
	for _, n := range c.Names {
		lines = append(lines, fmt.Sprintf("Monitor %s: last cycle %s ago", Esc(n.Name, 64),
			ages[string(n.Edition)].Round(time.Second)))
	}
	lines = append(lines, fmt.Sprintf("Bot running since %s", TS(new(c.Health.Started()), "R")))
	return strings.Join(lines, "\n")
}

const HelpText = "**MC Status Bot**: read-only monitoring\n" +
	"`/status [edition]`: current status (java, bedrock or both)\n" +
	"`/players [edition]`: player count and, where available, names\n" +
	"`/version [edition]`: server version\n" +
	"`/uptime [edition]`: estimated availability from checks\n" +
	"`/history [edition] [count]`: recent status changes\n" +
	"`/ping`: bot and monitor health\n" +
	"Statuses show the last known check; stale checks are shown as STALE."

// Commands returns the slash-command definitions (guild-scoped, read-only).
func Commands() []*discordgo.ApplicationCommand {
	both := []*discordgo.ApplicationCommandOptionChoice{{Name: "java", Value: "java"}, {Name: "bedrock", Value: "bedrock"}, {Name: "both", Value: "both"}}
	one := both[:2]
	opt := func(choices []*discordgo.ApplicationCommandOptionChoice) *discordgo.ApplicationCommandOption {
		return &discordgo.ApplicationCommandOption{Type: discordgo.ApplicationCommandOptionString, Name: "edition",
			Description: "java, bedrock or both", Choices: choices}
	}
	minCount := 1.0
	guildOnly := &[]discordgo.InteractionContextType{discordgo.InteractionContextGuild}
	return []*discordgo.ApplicationCommand{
		{Name: "status", Description: "Show the last checked server status", Options: []*discordgo.ApplicationCommandOption{opt(both)}, Contexts: guildOnly},
		{Name: "players", Description: "Show players online", Options: []*discordgo.ApplicationCommandOption{opt(one)}, Contexts: guildOnly},
		{Name: "version", Description: "Show the server version", Options: []*discordgo.ApplicationCommandOption{opt(both)}, Contexts: guildOnly},
		{Name: "uptime", Description: "Estimated availability based on checks", Options: []*discordgo.ApplicationCommandOption{opt(one)}, Contexts: guildOnly},
		{Name: "history", Description: "Recent status changes", Contexts: guildOnly, Options: []*discordgo.ApplicationCommandOption{
			opt(both),
			{Type: discordgo.ApplicationCommandOptionInteger, Name: "count", Description: "Number of events (1-25)", MinValue: &minCount, MaxValue: 25},
		}},
		{Name: "ping", Description: "Bot and monitor health", Contexts: guildOnly},
		{Name: "help", Description: "How to use the commands", Contexts: guildOnly},
	}
}

// Dispatch computes the reply for a command (pure w.r.t. Discord; used by the handler and tests).
func (c *CommandContext) Dispatch(ctx context.Context, name string, opts map[string]any, gateway time.Duration) Message {
	edition := func(def string) string {
		if v, ok := opts["edition"].(string); ok && (v == "java" || v == "bedrock" || v == "both") {
			return v
		}
		return def
	}
	switch name {
	case "status":
		return c.StatusCards(edition("both"))
	case "players":
		return textMessage(c.PlayersText(edition("java")))
	case "version":
		return textMessage(c.VersionText(edition("both")))
	case "uptime":
		return textMessage(c.UptimeText(ctx, edition("java")))
	case "history":
		count := 10
		if v, ok := opts["count"].(int64); ok {
			count = int(v)
		}
		return textMessage(c.HistoryText(ctx, edition("both"), count))
	case "ping":
		return textMessage(c.PingText(gateway))
	case "help":
		return textMessage(HelpText)
	}
	return textMessage("Unknown command.")
}
