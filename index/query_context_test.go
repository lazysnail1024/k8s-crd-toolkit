package index

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/lazysnail1024/k8s-crd-toolkit/source"
)

type queryWaitContext struct {
	context.Context
	checked chan struct{}
	once    sync.Once
}

func (c *queryWaitContext) Err() error {
	err := c.Context.Err()
	c.once.Do(func() { close(c.checked) })
	return err
}
func mustIdx[T any](v T, err error) func(*testing.T) T {
	return func(t *testing.T) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
}
func TestSymbolQueryCanceledWhileWaitingForLock(t *testing.T) {
	i := mustIdx(New(Limits{Files: 4, Symbols: 4, References: 4, Bytes: 4096}))(t)
	base, cancel := context.WithCancel(context.Background())
	defer cancel()
	ctx, done := &queryWaitContext{Context: base, checked: make(chan struct{})}, make(chan error, 1)
	i.mu.Lock()
	defer i.mu.Unlock()
	go func() {
		if res, err := i.SymbolsWithPrefixContext(ctx, "scope", "", "", 1, 1); res.Complete || res.Items != nil || res.Work != 0 {
			done <- errors.New("waiting query returned completed work")
		} else {
			done <- err
		}
	}()
	select {
	case <-ctx.checked:
	case <-time.After(time.Second):
		t.Fatal("query never reached cancellation boundary")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("waiting query: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("cancellation waited for lock")
	}
}
func TestSymbolQueryBatchDoesNotDrainWholeScope(t *testing.T) {
	i, syms := mustIdx(New(Limits{Files: 1, Symbols: 1024, References: 1, Bytes: 1 << 20}))(t), make([]Symbol, 1024)
	for n := range syms {
		sp := source.Span{Start: n, End: n + 1}
		syms[n] = Symbol{ID: SymbolID(string(rune(n + 1))), Key: "key", Span: sp, Selection: sp}
	}
	mustIdx(i.Commit(mustIdx(i.Begin("file:///symbols", "scope", 1))(t), Facts{Symbols: syms}))(t)
	st := i.scopes["scope"]
	cur := symbolCursor{member: st.first, symbol: -1}
	if items, work, err := i.symbolBatch(context.Background(), "scope", st.generation, &cur, 1025, nil); err != nil || work != 128 || len(items) != 127 || cur.member == nil {
		t.Fatalf("batch drained too much: work=%d items=%d remaining=%v err=%v", work, len(items), cur.member != nil, err)
	}
	if !i.mu.TryLock() {
		t.Fatal("query batch kept lock")
	}
	i.mu.Unlock()
}
func TestSymbolQueryGenerationCannotWrap(t *testing.T) {
	i := mustIdx(New(Limits{Files: 1, Symbols: 1, References: 1, Bytes: 4096}))(t)
	i.generation = ^uint64(0) - 1
	ticket := mustIdx(i.Begin("file:///last", "scope", 1))(t)
	if _, err := i.Commit(ticket, Facts{}); err == nil {
		t.Fatal("commit reused exhausted generation")
	}
	if _, err := i.Remove("file:///last"); err == nil {
		t.Fatal("remove reused exhausted generation")
	}
	if _, err := i.Begin("file:///last", "moved", 2); err == nil {
		t.Fatal("scope move reused exhausted generation")
	}
	if res, err := i.SymbolsWithPrefixContext(context.Background(), "scope", "", "", 1, 1); err != nil || !res.Complete || res.State.Generation != ^uint64(0) || res.State.Pending != 1 || res.Work != 1 || len(res.Items) != 0 {
		t.Fatalf("rejected mutations changed generation: %+v %v", res, err)
	}
}
