package schemacompile

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/lazysnail1024/k8s-crd-toolkit/schemavalidate"
	jsonschema "github.com/santhosh-tekuri/jsonschema/v6"
)

func buildLargeCRDJSON(versions, defsCount int) []byte {
	var defs []string
	defs = append(defs, `"env":{"type":"object","required":["name"],"additionalProperties":false,"properties":{"name":{"type":"string","minLength":1},"value":{"type":"string"}}}`)
	defs = append(defs, `"port":{"type":"object","required":["containerPort"],"additionalProperties":false,"properties":{"name":{"type":"string"},"containerPort":{"type":"integer","minimum":1,"maximum":65535},"protocol":{"enum":["TCP","UDP","SCTP"]}}}`)
	defs = append(defs, `"container":{"type":"object","required":["name","image"],"additionalProperties":false,"properties":{"name":{"type":"string"},"image":{"type":"string"},"command":{"type":"array","items":{"type":"string"}},"args":{"type":"array","items":{"type":"string"}},"env":{"type":"array","items":{"$ref":"#/$defs/env"}},"ports":{"type":"array","items":{"$ref":"#/$defs/port"}}}}`)
	for i := range defsCount {
		defs = append(defs, fmt.Sprintf(`"extra_%03d":{"type":"object","additionalProperties":false,"properties":{"name":{"type":"string"},"enabled":{"type":"boolean"},"count":{"type":"integer","minimum":0},"mode":{"enum":["a","b","c"]},"container":{"$ref":"#/$defs/container"}}}`, i))
	}
	var branches []string
	for v := range versions {
		var props []string
		props = append(props, `"apiVersion":{"const":"example.io/v1"}`)
		props = append(props, `"kind":{"const":"Workload"}`)
		props = append(props, fmt.Sprintf(`"v%dFlag":{"type":"boolean"}`, v))
		props = append(props, `"spec":{"type":"object","additionalProperties":false,"properties":{"containers":{"type":"array","items":{"$ref":"#/$defs/container"}},"extra":{"$ref":"#/$defs/extra_000"}}}`)
		branches = append(branches, fmt.Sprintf(`{"type":"object","required":["apiVersion","kind","spec"],"additionalProperties":false,"properties":{%s}}`, strings.Join(props, ",")))
	}
	return []byte(fmt.Sprintf(`{"$schema":"https://json-schema.org/draft/2020-12/schema","anyOf":[%s],"$defs":{%s}}`, strings.Join(branches, ","), strings.Join(defs, ",")))
}

func TestCompileMatchesStandardCompiler(t *testing.T) {
	schemas := []struct {
		name     string
		raw      string
		wantFast bool
	}{
		{"bool-true", `true`, true},
		{"bool-false", `false`, true},
		{"rich-2020", `{
			"$schema": "https://json-schema.org/draft/2020-12/schema",
			"$id": "urn:example:rich",
			"type": "object",
			"required": ["name", "spec"],
			"additionalProperties": false,
			"properties": {
				"name": {"type": "string", "minLength": 2, "maxLength": 20, "pattern": "^[a-z0-9-]+$", "description": "resource name"},
				"count": {"type": ["integer", "null"], "minimum": 0, "maximum": 100, "multipleOf": 2},
				"mode": {"enum": ["fast", "safe", 1, true]},
				"tag": {"const": "v1"},
				"tuple": {"type": "array", "prefixItems": [{"type": "string"}], "items": {"type": "integer"}},
				"spec": {"$ref": "#/$defs/node"},
				"cond": {"type": "object", "properties": {"a": {"type": "integer"}, "b": {"type": "integer"}}, "if": {"required": ["a"]}, "then": {"required": ["b"]}}
			},
			"$defs": {
				"node": {
					"type": "object",
					"additionalProperties": false,
					"properties": {
						"val": {"type": "string"},
						"next": {"$ref": "#/$defs/node"}
					}
				}
			}
		}`, true},
		{"draft7-fallback", `{"$schema":"http://json-schema.org/draft-07/schema#","type":"array","items":[{"type":"string"}],"additionalItems":{"type":"integer"}}`, false},
		{"uneval-fallback", `{"$schema":"https://json-schema.org/draft/2020-12/schema","type":"object","properties":{"a":{"type":"string"}},"unevaluatedProperties":false}`, false},
	}

	values := []any{
		map[string]any{"name": "demo-1", "count": json.Number("4"), "mode": "fast", "tag": "v1", "tuple": []any{"a", json.Number("1")}, "spec": map[string]any{"val": "x", "next": map[string]any{"val": "y"}}, "cond": map[string]any{"a": json.Number("1"), "b": json.Number("2")}},
		map[string]any{"name": "demo-1", "count": nil, "mode": json.Number("1"), "spec": map[string]any{"val": "x"}},
		map[string]any{"name": "demo-1", "count": json.Number("3"), "spec": map[string]any{"val": "x"}},
		map[string]any{"name": "demo-1", "mode": "invalid", "spec": map[string]any{"val": "x"}},
		map[string]any{"name": "demo-1", "spec": map[string]any{"val": "x", "next": map[string]any{"bad": true}}},
		map[string]any{"name": "demo-1", "spec": map[string]any{"val": "x"}, "cond": map[string]any{"a": json.Number("1")}},
		[]any{"hello", json.Number("2")},
		[]any{"hello", "bad"},
		map[string]any{"a": "ok", "extra": 1},
		map[string]any{"a": "ok"},
		"scalar",
		nil,
	}

	cache := NewCache()
	for _, sc := range schemas {
		t.Run(sc.name, func(t *testing.T) {
			raw := []byte(sc.raw)
			_, fastOK := cache.tryFastCompile("urn:test:"+sc.name, raw)
			if fastOK != sc.wantFast {
				t.Fatalf("tryFastCompile ok=%v want=%v", fastOK, sc.wantFast)
			}
			got, err := cache.Compile("urn:test:"+sc.name, raw)
			if err != nil {
				t.Fatalf("Compile: %v", err)
			}
			want, err := fallbackCompile("urn:test:"+sc.name, raw)
			if err != nil {
				t.Fatalf("fallbackCompile: %v", err)
			}
			for i, v := range values {
				gw := got.Validate(v) == nil
				ww := want.Validate(v) == nil
				gb := schemavalidate.Valid(got, v)
				if gw != ww || gb != ww {
					t.Fatalf("val[%d]=%#v: fast.Validate=%v std.Validate=%v Valid=%v", i, v, gw, ww, gb)
				}
			}
		})
	}
}

func TestCrossDocumentDefPointerSharingAndConcurrency(t *testing.T) {
	v1 := []byte(`{
		"$schema": "https://json-schema.org/draft/2020-12/schema",
		"type": "object",
		"properties": {"v1Only": {"type": "string"}, "c": {"$ref": "#/$defs/container"}},
		"$defs": {
			"env": {"type": "object", "properties": {"name": {"type": "string"}, "value": {"type": "string"}}},
			"container": {"type": "object", "properties": {"name": {"type": "string"}, "env": {"type": "array", "items": {"$ref": "#/$defs/env"}}}}
		}
	}`)
	v2 := []byte(`{
		"$schema": "https://json-schema.org/draft/2020-12/schema",
		"type": "object",
		"properties": {"v2Only": {"type": "integer"}, "c": {"$ref": "#/$defs/container"}},
		"$defs": {
			"env": {"type": "object", "properties": {"name": {"type": "string"}, "value": {"type": "string"}}},
			"container": {"type": "object", "properties": {"name": {"type": "string"}, "env": {"type": "array", "items": {"$ref": "#/$defs/env"}}}}
		}
	}`)
	cache := NewCache()
	s1, err := cache.Compile("urn:v1", v1)
	if err != nil {
		t.Fatal(err)
	}
	s2, err := cache.Compile("urn:v2", v2)
	if err != nil {
		t.Fatal(err)
	}
	if s1.Properties["c"].Ref != s2.Properties["c"].Ref {
		t.Fatalf("expected identical $defs/container across schemas to share one *jsonschema.Schema pointer")
	}

	// Concurrent Compile calls on shared Cache under -race.
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			raw := v1
			if id%2 == 1 {
				raw = v2
			}
			if _, err := cache.Compile(fmt.Sprintf("urn:par:%d", id), raw); err != nil {
				t.Errorf("concurrent compile %d: %v", id, err)
			}
		}(i)
	}
	wg.Wait()
}

func BenchmarkCompileLargeCRDStd(b *testing.B) {
	raw := buildLargeCRDJSON(25, 120)
	b.ReportAllocs()
	for b.Loop() {
		val, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
		if err != nil {
			b.Fatal(err)
		}
		c := jsonschema.NewCompiler()
		if err := c.AddResource("urn:bench:crd", val); err != nil {
			b.Fatal(err)
		}
		if _, err := c.Compile("urn:bench:crd"); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkCompileLargeCRDFast(b *testing.B) {
	raw := buildLargeCRDJSON(25, 120)
	b.ReportAllocs()
	for b.Loop() {
		if _, err := Compile("urn:bench:crd", raw); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkCompileLargeCRDFastWithCache(b *testing.B) {
	raw := buildLargeCRDJSON(25, 120)
	cache := NewCache()
	if _, err := cache.Compile("urn:bench:warmup", raw); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		if _, err := cache.Compile("urn:bench:crd", raw); err != nil {
			b.Fatal(err)
		}
	}
}

func FuzzCompileMatchesStandard(f *testing.F) {
	for _, seed := range []string{
		`{"type":"string","minLength":1}`,
		`{"type":["integer","null"],"minimum":0,"maximum":5}`,
		`{"type":"object","required":["a"],"additionalProperties":false,"properties":{"a":{"enum":["x","y"]}}}`,
		`{"anyOf":[{"const":1},{"const":"a"}]}`,
		`{"type":"array","prefixItems":[{"type":"string"}],"items":{"type":"integer"}}`,
		`{"$ref":"#/$defs/x","$defs":{"x":{"type":"boolean"}}}`,
	} {
		f.Add(seed)
	}
	probes := []any{
		nil, true, false, json.Number("0"), json.Number("1"), json.Number("3.5"),
		"", "a", "x", []any{"hi", json.Number("2")}, map[string]any{"a": "x"},
	}
	f.Fuzz(func(t *testing.T, raw string) {
		if len(raw) > 512 {
			t.Skip()
		}
		got, fastOK := (*Cache)(nil).tryFastCompile("urn:fuzz", []byte(raw))
		if !fastOK {
			return
		}
		want, err := fallbackCompile("urn:fuzz", []byte(raw))
		if err != nil {
			t.Fatalf("fast compile succeeded on %s but standard compiler failed: %v", raw, err)
		}
		for _, v := range probes {
			if (got.Validate(v) == nil) != (want.Validate(v) == nil) {
				t.Fatalf("validation mismatch on schema=%s val=%#v: got=%v want=%v", raw, v, got.Validate(v), want.Validate(v))
			}
		}
	})
}
