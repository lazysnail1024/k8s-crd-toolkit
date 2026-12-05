// Package index stores bounded, caller-defined symbol and dependency summaries.
package index

import (
	"errors"

	"github.com/lazysnail1024/k8s-crd-toolkit/source"
)

type (
	Scope    string
	Key      string
	SymbolID string
	Symbol   struct {
		ID              SymbolID
		Key             Key
		Name, Kind      string
		Span, Selection source.Span
	}
	Reference struct {
		Target Key
		Span   source.Span
	}
	Facts struct {
		SemanticDigest [32]byte
		Symbols        []Symbol
		References     []Reference
		Dependencies   []Key
	}
	Limits struct{ Files, Symbols, References, Bytes int }
	Ticket struct {
		owner  *identity
		uri    source.URI
		serial uint64
	}
	State struct {
		Generation uint64
		Pending    int
	}
	File struct {
		URI      source.URI
		Scope    Scope
		Revision source.Revision
		Fresh    bool
		Facts    Facts
	}
	Definition struct {
		URI      source.URI
		Revision source.Revision
		Symbol   Symbol
	}
	Use struct {
		URI       source.URI
		Revision  source.Revision
		Reference Reference
	}
	SymbolResult struct {
		Items     []Definition
		State     State
		Truncated bool
	}
	SymbolQueryResult struct {
		Items               []Definition
		State               State
		Truncated, Complete bool
		Work                int
	}
	Change struct {
		Generation      uint64
		SemanticChanged bool
		Affected        []source.URI
	}
)

var (
	ErrStaleTicket  = errors.New("index: stale ticket")
	ErrLimit        = errors.New("index: capacity exceeded")
	ErrNoPrevious   = errors.New("index: no retained facts for this scope")
	ErrQueryBudget  = errors.New("index: symbol query work budget exhausted")
	ErrQueryChanged = errors.New("index: symbol query scope changed")
)
