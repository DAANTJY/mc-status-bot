package monitor

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"mc-status-bot/internal/status"
)

type checkFunc = func(context.Context) status.CheckResult

func newPoller(name string, check checkFunc, onResult func(status.CheckResult), interval time.Duration, h *Health) *Poller[status.CheckResult] {
	return &Poller[status.CheckResult]{Name: name, Check: check, OnResult: onResult, Interval: interval, Timeout: 50 * time.Millisecond,
		JitterPct: 10, MaxBackoff: 4 * interval, Sem: make(chan struct{}, 2), Health: h, Log: slog.New(slog.DiscardHandler)}
}

func zeroPlayers(e status.Edition) checkFunc {
	return func(context.Context) status.CheckResult {
		return status.CheckResult{Edition: e, CheckedAt: time.Now().UTC(), Success: true, PlayersOnline: new(0)}
	}
}

// Scenario 1 + 2: online with 0 players keeps being polled every interval, independently per edition.
func TestPollsKeepRunningWithZeroPlayers(t *testing.T) {
	h := NewHealth([]string{"java", "bedrock"}, time.Second)
	var javaN, bedrockN atomic.Int64
	interval := 40 * time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), 600*time.Millisecond)
	defer cancel()
	var wg sync.WaitGroup
	for _, p := range []*Poller[status.CheckResult]{
		newPoller("java", zeroPlayers(status.Java), func(status.CheckResult) { javaN.Add(1) }, interval, h),
		newPoller("bedrock", zeroPlayers(status.Bedrock), func(status.CheckResult) { bedrockN.Add(1) }, interval, h),
	} {
		wg.Add(1)
		go func(p *Poller[status.CheckResult]) { defer wg.Done(); _ = p.Run(ctx) }(p)
	}
	wg.Wait()
	// 600ms / 40ms = 15 cycles nominal; jitter only shortens. Allow scheduler slack on CI.
	for name, n := range map[string]int64{"java": javaN.Load(), "bedrock": bedrockN.Load()} {
		if n < 10 {
			t.Errorf("%s polled only %d times", name, n)
		}
	}
}

// Offline endpoints are still polled at the normal cadence (no long sleep).
func TestOfflineStillPolled(t *testing.T) {
	h := NewHealth([]string{"java"}, time.Second)
	var n atomic.Int64
	fail := func(context.Context) status.CheckResult {
		return status.CheckResult{Edition: status.Java, CheckedAt: time.Now(), Error: status.ErrRefused}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
	defer cancel()
	_ = newPoller("java", fail, func(status.CheckResult) { n.Add(1) }, 40*time.Millisecond, h).Run(ctx)
	if n.Load() < 6 {
		t.Fatalf("offline endpoint polled only %d times", n.Load())
	}
}

// No overlapping checks per endpoint even if a check is slow.
func TestNoOverlap(t *testing.T) {
	h := NewHealth([]string{"java"}, time.Second)
	var inFlight, maxInFlight atomic.Int64
	slow := func(ctx context.Context) status.CheckResult {
		cur := inFlight.Add(1)
		for {
			m := maxInFlight.Load()
			if cur <= m || maxInFlight.CompareAndSwap(m, cur) {
				break
			}
		}
		time.Sleep(30 * time.Millisecond)
		inFlight.Add(-1)
		return status.CheckResult{Edition: status.Java, Success: true}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	p := newPoller("java", slow, func(status.CheckResult) {}, 10*time.Millisecond, h)
	p.Timeout = time.Second
	_ = p.Run(ctx)
	if maxInFlight.Load() != 1 {
		t.Fatalf("max in flight = %d", maxInFlight.Load())
	}
}

// A hanging check hits the hard timeout, delivers a timeout result and the loop continues.
func TestHardTimeoutDoesNotBlockNextCycle(t *testing.T) {
	h := NewHealth([]string{"java"}, time.Second)
	var timeouts atomic.Int64
	hang := func(ctx context.Context) status.CheckResult {
		<-ctx.Done()
		time.Sleep(500 * time.Millisecond)
		return status.CheckResult{}
	}
	p := newPoller("java", hang, func(r status.CheckResult) {
		if r.Error == status.ErrTimeout {
			timeouts.Add(1)
		}
	}, 20*time.Millisecond, h)
	p.Timeout = 10 * time.Millisecond
	p.OnTimeout = func() status.CheckResult { return status.CheckResult{Edition: status.Java, Error: status.ErrTimeout} }
	ctx, cancel := context.WithTimeout(context.Background(), 3500*time.Millisecond)
	defer cancel()
	_ = p.Run(ctx)
	if timeouts.Load() < 2 {
		t.Fatalf("expected repeated timeout results, got %d", timeouts.Load())
	}
}

// Scenario 16: a crashing (panicking) task is restarted by the supervisor.
func TestSupervisorRestartsCrashedTask(t *testing.T) {
	var runs atomic.Int64
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() {
		Supervise(ctx, slog.New(slog.DiscardHandler), "flaky", func(c context.Context) error {
			n := runs.Add(1)
			if n == 1 {
				panic("boom")
			}
			if n == 2 {
				return errors.New("returned unexpectedly")
			}
			<-c.Done()
			return c.Err()
		})
		close(done)
	}()
	deadline := time.Now().Add(3 * time.Second)
	for runs.Load() < 3 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if runs.Load() < 3 {
		t.Fatalf("task restarted %d times", runs.Load())
	}
	cancel()
	<-done
}

func TestPanickingCheckIsLocalErrorWithBackoff(t *testing.T) {
	h := NewHealth([]string{"java"}, time.Second)
	p := newPoller("java", func(context.Context) status.CheckResult { panic("bug") }, func(status.CheckResult) { t.Error("no result expected") }, 10*time.Millisecond, h)
	p.RunOnce(context.Background())
	if p.localErrors != 1 {
		t.Fatal("panic not counted as local error")
	}
	if d := p.nextDelay(); d < 18*time.Millisecond { // 2x interval minus max 10% jitter
		t.Fatalf("expected backoff, got %v", d)
	}
}

func TestJitterOnlyShortens(t *testing.T) {
	p := &Poller[status.CheckResult]{Interval: 5 * time.Second, JitterPct: 10, MaxBackoff: 15 * time.Second}
	for i := 0; i < 1000; i++ {
		d := p.nextDelay()
		if d > 5*time.Second || d < 4500*time.Millisecond {
			t.Fatalf("delay %v outside [4.5s, 5s]", d)
		}
	}
	p.consecutiveTimeouts = 100
	if d := p.nextDelay(); d > 15*time.Second {
		t.Fatalf("timeout backoff exceeds cap: %v", d)
	}
}

func TestHealthDetectsStalledPoller(t *testing.T) {
	h := NewHealth([]string{"java"}, 50*time.Millisecond)
	h.Mark("java")
	if ok, _ := h.Healthy(); !ok {
		t.Fatal("expected healthy")
	}
	time.Sleep(80 * time.Millisecond)
	if ok, _ := h.Healthy(); ok {
		t.Fatal("expected unhealthy after stall")
	}
	path := filepath.Join(t.TempDir(), "h.json")
	if err := h.WriteFile(path); err != nil {
		t.Fatal(err)
	}
	if ok, _ := CheckFile(path, time.Minute); ok {
		t.Fatal("file should report unhealthy")
	}
	_ = os.Remove(path)
	if ok, _ := CheckFile(path, time.Minute); ok {
		t.Fatal("missing file must be unhealthy")
	}
}
