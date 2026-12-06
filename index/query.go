package index

import (
	"cmp"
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
	uris := i.definitions[lookup{scope, key}]
	out := make([]Definition, 0, len(uris))
	for uri := range uris {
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
	if len(out) > 1 {
		slices.SortFunc(out, defCmp)
	}
	return out, i.state(scope)
}
func (i *Index) References(scope Scope, key Key) ([]Use, State) {
	i.mu.RLock()
	defer i.mu.RUnlock()
	uris := i.dependencies[lookup{scope, key}]
	out := make([]Use, 0, len(uris))
	for uri := range uris {
		if e := i.files[uri]; e.serial == 0 {
			for _, r := range e.data.facts.References {
				if r.Target == key {
					out = append(out, Use{uri, e.revision, r})
				}
			}
		}
	}
	if len(out) > 1 {
		slices.SortFunc(out, func(a, b Use) int {
			return cmp.Or(cmp.Compare(a.URI, b.URI), cmp.Compare(a.Reference.Span.Start, b.Reference.Span.Start), cmp.Compare(a.Reference.Span.End, b.Reference.Span.End))
		})
	}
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
		hasPrefix := len(prefix) > 0
		hasQuery := len(query) > 0
		for m := s.first; m != nil; m = m.next {
			if res.Truncated && m.uri > res.Items[0].URI {
				continue
			}
			if e := m.file; e.serial == 0 {
				syms := e.data.facts.Symbols
				for idx := range syms {
					s := syms[idx]
					if hasPrefix && !strings.HasPrefix(string(s.Key), string(prefix)) {
						continue
					}
					if hasQuery && !strings.Contains(s.Name, query) {
						continue
					}
					keepSymbol(&res, Definition{e.uri, e.revision, s}, limit)
				}
			}
		}
		if len(res.Items) > 1 {
			slices.SortFunc(res.Items, defCmp)
		}
	}
	return res, nil
}

func siftDownDef(items []Definition, i, n int) {
	for {
		left := 2*i + 1
		if left >= n {
			return
		}
		largest := left
		if right := left + 1; right < n && defCmp(items[largest], items[right]) < 0 {
			largest = right
		}
		if defCmp(items[i], items[largest]) >= 0 {
			return
		}
		items[i], items[largest] = items[largest], items[i]
		i = largest
	}
}
func initDefHeap(items []Definition) {
	n := len(items)
	for i := n/2 - 1; i >= 0; i-- {
		siftDownDef(items, i, n)
	}
}
func keepSymbol(res *SymbolResult, item Definition, limit int) {
	if len(res.Items) < limit {
		res.Items = append(res.Items, item)
		return
	}
	if !res.Truncated {
		res.Truncated = true
		initDefHeap(res.Items)
	}
	if defCmp(item, res.Items[0]) < 0 {
		res.Items[0] = item
		siftDownDef(res.Items, 0, len(res.Items))
	}
}
func defCmp(a, b Definition) int {
	return cmp.Or(cmp.Compare(a.URI, b.URI), cmp.Compare(a.Symbol.Span.Start, b.Symbol.Span.Start), cmp.Compare(a.Symbol.Span.End, b.Symbol.Span.End), cmp.Compare(a.Symbol.ID, b.Symbol.ID))
}
