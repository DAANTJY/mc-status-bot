package discord

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bwmarrin/discordgo"

	"mc-status-bot/internal/storage"
)

// GatewayInfo is exposed to the web UI.
type GatewayInfo struct {
	Connected     bool       `json:"connected"`
	LastConnected *time.Time `json:"last_connected"`
	Disconnects   int64      `json:"disconnects"`
	LatencyMS     *int64     `json:"latency_ms"`
}

// Bot owns the DiscordGo session. Heartbeats, RESUME and reconnects are handled by DiscordGo
// (ShouldReconnectOnError=true); we never implement gateway protocol ourselves.
type Bot struct {
	session  *discordgo.Session
	guildID  string
	statusCh string
	alertCh  string
	log      *slog.Logger
	cmds     *CommandContext
	kv       KVStore
	writer   Submitter
	ready    atomic.Bool
	lastConn atomic.Int64
	disconns atomic.Int64
	syncOnce sync.Once
}

func NewBot(token, guildID, statusChannel, alertChannel string, cmds *CommandContext, kv KVStore,
	writer Submitter, log *slog.Logger) (*Bot, error) {
	s, err := discordgo.New("Bot " + token)
	if err != nil {
		return nil, errors.New("create discord session")
	}
	s.Identify.Intents = discordgo.IntentsNone // no privileged (or any) intents; interactions need none
	s.ShouldReconnectOnError = true
	s.ShouldRetryOnRateLimit = false // 429 -> RateLimitError -> publisher waits RetryAfter
	s.MaxRestRetries = 0             // no library-level quick retries; our backoff policy decides
	s.Client = &http.Client{Timeout: 20 * time.Second}
	s.LogLevel = discordgo.LogWarning
	s.StateEnabled = false
	discordgo.Logger = func(msgL, _ int, format string, a ...interface{}) {
		// Routed through the redacting logger; DiscordGo debug output is never enabled.
		msg := fmt.Sprintf(format, a...)
		if msgL <= discordgo.LogError {
			log.Error("discordgo", "msg", msg)
		} else {
			log.Warn("discordgo", "msg", msg)
		}
	}
	b := &Bot{session: s, guildID: guildID, statusCh: statusChannel, alertCh: alertChannel, log: log, cmds: cmds,
		kv: kv, writer: writer}
	s.AddHandler(b.onReady)
	s.AddHandler(b.onResumed)
	s.AddHandler(b.onDisconnect)
	s.AddHandler(b.onInteraction)
	return b, nil
}

func (b *Bot) onReady(s *discordgo.Session, r *discordgo.Ready) {
	b.ready.Store(true)
	b.lastConn.Store(time.Now().Unix())
	b.log.Info("discord connected", "user_id", r.User.ID, "session_guilds", len(r.Guilds))
	b.syncOnce.Do(func() { go b.syncCommands(r.User.ID) })
}

func (b *Bot) onResumed(_ *discordgo.Session, _ *discordgo.Resumed) {
	b.ready.Store(true)
	b.lastConn.Store(time.Now().Unix())
	b.log.Info("discord session resumed")
}

func (b *Bot) onDisconnect(_ *discordgo.Session, _ *discordgo.Disconnect) {
	b.ready.Store(false)
	b.disconns.Add(1)
	b.log.Warn("discord disconnected; DiscordGo reconnects automatically")
}

// syncCommands only overwrites guild commands when their definition changed (saves API calls).
func (b *Bot) syncCommands(appID string) {
	cmds := Commands()
	hash := Fingerprint(cmds)
	key := "commands_hash:" + b.guildID
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if v, ok, err := b.kv.KVGet(ctx, key); err == nil && ok && v == hash {
		b.log.Info("slash commands unchanged; skipping sync")
		return
	}
	if _, err := b.session.ApplicationCommandBulkOverwrite(appID, b.guildID, cmds); err != nil {
		if st, _, ok := restStatus(err); ok && st == http.StatusForbidden {
			b.log.Error("cannot register slash commands: invite the bot with the applications.commands scope to the configured guild")
		} else {
			b.log.Error("slash command sync failed", "error", err)
		}
		return
	}
	b.writer.Submit(storage.KVSetStmt(key, hash))
	b.log.Info("slash commands synced", "count", len(cmds))
}

func (b *Bot) onInteraction(s *discordgo.Session, i *discordgo.InteractionCreate) {
	if i.Type != discordgo.InteractionApplicationCommand {
		return
	}
	reply := func(m Message) {
		if r := []rune(m.Content); len(r) > 2000 {
			m.Content = string(r[:1999]) + "…"
		}
		err := s.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
			Type: discordgo.InteractionResponseChannelMessageWithSource,
			Data: &discordgo.InteractionResponseData{Content: m.Content, Embeds: m.Embeds, Files: m.Files(),
				Flags: discordgo.MessageFlagsEphemeral, AllowedMentions: AllowNoMentions},
		})
		if err != nil {
			b.log.Warn("interaction response failed", "error", err)
		}
	}
	if i.GuildID != b.guildID {
		reply(textMessage("This bot is not available in this context."))
		return
	}
	data := i.ApplicationCommandData()
	opts := map[string]any{}
	for _, o := range data.Options {
		switch o.Type {
		case discordgo.ApplicationCommandOptionString:
			opts[o.Name] = o.StringValue()
		case discordgo.ApplicationCommandOptionInteger:
			opts[o.Name] = o.IntValue()
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second) // Discord wants a reply within 3s
	defer cancel()
	reply(b.cmds.Dispatch(ctx, data.Name, opts, b.session.HeartbeatLatency()))
}

// Run opens the gateway and keeps it open until ctx ends. If Open fails (network/DNS/token),
// it retries with bounded exponential backoff; monitoring is unaffected meanwhile.
func (b *Bot) Run(ctx context.Context) error {
	bo := Backoff{Base: 5 * time.Second, Cap: 15 * time.Minute}
	for ctx.Err() == nil {
		if err := b.session.Open(); err != nil {
			wait := bo.Next()
			b.log.Error("discord connect failed; monitoring continues", "error", err, "retry_in", wait.Round(time.Second))
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(wait):
			}
			continue
		}
		bo.Reset()
		<-ctx.Done()
	}
	b.ready.Store(false)
	if err := b.session.Close(); err != nil {
		b.log.Warn("discord close", "error", err)
	}
	return ctx.Err()
}

func (b *Bot) Ready() bool { return b.ready.Load() }

func (b *Bot) Info() GatewayInfo {
	gi := GatewayInfo{Connected: b.ready.Load(), Disconnects: b.disconns.Load()}
	if v := b.lastConn.Load(); v > 0 {
		t := time.Unix(v, 0).UTC()
		gi.LastConnected = &t
	}
	if gi.Connected {
		if l := b.session.HeartbeatLatency(); l > 0 {
			ms := l.Milliseconds()
			gi.LatencyMS = &ms
		}
	}
	return gi
}

func (b *Bot) FetchStatusMessage(id string) error {
	_, err := b.session.ChannelMessage(b.statusCh, id)
	return err
}

func (b *Bot) SendStatus(m Message) (string, error) {
	sent, err := b.session.ChannelMessageSendComplex(b.statusCh, &discordgo.MessageSend{
		Embeds: m.Embeds, Files: m.Files(), AllowedMentions: AllowNoMentions})
	if err != nil {
		return "", err
	}
	return sent.ID, nil
}

// EditStatus replaces the cards and the icons.
func (b *Bot) EditStatus(id string, m Message) error {
	empty := ""
	files := m.Files()
	keep := attachmentsFor(files)
	_, err := b.session.ChannelMessageEditComplex(&discordgo.MessageEdit{
		ID: id, Channel: b.statusCh, Content: &empty, Embeds: &m.Embeds,
		Files: files, Attachments: &keep, AllowedMentions: AllowNoMentions})
	return err
}

func (b *Bot) SendAlert(m Message) error {
	_, err := b.session.ChannelMessageSendComplex(b.alertCh, &discordgo.MessageSend{
		Content: m.Content, Embeds: m.Embeds, Files: m.Files(), AllowedMentions: AllowNoMentions})
	return err
}
