package discord

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"time"

	"mc-status-bot/internal/status"

	"github.com/bwmarrin/discordgo"
)

// Fingerprint is a stable hash over the visible fields of a view.
func Fingerprint(v any) string {
	b, _ := json.Marshal(v)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// EditionView holds only what users see; its fingerprint decides whether an edit is needed.
type EditionView struct {
	Edition       status.Edition       `json:"e"`
	Name          string               `json:"n"`
	Availability  status.Availability  `json:"a"`
	Version       string               `json:"v"`
	PlayersOnline *int                 `json:"po"`
	PlayersMax    *int                 `json:"pm"`
	PlayerNames   []string             `json:"pn"`
	NamesSource   string               `json:"ns"`
	NamesComplete bool                 `json:"nc"`
	LatencyMS     *int                 `json:"l"`
	Address       string               `json:"ad"`
	MOTD          string               `json:"m"`
	Protocol      int64                `json:"p"`
	Icon          []byte               `json:"-"`
	IconHash      string               `json:"ih"`
	StatusSince   int64                `json:"s"`
	Error         status.ErrorCategory `json:"err"`
}

type StatusView struct {
	Editions []EditionView `json:"ed"`
	Interval string        `json:"i"`
}

func (v StatusView) Fingerprint() string { return Fingerprint(v) }

func (v StatusView) AvailabilityKey() string {
	var b strings.Builder
	for _, e := range v.Editions {
		b.WriteString(string(e.Edition) + "=" + string(e.Availability) + ";")
	}
	return b.String()
}

func (v StatusView) Latencies() map[status.Edition]*int {
	m := map[status.Edition]*int{}
	for _, e := range v.Editions {
		m[e.Edition] = e.LatencyMS
	}
	return m
}

func (v StatusView) Overall() status.Availability {
	present := map[status.Availability]bool{}
	for _, e := range v.Editions {
		present[e.Availability] = true
	}
	for _, a := range []status.Availability{status.AvailOffline, status.AvailStale, status.AvailUnknown, status.AvailOnline} {
		if present[a] {
			return a
		}
	}
	return status.AvailUnknown
}

// GateLatency lets latency change the view only after a significant move or when a refresh is due.
func GateLatency(newLat time.Duration, shown *int, threshold time.Duration, refresh bool) *int {
	if newLat <= 0 {
		return nil
	}
	r := int(math.Round(float64(newLat.Microseconds()) / 1000))
	if refresh || shown == nil {
		return &r
	}
	if math.Abs(float64(r-*shown)) >= float64(threshold.Milliseconds()) {
		return &r
	}
	v := *shown
	return &v
}

type ViewOptions struct {
	Now        time.Time
	StaleAfter time.Duration
	Shown      map[status.Edition]*int
	Threshold  time.Duration
	Refresh    bool
	NamesLimit int
	Interval   time.Duration
}

func BuildView(statuses map[status.Edition]*status.ServerStatus, names []EditionName, o ViewOptions) StatusView {
	view := StatusView{Interval: o.Interval.String()}
	for _, en := range names {
		st := statuses[en.Edition]
		ev := EditionView{Edition: en.Edition, Name: en.Name, Address: en.Address, Availability: status.AvailUnknown, PlayerNames: []string{}}
		if st != nil {
			a := st.Availability(o.Now, o.StaleAfter)
			ev.Availability = a
			ev.Version = st.Version
			ev.Protocol = st.Protocol
			ev.MOTD = st.MOTDFormatted
			if len(st.Favicon) > 0 {
				ev.Icon, ev.IconHash = st.Favicon, Fingerprint(st.Favicon)
			}
			if st.StatusSince != nil {
				ev.StatusSince = st.StatusSince.Unix()
			}
			if a == status.AvailOnline {
				ev.PlayersOnline, ev.PlayersMax = st.PlayersOnline, st.PlayersMax
				n := min(len(st.PlayerNames), o.NamesLimit)
				ev.PlayerNames = append([]string{}, st.PlayerNames[:n]...)
				ev.NamesSource, ev.NamesComplete = st.PlayerNamesSource, st.PlayerNamesComplete
				ev.LatencyMS = GateLatency(st.Latency, o.Shown[en.Edition], o.Threshold, o.Refresh)
			}
			if a == status.AvailOffline {
				ev.Error = st.Error
			}
		}
		view.Editions = append(view.Editions, ev)
	}
	return view
}

// StatusMessage renders one card per edition.
func StatusMessage(v StatusView, renderedAt time.Time) Message {
	m := Message{Icons: map[string][]byte{}}
	for _, ev := range v.Editions {
		e := editionCard(ev, v.Interval, renderedAt)
		if len(ev.Icon) > 0 {
			name := string(ev.Edition) + ".png"
			m.Icons[name] = ev.Icon
			e.Thumbnail = &discordgo.MessageEmbedThumbnail{URL: "attachment://" + name}
		}
		m.Embeds = append(m.Embeds, e)
	}
	return m
}

func editionCard(ev EditionView, interval string, renderedAt time.Time) *discordgo.MessageEmbed {
	a := ev.Availability
	e := &discordgo.MessageEmbed{
		Title:       fmt.Sprintf("%s %s — %s", icon[a], Esc(ev.Name, 64), label[a]),
		Description: statusLine(ev),
		Color:       color[a],
		Timestamp:   renderedAt.UTC().Format(time.RFC3339),
		Footer:      &discordgo.MessageEmbedFooter{Text: "MC Status Bot • checked every " + interval},
	}
	e.Fields = append(e.Fields, field("General", generalLines(ev)))
	if a == status.AvailOnline {
		if motd := MOTDBlock(ev.MOTD); motd != "" {
			e.Fields = append(e.Fields, field("MOTD", motd))
		}
		e.Fields = append(e.Fields, field("Players", playerLines(ev)))
	}
	return e
}

func statusLine(ev EditionView) string {
	since := ""
	if ev.StatusSince > 0 {
		since = fmt.Sprintf(" since <t:%d:R>", ev.StatusSince)
	}
	switch ev.Availability {
	case status.AvailOnline:
		return "Server is reachable" + since + "."
	case status.AvailOffline:
		line := "Server is unreachable" + since + "."
		if ev.Error != "" {
			line += "\nReason: " + ev.Error.Describe()
		}
		return line
	case status.AvailStale:
		return "No recent check; the status is uncertain."
	}
	return "Not checked yet."
}

func generalLines(ev EditionView) string {
	var lines []string
	if ev.Address != "" {
		lines = append(lines, "**Address:** `"+ev.Address+"`")
	}
	lines = append(lines, "**Edition:** "+editionLabel[ev.Edition])
	if ev.Version != "" {
		lines = append(lines, "**Version:** "+Esc(ev.Version, 64))
	}
	if ev.Protocol > 0 {
		lines = append(lines, fmt.Sprintf("**Protocol:** %d", ev.Protocol))
	}
	if ev.LatencyMS != nil {
		lines = append(lines, fmt.Sprintf("**Latency:** %d ms", *ev.LatencyMS))
	}
	return strings.Join(lines, "\n")
}

func playerLines(ev EditionView) string {
	if ev.PlayersOnline == nil {
		return "No player information."
	}
	maxP := "?"
	if ev.PlayersMax != nil {
		maxP = fmt.Sprint(*ev.PlayersMax)
	}
	line := fmt.Sprintf("**Online:** %d / %s", *ev.PlayersOnline, maxP)
	if len(ev.PlayerNames) > 0 {
		esc := make([]string, len(ev.PlayerNames))
		for i, n := range ev.PlayerNames {
			esc[i] = Esc(n, 32)
		}
		line += "\n" + strings.Join(esc, ", ")
		if !ev.NamesComplete {
			line += "\n_Sample from the server; may not list everyone._"
		}
	}
	return line
}

// field builds a full-width embed field, cut to Discord's 1024-character limit.
func field(name, value string) *discordgo.MessageEmbedField {
	if r := []rune(value); len(r) > 1024 {
		value = string(r[:1023]) + "…"
	}
	return &discordgo.MessageEmbedField{Name: name, Value: value}
}
