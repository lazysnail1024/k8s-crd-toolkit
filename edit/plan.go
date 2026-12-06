// Package edit validates and applies atomic same-snapshot text replacement plans.
package edit

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/lazysnail1024/k8s-crd-toolkit/source"
)

type (
	Replacement struct {
		Span                  source.Span
		ExpectedText, NewText string
	}
	Plan struct {
		BaseRevision source.Revision
		Replacements []Replacement
	}
)

func Apply(base source.Snapshot, next source.Revision, p Plan) (source.Snapshot, error) {
	if p.BaseRevision != base.Revision() || next <= base.Revision() {
		return source.Snapshot{}, fmt.Errorf("edit: invalid revision transition")
	}
	rs := p.Replacements
	if len(rs) == 0 {
		return base.Apply(next, nil)
	}
	sorted := true
	newLen := len(base.Text())
	for i, r := range rs {
		text, err := base.Slice(r.Span)
		if err != nil {
			return source.Snapshot{}, fmt.Errorf("edit: replacement %d: %w", i, err)
		}
		if text != r.ExpectedText || !utf8.ValidString(r.NewText) {
			return source.Snapshot{}, fmt.Errorf("edit: replacement %d invalid", i)
		}
		newLen += len(r.NewText) - (r.Span.End - r.Span.Start)
		if i > 0 {
			prev := rs[i-1].Span
			if r.Span.Start < prev.Start || (r.Span.Start == prev.Start && r.Span.End < prev.End) {
				sorted = false
			}
		}
	}
	if !sorted {
		rs = append([]Replacement(nil), p.Replacements...)
		slices.SortFunc(rs, func(a, b Replacement) int {
			return cmp.Or(cmp.Compare(a.Span.Start, b.Span.Start), cmp.Compare(a.Span.End, b.Span.End))
		})
	}
	for i := 1; i < len(rs); i++ {
		if a, b := rs[i-1].Span, rs[i].Span; b.Start < a.End || (a.Start == a.End && b.Start == b.End && a.Start == b.Start) {
			return source.Snapshot{}, fmt.Errorf("edit: overlapping replacements")
		}
	}
	text := base.Text()
	var b strings.Builder
	b.Grow(newLen)
	cursor := 0
	for _, r := range rs {
		b.WriteString(text[cursor:r.Span.Start])
		b.WriteString(r.NewText)
		cursor = r.Span.End
	}
	b.WriteString(text[cursor:])
	return source.New(base.URI(), next, b.String())
}
