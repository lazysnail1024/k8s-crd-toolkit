package index

import (
	"cmp"
	"container/heap"
	"fmt"
	"slices"
	"strings"

	"github.com/lazysnail1024/k8s-crd-toolkit/source"
)

func (i *Index) state(scope Scope) State {
	if s := i.scopes[scope]; s != nil {
		return State{s.generation, s.pending}
	}
	return State{Generation: i.generation}
}
func (i *Index) GetFile(uri source.URI) (File, bool, State) {
	i.mu.RLock()
	defer i.mu.RUnlock()
	e := i.files[uri]
	if e == nil {
		return File{}, false, State{Generation: i.generation}
	}
	res := File{URI: e.uri, Scope: e.scope, Revision: e.revision, Fresh: e.serial == 0}
	if e.serial == 0 {
		f := e.data.facts
		res.Facts = Facts{f.SemanticDigest, append([]Symbol(nil), f.Symbols...), append([]Reference(nil), f.References...), append([]Key(nil), f.Dependencies...)}
	}
	return res, true, i.state(e.scope)
}
func (i *Index) Definitions(scope Scope, key Key) ([]Definition, State) {
	i.mu.RLock()
	defer i.mu.RUnlock()
	out := []Definition{}
	for uri := range i.definitions[lookup{scope, key}] {
		e := i.files[uri]
		if e.serial != 0 {
			continue
		}
		for _, s := range e.data.facts.Symbols {
			if s.Key == key {
				out = append(out, Definition{uri, e.revision, s})
			}
		}
	}
	slices.SortFunc(out, defCmp)
	return out, i.state(scope)
}
func (i *Index) References(scope Scope, key Key) ([]Use, State) {
	i.mu.RLock()
	defer i.mu.RUnlock()
	out := []Use{}
	for uri := range i.dependencies[lookup{scope, key}] {
		if e := i.files[uri]; e.serial == 0 {
			for _, r := range e.data.facts.References {
				if r.Target == key {
					out = append(out, Use{uri, e.revision, r})
				}
			}
		}
	}
	slices.SortFunc(out, func(a, b Use) int {
		return cmp.Or(cmp.Compare(a.URI, b.URI), cmp.Compare(a.Reference.Span.Start, b.Reference.Span.Start), cmp.Compare(a.Reference.Span.End, b.Reference.Span.End))
	})
	return out, i.state(scope)
}
func (i *Index) Dependents(scope Scope, key Key) ([]source.URI, State) {
	i.mu.RLock()
	defer i.mu.RUnlock()
	return sortedURIs(i.dependencies[lookup{scope, key}]), i.state(scope)
}
func (i *Index) Symbols(scope Scope, query string, limit int) (SymbolResult, error) {
	return i.SymbolsWithPrefix(scope, "", query, limit)
}
func (i *Index) SymbolsWithPrefix(scope Scope, prefix Key, query string, limit int) (SymbolResult, error) {
	if limit <= 0 {
		return SymbolResult{}, fmt.Errorf("index: symbol result limit must be positive")
	}
	i.mu.RLock()
	defer i.mu.RUnlock()
	res := SymbolResult{Items: []Definition{}, State: i.state(scope)}
	if s := i.scopes[scope]; s != nil {
		cands := &symbolHeap{&res}
		for m := s.first; m != nil; m = m.next {
			if e := m.file; e.serial == 0 {
				for _, s := range e.data.facts.Symbols {
					if !strings.HasPrefix(string(s.Key), string(prefix)) || !strings.Contains(s.Name, query) {
						continue
					}
					keepSymbol(cands, Definition{e.uri, e.revision, s}, limit)
				}
			}
		}
		slices.SortFunc(res.Items, defCmp)
	}
	return res, nil
}

type symbolHeap struct{ *SymbolResult }

func (h *symbolHeap) Len() int           { return len(h.Items) }
func (h *symbolHeap) Less(a, b int) bool { return defCmp(h.Items[b], h.Items[a]) < 0 }
func (h *symbolHeap) Swap(a, b int)      { h.Items[a], h.Items[b] = h.Items[b], h.Items[a] }
func (h *symbolHeap) Push(v any)         { h.Items = append(h.Items, v.(Definition)) }
func (h *symbolHeap) Pop() any {
	end := len(h.Items) - 1
	v := h.Items[end]
	h.Items[end], h.Items = Definition{}, h.Items[:end]
	return v
}
func keepSymbol(h *symbolHeap, item Definition, limit int) {
	if h.Len() < limit {
		h.Items = append(h.Items, item)
		return
	}
	if !h.Truncated {
		h.Truncated = true
		heap.Init(h)
	}
	if defCmp(item, h.Items[0]) < 0 {
		h.Items[0] = item
		heap.Fix(h, 0)
	}
}
func defCmp(a, b Definition) int {
	return cmp.Or(cmp.Compare(a.URI, b.URI), cmp.Compare(a.Symbol.Span.Start, b.Symbol.Span.Start), cmp.Compare(a.Symbol.Span.End, b.Symbol.Span.End), cmp.Compare(a.Symbol.ID, b.Symbol.ID))
}
