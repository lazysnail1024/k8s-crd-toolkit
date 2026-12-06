package yamlvalue

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
	"unicode/utf8"

	"sigs.k8s.io/yaml"
)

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
			got, ok, err := fastProjectOrdinary(ctx, tc.raw, 0)
			if err != nil {
				t.Fatalf("unexpected err: %v", err)
			}
			if ok != tc.wantFast {
				t.Fatalf("ok=%v want=%v", ok, tc.wantFast)
			}
			if !ok {
				return
			}
			data, yerr := yaml.YAMLToJSONStrict([]byte(tc.raw))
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
		got, ok, err := fastProjectOrdinary(context.Background(), raw, 0)
		if err != nil || !ok {
			return
		}
		data, yerr := yaml.YAMLToJSONStrict([]byte(raw))
		if yerr != nil {
			t.Fatalf("fastProject succeeded on %q but YAMLToJSONStrict failed: %v", raw, yerr)
		}
		want, derr := decodeJSONNumber(data)
		if derr != nil {
			t.Fatalf("decodeJSONNumber failed on %q: %v", raw, derr)
		}
		if !reflect.DeepEqual(got, want) {
			gb, _ := json.Marshal(got)
			wb, _ := json.Marshal(want)
			t.Fatalf("mismatch on %q:\n  got:  %s\n  want: %s", raw, gb, wb)
		}
	})
}
