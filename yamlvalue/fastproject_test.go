package yamlvalue

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/lazysnail1024/k8s-crd-toolkit/source"
	"github.com/lazysnail1024/k8s-crd-toolkit/yamlview"
	"sigs.k8s.io/yaml"
)

func projectFastForTest(ctx context.Context, text string) (any, string, bool, error) {
	snap, err := source.New("file:///test.yaml", 1, text)
	if err != nil {
		return nil, "", false, err
	}
	v, err := yamlview.Parse(ctx, snap)
	if err != nil || len(v.Documents()) != 1 || !v.Documents()[0].Complete() {
		return nil, "", false, nil
	}
	doc := v.Documents()[0]
	span, err := doc.ContentSpan(snap)
	if err != nil {
		return nil, "", false, err
	}
	raw, err := documentText(snap, span)
	if err != nil {
		return nil, "", false, err
	}
	if strings.ContainsAny(raw, "!&") {
		return nil, raw, false, nil
	}
	rawStart := span.Start
	if ls := strings.LastIndexByte(snap.Text()[:span.Start], '\n') + 1; strings.Trim(snap.Text()[ls:span.Start], " \t\r") == "" {
		rawStart = ls
	}
	val, ok, err := fastProjectFromView(ctx, raw, rawStart, doc.Root(), 0)
	return val, raw, ok, err
}

func TestFastProjectMatchesStrictYAML(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name     string
		raw      string
		wantFast bool
	}{
		{"simple", "apiVersion: example.io/v1\nkind: Widget\ncount: 2\n", true},
		{"flags-and-urls", "command: [sh, -c]\nargs: [--port, \"8080\"]\nurl: https://example.com:8443/v1\n", true},
		{"yaml11-bools", "a: yes\nb: no\nc: on\nd: off\ne: y\nf: n\ng: true\nh: false\ni: null\nj: ~\n", true},
		{"mixed-case-strings", "oN: value\nyEs: value\nnUlL: value\nfalsePositive: 1\n", true},
		{"neg-and-zero", "z: 0\nneg: -42\nstr: -foo\n", true},
		{"quoted-keys-vals", "'yes': 'it''s'\n\"on\": \"a\\nb\\tc\\\"d\"\n'42': \"hello\"\n", true},
		{"nested-flow", "- {name: a, items: [1, 2, true, null], empty: {}, seq: []}\n- {name: b, x: }\n", true},
		{"flow-nospace-colon", "{name: b, x:}\n", false},
		{"same-indent-seq", "a:\n- 1\n- 2\nb: 3\n", true},
		{"comments", "a: one # tail\n# mid\nb: two\n", true},
		{"crlf", "a: 1\r\nb: [x, y]\r\n", true},
		{"doc-marker", "---\na: 1\nb: 2\n", true},
		{"unicode", "caf\u00e9: \U0001f600\n", true},
		{"cjk", "desc: \u4e2d\u6587\u6ce8\u91ca\n# \u4e2d\u6587\nname: ok\n", true},
		// Must fall back cleanly:
		{"date-key", "2001-12-14: value\n", false},
		{"float", "pi: 3.14\n", false},
		{"octal", "mode: 0755\n", false},
		{"hex", "mask: 0x20\n", false},
		{"duplicate", "a: 1\na: 2\n", false},
		{"bool-key", "on: value\n", false},
		{"int-key", "42: value\n", false},
		{"merge-key", "<<: value\n", false},
		{"block-scalar", "a: |\n  hi\n", false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, docRaw, ok, err := projectFastForTest(ctx, tc.raw)
			if err != nil {
				t.Fatalf("unexpected err: %v", err)
			}
			if ok != tc.wantFast {
				t.Fatalf("ok=%v want=%v", ok, tc.wantFast)
			}
			if !ok {
				return
			}
			data, yerr := yaml.YAMLToJSONStrict([]byte(docRaw))
			if yerr != nil {
				t.Fatalf("fastProject succeeded but YAMLToJSONStrict failed: %v", yerr)
			}
			want, derr := decodeJSONNumber(data)
			if derr != nil {
				t.Fatalf("decodeJSONNumber failed: %v", derr)
			}
			if !reflect.DeepEqual(got, want) {
				gb, _ := json.Marshal(got)
				wb, _ := json.Marshal(want)
				t.Fatalf("mismatch:\n  got:  %s (%#v)\n  want: %s (%#v)", gb, got, wb, want)
			}
		})
	}
}

func FuzzFastProjectMatchesStrictYAML(f *testing.F) {
	for _, seed := range []string{
		"a: 1\nb: 2\n",
		"a: [1, -c, true, null, \"x\"]\n",
		"- {name: a, count: 2, ok: yes}\n",
		"k:\n  - a: 1\n    b: 'hi'\n",
		"---\na: yes\nb: no\n",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		if len(raw) > 1024 || !utf8.ValidString(raw) {
			t.Skip()
		}
		got, docRaw, ok, err := projectFastForTest(context.Background(), raw)
		if err != nil || !ok {
			return
		}
		data, yerr := yaml.YAMLToJSONStrict([]byte(docRaw))
		if yerr != nil {
			t.Fatalf("fastProject succeeded on %q (docRaw=%q) but YAMLToJSONStrict failed: %v", raw, docRaw, yerr)
		}
		want, derr := decodeJSONNumber(data)
		if derr != nil {
			t.Fatalf("decodeJSONNumber failed on %q: %v", docRaw, derr)
		}
		if !reflect.DeepEqual(got, want) {
			gb, _ := json.Marshal(got)
			wb, _ := json.Marshal(want)
			t.Fatalf("mismatch on %q (docRaw=%q):\n  got:  %s\n  want: %s", raw, docRaw, gb, wb)
		}
	})
}
