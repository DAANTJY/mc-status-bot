package storage

import (
	"context"
	"log/slog"
	"sync/atomic"
	"time"
)

// Writer serializes all writes through one goroutine and batches them into short transactions.
// Order is preserved (e.g. insert-event before mark-delivered). Submit never blocks: monitoring
// must never wait on disk; on overload writes are dropped and counted.
type Writer struct {
	store    *Store
	ch       chan Statement
	log      *slog.Logger
	dropped  atomic.Int64
	maxBatch int
	done     chan struct{}
}

func NewWriter(store *Store, log *slog.Logger, capacity int) *Writer {
	return &Writer{store: store, ch: make(chan Statement, capacity), log: log, maxBatch: 200, done: make(chan struct{})}
}

func (w *Writer) Submit(st Statement) {
	select {
	case w.ch <- st:
	default:
		n := w.dropped.Add(1)
		if n == 1 || n == 10 || n%1000 == 0 {
			w.log.Warn("storage queue full; dropping writes", "dropped", n)
		}
	}
}

func (w *Writer) Dropped() int64 { return w.dropped.Load() }

// Run writes until ctx is cancelled, then drains what is still queued before returning.
func (w *Writer) Run(ctx context.Context) error {
	defer close(w.done)
	for {
		select {
		case <-ctx.Done():
			w.drain()
			return nil
		case st := <-w.ch:
			batch := w.collect(st)
			w.write(context.Background(), batch)
		}
	}
}

func (w *Writer) collect(first Statement) []Statement {
	batch := []Statement{first}
	for len(batch) < w.maxBatch {
		select {
		case st := <-w.ch:
			batch = append(batch, st)
		default:
			return batch
		}
	}
	return batch
}

func (w *Writer) write(ctx context.Context, batch []Statement) {
	defer func() {
		for _, st := range batch {
			if st.notify != nil {
				close(st.notify)
			}
		}
	}()
	for attempt := 0; attempt < 3; attempt++ {
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		err := w.store.ExecBatch(ctx, batch)
		cancel()
		if err == nil {
			return
		}
		w.log.Error("sqlite write failed", "error", err, "statements", len(batch), "attempt", attempt+1)
		time.Sleep(time.Duration(attempt+1) * 200 * time.Millisecond)
	}
}

func (w *Writer) drain() {
	for {
		select {
		case st := <-w.ch:
			w.write(context.Background(), w.collect(st))
		default:
			return
		}
	}
}

// Wait blocks until Run has returned (after drain) or the timeout passes.
func (w *Writer) Wait(timeout time.Duration) bool {
	select {
	case <-w.done:
		return true
	case <-time.After(timeout):
		return false
	}
}

// Flush blocks until everything submitted before it has been written (or timeout).
func (w *Writer) Flush(timeout time.Duration) bool {
	ch := make(chan struct{})
	select {
	case w.ch <- Statement{notify: ch}:
	case <-time.After(timeout):
		return false
	}
	select {
	case <-ch:
		return true
	case <-time.After(timeout):
		return false
	}
}
