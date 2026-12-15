package discord

import (
	"fmt"
	"sort"
	"time"

	"github.com/bwmarrin/discordgo"

	"mc-status-bot/internal/status"
)

type alertGroup struct {
	pending      *status.Event
	pendingSince time.Time
	superseded   []string
	lastSentAt   time.Time
	lastSentKind status.EventKind
}

// DueAlerts is what the coalescer releases at a given time.
type DueAlerts struct {
	Send    []status.Event
	Dropped []string // event IDs coalesced away (flapping / superseded / reverted)
}

// Coalescer keeps one pending alert per (edition, event group), a bundle window and a cooldown.
// Newer events replace older pending ones; a flapping server that ends in the state users were
// last told about produces no alert at all. Not safe for concurrent use (Publisher locks).
type Coalescer struct {
	Cooldown time.Duration
	Bundle   time.Duration
	groups   map[string]*alertGroup
}

func NewCoalescer(cooldown, bundle time.Duration) *Coalescer {
	return &Coalescer{Cooldown: cooldown, Bundle: bundle, groups: map[string]*alertGroup{}}
}

func (c *Coalescer) group(ev status.Event) *alertGroup {
	k := string(ev.Edition) + "|" + ev.Kind.Group()
	g, ok := c.groups[k]
	if !ok {
		g = &alertGroup{}
		c.groups[k] = g
	}
	return g
}

func (c *Coalescer) Add(ev status.Event, now time.Time) {
	g := c.group(ev)
	if g.pending == nil {
		e := ev
		g.pending, g.pendingSince = &e, now
		return
	}
	if ev.Kind == status.EventVersionChanged && g.pending.Kind == status.EventVersionChanged {
		// Keep the original "old" so the alert describes the net change.
		d := map[string]string{}
		for k, v := range ev.Details {
			d[k] = v
		}
		d["old"] = g.pending.Details["old"]
		ev.Details = d
	}
	g.superseded = append(g.superseded, g.pending.ID)
	e := ev
	g.pending = &e
}

// Requeue puts back alerts whose delivery failed, unless something newer is pending.
func (c *Coalescer) Requeue(evs []status.Event, now time.Time) {
	for _, ev := range evs {
		g := c.group(ev)
		if g.pending == nil {
			e := ev
			g.pending, g.pendingSince = &e, now.Add(-c.Bundle)
		}
	}
}

func (c *Coalescer) readyAt(g *alertGroup) time.Time {
	r := g.pendingSince.Add(c.Bundle)
	if !g.lastSentAt.IsZero() {
		if cd := g.lastSentAt.Add(c.Cooldown); cd.After(r) {
			r = cd
		}
	}
	return r
}

func (c *Coalescer) PopDue(now time.Time) DueAlerts {
	var out DueAlerts
	for _, g := range c.groups {
		if g.pending == nil || now.Before(c.readyAt(g)) {
			continue
		}
		ev := *g.pending
		out.Dropped = append(out.Dropped, g.superseded...)
		g.superseded, g.pending = nil, nil
		switch {
		case ev.Kind.Group() == "availability" && g.lastSentKind == ev.Kind:
			out.Dropped = append(out.Dropped, ev.ID) // flapped back to what users already know
		case ev.Kind == status.EventVersionChanged && ev.Details["old"] == ev.Details["new"]:
			out.Dropped = append(out.Dropped, ev.ID) // reverted within the window
		default:
			out.Send = append(out.Send, ev)
		}
	}
	sort.Slice(out.Send, func(i, j int) bool { return out.Send[i].CreatedAt.Before(out.Send[j].CreatedAt) })
	return out
}

func (c *Coalescer) MarkSent(evs []status.Event, now time.Time) {
	for _, ev := range evs {
		g := c.group(ev)
		g.lastSentAt, g.lastSentKind = now, ev.Kind
	}
}

// NextDue returns the time until the next pending alert may go out.
func (c *Coalescer) NextDue(now time.Time) (time.Duration, bool) {
	found := false
	var best time.Duration
	for _, g := range c.groups {
		if g.pending == nil {
			continue
		}
		d := max(0, c.readyAt(g).Sub(now))
		if !found || d < best {
			best, found = d, true
		}
	}
	return best, found
}

// maxEmbeds is Discord's limit of cards per message.
const maxEmbeds = 10

// AlertMessage renders a bundle of events as cards, one per event.
func AlertMessage(evs []status.Event, names []EditionName) Message {
	byEdition := map[status.Edition]EditionName{}
	for _, n := range names {
		byEdition[n.Edition] = n
	}
	var m Message
	for _, ev := range evs[:min(len(evs), maxEmbeds)] {
		m.Embeds = append(m.Embeds, alertCard(ev, byEdition[ev.Edition]))
	}
	return m
}

func alertCard(ev status.Event, en EditionName) *discordgo.MessageEmbed {
	name := Esc(en.Name, 64)
	if en.Name == "" {
		name = Esc(string(ev.Edition), 64)
	}
	d := ev.Details
	e := &discordgo.MessageEmbed{
		Timestamp: ev.CreatedAt.UTC().Format(time.RFC3339),
		Footer:    &discordgo.MessageEmbedFooter{Text: "MC Status Bot"},
	}
	switch ev.Kind {
	case status.EventWentOffline:
		e.Color = color[status.AvailOffline]
		e.Title = "🔴 " + name + " is offline"
		e.Description = "The server stopped responding."
		if en.Address != "" {
			e.Description = "`" + en.Address + "` is unreachable."
		}
		if reason := status.ErrorCategory(d["error"]).Describe(); reason != "" {
			e.Fields = append(e.Fields, &discordgo.MessageEmbedField{Name: "Reason", Value: reason, Inline: true})
		}
	case status.EventCameOnline:
		e.Color = color[status.AvailOnline]
		e.Title = "🟢 " + name + " is back online"
		e.Description = "The server is reachable again."
		if d["version"] != "" {
			e.Fields = append(e.Fields, &discordgo.MessageEmbedField{Name: "Version", Value: Esc(d["version"], 64), Inline: true})
		}
		if d["players"] != "" {
			e.Fields = append(e.Fields, &discordgo.MessageEmbedField{Name: "Players", Value: Esc(d["players"], 16), Inline: true})
		}
	case status.EventVersionChanged:
		e.Color = 0x5865F2
		e.Title = "🔄 New version on " + name
		e.Description = "**" + Esc(d["old"], 64) + "** → **" + Esc(d["new"], 64) + "**"
	case status.EventPlayerThreshold:
		e.Color = 0x9B59B6
		e.Title = "👥 Busy on " + name
		e.Description = fmt.Sprintf("**%s** players online (threshold %s).", Esc(d["players"], 8), Esc(d["threshold"], 8))
	}
	if d["detected_at_startup"] == "true" {
		e.Description += "\n_Detected when the bot started._"
	}
	return e
}
