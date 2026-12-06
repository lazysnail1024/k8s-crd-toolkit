package index

import (
	"fmt"
	"strings"

	"github.com/lazysnail1024/k8s-crd-toolkit/source"
)

func useCount(f Facts) int         { return len(f.References) + len(f.Dependencies) }
func validSpan(s source.Span) bool { return s.Start >= 0 && s.End >= s.Start }

func (i *Index) measure(f Facts) (int, error) {
	if len(f.Symbols) > i.limits.Symbols || len(f.References) > i.limits.References || len(f.Dependencies) > i.limits.References-len(f.References) {
		return 0, ErrLimit
	}
	bytes := 0
	for _, s := range f.Symbols {
		n := len(s.ID) + len(s.Key) + len(s.Name) + len(s.Kind)
		if len(s.ID) > i.limits.Bytes-bytes || len(s.Key) > i.limits.Bytes-bytes-len(s.ID) || len(s.Name) > i.limits.Bytes-bytes-len(s.ID)-len(s.Key) || n > i.limits.Bytes-bytes {
			return 0, ErrLimit
		}
		bytes += n
	}
	for _, r := range f.References {
		if len(r.Target) > i.limits.Bytes-bytes {
			return 0, ErrLimit
		}
		bytes += len(r.Target)
	}
	for _, k := range f.Dependencies {
		if len(k) > i.limits.Bytes-bytes {
			return 0, ErrLimit
		}
		bytes += len(k)
	}
	return bytes, nil
}
func (i *Index) fits(old *stored, f Facts, bytes int) bool {
	syms, uses, strs := i.symbols, i.uses, i.strings
	if old != nil {
		syms, uses, strs = syms-len(old.facts.Symbols), uses-useCount(old.facts), strs-old.bytes
	}
	return len(f.Symbols) <= i.limits.Symbols-syms && useCount(f) <= i.limits.References-uses && bytes <= i.limits.Bytes-strs
}
func validate(f Facts) error {
	if len(f.Symbols) == 1 {
		s := f.Symbols[0]
		if s.ID == "" || s.Key == "" || !validSpan(s.Span) || !validSpan(s.Selection) || s.Selection.Start < s.Span.Start || s.Selection.End > s.Span.End {
			return fmt.Errorf("index: invalid or duplicate symbol")
		}
	} else if len(f.Symbols) > 1 {
		ids := make(map[SymbolID]struct{}, len(f.Symbols))
		for _, s := range f.Symbols {
			if _, dup := ids[s.ID]; dup || s.ID == "" || s.Key == "" || !validSpan(s.Span) || !validSpan(s.Selection) || s.Selection.Start < s.Span.Start || s.Selection.End > s.Span.End {
				return fmt.Errorf("index: invalid or duplicate symbol")
			}
			ids[s.ID] = struct{}{}
		}
	}
	for _, r := range f.References {
		if r.Target == "" || !validSpan(r.Span) {
			return fmt.Errorf("index: invalid reference")
		}
	}
	for _, k := range f.Dependencies {
		if k == "" {
			return fmt.Errorf("index: empty dependency key")
		}
	}
	return nil
}
func cloneFacts(f Facts) Facts {
	next := Facts{f.SemanticDigest, append([]Symbol(nil), f.Symbols...), append([]Reference(nil), f.References...), append([]Key(nil), f.Dependencies...)}
	for n, s := range next.Symbols {
		s.ID, s.Key = SymbolID(strings.Clone(string(s.ID))), Key(strings.Clone(string(s.Key)))
		s.Name, s.Kind = strings.Clone(s.Name), strings.Clone(s.Kind)
		next.Symbols[n] = s
	}
	for n, r := range next.References {
		next.References[n].Target = Key(strings.Clone(string(r.Target)))
	}
	for n, k := range next.Dependencies {
		next.Dependencies[n] = Key(strings.Clone(string(k)))
	}
	return next
}
func sameKeyBag[T any](a, b []T, key func(T) Key) bool {
	if len(a) == 0 {
		return true
	}
	if len(a) == 1 {
		return key(a[0]) == key(b[0])
	}
	counts := make(map[Key]int, len(a))
	for _, v := range a {
		counts[key(v)]++
	}
	for _, v := range b {
		if k := key(v); counts[k] == 0 {
			return false
		} else {
			counts[k]--
		}
	}
	return true
}
func normSym(s Symbol) Symbol {
	s.Span, s.Selection = source.Span{}, source.Span{}
	return s
}
func sameMeaning(a, b Facts) bool {
	if a.SemanticDigest != b.SemanticDigest || len(a.Symbols) != len(b.Symbols) || len(a.References) != len(b.References) || len(a.Dependencies) != len(b.Dependencies) {
		return false
	}
	if len(a.Symbols) == 1 {
		if normSym(a.Symbols[0]) != normSym(b.Symbols[0]) {
			return false
		}
	} else if len(a.Symbols) > 1 {
		syms := make(map[SymbolID]Symbol, len(a.Symbols))
		for _, s := range a.Symbols {
			s = normSym(s)
			syms[s.ID] = s
		}
		for _, s := range b.Symbols {
			s = normSym(s)
			if syms[s.ID] != s {
				return false
			}
		}
	}
	return sameKeyBag(a.References, b.References, func(r Reference) Key { return r.Target }) && sameKeyBag(a.Dependencies, b.Dependencies, func(k Key) Key { return k })
}
