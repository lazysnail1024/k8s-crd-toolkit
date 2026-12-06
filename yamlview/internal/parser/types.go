// Package parser owns the fallback YAML CST backend. Only copied Go values escape.
package parser

import (
	"context"
	"errors"
)

// ErrNativeUnavailable is returned when a document requires the Tree-sitter
// fallback backend, but the binary was built with purego or CGO disabled.
var ErrNativeUnavailable = errors.New("yamlview: native parser unavailable in purego build")

// ErrClosed is returned when a parser backend is used after Close.
var ErrClosed = errors.New("yamlview: parser backend closed")

// Node is the backend-agnostic CST node copied out of a fallback parser.
type Node struct {
	Kind             string
	Start, End       int
	Damaged, Missing bool
	Children         []Node
	Fields           []string
}

// Backend defines the fallback YAML parsing interface with explicit lifecycle.
type Backend interface {
	Parse(ctx context.Context, text string) (Node, error)
	Close() error
}

// Parse delegates to the process default fallback backend.
func Parse(ctx context.Context, text string) (Node, error) {
	return Default().Parse(ctx, text)
}
