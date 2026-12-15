package discord

import (
	"context"
	"errors"
	"net/http"
	"time"

	"mc-status-bot/internal/status"
	"mc-status-bot/internal/storage"
)

func (p *Publisher) view(refresh bool) StatusView {
	var shown map[status.Edition]*int
	if p.lastView != nil {
		shown = p.lastView.Latencies()
	}
	return BuildView(p.statuses(), p.names, ViewOptions{
		Now: p.now(), StaleAfter: p.cfg.StaleAfter, Shown: shown, Threshold: p.cfg.LatencyThreshold,
		Refresh: refresh, NamesLimit: p.cfg.NamesLimit, Interval: p.cfg.PollInterval,
	})
}

func (p *Publisher) loadState(ctx context.Context) {
	if p.loaded {
		return
	}
	if id, ok, err := p.kv.KVGet(ctx, p.kvMessageKey()); err == nil && ok {
		p.messageID = id
	}
	if fp, ok, err := p.kv.KVGet(ctx, p.kvFPKey()); err == nil && ok {
		p.lastFP = fp
	}
	p.loaded = true
}

func (p *Publisher) statusStep(ctx context.Context, now time.Time) (time.Duration, bool) {
	p.loadState(ctx)

	if p.messageID != "" && !p.verified {
		// After a restart: reuse the stored message if it still exists.
		if err := p.target.FetchStatusMessage(p.messageID); err != nil {
			if !isUnknownMessage(err) {
				p.handleError(err, "fetch_status_message")
				return p.untilUnblocked(), true
			}
			p.log.Warn("stored status message no longer exists", "message_id", p.messageID)
			p.forgetMessage()
		} else {
			p.verified = true
			p.log.Info("status message found; reusing it", "message_id", p.messageID)
		}
	}

	refreshDue := p.lastRefresh.IsZero() || now.Sub(p.lastRefresh) >= p.cfg.RefreshInterval
	v := p.view(refreshDue)
	fp := v.Fingerprint()

	if p.messageID == "" {
		return p.createMessage(v, fp, now)
	}
	if fp == p.lastFP {
		if refreshDue {
			p.lastRefresh = now // nothing visible changed: no request, restart the refresh period
		}
		p.log.Debug("status unchanged; no discord request")
		return p.nextRefresh(now), true
	}
	priority := p.lastView == nil || v.AvailabilityKey() != p.lastView.AvailabilityKey()
	gap := p.cfg.MinEditInterval
	if priority {
		gap = p.cfg.PriorityInterval
	}
	if !p.lastEdit.IsZero() && now.Sub(p.lastEdit) < gap {
		wait := gap - now.Sub(p.lastEdit)
		p.log.Debug("status edit deferred by min interval", "wait", wait, "priority", priority)
		return wait, true
	}
	m := p.render(v)
	if err := p.target.EditStatus(p.messageID, m); err != nil {
		if isUnknownMessage(err) {
			return p.handleMissing(v, fp, now)
		}
		if p.iconsRejected(err, m) {
			return p.untilUnblocked(), true
		}
		p.handleError(err, "edit_status")
		return p.untilUnblocked(), true
	}
	p.commit(v, fp, now)
	p.log.Info("status message updated", "priority", priority, "overall", string(v.Overall()))
	return p.nextRefresh(now), true
}

// render builds the status message, without server icons once Discord refused them.
func (p *Publisher) render(v StatusView) Message {
	m := StatusMessage(v, p.now())
	if p.noIcons {
		m = m.withoutIcons()
	}
	return m
}

// iconsRejected handles a 403 on a message with server icons: the bot probably lacks the
// Attach Files permission. Icons are switched off and the message is retried once without them.
func (p *Publisher) iconsRejected(err error, m Message) bool {
	st, _, ok := restStatus(err)
	if !ok || st != http.StatusForbidden || len(m.Icons) == 0 || p.noIcons {
		return false
	}
	p.noIcons = true
	p.blockedUntil = p.now().Add(p.cfg.PriorityInterval)
	p.log.Warn("discord refused the server icon (missing Attach Files permission?); continuing without icons")
	return true
}

func (p *Publisher) nextRefresh(now time.Time) time.Duration {
	return max(time.Second, p.lastRefresh.Add(p.cfg.RefreshInterval).Sub(now))
}

func (p *Publisher) commit(v StatusView, fp string, now time.Time) {
	p.backoff.Reset()
	p.forbiddenLogged = false
	vc := v
	p.lastView, p.lastFP, p.lastEdit, p.lastRefresh = &vc, fp, now, now
	p.writer.Submit(storage.KVSetStmt(p.kvFPKey(), fp))
}

func (p *Publisher) forgetMessage() {
	p.messageID, p.verified, p.lastFP = "", false, ""
	p.writer.Submit(storage.KVDeleteStmt(p.kvMessageKey()))
	p.writer.Submit(storage.KVDeleteStmt(p.kvFPKey()))
}

// handleMissing: an edit returned 404 Unknown Message. Verify once, then recreate once.
func (p *Publisher) handleMissing(v StatusView, fp string, now time.Time) (time.Duration, bool) {
	err := p.target.FetchStatusMessage(p.messageID)
	if err == nil {
		p.handleError(errors.New("edit returned 404 for an existing message"), "edit_status")
		return p.untilUnblocked(), true
	}
	if !isUnknownMessage(err) {
		p.handleError(err, "verify_status_message")
		return p.untilUnblocked(), true
	}
	p.log.Warn("status message was deleted; recreating once", "message_id", p.messageID)
	p.forgetMessage()
	return p.createMessage(v, fp, now)
}

func (p *Publisher) createMessage(v StatusView, fp string, now time.Time) (time.Duration, bool) {
	kept := p.recreates[:0]
	for _, t := range p.recreates {
		if now.Sub(t) < 10*time.Minute {
			kept = append(kept, t)
		}
	}
	p.recreates = kept
	if len(p.recreates) >= 2 {
		p.log.Error("status message keeps disappearing; pausing status output (check who deletes it / permissions)")
		p.recreates = nil
		p.blockedUntil = now.Add(p.cfg.ForbiddenRetry)
		return p.cfg.ForbiddenRetry, true
	}
	m := p.render(v)
	id, err := p.target.SendStatus(m)
	if err != nil {
		if p.iconsRejected(err, m) {
			return p.untilUnblocked(), true
		}
		p.handleError(err, "send_status")
		return p.untilUnblocked(), true
	}
	p.recreates = append(p.recreates, now)
	p.messageID, p.verified = id, true
	p.writer.Submit(storage.KVSetStmt(p.kvMessageKey(), id))
	p.commit(v, fp, now)
	p.log.Info("status message created", "message_id", id)
	return p.nextRefresh(now), true
}
