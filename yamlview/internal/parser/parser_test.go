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
