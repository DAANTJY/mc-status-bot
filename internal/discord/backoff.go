package discord

import (
	"math/rand/v2"
	"time"
)

// Backoff: bounded exponential backoff with "equal jitter" (never below half the ceiling).
type Backoff struct {
	Base, Cap time.Duration
	failures  int
}

func (b *Backoff) Next() time.Duration {
	b.failures++
	ceiling := min(b.Cap, b.Base<<min(b.failures-1, 16))
	half := ceiling / 2
	return half + time.Duration(rand.Int64N(int64(half)+1))
}

func (b *Backoff) Reset() { b.failures = 0 }
