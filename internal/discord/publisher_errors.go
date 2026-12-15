package discord

import (
	"errors"
	"net/http"
	"time"

	"github.com/bwmarrin/discordgo"
)

func restStatus(err error) (int, int, bool) {
	var re *discordgo.RESTError
	if errors.As(err, &re) && re.Response != nil {
		code := 0
		if re.Message != nil {
			code = re.Message.Code
		}
		return re.Response.StatusCode, code, true
	}
	return 0, 0, false
}

func isUnknownMessage(err error) bool {
	st, code, ok := restStatus(err)
	return ok && st == http.StatusNotFound && (code == discordgo.ErrCodeUnknownMessage || code == 0)
}

// handleError applies the error policy and sets blockedUntil. It never retries by itself.
func (p *Publisher) handleError(err error, action string) {
	now := p.now()
	var wait time.Duration
	var rle *discordgo.RateLimitError
	st, code, isREST := restStatus(err)
	switch {
	case errors.As(err, &rle) && rle.RateLimit != nil && rle.TooManyRequests != nil:
		wait = max(rle.RetryAfter, time.Second)
		p.log.Warn("discord rate limited (429); waiting retry_after", "action", action, "retry_after", wait)
	case isREST && st == http.StatusTooManyRequests:
		wait = p.backoff.Next()
		p.log.Warn("discord 429 without retry_after; backing off", "action", action, "wait", wait)
	case isREST && (st == http.StatusForbidden || st == http.StatusUnauthorized):
		wait = p.cfg.ForbiddenRetry
		if !p.forbiddenLogged {
			p.log.Error("discord permission error: not retrying until wait passes. The bot needs View Channel, "+
				"Send Messages, Embed Links and Read Message History in the configured channels",
				"action", action, "status", st, "code", code, "wait", wait)
			p.forbiddenLogged = true
		}
	case isREST && st == http.StatusNotFound:
		wait = p.cfg.ForbiddenRetry
		p.log.Error("discord channel not found; check DISCORD_*_CHANNEL_ID", "action", action, "code", code)
	case isREST && st >= 500:
		wait = p.backoff.Next()
		p.log.Warn("discord server error; backing off", "action", action, "status", st, "wait", wait)
	case isREST:
		wait = p.cfg.RetryMax
		p.log.Error("discord rejected request", "action", action, "status", st, "code", code)
	default: // network errors, timeouts and anything unexpected
		wait = p.backoff.Next()
		p.log.Warn("discord request failed; backing off", "action", action, "error", err, "wait", wait)
	}
	p.blockedUntil = now.Add(wait)
}
