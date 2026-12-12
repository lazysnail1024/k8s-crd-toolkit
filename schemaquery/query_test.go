package schemaquery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/lazysnail1024/k8s-crd-toolkit/schemacompile"
	jsonschema "github.com/santhosh-tekuri/jsonschema/v6"
)

func compileStdSchema(t testing.TB, raw string) *jsonschema.Schema {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		t.Fatalf("unmarshal schema: %v", err)
	}
	c := jsonschema.NewCompiler()
	if err := c.AddResource("urn:test:schema", v); err != nil {
		t.Fatalf("add resource: %v", err)
	}
	s, err := c.Compile("urn:test:schema")
	if err != nil {
		t.Fatalf("compile schema: %v", err)
	}
	return s
}

func compileFastSchema(t testing.TB, raw string) *jsonschema.Schema {
	t.Helper()
	s, err := schemacompile.Compile("urn:test:fast", []byte(raw))
	if err != nil {
		t.Fatalf("schemacompile.Compile: %v", err)
	}
	return s
}

// buildAutoCRDSchemaJSON builds a realistic multi-version auto CRD schema with
// nBranches version branches sharing $defs (spec, item, meta) and small
// version-specific field deltas.
func buildAutoCRDSchemaJSON(nBranches int) string {
	var b strings.Builder
	b.WriteString(`{"$schema":"https://json-schema.org/draft/2020-12/schema","anyOf":[`)
	for i := range nBranches {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `{"type":"object","additionalProperties":false,"required":["apiVersion","kind","spec"],"properties":{`+
			`"apiVersion":{"const":"example.test/v1"},`+
			`"kind":{"const":"Widget"},`+
			`"metadata":{"$ref":"#/$defs/ObjectMeta"},`+
			`"spec":{"$ref":"#/$defs/SpecCommon"}`)
		if i >= nBranches/2 {
			b.WriteString(`,"extraV2":{"type":"string","description":"Added in newer versions"}`)
		}
		if i == nBranches-1 {
			b.WriteString(`,"latestOnly":{"type":"boolean","deprecated":true,"default":false}`)
		}
		b.WriteString(`}}`)
	}
	b.WriteString(`],"$defs":{`)
	b.WriteString(`"ObjectMeta":{"type":"object","additionalProperties":false,"required":["name"],"properties":{` +
		`"name":{"type":"string","description":"Resource name"},` +
		`"namespace":{"type":"string","description":"Resource namespace"},` +
		`"labels":{"type":"object","additionalProperties":{"type":"string"}}` +
		`}},`)
	b.WriteString(`"Item":{"type":"object","additionalProperties":false,"required":["id","name"],"properties":{` +
		`"id":{"type":"string","description":"Item identifier"},` +
		`"name":{"type":"string","description":"Display name"},` +
		`"replicas":{"type":"integer","default":1,"description":"Replica count"},` +
		`"enabled":{"type":"boolean","description":"Enable flag"},` +
		`"mode":{"enum":["fast","safe","balanced"],"description":"Execution mode"},` +
		`"tags":{"type":"array","items":{"type":"string"}},` +
		`"config":{"type":"object","additionalProperties":{"type":"string"}}` +
		`}},`)
	b.WriteString(`"SpecCommon":{"type":"object","additionalProperties":false,"required":["items"],"properties":{` +
		`"entrypoint":{"type":"string","description":"Entrypoint name"},` +
		`"suspended":{"type":"boolean","default":false,"description":"Suspend processing"},` +
		`"retries":{"allOf":[{"type":"number"},{"type":"integer"}],"description":"Retry limit"},` +
		`"items":{"type":"array","items":{"$ref":"#/$defs/Item"},"description":"Work items"},` +
		`"policy":{"$ref":"#/$defs/Policy"}` +
		`}},`)
	b.WriteString(`"Policy":{"oneOf":[` +
		`{"type":"object","additionalProperties":false,"required":["kind","url"],"properties":{"kind":{"const":"http"},"url":{"type":"string","description":"HTTP URL"},"timeout":{"type":"integer"}}},` +
		`{"type":"object","additionalProperties":false,"required":["kind","topic"],"properties":{"kind":{"const":"queue"},"topic":{"type":"string","description":"Queue topic"},"retries":{"type":"integer"}}}` +
		`]}`)
	b.WriteString(`}}`)
	return b.String()
}

func buildAutoDoc(numItems int) map[string]any {
	items := make([]any, numItems)
	for i := range numItems {
		items[i] = map[string]any{
			"id":       fmt.Sprintf("item-%d", i),
			"name":     fmt.Sprintf("Item %d", i),
			"replicas": i%5 + 1,
			"enabled":  i%2 == 0,
			"mode":     "fast",
			"tags":     []any{"a", "b"},
			"config":   map[string]any{"k1": "v1", "k2": "v2"},
		}
	}
	return map[string]any{
		"apiVersion": "example.test/v1",
		"kind":       "Widget",
		"metadata": map[string]any{
			"name":      "demo",
			"namespace": "default",
			"labels":    map[string]any{"app": "demo"},
		},
		"spec": map[string]any{
			"entrypoint": "main",
			"suspended":  false,
			"retries":    3,
			"items":      items,
			"policy": map[string]any{
				"kind":    "http",
				"url":     "https://example.test",
				"timeout": 30,
			},
		},
	}
}

func selectShapesSequential(ctx context.Context, branches []*jsonschema.Schema, value any, active []string, limits Limits) ([]*jsonschema.Schema, error) {
	w := newWalk(ctx, limits)
	out := make([]*jsonschema.Schema, 0, len(branches))
	for _, b := range branches {
		if w.shape(b, value, active, 0) {
			out = append(out, b)
		}
		if w.err != nil {
			return nil, w.finish()
		}
	}
	if err := w.finish(); err != nil {
		return nil, err
	}
	return out, nil
}

func TestSelectShapesBitmaskMatchesSequential(t *testing.T) {
	ctx := context.Background()
	lim := Limits{}

	for _, nBranches := range []int{0, 1, 2, 25, 70} {
		raw := buildAutoCRDSchemaJSON(max(1, nBranches))
		for _, compiler := range []string{"std", "fast"} {
			var root *jsonschema.Schema
			if compiler == "std" {
				root = compileStdSchema(t, raw)
			} else {
				root = compileFastSchema(t, raw)
			}
			branches := root.AnyOf
			if nBranches == 0 {
				branches = nil
			}
			doc := buildAutoDoc(12)
			docV2 := buildAutoDoc(4)
			docV2["extraV2"] = "present"
			docLatest := buildAutoDoc(4)
			docLatest["latestOnly"] = true
			docBad := buildAutoDoc(4)
			docBad["unknownTop"] = "x"
			docBadNested := buildAutoDoc(4)
			docBadNested["spec"].(map[string]any)["items"].([]any)[2].(map[string]any)["bogus"] = 1

			cases := []struct {
				name   string
				val    any
				active []string
			}{
				{"common", doc, nil},
				{"v2-field", docV2, nil},
				{"v2-active-excluded", docV2, []string{"extraV2"}},
				{"latest-only", docLatest, nil},
				{"unknown-top", docBad, nil},
				{"unknown-top-active", docBad, []string{"unknownTop"}},
				{"unknown-nested-item", docBadNested, nil},
				{"unknown-nested-item-active", docBadNested, []string{"spec", "items", "2", "bogus"}},
			}
			for _, tc := range cases {
				t.Run(fmt.Sprintf("%s/n=%d/%s", compiler, nBranches, tc.name), func(t *testing.T) {
					want, wantErr := selectShapesSequential(ctx, branches, tc.val, tc.active, lim)
					got, gotErr := SelectShapes(ctx, branches, tc.val, tc.active, lim)
					if !errors.Is(gotErr, wantErr) {
						t.Fatalf("err got %v, want %v", gotErr, wantErr)
					}
					if !slices.Equal(got, want) {
						t.Fatalf("selected len got %d, want %d", len(got), len(want))
					}
				})
			}
		}
	}

	// Tuple / prefixItems / legacy items / nil branch / allOf / nested anyOf / oneOf.
	t.Run("tuple-and-legacy-and-nil-branches", func(t *testing.T) {
		tupleA := compileStdSchema(t, `{"$schema":"https://json-schema.org/draft/2020-12/schema","type":"array","prefixItems":[{"type":"object","additionalProperties":false,"properties":{"a":{"type":"string"}}}],"items":{"type":"object","additionalProperties":false,"properties":{"x":{"type":"integer"}}}}`)
		tupleB := compileStdSchema(t, `{"$schema":"https://json-schema.org/draft/2020-12/schema","type":"array","prefixItems":[{"type":"object","additionalProperties":false,"properties":{"b":{"type":"string"}}}],"items":{"type":"object","additionalProperties":false,"properties":{"x":{"type":"integer"}}}}`)
		legacy := compileStdSchema(t, `{"$schema":"http://json-schema.org/draft-07/schema#","type":"array","items":[{"type":"object","additionalProperties":false,"properties":{"a":{"type":"string"}}}],"additionalItems":{"type":"object","additionalProperties":false,"properties":{"x":{"type":"integer"}}}}`)
		allOfB := compileStdSchema(t, `{"$schema":"https://json-schema.org/draft/2020-12/schema","allOf":[{"type":"object","additionalProperties":false,"properties":{"k":{"type":"string"}}}]}`)
		branches := []*jsonschema.Schema{nil, tupleA, tupleB, legacy, allOfB}

		arrVal := []any{map[string]any{"a": "hi"}, map[string]any{"x": 1}}
		want, wantErr := selectShapesSequential(ctx, branches, arrVal, nil, lim)
		got, gotErr := SelectShapes(ctx, branches, arrVal, nil, lim)
		if !errors.Is(gotErr, wantErr) || !slices.Equal(got, want) {
			t.Fatalf("array branches mismatch: got (%d, %v), want (%d, %v)", len(got), gotErr, len(want), wantErr)
		}

		// Large array index beyond smallInts table (index 300).
		bigArr := make([]any, 305)
		bigArr[0] = map[string]any{"a": "hi"}
		for i := 1; i < len(bigArr); i++ {
			bigArr[i] = map[string]any{"x": i}
		}
		bigArr[300] = map[string]any{"bad": true}
		for _, active := range [][]string{nil, {"300", "bad"}, {"300"}} {
			want, wantErr := selectShapesSequential(ctx, []*jsonschema.Schema{tupleA, tupleB}, bigArr, active, lim)
			got, gotErr := SelectShapes(ctx, []*jsonschema.Schema{tupleA, tupleB}, bigArr, active, lim)
			if !errors.Is(gotErr, wantErr) || !slices.Equal(got, want) {
				t.Fatalf("bigArr active=%v mismatch: got (%d, %v), want (%d, %v)", active, len(got), gotErr, len(want), wantErr)
			}
		}
	})

	t.Run("errors-and-budget", func(t *testing.T) {
		cond := compileStdSchema(t, `{"type":"object","if":{"properties":{"a":{"const":1}}},"then":{"properties":{"b":{"type":"string"}}}}`)
		okSchema := compileStdSchema(t, `{"type":"object","properties":{"a":{"type":"integer"}}}`)
		if _, err := SelectShapes(ctx, []*jsonschema.Schema{okSchema, cond}, map[string]any{"a": 1}, nil, lim); !errors.Is(err, ErrUnsupported) {
			t.Fatalf("expected ErrUnsupported, got %v", err)
		}
		if _, err := SelectShapes(ctx, []*jsonschema.Schema{okSchema, okSchema}, map[string]any{"a": 1}, nil, Limits{Work: 1}); !errors.Is(err, ErrBudget) {
			t.Fatalf("expected ErrBudget, got %v", err)
		}
		cctx, cancel := context.WithCancel(ctx)
		cancel()
		if _, err := SelectShapes(cctx, []*jsonschema.Schema{okSchema, okSchema}, map[string]any{"a": 1}, nil, lim); !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
	})
}

func effectiveSchemaSet(nodes []*jsonschema.Schema) map[*jsonschema.Schema]bool {
	m := make(map[*jsonschema.Schema]bool, len(nodes))
	for _, s := range nodes {
		if !isPureRefSchema(s) {
			m[s] = true
		}
	}
	return m
}

func stepCursorByPath(ctx context.Context, prep *Prepared, path []string, value any, lim Limits) (Cursor, error) {
	cur, err := prep.Root(ctx, value, lim)
	if err != nil {
		return Cursor{}, err
	}
	curVal := value
	for _, seg := range path {
		if arr, isArr := curVal.([]any); isArr {
			idx, err := strconv.Atoi(seg)
			if err != nil {
				idx = -1
			}
			var nextVal any
			if idx >= 0 && idx < len(arr) {
				nextVal = arr[idx]
			}
			cur, err = cur.StepItem(ctx, idx, nextVal, lim)
			if err != nil {
				return Cursor{}, err
			}
			curVal = nextVal
		} else {
			var nextVal any
			if obj, ok := curVal.(map[string]any); ok {
				nextVal = obj[seg]
			}
			cur, err = cur.StepProperty(ctx, seg, nextVal, lim)
			if err != nil {
				return Cursor{}, err
			}
			curVal = nextVal
		}
	}
	return cur, nil
}

func TestPreparedMatchesStateless(t *testing.T) {
	ctx := context.Background()
	lim := Limits{}

	auto25Raw := buildAutoCRDSchemaJSON(25)
	auto25Doc := buildAutoDoc(5)
	auto25DocUnfinishedPolicy := buildAutoDoc(2)
	auto25DocUnfinishedPolicy["spec"].(map[string]any)["policy"] = map[string]any{"kind": "unfinished"}

	policyRoot := compileStdSchema(t, `{
		"$schema":"https://json-schema.org/draft/2020-12/schema",
		"type":"object",
		"properties":{
			"spec":{"$ref":"#/$defs/policy"},
			"payload":{"type":"object","properties":{"enabled":{"type":"boolean"}}},
			"tuple":{"type":"array","prefixItems":[{"enum":["header"]}],"items":{"enum":["tail"]}},
			"count":{"allOf":[{"type":"number"},{"type":"integer"}]},
			"allOfClosed":{"allOf":[
				{"type":"object","properties":{"a":{"type":"string","description":"desc-a"},"b":{"type":"integer"}},"required":["a"]},
				{"type":"object","properties":{"a":{"type":"string"}},"additionalProperties":false}
			]},
			"anyOfOpen":{"anyOf":[
				{"type":"object","properties":{"a":{"type":"string"}}},
				{"type":"object","properties":{"b":{"type":"boolean"}}}
			]},
			"anyOfClosed":{"anyOf":[
				{"type":"object","properties":{"a":{"type":"string"}},"additionalProperties":false},
				{"type":"object","properties":{"a":{"type":"integer"},"b":{"type":"boolean"}},"additionalProperties":false}
			]},
			"forbidProp":{"type":"object","properties":{"ok":{"type":"string"},"nope":false}},
			"emptyKeyObj":{"type":"object","additionalProperties":false,"properties":{"":{"type":"string"},"x":{"type":"integer"}}}
		},
		"$defs":{"policy":{"oneOf":[
			{"type":"object","properties":{"mode":{"const":"http"},"endpoint":{"type":"string","description":"HTTP endpoint"},"scheme":{"enum":["http","https"]}},"required":["mode","endpoint"],"additionalProperties":false},
			{"type":"object","properties":{"mode":{"const":"queue"},"queueName":{"type":"string"},"scheme":{"enum":["amqp"]}},"required":["mode","queueName"],"additionalProperties":false}
		]}}
	}`)

	recursiveSchema := compileFastSchema(t, `{
		"$schema":"https://json-schema.org/draft/2020-12/schema",
		"$ref":"#/$defs/Node",
		"$defs":{"Node":{
			"type":"object",
			"additionalProperties":false,
			"properties":{
				"name":{"type":"string"},
				"children":{"type":"array","items":{"$ref":"#/$defs/Node"}}
			}
		}}
	}`)

	legacyTuple := compileStdSchema(t, `{"$schema":"http://json-schema.org/draft-07/schema#","type":"array","items":[{"type":"string"}],"additionalItems":false}`)

	suites := []struct {
		name      string
		root      *jsonschema.Schema
		val       any
		paths     [][]string
		allowKeys []string
	}{
		{
			name: "nil-root",
			root: nil,
			val:  map[string]any{"a": 1},
			paths: [][]string{
				nil,
				{"a"},
			},
			allowKeys: []string{"a", "b"},
		},
		{
			name: "policy-rich",
			root: policyRoot,
			val: map[string]any{
				"spec":        map[string]any{"mode": "http", "endpoint": "https://a", "scheme": "unfinished"},
				"payload":     map[string]any{"enabled": true, "extra": map[string]any{"deep": 1}},
				"tuple":       []any{"header", "tail"},
				"count":       4,
				"allOfClosed": map[string]any{"a": "x"},
				"anyOfOpen":   map[string]any{"a": "x"},
				"anyOfClosed": map[string]any{"a": "x"},
				"forbidProp":  map[string]any{"ok": "yes"},
				"emptyKeyObj": map[string]any{"": "v", "x": 1},
			},
			paths: [][]string{
				nil,
				{"spec"},
				{"spec", "mode"},
				{"spec", "endpoint"},
				{"spec", "queueName"},
				{"payload"},
				{"payload", "unknown"},
				{"payload", "unknown", "deep"},
				{"tuple"},
				{"tuple", "0"},
				{"tuple", "1"},
				{"count"},
				{"allOfClosed"},
				{"allOfClosed", "a"},
				{"allOfClosed", "b"},
				{"anyOfOpen"},
				{"anyOfOpen", "a"},
				{"anyOfOpen", "b"},
				{"anyOfClosed"},
				{"anyOfClosed", "a"},
				{"anyOfClosed", "b"},
				{"forbidProp"},
				{"forbidProp", "ok"},
				{"forbidProp", "nope"},
				{"emptyKeyObj"},
				{"emptyKeyObj", ""},
				{"emptyKeyObj", "x"},
			},
			allowKeys: []string{"mode", "endpoint", "queueName", "unknown", "a", "b", "ok", "nope", "", "x", "0", "1"},
		},
		{
			name: "policy-unfinished-discriminator",
			root: policyRoot,
			val:  map[string]any{"spec": map[string]any{"mode": "unfinished"}},
			paths: [][]string{
				{"spec"},
				{"spec", "mode"},
				{"spec", "endpoint"},
			},
			allowKeys: []string{"mode", "endpoint", "queueName"},
		},
		{
			name: "policy-empty-ambiguous",
			root: policyRoot,
			val:  map[string]any{"spec": map[string]any{}},
			paths: [][]string{
				{"spec"},
				{"spec", "mode"},
				{"spec", "endpoint"},
				{"spec", "queueName"},
			},
			allowKeys: []string{"mode", "endpoint", "queueName", "other"},
		},
		{
			name: "auto25-fast",
			root: compileFastSchema(t, auto25Raw),
			val:  auto25Doc,
			paths: [][]string{
				nil,
				{"metadata"},
				{"metadata", "name"},
				{"metadata", "labels"},
				{"metadata", "labels", "app"},
				{"spec"},
				{"spec", "retries"},
				{"spec", "items"},
				{"spec", "items", "0"},
				{"spec", "items", "0", "id"},
				{"spec", "items", "0", "config"},
				{"spec", "items", "0", "config", "k1"},
				{"spec", "policy"},
				{"spec", "policy", "kind"},
				{"spec", "policy", "url"},
				{"spec", "policy", "topic"},
			},
			allowKeys: []string{"apiVersion", "kind", "spec", "extraV2", "latestOnly", "bogus", "id", "name", "url", "topic", "retries"},
		},
		{
			name: "auto25-std",
			root: compileStdSchema(t, auto25Raw),
			val:  auto25DocUnfinishedPolicy,
			paths: [][]string{
				nil,
				{"spec"},
				{"spec", "policy"},
				{"spec", "policy", "kind"},
				{"spec", "policy", "url"},
			},
			allowKeys: []string{"kind", "url", "topic", "bogus"},
		},
		{
			name: "recursive-node",
			root: recursiveSchema,
			val: map[string]any{
				"name": "root",
				"children": []any{
					map[string]any{
						"name": "child",
						"children": []any{
							map[string]any{"name": "leaf"},
						},
					},
				},
			},
			paths: [][]string{
				nil,
				{"name"},
				{"children"},
				{"children", "0"},
				{"children", "0", "children"},
				{"children", "0", "children", "0"},
				{"children", "0", "children", "0", "name"},
			},
			allowKeys: []string{"name", "children", "bogus"},
		},
		{
			name: "legacy-tuple-closed",
			root: legacyTuple,
			val:  []any{"a", "b"},
			paths: [][]string{
				nil,
				{"0"},
				{"1"},
			},
			allowKeys: []string{"0", "1", "bad"},
		},
	}

	for _, suite := range suites {
		t.Run(suite.name, func(t *testing.T) {
			prep := Prepare(suite.root)
			for _, p := range suite.paths {
				wantRes, wantErr := Lookup(ctx, suite.root, p, suite.val, lim)
				gotRes, gotErr := prep.Lookup(ctx, p, suite.val, lim)
				if !errors.Is(gotErr, wantErr) {
					t.Fatalf("path=%v Lookup err got %v, want %v", p, gotErr, wantErr)
				}
				if gotRes.Complete != wantRes.Complete || gotRes.Ambiguous != wantRes.Ambiguous {
					t.Fatalf("path=%v Lookup meta got (%v,%v), want (%v,%v)", p, gotRes.Complete, gotRes.Ambiguous, wantRes.Complete, wantRes.Ambiguous)
				}
				if !reflect.DeepEqual(effectiveSchemaSet(gotRes.Nodes), effectiveSchemaSet(wantRes.Nodes)) {
					t.Fatalf("path=%v Lookup nodes mismatch: got %d, want %d", p, len(gotRes.Nodes), len(wantRes.Nodes))
				}

				curAt, errAt := prep.At(ctx, p, suite.val, lim)
				if errAt != nil {
					t.Fatalf("path=%v At err: %v", p, errAt)
				}
				curStep, errStep := stepCursorByPath(ctx, prep, p, suite.val, lim)
				if errStep != nil {
					t.Fatalf("path=%v Step err: %v", p, errStep)
				}
				if !reflect.DeepEqual(effectiveSchemaSet(curStep.Nodes()), effectiveSchemaSet(curAt.Nodes())) {
					t.Fatalf("path=%v Step vs At nodes mismatch", p)
				}
				if curStep.Empty() != (len(curStep.Nodes()) == 0) {
					t.Fatalf("path=%v Empty mismatch", p)
				}

				// Compare Type.
				wantType, wantTypeErr := Type(ctx, suite.root, p, suite.val, lim)
				gotTypeAt, errTypeAt := curAt.Type(ctx, lim)
				gotTypeStep, errTypeStep := curStep.Type(ctx, lim)
				if !errors.Is(errTypeAt, wantTypeErr) || !errors.Is(errTypeStep, wantTypeErr) {
					t.Fatalf("path=%v Type err mismatch: at=%v step=%v want=%v", p, errTypeAt, errTypeStep, wantTypeErr)
				}
				if gotTypeAt != wantType || gotTypeStep != wantType {
					t.Fatalf("path=%v Type mismatch: at=%q step=%q want=%q", p, gotTypeAt, gotTypeStep, wantType)
				}

				// Compare AllowsKey for each candidate key.
				for _, k := range suite.allowKeys {
					cp := append(slices.Clone(p), k)
					wantAllow, wantAllowErr := AllowsKey(ctx, suite.root, cp, suite.val, lim)
					gotAllowAt, errAllowAt := curAt.AllowsKey(ctx, k, lim)
					gotAllowStep, errAllowStep := curStep.AllowsKey(ctx, k, lim)
					if !errors.Is(errAllowAt, wantAllowErr) || !errors.Is(errAllowStep, wantAllowErr) {
						t.Fatalf("path=%v key=%q AllowsKey err mismatch: at=%v step=%v want=%v", p, k, errAllowAt, errAllowStep, wantAllowErr)
					}
					if gotAllowAt != wantAllow || gotAllowStep != wantAllow {
						t.Fatalf("path=%v key=%q AllowsKey mismatch: at=%v step=%v want=%v", p, k, gotAllowAt, gotAllowStep, wantAllow)
					}
				}

				// Compare Properties (stateless vs Prepared vs Cursor).
				wantProps, wantAmb, wantPropErr := Properties(ctx, suite.root, p, suite.val, lim)
				gotProps, gotAmb, gotPropErr := prep.Properties(ctx, p, suite.val, lim)
				curProps, curPropErr := curStep.Properties(ctx, lim)
				if !errors.Is(gotPropErr, wantPropErr) || !errors.Is(curPropErr, wantPropErr) {
					t.Fatalf("path=%v Properties err mismatch: prep=%v cur=%v want=%v", p, gotPropErr, curPropErr, wantPropErr)
				}
				if gotAmb != wantAmb {
					t.Fatalf("path=%v Properties amb got %v, want %v", p, gotAmb, wantAmb)
				}
				assertPropertiesEqual(t, fmt.Sprintf("%s path=%v prep vs stateless", suite.name, p), gotProps, wantProps)
				assertPropertiesEqual(t, fmt.Sprintf("%s path=%v step vs stateless", suite.name, p), curProps, wantProps)
			}
		})
	}
}

func assertPropertiesEqual(t *testing.T, label string, got, want []PropertyInfo) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s: len got %d, want %d\ngot=%+v\nwant=%+v", label, len(got), len(want), got, want)
	}
	for i := range got {
		g, w := got[i], want[i]
		if g.Name != w.Name || g.Type != w.Type || g.Description != w.Description || g.Deprecated != w.Deprecated || g.Required != w.Required {
			t.Fatalf("%s[%d]: got %+v, want %+v", label, i, g, w)
		}
		if (g.Default == nil) != (w.Default == nil) || (g.Default != nil && !reflect.DeepEqual(*g.Default, *w.Default)) {
			t.Fatalf("%s[%d] %s default mismatch: got %v, want %v", label, i, g.Name, g.Default, w.Default)
		}
		if !reflect.DeepEqual(effectiveSchemaSet(g.Nodes), effectiveSchemaSet(w.Nodes)) {
			t.Fatalf("%s[%d] %s nodes mismatch: got %d, want %d", label, i, g.Name, len(g.Nodes), len(w.Nodes))
		}
	}
}

func TestPreparedUnsupportedBudgetAndCycles(t *testing.T) {
	ctx := context.Background()
	lim := Limits{}

	// Conditional and active vs inactive not.
	neg := compileStdSchema(t, `{"type":"object","properties":{"name":{"type":"string"},"options":{"type":"object","properties":{"left":{"type":"integer"}},"allOf":[{"not":{"required":["left"]}}]}},"additionalProperties":false}`)
	prepNeg := Prepare(neg)
	if res, err := prepNeg.Lookup(ctx, []string{"name"}, map[string]any{"name": "ok"}, lim); err != nil || !res.Complete || len(res.Nodes) != 1 {
		t.Fatalf("unrelated field next to not should succeed: res=%+v err=%v", res, err)
	}
	if _, err := prepNeg.Lookup(ctx, []string{"options", "left"}, map[string]any{"options": map[string]any{"left": 1}}, lim); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("active not should return ErrUnsupported, got %v", err)
	}

	cond := compileStdSchema(t, `{"type":"object","if":{"properties":{"a":{"const":1}}},"then":{"properties":{"b":{"type":"string"}}}}`)
	prepCond := Prepare(cond)
	if _, err := prepCond.Root(ctx, map[string]any{"a": 1}, lim); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("conditional root should return ErrUnsupported, got %v", err)
	}

	// Direct ref cycle must not hang Prepare and must return ErrBudget on query.
	cyc := &jsonschema.Schema{DraftVersion: 2020}
	cyc.Ref = cyc
	prepCyc := Prepare(cyc)
	if _, err := prepCyc.Root(ctx, map[string]any{}, lim); !errors.Is(err, ErrBudget) {
		t.Fatalf("direct ref cycle should return ErrBudget, got %v", err)
	}

	// Work/Depth limits and context cancellation.
	auto25 := compileFastSchema(t, buildAutoCRDSchemaJSON(25))
	prepAuto := Prepare(auto25)
	doc := buildAutoDoc(2)
	if _, err := prepAuto.Lookup(ctx, []string{"spec", "items", "0", "id"}, doc, Limits{Work: 1}); !errors.Is(err, ErrBudget) {
		t.Fatalf("Work=1 should return ErrBudget, got %v", err)
	}
	if _, err := prepAuto.Lookup(ctx, []string{"spec", "items", "0", "id"}, doc, Limits{Depth: 1}); !errors.Is(err, ErrBudget) {
		t.Fatalf("Depth=1 should return ErrBudget, got %v", err)
	}
	if _, err := prepAuto.Root(ctx, doc, Limits{Work: -1}); !errors.Is(err, ErrBudget) {
		t.Fatalf("Work=-1 should return ErrBudget, got %v", err)
	}
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := prepAuto.Root(cctx, doc, lim); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled ctx should return context.Canceled, got %v", err)
	}
}

func TestCursorZeroAllocFastPath(t *testing.T) {
	ctx := context.Background()
	lim := Limits{}
	prep := Prepare(compileFastSchema(t, buildAutoCRDSchemaJSON(25)))
	doc := buildAutoDoc(10)

	cur, err := prep.At(ctx, []string{"spec", "items"}, doc, lim)
	if err != nil {
		t.Fatal(err)
	}
	itemVal := doc["spec"].(map[string]any)["items"].([]any)[0]
	itemCur, err := cur.StepItem(ctx, 0, itemVal, lim)
	if err != nil {
		t.Fatal(err)
	}

	if allocs := testing.AllocsPerRun(200, func() {
		c, err := cur.StepItem(ctx, 0, itemVal, lim)
		if err != nil || c.Empty() {
			t.Fatal(err)
		}
	}); allocs != 0 {
		t.Fatalf("StepItem fast path allocs = %v, want 0", allocs)
	}

	if allocs := testing.AllocsPerRun(200, func() {
		ok, err := itemCur.AllowsKey(ctx, "name", lim)
		if err != nil || !ok {
			t.Fatal(err)
		}
	}); allocs != 0 {
		t.Fatalf("AllowsKey fast path allocs = %v, want 0", allocs)
	}

	if allocs := testing.AllocsPerRun(200, func() {
		c, err := itemCur.StepProperty(ctx, "config", itemVal.(map[string]any)["config"], lim)
		if err != nil || c.Empty() {
			t.Fatal(err)
		}
	}); allocs != 0 {
		t.Fatalf("StepProperty fast path allocs = %v, want 0", allocs)
	}

	if allocs := testing.AllocsPerRun(200, func() {
		typ, err := itemCur.Type(ctx, lim)
		if err != nil || typ != "object" {
			t.Fatal(err, typ)
		}
	}); allocs != 0 {
		t.Fatalf("Type fast path allocs = %v, want 0", allocs)
	}
}

func TestPreparedConcurrent(t *testing.T) {
	ctx := context.Background()
	lim := Limits{}
	prep := Prepare(compileFastSchema(t, buildAutoCRDSchemaJSON(25)))
	doc := buildAutoDoc(20)
	rootCur, err := prep.Root(ctx, doc, lim)
	if err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 50 {
				specCur, err := rootCur.StepProperty(ctx, "spec", doc["spec"], lim)
				if err != nil {
					t.Errorf("StepProperty: %v", err)
					return
				}
				props, err := specCur.Properties(ctx, lim)
				if err != nil || len(props) == 0 {
					t.Errorf("Properties: %v %d", err, len(props))
					return
				}
				itemsCur, err := specCur.StepProperty(ctx, "items", doc["spec"].(map[string]any)["items"], lim)
				if err != nil {
					t.Errorf("StepProperty items: %v", err)
					return
				}
				itemCur, err := itemsCur.StepItem(ctx, 0, doc["spec"].(map[string]any)["items"].([]any)[0], lim)
				if err != nil {
					t.Errorf("StepItem: %v", err)
					return
				}
				ok, err := itemCur.AllowsKey(ctx, "name", lim)
				if err != nil || !ok {
					t.Errorf("AllowsKey: %v %v", err, ok)
					return
				}
				if _, err := prep.Lookup(ctx, []string{"spec", "policy", "url"}, doc, lim); err != nil {
					t.Errorf("Lookup: %v", err)
					return
				}
			}
		}()
	}
	wg.Wait()
}

func TestCursorAllowsKeyBudgetParity(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name   string
		schema string
		key    string
		works  []int
	}{
		{
			name:   "direct-prop",
			schema: `{"type":"object","properties":{"a":{"type":"string"}}}`,
			key:    "a",
			works:  []int{-1, 1, 2, 3},
		},
		{
			name:   "ref-prop",
			schema: `{"type":"object","properties":{"a":{"$ref":"#/$defs/s"}},"$defs":{"s":{"type":"string"}}}`,
			key:    "a",
			works:  []int{-1, 1, 2, 3, 4},
		},
		{
			name:   "missing-key-closed",
			schema: `{"type":"object","additionalProperties":false,"properties":{"a":{"type":"string"}}}`,
			key:    "missing",
			works:  []int{-1, 1, 2},
		},
		{
			name:   "missing-key-open",
			schema: `{"type":"object","properties":{"a":{"type":"string"}}}`,
			key:    "missing",
			works:  []int{-1, 1, 2},
		},
	}
	doc := map[string]any{}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sch := compileFastSchema(t, tc.schema)
			prep := Prepare(sch)
			cur, err := prep.Root(ctx, doc, Limits{})
			if err != nil {
				t.Fatalf("prep.Root: %v", err)
			}
			for _, w := range tc.works {
				lim := Limits{Work: w}
				wantOK, wantErr := AllowsKey(ctx, sch, []string{tc.key}, doc, lim)
				gotOK, gotErr := cur.AllowsKey(ctx, tc.key, lim)
				if gotOK != wantOK || !errors.Is(gotErr, wantErr) {
					t.Fatalf("Work=%d: cur.AllowsKey=(%v, %v), stateless AllowsKey=(%v, %v)", w, gotOK, gotErr, wantOK, wantErr)
				}
			}
		})
	}
}

func TestDifferentialPreparedVsStateless(t *testing.T) {
	ctx := context.Background()
	rng := rand.New(rand.NewPCG(2026, 7005))

	schemas := []string{
		`{"type":"object","additionalProperties":false,"required":["kind"],"properties":{"kind":{"enum":["A","B"]},"spec":{"type":"object","properties":{"name":{"type":"string"},"count":{"type":"integer"}}}}}`,
		`{"anyOf":[{"type":"object","additionalProperties":false,"required":["kind"],"properties":{"kind":{"const":"A"},"aOnly":{"type":"string"}}},{"type":"object","additionalProperties":false,"required":["kind"],"properties":{"kind":{"const":"B"},"bOnly":{"type":"integer"}}}]}`,
		`{"oneOf":[{"type":"object","properties":{"mode":{"const":"fast"},"x":{"type":"boolean"}}},{"anyOf":[{"type":"object","properties":{"mode":{"const":"slow"},"y":{"type":"string"}}},false]}]}`,
		`{"type":"object","properties":{"arr":{"type":"array","prefixItems":[{"type":"string"}],"items":{"type":"object","additionalProperties":false,"properties":{"id":{"type":"integer"}}}},"ref":{"$ref":"#/$defs/node"}},"$defs":{"node":{"type":"object","properties":{"val":{"type":"string"},"next":{"$ref":"#/$defs/node"}}}}}`,
		`{"allOf":[{"type":"object","required":["a"],"properties":{"a":{"type":"string"}}},{"type":"object","additionalProperties":false,"properties":{"a":{"type":"string"},"b":{"type":"integer"}}}]}`,
		`{"type":"array","additionalProperties":false,"items":{"type":"object","properties":{"k":{"type":"string"}}}}`,
	}
	docs := []any{
		map[string]any{"kind": "A", "spec": map[string]any{"name": "x"}},
		map[string]any{"kind": "B", "bOnly": json.Number("1")},
		map[string]any{"mode": "slow", "y": "ok"},
		map[string]any{"arr": []any{"s0", map[string]any{"id": json.Number("1")}}, "ref": map[string]any{"val": "v"}},
		map[string]any{"a": "hi", "b": json.Number("2")},
		[]any{map[string]any{"k": "v"}},
		map[string]any{},
	}
	paths := [][]string{
		nil,
		{"kind"},
		{"spec"},
		{"spec", "name"},
		{"aOnly"},
		{"bOnly"},
		{"y"},
		{"arr"},
		{"arr", "0"},
		{"arr", "1"},
		{"arr", "1", "id"},
		{"ref"},
		{"ref", "next"},
		{"a"},
		{"b"},
		{"missing"},
		{"0"},
		{"0", "k"},
	}
	candVals := []any{"A", "B", "fast", "slow", json.Number("1"), true, "x"}
	keys := []string{"kind", "spec", "aOnly", "bOnly", "x", "y", "a", "b", "id", "val", "next", "missing", "0"}

	lim := Limits{Work: 10000, Depth: 64}
	for si, raw := range schemas {
		sch := compileFastSchema(t, raw)
		prep := Prepare(sch)
		for di, doc := range docs {
			rootCur, rerr := prep.Root(ctx, doc, lim)
			if rerr != nil {
				t.Fatalf("schema=%d doc=%d Root: %v", si, di, rerr)
			}
			for range 25 {
				p := paths[rng.IntN(len(paths))]
				// Compare Lookup
				wRes, wErr := Lookup(ctx, sch, p, doc, lim)
				gRes, gErr := prep.Lookup(ctx, p, doc, lim)
				if (gErr == nil) != (wErr == nil) {
					t.Fatalf("schema=%d doc=%d path=%v: Lookup err got=%v want=%v", si, di, p, gErr, wErr)
				}
				if wErr == nil {
					if gRes.Complete != wRes.Complete || gRes.Ambiguous != wRes.Ambiguous || !reflect.DeepEqual(effectiveSchemaSet(gRes.Nodes), effectiveSchemaSet(wRes.Nodes)) {
						t.Fatalf("schema=%d doc=%d path=%v: Lookup mismatch got=(comp=%v,amb=%v,n=%d) want=(comp=%v,amb=%v,n=%d)",
							si, di, p, gRes.Complete, gRes.Ambiguous, len(gRes.Nodes), wRes.Complete, wRes.Ambiguous, len(wRes.Nodes))
					}
				}

				// Walk cursor along p
				cur := rootCur
				curVal := doc
				walkOK := true
				for _, seg := range p {
					if arr, isArr := curVal.([]any); isArr {
						idx, err := strconv.Atoi(seg)
						if err != nil {
							walkOK = false
							break
						}
						var cv any
						if idx >= 0 && idx < len(arr) {
							cv = arr[idx]
						}
						next, err := cur.StepItem(ctx, idx, cv, lim)
						if err != nil {
							walkOK = false
							break
						}
						cur, curVal = next, cv
					} else {
						var cv any
						if obj, ok := curVal.(map[string]any); ok {
							cv = obj[seg]
						}
						next, err := cur.StepProperty(ctx, seg, cv, lim)
						if err != nil {
							walkOK = false
							break
						}
						cur, curVal = next, cv
					}
				}
				if !walkOK {
					continue
				}

				// Compare cursor Nodes / Ambiguous with stateless Lookup
				if wErr == nil {
					if cur.Ambiguous() != wRes.Ambiguous || !reflect.DeepEqual(effectiveSchemaSet(cur.Nodes()), effectiveSchemaSet(wRes.Nodes)) {
						t.Fatalf("schema=%d doc=%d path=%v: cursor Nodes/Amb mismatch got=(amb=%v,n=%d) want=(amb=%v,n=%d)",
							si, di, p, cur.Ambiguous(), len(cur.Nodes()), wRes.Ambiguous, len(wRes.Nodes))
					}
				}

				// Compare Type
				wType, wTErr := Type(ctx, sch, p, doc, lim)
				gType, gTErr := cur.Type(ctx, lim)
				if (gTErr == nil) != (wTErr == nil) || (wTErr == nil && gType != wType) {
					t.Fatalf("schema=%d doc=%d path=%v: Type got=(%q,%v) want=(%q,%v)", si, di, p, gType, gTErr, wType, wTErr)
				}

				// Compare Properties names/types/required/ambiguous
				wProps, wAmb, wPErr := Properties(ctx, sch, p, doc, lim)
				gProps, gPErr := cur.Properties(ctx, lim)
				if (gPErr == nil) != (wPErr == nil) {
					t.Fatalf("schema=%d doc=%d path=%v: Properties err got=%v want=%v", si, di, p, gPErr, wPErr)
				}
				if wPErr == nil {
					if cur.Ambiguous() != wAmb {
						t.Fatalf("schema=%d doc=%d path=%v: Properties amb got=%v want=%v", si, di, p, cur.Ambiguous(), wAmb)
					}
					if len(gProps) != len(wProps) {
						t.Fatalf("schema=%d doc=%d path=%v: Properties len got=%d want=%d", si, di, p, len(gProps), len(wProps))
					}
					for j := range gProps {
						if gProps[j].Name != wProps[j].Name || gProps[j].Type != wProps[j].Type || gProps[j].Required != wProps[j].Required {
							t.Fatalf("schema=%d doc=%d path=%v prop[%d]: got=%+v want=%+v", si, di, p, j, gProps[j], wProps[j])
						}
					}
				}

				// Compare AllowsKey
				k := keys[rng.IntN(len(keys))]
				kp := append(slices.Clone(p), k)
				wAK, wAKErr := AllowsKey(ctx, sch, kp, doc, lim)
				gAK, gAKErr := cur.AllowsKey(ctx, k, lim)
				if (gAKErr == nil) != (wAKErr == nil) || (wAKErr == nil && gAK != wAK) {
					t.Fatalf("schema=%d doc=%d path=%v key=%q: AllowsKey got=(%v,%v) want=(%v,%v)", si, di, p, k, gAK, gAKErr, wAK, wAKErr)
				}
			}
		}
	}
	_ = candVals
}
