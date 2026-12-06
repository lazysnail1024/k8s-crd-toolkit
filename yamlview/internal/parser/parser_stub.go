//go:build !cgo || purego

package parser

import (
	"context"
	"time"
)

type stubBackend struct{}

var defaultBackend Backend = stubBackend{}

// Default returns the process-wide fallback backend.
func Default() Backend { return defaultBackend }

// New creates an isolated fallback backend instance with explicit lifecycle.
func New(maxWorkers int, idleExpiry time.Duration) Backend { return stubBackend{} }

func (stubBackend) Parse(ctx context.Context, _ string) (Node, error) {
	if err := ctx.Err(); err != nil {
		return Node{}, err
	}
	return Node{}, ErrNativeUnavailable
}

func (stubBackend) Close() error { return nil }
