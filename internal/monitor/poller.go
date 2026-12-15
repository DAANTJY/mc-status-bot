// Package monitor runs the always-on polling loops.
//
//   - One sequential loop per endpoint: never more than one in-flight check per endpoint.
//   - Polls regardless of player count or online state (offline servers keep being polled).
//   - time.Now() carries a monotonic reading, so scheduling is immune to wall-clock jumps.
//   - Jitter only shortens the interval, so it never increases worst-case detection delay.
//   - Backoff only for local errors (panics) or repeated timeouts, capped (default 15s).
//   - OnResult must be fast and do no I/O; Discord and SQLite are decoupled via queues.
package monitor

import (
	"context"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"time"

	"mc-status-bot/internal/status"
)

// Result is what a check returns. Failure is status.ErrNone on success.
type Result interface {
	Failure() status.ErrorCategory
}

type Poller[T Result] struct {
	Name       string
	Check      func(ctx context.Context) T // must honour ctx and never block past it
	OnResult   func(T)
	OnTimeout  func() T // result to deliver if the hard timeout fires
	Interval   time.Duration
	Timeout    time.Duration
	JitterPct  float64
	MaxBackoff time.Duration
	Sem        chan struct{} // bounds concurrency across all pollers
	Health     *Health
	Log        *slog.Logger

	localErrors         int
	consecutiveTimeouts int
}

type outcome[T Result] struct {
	result T
	panic  error
}

func (p *Poller[T]) nextDelay() time.Duration {
	base := p.Interval
	maxB := max(p.MaxBackoff, p.Interval)
	switch {
	case p.localErrors > 0:
		base = min(p.Interval<<min(p.localErrors, 8), maxB)
	case p.consecutiveTimeouts >= 3:
		// Stretch gently, capped. The endpoint is still polled.
		base = min(p.Interval+p.Interval*time.Duration(p.consecutiveTimeouts-2)/2, maxB)
	}
	j := p.JitterPct / 100 * rand.Float64()
	return time.Duration(float64(base) * (1 - j))
}

// RunOnce performs a single check with a hard deadline and panic protection.
func (p *Poller[T]) RunOnce(ctx context.Context) {
	start := time.Now()
	p.Log.Debug("check started", "endpoint", p.Name)
	select {
	case p.Sem <- struct{}{}:
	case <-ctx.Done():
		return
	}
	defer func() { <-p.Sem }()
	defer p.Health.Mark(p.Name)

	hardTimeout := p.Timeout + time.Second
	cctx, cancel := context.WithTimeout(ctx, hardTimeout)
	defer cancel()
	done := make(chan outcome[T], 1)
	go func() {
		defer func() {
			if r := recover(); r != nil {
				done <- outcome[T]{panic: fmt.Errorf("check panicked: %v", r)}
			}
		}()
		done <- outcome[T]{result: p.Check(cctx)}
	}()

	var out outcome[T]
	select {
	case out = <-done:
	case <-cctx.Done():
		if ctx.Err() != nil {
			return // shutting down
		}
		p.consecutiveTimeouts++
		p.localErrors = 0
		p.Log.Warn("check exceeded hard timeout", "endpoint", p.Name, "timeout", hardTimeout)
		if p.OnTimeout != nil {
			p.deliver(p.OnTimeout())
		}
		return
	}
	if out.panic != nil {
		p.localErrors++
		p.Log.Error("check crashed", "endpoint", p.Name, "error", out.panic, "local_errors", p.localErrors)
		return
	}

	p.localErrors = 0
	failure := out.result.Failure()
	if failure == status.ErrTimeout {
		p.consecutiveTimeouts++
	} else {
		p.consecutiveTimeouts = 0
	}
	p.Log.Debug("check finished", "endpoint", p.Name, "error", string(failure),
		"duration_ms", time.Since(start).Milliseconds())
	p.deliver(out.result)
}

func (p *Poller[T]) deliver(r T) {
	defer func() {
		if rec := recover(); rec != nil {
			p.Log.Error("result handler panicked", "endpoint", p.Name, "panic", fmt.Sprint(rec))
		}
	}()
	p.OnResult(r)
}

// Run polls until ctx is cancelled.
func (p *Poller[T]) Run(ctx context.Context) error {
	p.Log.Info("poller started", "endpoint", p.Name, "interval", p.Interval, "timeout", p.Timeout)
	next := time.Now()
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		p.RunOnce(ctx)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		next = next.Add(p.nextDelay())
		now := time.Now()
		if next.Before(now) {
			if lag := now.Sub(next); lag > p.Interval {
				p.Log.Warn("poll cycle delayed", "endpoint", p.Name, "lag", lag.Round(time.Millisecond))
			}
			next = now
		}
		timer.Reset(next.Sub(now))
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
		}
	}
}

// Supervise runs fn until ctx is done, restarting it with bounded backoff when it
// returns or panics unexpectedly.
func Supervise(ctx context.Context, log *slog.Logger, name string, fn func(context.Context) error) {
	failures := 0
	for ctx.Err() == nil {
		start := time.Now()
		err := func() (err error) {
			defer func() {
				if r := recover(); r != nil {
					err = fmt.Errorf("panic: %v", r)
				}
			}()
			return fn(ctx)
		}()
		if ctx.Err() != nil {
			return
		}
		if time.Since(start) > time.Minute {
			failures = 0
		}
		failures++
		delay := min(60*time.Second, 500*time.Millisecond<<min(failures, 10))
		delay = time.Duration(float64(delay) * (0.8 + 0.2*rand.Float64()))
		log.Error("task stopped unexpectedly; restarting", "task", name, "error", err, "attempt", failures, "delay", delay)
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
	}
}
