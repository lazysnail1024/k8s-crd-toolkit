package edit

import (
	"strings"
	"testing"

	"github.com/lazysnail1024/k8s-crd-toolkit/source"
)

func BenchmarkApply200Replacements(b *testing.B) {
	var buf strings.Builder
	repls := make([]Replacement, 0, 200)
	for range 200 {
		buf.WriteString(strings.Repeat("x: padding-line-for-realistic-file-size\n", 12))
		start := buf.Len()
		buf.WriteString("old_symbol_name")
		end := buf.Len()
		buf.WriteString("\n")
		repls = append(repls, Replacement{
			Span:         source.Span{Start: start, End: end},
			ExpectedText: "old_symbol_name",
			NewText:      "renamed_symbol_name",
		})
	}
	snap, err := source.New("file:///edit.yaml", 1, buf.String())
	if err != nil {
		b.Fatal(err)
	}
	plan := Plan{BaseRevision: 1, Replacements: repls}
	b.ReportAllocs()
	for b.Loop() {
		ns, err := Apply(snap, 2, plan)
		if err != nil || len(ns.Text()) == 0 {
			b.Fatal(err)
		}
	}
}
