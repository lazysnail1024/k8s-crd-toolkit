//go:build cgo && !purego

package parser

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

func TestWorkerPoolIdleReclaimAndClose(t *testing.T) {
	p := newWorkerPool(2, 40*time.Millisecond)
	defer p.Close()

	if got := p.activeWorkers(); got != 0 {
		t.Fatalf("expected 0 lazy workers before first parse, got %d", got)
	}

	ctx := context.Background()
	node, err := p.Parse(ctx, "? a\n: 1\n")
	if err != nil || node.Kind != "stream" {
		t.Fatalf("Parse failed: kind=%q err=%v", node.Kind, err)
	}
	if got := p.activeWorkers(); got == 0 {
		t.Fatalf("expected active worker right after parse")
	}

	deadline := time.Now().Add(2 * time.Second)
	for p.activeWorkers() != 0 && time.Now().Before(deadline) {
		time.Sleep(15 * time.Millisecond)
	}
	if got := p.activeWorkers(); got != 0 {
		t.Fatalf("expected idle workers to be reclaimed, still active=%d", got)
	}

	// Respawn transparently after idle reclamation.
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if n, err := p.Parse(ctx, "? k\n: v\n"); err != nil || n.Kind != "stream" {
				t.Errorf("respawn Parse failed: kind=%q err=%v", n.Kind, err)
			}
		}()
	}
	wg.Wait()

	if err := p.Close(); err != nil {
		t.Fatalf("Close failed: %v", err)
	}
	if got := p.activeWorkers(); got != 0 {
		t.Fatalf("expected 0 active workers after Close, got %d", got)
	}
	if _, err := p.Parse(ctx, "? a\n: 1\n"); !errors.Is(err, ErrClosed) {
		t.Fatalf("expected ErrClosed after Close, got %v", err)
	}
}

func TestWorkerPoolSubmitFastPathRejectsCanceledAndClosed(t *testing.T) {
	t.Run("canceled_ctx_with_idle_worker", func(t *testing.T) {
		p := newWorkerPool(1, time.Second)
		defer p.Close()

		// Warm up one idle worker parked on <-p.jobs.
		if _, err := p.Parse(context.Background(), "? a\n: 1\n"); err != nil {
			t.Fatalf("warmup Parse: %v", err)
		}
		if p.activeWorkers() != 1 {
			t.Fatalf("expected 1 active worker, got %d", p.activeWorkers())
		}
		time.Sleep(10 * time.Millisecond)

		canceledCtx, cancel := context.WithCancel(context.Background())
		cancel()

		for i := range 20 {
			job := parseJob{
				call:   &parseCall{ctx: canceledCtx, text: "? a\n: 1\n"},
				result: make(chan parseResult, 1),
			}
			err := p.submit(canceledCtx, job)
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("iter %d: submit with canceled ctx returned %v, want context.Canceled", i, err)
			}
		}
	})

	t.Run("concurrent_submit_and_close", func(t *testing.T) {
		for range 50 {
			p := newWorkerPool(2, time.Second)
			if _, err := p.Parse(context.Background(), "? a\n: 1\n"); err != nil {
				t.Fatalf("warmup Parse: %v", err)
			}
			start := make(chan struct{})
			var wg sync.WaitGroup
			for range 4 {
				wg.Add(1)
				go func() {
					defer wg.Done()
					<-start
					for range 10 {
						_, err := p.Parse(context.Background(), "? k\n: v\n")
						if err != nil && !errors.Is(err, ErrClosed) {
							t.Errorf("unexpected error during close race: %v", err)
							return
						}
					}
				}()
			}
			close(start)
			if err := p.Close(); err != nil {
				t.Fatalf("Close: %v", err)
			}
			wg.Wait()
			if got := p.activeWorkers(); got != 0 {
				t.Fatalf("expected 0 active workers after Close, got %d", got)
			}
		}
	})
}
