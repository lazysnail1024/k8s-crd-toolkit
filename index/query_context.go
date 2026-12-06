package index

import (
	"context"
	"fmt"
	"strings"
	"time"
)

const symbolQueryBatch = 128

type symbolCursor struct {
	member *scopeMember
	symbol int
}

func (i *Index) SymbolsWithPrefixContext(ctx context.Context, scope Scope, prefix Key, query string, limit, maxWork int) (SymbolQueryResult, error) {
	var result SymbolQueryResult
	if ctx == nil || limit <= 0 || maxWork <= 0 {
		return result, fmt.Errorf("index: context and positive result/work limits required")
	}
	if err := i.lockSymbolQuery(ctx); err != nil {
		return result, err
	}
	cursor := symbolCursor{symbol: -1}
	if st := i.scopes[scope]; st != nil {
		result.State, cursor.member = State{st.generation, st.pending}, st.first
	}
	i.mu.RUnlock()
	kept := SymbolResult{Items: []Definition{}}
	hasPrefix := len(prefix) > 0
	hasQuery := len(query) > 0
	var storage [symbolQueryBatch]Definition
	for cursor.member != nil {
		items, used, err := i.symbolBatch(ctx, scope, result.State.Generation, &cursor, maxWork-result.Work, storage[:0])
		if result.Work += used; err != nil {
			return result, err
		}
		for idx := range items {
			if err := ctx.Err(); err != nil {
				clear(storage[:len(items)])
				return result, err
			}
			item := items[idx]
			if kept.Truncated && item.URI > kept.Items[0].URI {
				continue
			}
			if (!hasPrefix || strings.HasPrefix(string(item.Symbol.Key), string(prefix))) && (!hasQuery || strings.Contains(item.Symbol.Name, query)) {
				keepSymbol(&kept, item, limit)
			}
		}
		clear(storage[:len(items)])
		if err := ctx.Err(); err != nil {
			return result, err
		}
	}
	if !kept.Truncated {
		initDefHeap(kept.Items)
	}
	items := kept.Items
	for n := len(items); n > 1; n-- {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		items[0], items[n-1] = items[n-1], items[0]
		siftDownDef(items, 0, n-1)
	}
	if len(items) == 1 {
		if err := ctx.Err(); err != nil {
			return result, err
		}
	}
	if err := i.lockSymbolQuery(ctx); err != nil {
		return result, err
	}
	valid := i.symbolScopeUnchanged(scope, result.State.Generation)
	i.mu.RUnlock()
	if !valid {
		return result, ErrQueryChanged
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	result.Items, result.Truncated, result.Complete = items, kept.Truncated, true
	return result, nil
}
func (i *Index) lockSymbolQuery(ctx context.Context) error {
	if err := ctx.Err(); err != nil || i.mu.TryRLock() {
		return err
	}
	timer := time.NewTicker(time.Millisecond)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			if err := ctx.Err(); err != nil || i.mu.TryRLock() {
				return err
			}
		}
	}
}
func (i *Index) symbolScopeUnchanged(scope Scope, generation uint64) bool {
	cur := i.scopes[scope]
	return (cur == nil && generation == 0) || (cur != nil && cur.generation == generation)
}
func (i *Index) symbolBatch(ctx context.Context, scope Scope, generation uint64, cursor *symbolCursor, budget int, items []Definition) ([]Definition, int, error) {
	if err := i.lockSymbolQuery(ctx); err != nil {
		return nil, 0, err
	}
	defer i.mu.RUnlock()
	if !i.symbolScopeUnchanged(scope, generation) {
		return nil, 0, ErrQueryChanged
	}
	used := 0
	for cursor.member != nil && used < symbolQueryBatch {
		if used == budget {
			return nil, used, ErrQueryBudget
		}
		file := cursor.member.file
		if cursor.symbol == -1 {
			used++ // A pending or symbol-free file still costs one visit.
			cursor.symbol = 0
		} else {
			used++
			items = append(items, Definition{file.uri, file.revision, file.data.facts.Symbols[cursor.symbol]})
			cursor.symbol++
		}
		if file.serial != 0 || cursor.symbol == len(file.data.facts.Symbols) {
			cursor.member, cursor.symbol = cursor.member.next, -1
		}
	}
	return items, used, nil
}
