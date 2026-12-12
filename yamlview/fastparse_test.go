//go:build cgo && !purego

package yamlview

import (
	"context"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/lazysnail1024/k8s-crd-toolkit/source"
)

func equalNodes(t *testing.T, path string, got, want Node) {
	t.Helper()
	if got.Kind() != want.Kind() || got.Span() != want.Span() || got.Raw() != want.Raw() || got.Damaged() != want.Damaged() {
		t.Fatalf("%s mismatch:\n  got:  kind=%d span=%v damaged=%v raw=%q\n  want: kind=%d span=%v damaged=%v raw=%q",
			path, got.Kind(), got.Span(), got.Damaged(), got.Raw(),
			want.Kind(), want.Span(), want.Damaged(), want.Raw())
	}
	gm, wm := got.Members(), want.Members()
	if len(gm) != len(wm) {
		t.Fatalf("%s member count got=%d want=%d", path, len(gm), len(wm))
	}
	for i := range gm {
		equalNodes(t, fmt.Sprintf("%s.M[%d].K", path, i), gm[i].Key, wm[i].Key)
		equalNodes(t, fmt.Sprintf("%s.M[%d].V", path, i), gm[i].Value, wm[i].Value)
	}
	ge, we := got.Elements(), want.Elements()
	if len(ge) != len(we) {
		t.Fatalf("%s element count got=%d want=%d", path, len(ge), len(we))
	}
	for i := range ge {
		equalNodes(t, fmt.Sprintf("%s.E[%d]", path, i), ge[i], we[i])
	}
}

func TestFastParseMatchesFallback(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name     string
		text     string
		wantFast bool
	}{
		{"empty", "", true},
		{"comments-only", "# hello\n  # world\n", true},
		{"simple-map", "a: 1\nb: 2\n", true},
		{"duplicate-keys", "a: 1\na: 2\n", true},
		{"inline-comment", "a: one # tail\n", true},
		{"trailing-comments", "a: one\n# tail\n  \n# last\n", true},
		{"trailing-no-nl", "a: one\n#xxx", true},
		{"comment-tab", "a: one\n# tail\t\n", true},
		{"null-val", "a: # tail\nb:\nc: 1\n", true},
		{"null-only", "a: # tail\n", true},
		{"anchor-flow", "base: &x {a: 1}\ncopy: *x\n", true},
		{"anchor-block", "base: &x\n  a: 1\ncopy: *x\n", true},
		{"anchor-scalar", "a: &x hello\nb: *x\n", true},
		{"merge-flow", "base: &x {a: 1}\ncopy: *x\nmerge: {<<: *x, a: 2, a: 3}\nquoted: \"x\\ny\"\n", true},
		{"crlf-anchors", "label: \U0001f600\r\nfirst: &first {name: first, selected: 1}\r\nsecond: &second {name: second, extra: 2}\r\nmerged: {<<: [*first, *second], selected: 3}\r\nuse: *first\r\nindependent: yes\r\n", true},
		{"seq-of-maps", "- name: a\n  val: 1\n- name: b\n", true},
		{"nested-seq", "- - a\n  - b\n", true},
		{"empty-seq-item", "-\n- a\n", true},
		{"map-seq-same-indent", "a:\n- 1\n- 2\nb: 3\n", true},
		{"seq-in-map-trailing-nl", "spec:\n  templates:\n    - name: a\n      val: 1\n    - name: b\n", true},
		{"flow-empty", "a: {}\nb: []\n", true},
		{"flow-trailing-comma", "a: [1, 2, ]\nb: {x: 1, }\n", true},
		{"flow-multiline", "{\n  a: 1,\n  # c\n  b: 2\n} # tail\n", true},
		{"flow-empty-val", "a: {x:, y: 1}\n", true},
		{"block-scalar", "a: |\n  line1\n  line2\nb: 2\n", true},
		{"block-keep", "a: |+\n  line\n  # literal\n\n# tail\n", true},
		{"block-strip", "a: |-\n  line\n\n# tail\n", true},
		{"block-indent", "a: |2+\n  line\n\n # tail\n", true},
		{"block-first-hash", "a: |+\n # literal\n\n", true},
		{"block-folded", "a: >+\n  line\n  # literal\n\n# tail\n", true},
		{"block-eof", "a: |\n  line1\n  line2", true},
		{"block-crlf", "a: |+\r\n  line\r\n\r\n# tail\r\n", true},
		{"quoted-multiline", "a: \"first\n  # literal\n  last\" # tail\n", true},
		{"single-quoted", "a: 'it''s ok'\n", true},
		{"multi-doc", "---\na: 1\na: 2\nblock: |\n  ---\n  hi\nref: *x\n---\n- \u4e2d\n- \U0001f600\n---\n", true},
		{"empty-doc", "---\n", true},
		{"doc-leading-comment", "# lead\na: 1\n", true},
		{"doc-leading-blank", "\n\na: 1\n", true},
		{"unicode-comment", "a: one\n# \u6ce8\u91ca\U0001f600\n", true},
		{"flow-records", strings.Repeat("- {name: example, source: input, metadata: label, enabled: true, count: 2}\n", 10), true},
		// Cases that must cleanly fall back and match fallback behavior:
		{"directive", "%YAML 1.1\n---\na: 1\n", false},
		{"end-marker", "---\na: one # inside\n... # tail\n", false},
		{"broken-bracket", "---\na: [broken\n---\ngood: yes\n", false},
		{"tab-gap", "a: one\n# tail\n \t\n# last\n", false},
		{"unicode-break", "a: one\n# comment\u0085extra: two\n", false},
		{"explicit-tag", "a: !!str on\n", false},
		{"explicit-key", "? &k actual\n: val\n", false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			snap, err := source.New("file:///diff.yaml", 1, tc.text)
			if err != nil {
				t.Fatal(err)
			}
			got, ok, ferr := fastParse(ctx, tc.text)
			if ferr != nil {
				t.Fatalf("fastParse err: %v", ferr)
			}
			if ok != tc.wantFast {
				t.Fatalf("fastParse ok=%v want=%v", ok, tc.wantFast)
			}
			if !ok {
				return
			}
			want, werr := parseFallback(ctx, tc.text)
			if werr != nil {
				t.Fatalf("fallback err: %v", werr)
			}
			if len(got.Issues()) != len(want.Issues()) {
				t.Fatalf("issues got=%d want=%d", len(got.Issues()), len(want.Issues()))
			}
			gd, wd := got.Documents(), want.Documents()
			if len(gd) != len(wd) {
				t.Fatalf("docs got=%d want=%d", len(gd), len(wd))
			}
			for i := range gd {
				if gd[i].Span() != wd[i].Span() || gd[i].Complete() != wd[i].Complete() {
					t.Fatalf("doc[%d] got=(%v,%v) want=(%v,%v)", i, gd[i].Span(), gd[i].Complete(), wd[i].Span(), wd[i].Complete())
				}
				gcs, ge := gd[i].ContentSpan(snap)
				wcs, we := wd[i].ContentSpan(snap)
				if ge != nil || we != nil || gcs != wcs {
					t.Fatalf("doc[%d] contentSpan got=(%v,%v) want=(%v,%v)", i, gcs, ge, wcs, we)
				}
				equalNodes(t, fmt.Sprintf("doc[%d].root", i), gd[i].Root(), wd[i].Root())
			}
		})
	}
}

func FuzzFastParseMatchesFallback(f *testing.F) {
	for _, seed := range []string{
		"a: 1\nb: 2\n",
		"---\na: 1\n---\n- x\n",
		"a: [1, 2, {k: v}]\n",
		"a: |\n  line1\n  line2\n# tail\n",
		"base: &x {a: 1}\nuse: *x\n",
		"- name: a\n  items:\n    - 1\n    - 2\n",
		"a: \"hello\\nworld\"\nb: 'it''s'\n",
		"a:\n- 1\n- 2\nb: 3\n",
		"a: # c\nb:\n",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, text string) {
		if len(text) > 2048 {
			t.Skip()
		}
		snap, err := source.New("file:///fuzz.yaml", 1, text)
		if err != nil {
			t.Skip()
		}
		ctx := context.Background()
		got, ok, ferr := fastParse(ctx, text)
		if ferr != nil || !ok {
			return
		}
		want, werr := parseFallback(ctx, text)
		if werr != nil {
			t.Fatalf("fastParse succeeded on %q but fallback failed: %v", text, werr)
		}
		if len(got.Issues()) != len(want.Issues()) {
			t.Fatalf("issues mismatch on %q: got=%d want=%d", text, len(got.Issues()), len(want.Issues()))
		}
		gd, wd := got.Documents(), want.Documents()
		if len(gd) != len(wd) {
			t.Fatalf("docs mismatch on %q: got=%d want=%d", text, len(gd), len(wd))
		}
		for i := range gd {
			if gd[i].Span() != wd[i].Span() || gd[i].Complete() != wd[i].Complete() {
				t.Fatalf("doc[%d] on %q: got=(%v,%v) want=(%v,%v)", i, text, gd[i].Span(), gd[i].Complete(), wd[i].Span(), wd[i].Complete())
			}
			gcs, ge := gd[i].ContentSpan(snap)
			wcs, we := wd[i].ContentSpan(snap)
			if ge != nil || we != nil || gcs != wcs {
				t.Fatalf("doc[%d] contentSpan on %q: got=(%v,%v) want=(%v,%v)", i, text, gcs, ge, wcs, we)
			}
			equalNodes(t, fmt.Sprintf("doc[%d]", i), gd[i].Root(), wd[i].Root())
		}
	})
}

func TestDifferentialFastParseVsFallbackGenerated(t *testing.T) {
	ctx := context.Background()
	rng := rand.New(rand.NewPCG(2026, 7002))
	keys := []string{"a", "b", "name", "spec", "items", "x-ext", "'yes'", `"k1"`}
	scalars := []string{
		"1", "0", "-42", "true", "false", "null", "hello",
		`"hi\nworld"`, "'it''s'", "[]", "{}", "[1, 2, 3]", "{a: 1, b: true}",
		"|\n    line1\n    line2", "|-\n    strip", ">+\n    fold\n",
		"\u4e2d\u6587", "\U0001f600",
	}
	genDoc := func() string {
		var sb strings.Builder
		nl := "\n"
		if rng.IntN(4) == 0 {
			nl = "\r\n"
		}
		if rng.IntN(3) == 0 {
			sb.WriteString("---" + nl)
		}
		if rng.IntN(3) == 0 {
			sb.WriteString("# header comment" + nl)
		}
		entries := 1 + rng.IntN(5)
		for range entries {
			k := keys[rng.IntN(len(keys))]
			switch rng.IntN(5) {
			case 0:
				sb.WriteString(k + ": " + scalars[rng.IntN(len(scalars))] + nl)
			case 1:
				sb.WriteString(k + ":" + nl)
				for range 1 + rng.IntN(3) {
					sb.WriteString("  " + keys[rng.IntN(len(keys))] + ": " + scalars[rng.IntN(10)] + nl)
				}
			case 2:
				sb.WriteString(k + ":" + nl)
				indent := "  "
				if rng.IntN(2) == 0 {
					indent = ""
				}
				for range 1 + rng.IntN(3) {
					sb.WriteString(indent + "- " + scalars[rng.IntN(10)] + nl)
				}
			case 3:
				sb.WriteString(k + ": {" + nl + "  a: 1," + nl + "  # mid" + nl + "  b: 2" + nl + "}" + nl)
			case 4:
				sb.WriteString(k + ": # empty" + nl)
			}
		}
		return sb.String()
	}

	fastHits := 0
	for i := range 200 {
		text := genDoc()
		snap, err := source.New("file:///gen.yaml", 1, text)
		if err != nil {
			t.Fatalf("case %d: source.New: %v", i, err)
		}
		got, ok, ferr := fastParse(ctx, text)
		if ferr != nil {
			t.Fatalf("case %d: fastParse err=%v text=%q", i, ferr, text)
		}
		if !ok {
			continue
		}
		fastHits++
		want, werr := parseFallback(ctx, text)
		if werr != nil {
			t.Fatalf("case %d: fastParse succeeded but fallback failed (%v) on %q", i, werr, text)
		}
		if len(got.Issues()) != len(want.Issues()) {
			t.Fatalf("case %d: issues got=%d want=%d on %q", i, len(got.Issues()), len(want.Issues()), text)
		}
		gd, wd := got.Documents(), want.Documents()
		if len(gd) != len(wd) {
			t.Fatalf("case %d: docs got=%d want=%d on %q", i, len(gd), len(wd), text)
		}
		for d := range gd {
			if gd[d].Span() != wd[d].Span() || gd[d].Complete() != wd[d].Complete() {
				t.Fatalf("case %d doc[%d]: got=(%v,%v) want=(%v,%v)", i, d, gd[d].Span(), gd[d].Complete(), wd[d].Span(), wd[d].Complete())
			}
			gcs, ge := gd[d].ContentSpan(snap)
			wcs, we := wd[d].ContentSpan(snap)
			if ge != nil || we != nil || gcs != wcs {
				t.Fatalf("case %d doc[%d]: contentSpan got=(%v,%v) want=(%v,%v)", i, d, gcs, ge, wcs, we)
			}
			equalNodes(t, fmt.Sprintf("case%d.doc[%d]", i, d), gd[d].Root(), wd[d].Root())
			// Out-of-range MemberAt / ElementAt must return zero-value without panicking.
			root := gd[d].Root()
			if m := root.MemberAt(-1); m.Key.Kind() != 0 || m.Value.Kind() != 0 {
				t.Fatalf("case %d: MemberAt(-1) non-zero", i)
			}
			if m := root.MemberAt(len(root.Members()) + 1); m.Key.Kind() != 0 || m.Value.Kind() != 0 {
				t.Fatalf("case %d: MemberAt(oob) non-zero", i)
			}
			if e := root.ElementAt(-1); e.Kind() != 0 {
				t.Fatalf("case %d: ElementAt(-1) non-zero", i)
			}
		}
	}
	if fastHits < 50 {
		t.Fatalf("expected substantial fastParse coverage, got only %d/200 fast hits", fastHits)
	}
}
