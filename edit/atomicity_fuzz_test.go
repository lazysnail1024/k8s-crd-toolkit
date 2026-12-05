package edit_test

import (
	"testing"
	"unicode/utf8"

	"github.com/lazysnail1024/k8s-crd-toolkit/edit"
	"github.com/lazysnail1024/k8s-crd-toolkit/source"
)

func FuzzAtomicEdit(f *testing.F) {
	f.Add("before", "after")
	f.Add("\u4e2d\r\n", "\U0001f600")
	f.Fuzz(func(t *testing.T, before, after string) {
		if len(before)+len(after) > 4096 || !utf8.ValidString(before) || !utf8.ValidString(after) {
			t.Skip()
		}
		s, _ := source.New("file:///fuzz", 1, before)
		plan := edit.Plan{BaseRevision: 1, Replacements: []edit.Replacement{{Span: source.Span{End: len(before)}, ExpectedText: before, NewText: after}}}
		if got, err := edit.Apply(s, 2, plan); err != nil || got.Text() != after || s.Text() != before {
			t.Fatal("replacement or immutability")
		}
		plan.BaseRevision = 0
		if _, err := edit.Apply(s, 2, plan); err == nil {
			t.Fatal("stale revision accepted")
		}
		plan.BaseRevision, plan.Replacements[0].ExpectedText = 1, before+"!"
		if _, err := edit.Apply(s, 2, plan); err == nil || s.Text() != before {
			t.Fatal("wrong source accepted")
		}
	})
}
