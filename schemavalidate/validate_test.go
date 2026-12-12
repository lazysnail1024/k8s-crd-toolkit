package schemavalidate

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	jsonschema "github.com/santhosh-tekuri/jsonschema/v6"
)

func compileTestSchema(t testing.TB, raw string) *jsonschema.Schema {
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

func TestValidMatchesJSONSchemaV6(t *testing.T) {
	schemaJSON := `{
		"$schema": "https://json-schema.org/draft/2020-12/schema",
		"type": "object",
		"required": ["name", "spec"],
		"additionalProperties": false,
		"properties": {
			"name": {"type": "string", "minLength": 2, "maxLength": 16, "pattern": "^[a-z0-9-]+$"},
			"count": {"type": "integer", "minimum": 0, "maximum": 100, "multipleOf": 2},
			"ratio": {"type": "number", "exclusiveMinimum": 0, "exclusiveMaximum": 1.5},
			"mode": {"enum": ["fast", "safe", 1]},
			"tag": {"const": "v1"},
			"labels": {"type": "object", "additionalProperties": {"type": "string"}, "propertyNames": {"pattern": "^[a-z]+$"}},
			"items": {"type": "array", "minItems": 1, "maxItems": 4, "uniqueItems": true, "items": {"$ref": "#/$defs/item"}},
			"tuple": {"type": "array", "prefixItems": [{"type": "string"}, {"type": "integer"}], "items": {"type": "boolean"}},
			"spec": {
				"oneOf": [
					{"type": "object", "required": ["kind", "url"], "additionalProperties": false, "properties": {"kind": {"const": "http"}, "url": {"type": "string"}}},
					{"type": "object", "required": ["kind", "topic"], "additionalProperties": false, "properties": {"kind": {"const": "queue"}, "topic": {"type": "string"}}}
				]
			},
			"opt": {
				"type": "object",
				"properties": {"a": {"type": "integer"}, "b": {"type": "integer"}},
				"dependentRequired": {"a": ["b"]},
				"if": {"required": ["a"]},
				"then": {"properties": {"b": {"minimum": 5}}},
				"else": {"not": {"required": ["b"]}}
			}
		},
		"$defs": {
			"item": {
				"type": "object",
				"required": ["id"],
				"additionalProperties": false,
				"properties": {
					"id": {"type": "string"},
					"weight": {"type": "integer", "minimum": 1}
				}
			}
		}
	}`
	s := compileTestSchema(t, schemaJSON)

	cases := []any{
		map[string]any{"name": "demo-1", "count": json.Number("4"), "ratio": json.Number("0.5"), "mode": "fast", "tag": "v1", "labels": map[string]any{"env": "prod"}, "items": []any{map[string]any{"id": "a", "weight": json.Number("2")}}, "tuple": []any{"x", json.Number("1"), true}, "spec": map[string]any{"kind": "http", "url": "https://x"}, "opt": map[string]any{"a": json.Number("1"), "b": json.Number("6")}},
		map[string]any{"name": "demo-1", "count": json.Number("3"), "spec": map[string]any{"kind": "http", "url": "https://x"}},                                       // fails multipleOf
		map[string]any{"name": "demo-1", "count": json.Number("2.5"), "spec": map[string]any{"kind": "http", "url": "https://x"}},                                     // non-integer
		map[string]any{"name": "demo-1", "count": json.Number("2.0"), "spec": map[string]any{"kind": "http", "url": "https://x"}},                                     // float integral
		map[string]any{"name": "demo-1", "ratio": json.Number("0"), "spec": map[string]any{"kind": "http", "url": "https://x"}},                                       // exclusiveMinimum
		map[string]any{"name": "demo-1", "mode": json.Number("1"), "spec": map[string]any{"kind": "queue", "topic": "t"}},                                             // numeric enum match
		map[string]any{"name": "demo-1", "mode": "bad", "spec": map[string]any{"kind": "queue", "topic": "t"}},                                                        // bad enum
		map[string]any{"name": "BAD", "spec": map[string]any{"kind": "queue", "topic": "t"}},                                                                          // pattern fail
		map[string]any{"name": "x", "spec": map[string]any{"kind": "queue", "topic": "t"}},                                                                            // minLength fail
		map[string]any{"name": "demo-1", "unknown": true, "spec": map[string]any{"kind": "queue", "topic": "t"}},                                                      // additionalProperties
		map[string]any{"name": "demo-1", "labels": map[string]any{"BAD": "v"}, "spec": map[string]any{"kind": "queue", "topic": "t"}},                                 // propertyNames
		map[string]any{"name": "demo-1", "items": []any{map[string]any{"id": "a"}, map[string]any{"id": "a"}}, "spec": map[string]any{"kind": "queue", "topic": "t"}}, // uniqueItems fail
		map[string]any{"name": "demo-1", "tuple": []any{"x", json.Number("1"), "notbool"}, "spec": map[string]any{"kind": "queue", "topic": "t"}},                     // items2020 fail
		map[string]any{"name": "demo-1", "opt": map[string]any{"a": json.Number("1"), "b": json.Number("2")}, "spec": map[string]any{"kind": "queue", "topic": "t"}},  // if/then fail
		map[string]any{"name": "demo-1", "opt": map[string]any{"b": json.Number("9")}, "spec": map[string]any{"kind": "queue", "topic": "t"}},                         // else/not fail
		map[string]any{"name": "demo-1", "spec": map[string]any{"kind": "http", "url": "x", "topic": "y"}},                                                            // oneOf fail
		"not-an-object",
		nil,
	}

	memo := NewMemo()
	for i, val := range cases {
		want := s.Validate(val) == nil
		got := Valid(s, val)
		memo.Reset()
		gotMemo := ValidMemo(s, val, memo)
		gotMemo2 := ValidMemo(s, val, memo)
		gotErr := Validate(s, val) == nil
		if got != want || gotMemo != want || gotMemo2 != want || gotErr != want {
			t.Fatalf("case %d: want=%v got=%v gotMemo=%v gotMemo2=%v gotErr=%v val=%#v", i, want, got, gotMemo, gotMemo2, gotErr, val)
		}
	}

	// Verify zero allocations on valid integer/string/object/array/oneOf/enum document.
	zeroAllocDoc := map[string]any{
		"name":  "demo-1",
		"count": json.Number("4"),
		"mode":  "fast",
		"tag":   "v1",
		"items": []any{map[string]any{"id": "a", "weight": json.Number("2")}},
		"tuple": []any{"x", json.Number("1"), true},
		"spec":  map[string]any{"kind": "http", "url": "https://x"},
		"opt":   map[string]any{"a": json.Number("1"), "b": json.Number("6")},
	}
	allocs := testing.AllocsPerRun(200, func() {
		if !Valid(s, zeroAllocDoc) {
			t.Fatal("expected valid")
		}
	})
	if allocs != 0 {
		t.Fatalf("expected 0 allocs for Valid on valid document, got %v", allocs)
	}
}

func FuzzValidMatchesJSONSchemaV6(f *testing.F) {
	schemaJSON := `{
		"$schema": "https://json-schema.org/draft/2020-12/schema",
		"anyOf": [
			{"type": "object", "required": ["a"], "additionalProperties": false, "properties": {"a": {"type": "string", "minLength": 1}, "n": {"type": "integer", "minimum": -5, "maximum": 10}}},
			{"type": "array", "minItems": 1, "uniqueItems": true, "items": {"enum": ["x", "y", 1, true, null]}},
			{"type": "number", "multipleOf": 0.5}
		]
	}`
	s := compileTestSchema(f, schemaJSON)
	for _, seed := range []string{
		`{"a":"ok","n":3}`,
		`{"a":"","n":3}`,
		`{"a":"ok","n":3.5}`,
		`["x",1,true,null]`,
		`["x","x"]`,
		`1.5`,
		`1.3`,
		`null`,
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		if len(raw) > 512 {
			t.Skip()
		}
		var v any
		dec := json.NewDecoder(strings.NewReader(raw))
		dec.UseNumber()
		if err := dec.Decode(&v); err != nil {
			t.Skip()
		}
		want := s.Validate(v) == nil
		got := Valid(s, v)
		memo := NewMemo()
		gotM := ValidMemo(s, v, memo)
		gotM2 := ValidMemo(s, v, memo)
		if got != want || gotM != want || gotM2 != want {
			t.Fatalf("mismatch on %s: want=%v got=%v gotM=%v gotM2=%v", raw, want, got, gotM, gotM2)
		}
	})
}

func buildMultiVersionSchema(t testing.TB, branches int) (*jsonschema.Schema, map[string]any) {
	t.Helper()
	var anyOf []string
	for i := range branches {
		anyOf = append(anyOf, fmt.Sprintf(`{
			"type": "object",
			"required": ["apiVersion", "kind", "spec"],
			"additionalProperties": false,
			"properties": {
				"apiVersion": {"const": "example.io/v1"},
				"kind": {"const": "Pipeline"},
				"v%dOnly": {"type": "string"},
				"spec": {"$ref": "#/$defs/spec"}
			}
		}`, i))
	}
	raw := fmt.Sprintf(`{
		"$schema": "https://json-schema.org/draft/2020-12/schema",
		"anyOf": [%s],
		"$defs": {
			"spec": {
				"type": "object",
				"additionalProperties": false,
				"properties": {
					"tasks": {"type": "array", "items": {"$ref": "#/$defs/task"}}
				}
			},
			"task": {
				"type": "object",
				"required": ["name", "image"],
				"additionalProperties": false,
				"properties": {
					"name": {"type": "string"},
					"image": {"type": "string"},
					"retries": {"type": "integer", "minimum": 0, "maximum": 10},
					"env": {"type": "array", "items": {"$ref": "#/$defs/env"}}
				}
			},
			"env": {
				"type": "object",
				"required": ["name"],
				"additionalProperties": false,
				"properties": {
					"name": {"type": "string"},
					"value": {"type": "string"}
				}
			}
		}
	}`, strings.Join(anyOf, ","))
	s := compileTestSchema(t, raw)

	tasks := make([]any, 100)
	for i := range tasks {
		tasks[i] = map[string]any{
			"name":    fmt.Sprintf("task-%03d", i),
			"image":   "alpine:3.20",
			"retries": json.Number("2"),
			"env": []any{
				map[string]any{"name": "ENV", "value": "prod"},
				map[string]any{"name": "DEBUG", "value": "false"},
			},
		}
	}
	doc := map[string]any{
		"apiVersion": "example.io/v1",
		"kind":       "Pipeline",
		"spec":       map[string]any{"tasks": tasks},
	}
	return s, doc
}

func BenchmarkMultiVersionValidateStd(b *testing.B) {
	s, doc := buildMultiVersionSchema(b, 20)
	b.ReportAllocs()
	for b.Loop() {
		for _, br := range s.AnyOf {
			if err := br.Validate(doc); err != nil {
				b.Fatal(err)
			}
		}
	}
}

func BenchmarkMultiVersionValidMemo(b *testing.B) {
	s, doc := buildMultiVersionSchema(b, 20)
	memo := NewMemo()
	b.ReportAllocs()
	for b.Loop() {
		memo.Reset()
		for _, br := range s.AnyOf {
			if !ValidMemo(br, doc, memo) {
				b.Fatal("expected valid")
			}
		}
	}
}

func TestDifferentialDraftVersionAndMemoParity(t *testing.T) {
	strType := new(jsonschema.Types)
	strType.Add("string")
	intType := new(jsonschema.Types)
	intType.Add("integer")
	minTen := 10
	leafStr := &jsonschema.Schema{Types: strType}
	leafInt := &jsonschema.Schema{Types: intType}

	schemas := []struct {
		name string
		sch  *jsonschema.Schema
	}{
		{
			name: "draft4-ref-ignores-siblings",
			sch:  compileTestSchema(t, `{"$schema":"http://json-schema.org/draft-04/schema#","$ref":"#/definitions/s","minLength":10,"definitions":{"s":{"type":"string"}}}`),
		},
		{
			name: "draft7-ref-ignores-siblings",
			sch:  compileTestSchema(t, `{"$schema":"http://json-schema.org/draft-07/schema#","$ref":"#/definitions/s","minLength":10,"definitions":{"s":{"type":"string"}}}`),
		},
		{
			name: "draft2019-ref-enforces-siblings",
			sch:  compileTestSchema(t, `{"$schema":"https://json-schema.org/draft/2019-09/schema","$ref":"#/$defs/s","minLength":10,"$defs":{"s":{"type":"string"}}}`),
		},
		{
			name: "draft2020-ref-enforces-siblings",
			sch:  compileTestSchema(t, `{"$schema":"https://json-schema.org/draft/2020-12/schema","$ref":"#/$defs/s","minLength":10,"$defs":{"s":{"type":"string"}}}`),
		},
		{
			name: "draft7-tuple-items-additionalItems",
			sch:  compileTestSchema(t, `{"$schema":"http://json-schema.org/draft-07/schema#","type":"array","items":[{"type":"string"}],"additionalItems":{"type":"integer"}}`),
		},
		{
			name: "draft2020-prefixItems-items",
			sch:  compileTestSchema(t, `{"$schema":"https://json-schema.org/draft/2020-12/schema","type":"array","prefixItems":[{"type":"string"}],"items":{"type":"integer"}}`),
		},
		{
			name: "synthetic-draft0-ref-ignores-siblings",
			sch:  &jsonschema.Schema{DraftVersion: 0, Ref: leafStr, MinLength: &minTen},
		},
		{
			name: "synthetic-draft0-legacy-items",
			sch:  &jsonschema.Schema{DraftVersion: 0, Items: []*jsonschema.Schema{leafStr}, AdditionalItems: leafInt},
		},
	}

	sharedArr := []any{"ok", json.Number("7"), "tail"}
	probes := []any{
		"short",
		"long-enough-string",
		json.Number("42"),
		sharedArr[:1],
		sharedArr[:2],
		sharedArr[:3],
		[]any{},
		[]any{json.Number("1"), "two"},
		map[string]any{"k": "v"},
	}

	memo := NewMemo()
	for _, tc := range schemas {
		t.Run(tc.name, func(t *testing.T) {
			for i, v := range probes {
				want := tc.sch.Validate(v) == nil
				gotDirect := Valid(tc.sch, v)
				gotMemo1 := ValidMemo(tc.sch, v, memo)
				gotMemo2 := ValidMemo(tc.sch, v, memo)
				if gotDirect != want || gotMemo1 != want || gotMemo2 != want {
					t.Fatalf("probe[%d]=%#v: direct=%v memo1=%v memo2=%v want=%v", i, v, gotDirect, gotMemo1, gotMemo2, want)
				}
			}
		})
	}
}
