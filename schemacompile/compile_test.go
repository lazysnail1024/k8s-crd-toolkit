package schemacompile

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/url"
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
		defs = append(defs, fmt.Sprintf(`"extra_%03d":{"type":"object","additionalProperties":false,"properties":{"name":{"type":"string","description":"Field %d description with \\\"quotes\\\" and newline\\nend"},"enabled":{"type":"boolean"},"count":{"type":"integer","minimum":0},"mode":{"enum":["a","b","c"]},"container":{"$ref":"#/$defs/container"}}}`, i, i))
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

// buildDeepNoDefsCRDJSON generates a ~2.3 MB deeply nested K8s-style CRD schema
// with NO $defs (simulating flattened single-version CRDs like 4.1.6-Workflow).
func buildDeepNoDefsCRDJSON() []byte {
	envVar := `{"type":"object","description":"EnvVar represents an environment variable present in a Container.","required":["name"],"properties":{"name":{"type":"string","description":"Name of the environment variable. Must be a C_IDENTIFIER."},"value":{"type":"string","description":"Variable references $(VAR_NAME) are expanded using the previously defined environment variables."},"valueFrom":{"type":"object","description":"Source for the environment variable's value.","properties":{"fieldRef":{"type":"object","required":["fieldPath"],"properties":{"apiVersion":{"type":"string"},"fieldPath":{"type":"string"}}},"secretKeyRef":{"type":"object","required":["key"],"properties":{"key":{"type":"string"},"name":{"type":"string"},"optional":{"type":"boolean"}}},"configMapKeyRef":{"type":"object","required":["key"],"properties":{"key":{"type":"string"},"name":{"type":"string"},"optional":{"type":"boolean"}}}}}}}`
	volMount := `{"type":"object","description":"VolumeMount describes a mounting of a Volume within a container.","required":["mountPath","name"],"properties":{"mountPath":{"type":"string"},"mountPropagation":{"type":"string","enum":["None","HostToContainer","Bidirectional"]},"name":{"type":"string"},"readOnly":{"type":"boolean"},"subPath":{"type":"string"},"subPathExpr":{"type":"string"}}}`
	resources := `{"type":"object","description":"ResourceRequirements describes the compute resource requirements.","properties":{"limits":{"type":"object","additionalProperties":{"anyOf":[{"type":"integer"},{"type":"string"}],"pattern":"^(\\+|-)?(([0-9]+(\\.[0-9]*)?)|(\\.[0-9]+))(([KMGTPE]i)|[numkMGTPE]|([eE](\\+|-)?(([0-9]+(\\.[0-9]*)?)|(\\.[0-9]+))))?$"}},"requests":{"type":"object","additionalProperties":{"anyOf":[{"type":"integer"},{"type":"string"}]}}}}`
	container := fmt.Sprintf(`{"type":"object","description":"A single application container that you want to run within a pod.","required":["name"],"properties":{"name":{"type":"string","minLength":1},"image":{"type":"string"},"imagePullPolicy":{"type":"string","enum":["Always","Never","IfNotPresent"]},"command":{"type":"array","items":{"type":"string"}},"args":{"type":"array","items":{"type":"string"}},"workingDir":{"type":"string"},"env":{"type":"array","items":%s},"volumeMounts":{"type":"array","items":%s},"resources":%s,"securityContext":{"type":"object","properties":{"privileged":{"type":"boolean"},"readOnlyRootFilesystem":{"type":"boolean"},"runAsNonRoot":{"type":"boolean"},"runAsUser":{"type":"integer","minimum":0}}},"ports":{"type":"array","items":{"type":"object","required":["containerPort"],"properties":{"containerPort":{"type":"integer","minimum":1,"maximum":65535},"name":{"type":"string"},"protocol":{"type":"string","enum":["TCP","UDP","SCTP"]}}}}}}`, envVar, volMount, resources)
	// Nest containers inside deep template/step/dag/podSpec branches to hit ~2.3 MB and 12+ levels.
	stage := fmt.Sprintf(`{"type":"object","description":"Stage definition with nested containers and sidecars.","properties":{"name":{"type":"string"},"container":%s,"initContainers":{"type":"array","items":%s},"sidecars":{"type":"array","items":%s},"metadata":{"type":"object","x-kubernetes-preserve-unknown-fields":true,"properties":{"labels":{"type":"object","additionalProperties":{"type":"string"}},"annotations":{"type":"object","additionalProperties":{"type":"string"}}}},"retryStrategy":{"type":"object","properties":{"limit":{"anyOf":[{"type":"integer"},{"type":"string"}]},"retryPolicy":{"type":"string","enum":["Always","OnFailure","OnError","OnTransientError"]}}}}}`, container, container, container)
	group := fmt.Sprintf(`{"type":"object","description":"Execution group containing deeply nested stages.","properties":{"primary":%s,"fallback":%s,"steps":{"type":"array","items":{"type":"array","items":%s}}}}`, stage, stage, stage)

	var b strings.Builder
	b.Grow(2_500_000)
	b.WriteString(`{"$schema":"https://json-schema.org/draft/2020-12/schema","type":"object","required":["apiVersion","kind","spec"],"properties":{"apiVersion":{"type":"string"},"kind":{"type":"string"},"metadata":{"type":"object","properties":{"name":{"type":"string"},"namespace":{"type":"string"}}},"spec":{"type":"object","properties":{`)
	// ~100 groups * ~23 KB each ~= 2.3 MB.
	for i := range 100 {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `"section_%03d":%s`, i, group)
	}
	b.WriteString(`}}}}`)
	return []byte(b.String())
}

func assertSchemaLocationsMatch(t *testing.T, path string, got, want *jsonschema.Schema, visited map[*jsonschema.Schema]bool) {
	t.Helper()
	if (got == nil) != (want == nil) {
		t.Fatalf("%s: nil mismatch got=%v want=%v", path, got != nil, want != nil)
	}
	if got == nil || visited[got] {
		return
	}
	visited[got] = true
	if got.Location != want.Location {
		t.Fatalf("%s: Location got %q, want %q", path, got.Location, want.Location)
	}
	if got.Ref != nil || want.Ref != nil {
		assertSchemaLocationsMatch(t, path+"/$ref", got.Ref, want.Ref, visited)
	}
	if got.Not != nil || want.Not != nil {
		assertSchemaLocationsMatch(t, path+"/not", got.Not, want.Not, visited)
	}
	if got.If != nil || want.If != nil {
		assertSchemaLocationsMatch(t, path+"/if", got.If, want.If, visited)
	}
	if got.Then != nil || want.Then != nil {
		assertSchemaLocationsMatch(t, path+"/then", got.Then, want.Then, visited)
	}
	if got.Else != nil || want.Else != nil {
		assertSchemaLocationsMatch(t, path+"/else", got.Else, want.Else, visited)
	}
	if got.Items2020 != nil || want.Items2020 != nil {
		assertSchemaLocationsMatch(t, path+"/items", got.Items2020, want.Items2020, visited)
	}
	if got.Contains != nil || want.Contains != nil {
		assertSchemaLocationsMatch(t, path+"/contains", got.Contains, want.Contains, visited)
	}
	if got.PropertyNames != nil || want.PropertyNames != nil {
		assertSchemaLocationsMatch(t, path+"/propertyNames", got.PropertyNames, want.PropertyNames, visited)
	}
	if gs, ok := got.AdditionalProperties.(*jsonschema.Schema); ok {
		ws, wok := want.AdditionalProperties.(*jsonschema.Schema)
		if !wok {
			t.Fatalf("%s/additionalProperties: want schema", path)
		}
		assertSchemaLocationsMatch(t, path+"/additionalProperties", gs, ws, visited)
	}
	for k, ws := range want.Properties {
		assertSchemaLocationsMatch(t, path+"/properties/"+k, got.Properties[k], ws, visited)
	}
	for k, ws := range want.DependentSchemas {
		assertSchemaLocationsMatch(t, path+"/dependentSchemas/"+k, got.DependentSchemas[k], ws, visited)
	}
	for i := range want.AllOf {
		assertSchemaLocationsMatch(t, fmt.Sprintf("%s/allOf/%d", path, i), got.AllOf[i], want.AllOf[i], visited)
	}
	for i := range want.AnyOf {
		assertSchemaLocationsMatch(t, fmt.Sprintf("%s/anyOf/%d", path, i), got.AnyOf[i], want.AnyOf[i], visited)
	}
	for i := range want.OneOf {
		assertSchemaLocationsMatch(t, fmt.Sprintf("%s/oneOf/%d", path, i), got.OneOf[i], want.OneOf[i], visited)
	}
	for i := range want.PrefixItems {
		assertSchemaLocationsMatch(t, fmt.Sprintf("%s/prefixItems/%d", path, i), got.PrefixItems[i], want.PrefixItems[i], visited)
	}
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
				"name": {"type": "string", "minLength": 2, "maxLength": 20, "pattern": "^[a-z0-9-]+$", "description": "resource \"name\"\nline2\t\u0041\uD83D\uDE00"},
				"count": {"type": ["integer", "null"], "minimum": 0, "maximum": 100, "multipleOf": 2},
				"mode": {"enum": ["fast", "safe", 1, true]},
				"tag": {"const": "v1"},
				"tuple": {"type": "array", "prefixItems": [{"type": "string"}], "items": {"type": "integer"}},
				"spec": {"$ref": "#/$defs/node"},
				"cond": {"type": "object", "properties": {"a": {"type": "integer"}, "b": {"type": "integer"}}, "then": {"required": ["b"]}, "if": {"required": ["a"]}, "else": {"required": ["a"]}},
				"a/b~c d%e;f,g?h": {"type": "object", "x-kubernetes-preserve-unknown-fields": true, "additionalProperties": {"type": "string"}},
				"boolProp": true,
				"forbidProp": false,
				"depObj": {"type": "object", "dependentSchemas": {"x": {"required": ["y"]}}}
			},
			"$defs": {
				"node": {
					"type": "object",
					"additionalProperties": false,
					"properties": {
						"val": {"type": "string"},
						"next": {"$ref": "#/$defs/node"},
						"other": {"$ref": "#/$defs/peer~1item%20one"}
					}
				},
				"peer/item one": {
					"type": "object",
					"properties": {
						"back": {"$ref": "#/$defs/node"}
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
			url := "urn:test:" + sc.name
			_, fastOK := (*Cache)(nil).tryFastCompile(url, raw, Options{})
			if fastOK != sc.wantFast {
				t.Fatalf("tryFastCompile ok=%v want=%v", fastOK, sc.wantFast)
			}
			gotDirect, err := Compile(url, raw)
			if err != nil {
				t.Fatalf("Compile: %v", err)
			}
			gotDedup, err := CompileWithOptions(url, raw, Options{DeduplicateSubtrees: true})
			if err != nil {
				t.Fatalf("CompileWithOptions(dedup): %v", err)
			}
			gotCached, err := cache.Compile(url, raw)
			if err != nil {
				t.Fatalf("cache.Compile: %v", err)
			}
			decoded, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
			if err != nil {
				t.Fatalf("UnmarshalJSON: %v", err)
			}
			gotVal, err := CompileValue(url, decoded)
			if err != nil {
				t.Fatalf("CompileValue: %v", err)
			}
			want, err := fallbackCompile(url, raw)
			if err != nil {
				t.Fatalf("fallbackCompile: %v", err)
			}

			// Verify exact Location parity on every reachable node.
			assertSchemaLocationsMatch(t, "Compile/"+sc.name, gotDirect, want, map[*jsonschema.Schema]bool{})
			assertSchemaLocationsMatch(t, "CompileValue/"+sc.name, gotVal, want, map[*jsonschema.Schema]bool{})

			// Verify description unescaping matches encoding/json exactly.
			if sc.name == "rich-2020" {
				if gotDirect.Properties["name"].Description != want.Properties["name"].Description {
					t.Fatalf("description got %q, want %q", gotDirect.Properties["name"].Description, want.Properties["name"].Description)
				}
			}

			for i, v := range values {
				ww := want.Validate(v) == nil
				if (gotDirect.Validate(v) == nil) != ww ||
					(gotDedup.Validate(v) == nil) != ww ||
					(gotCached.Validate(v) == nil) != ww ||
					(gotVal.Validate(v) == nil) != ww ||
					schemavalidate.Valid(gotDirect, v) != ww {
					t.Fatalf("val[%d]=%#v mismatch vs std=%v", i, v, ww)
				}
			}
		})
	}
}

func TestOfflineFallbackAndDefaultDraft2020(t *testing.T) {
	// External HTTP and file:// $refs must fail cleanly without network or disk reads.
	for _, tc := range []struct {
		name string
		raw  string
	}{
		{"remote-http", `{"$ref":"https://example.invalid/schema.json"}`},
		{"local-file", `{"$ref":"file:///etc/hosts"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Compile("urn:offline:"+tc.name, []byte(tc.raw)); err == nil {
				t.Fatalf("expected offline load error for %s, got nil", tc.name)
			}
		})
	}

	// Schema omitting $schema that falls back (unevaluatedProperties) must default to Draft 2020-12.
	noSchema := []byte(`{"type":"object","properties":{"a":{"type":"string"}},"unevaluatedProperties":false}`)
	s, err := Compile("urn:default-draft", noSchema)
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	if s.DraftVersion != 2020 {
		t.Fatalf("DraftVersion = %d, want 2020", s.DraftVersion)
	}
	if s.Validate(map[string]any{"a": "ok"}) != nil {
		t.Fatalf("valid object failed")
	}
	if s.Validate(map[string]any{"a": "ok", "b": 1}) == nil {
		t.Fatalf("unexpected unevaluated property accepted")
	}
}

func TestCrossDocumentDefPointerSharingAndConcurrency(t *testing.T) {
	v1 := []byte(`{
		"$schema": "https://json-schema.org/draft/2020-12/schema",
		"type": "object",
		"properties": {"v1Only": {"type": "string"}, "c": {"$ref": "#/$defs/container"}},
		"$defs": {
			"env": {"type": "object", "properties": {"name": {"type": "string"}, "value": {"type": "string"}}},
			"container": {"type": "object", "properties": {"name": {"type": "string"}, "env": {"type": "array", "items": {"$ref": "#/$defs/env"}}}},
			"cycA": {"type": "object", "properties": {"b": {"$ref": "#/$defs/cycB"}}},
			"cycB": {"type": "object", "properties": {"a": {"$ref": "#/$defs/cycA"}}}
		}
	}`)
	v2 := []byte(`{
		"$schema": "https://json-schema.org/draft/2020-12/schema",
		"type": "object",
		"properties": {"v2Only": {"type": "integer"}, "c": {"$ref": "#/$defs/container"}},
		"$defs": {
			"env": {"type": "object", "properties": {"name": {"type": "string"}, "value": {"type": "string"}}},
			"container": {"type": "object", "properties": {"name": {"type": "string"}, "env": {"type": "array", "items": {"$ref": "#/$defs/env"}}}},
			"cycA": {"type": "object", "properties": {"b": {"$ref": "#/$defs/cycB"}}},
			"cycB": {"type": "object", "properties": {"a": {"$ref": "#/$defs/cycA"}}}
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
	// Inline property Locations remain document-specific!
	if s1.Properties["v1Only"].Location != "urn:v1#/properties/v1Only" {
		t.Fatalf("s1 v1Only Location = %q", s1.Properties["v1Only"].Location)
	}
	if s2.Properties["v2Only"].Location != "urn:v2#/properties/v2Only" {
		t.Fatalf("s2 v2Only Location = %q", s2.Properties["v2Only"].Location)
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

func TestPointerEscapingMatchesNetURLAllBytes(t *testing.T) {
	for b := range 256 {
		tok := string([]byte{'a', byte(b), 'z'})
		got := string(appendEscapedPointerToken(nil, tok))
		escaped := strings.ReplaceAll(strings.ReplaceAll(tok, "~", "~0"), "/", "~1")
		want := url.PathEscape(escaped)
		if got != want {
			t.Fatalf("byte 0x%02X: got %q, want %q", b, got, want)
		}
	}
}

func TestStringUnescapingMatchesEncodingJSON(t *testing.T) {
	cases := []string{
		`""`,
		`"simple ascii"`,
		`"\"\\\/\b\f\n\r\t"`,
		`"\u0041\u00e9\u4e2d\u6587"`,
		`"\uD83D\uDE00"`,
		`"\uD800lone\uDFFF"`,
		`"\uD83Dnotpair"`,
		"\"utf8-\xe4\xb8\xad\xe6\x96\x87-\xf0\x9f\x98\x80\"",
		"\"bad-utf8-\xff\xfe-tail\"",
		"\"bad-utf8-escaped-\\n-\xff\"",
	}
	for _, raw := range cases {
		var want string
		if err := json.Unmarshal([]byte(raw), &want); err != nil {
			t.Fatalf("json.Unmarshal(%q): %v", raw, err)
		}
		got, next, ok := parseString(raw, 0)
		if !ok || next != len(raw) || got != want {
			t.Fatalf("parseString(%q) = (%q, %d, %v), want (%q, %d, true)", raw, got, next, ok, want, len(raw))
		}
	}
}

func TestDedupOptionsSharesSubtreesAndKeepsDistinctExtensions(t *testing.T) {
	raw := []byte(`{
		"$schema": "https://json-schema.org/draft/2020-12/schema",
		"type": "object",
		"properties": {
			"first": {"type": "object", "description": "shared container object for dedup test", "properties": {"name": {"type": "string"}, "value": {"type": "string"}}},
			"second": {"type": "object", "description": "shared container object for dedup test", "properties": {"name": {"type": "string"}, "value": {"type": "string"}}},
			"open": {"type": "object", "x-kubernetes-preserve-unknown-fields": true},
			"plain": {"type": "object"}
		}
	}`)
	exact, err := Compile("urn:test:dedup", raw)
	if err != nil {
		t.Fatal(err)
	}
	if exact.Properties["first"] == exact.Properties["second"] {
		t.Fatalf("exact Compile should not merge distinct inline paths")
	}
	if exact.Properties["first"].Location != "urn:test:dedup#/properties/first" ||
		exact.Properties["second"].Location != "urn:test:dedup#/properties/second" ||
		exact.Properties["open"].Location != "urn:test:dedup#/properties/open" ||
		exact.Properties["plain"].Location != "urn:test:dedup#/properties/plain" {
		t.Fatalf("unexpected exact locations: first=%q second=%q open=%q plain=%q",
			exact.Properties["first"].Location, exact.Properties["second"].Location,
			exact.Properties["open"].Location, exact.Properties["plain"].Location)
	}

	dedup, err := CompileWithOptions("urn:test:dedup", raw, Options{DeduplicateSubtrees: true})
	if err != nil {
		t.Fatal(err)
	}
	if dedup.Properties["first"] != dedup.Properties["second"] {
		t.Fatalf("DeduplicateSubtrees should share identical inline subtrees")
	}
	if dedup.Properties["first"].Location != "urn:test:dedup#/properties/first" {
		t.Fatalf("first-occurrence Location = %q, want urn:test:dedup#/properties/first", dedup.Properties["first"].Location)
	}
	if dedup.Properties["open"] == dedup.Properties["plain"] {
		t.Fatalf("distinct raw JSON (x-kubernetes-preserve-unknown-fields) must not collide")
	}
	if dedup.Properties["open"].Location != "urn:test:dedup#/properties/open" {
		t.Fatalf("open Location = %q", dedup.Properties["open"].Location)
	}
}

func BenchmarkCompileLargeCRDStd(b *testing.B) {
	raw := buildLargeCRDJSON(25, 120)
	b.ReportAllocs()
	for b.Loop() {
		if _, err := fallbackCompile("urn:bench:crd", raw); err != nil {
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

func BenchmarkCompileDeepNoDefs2MBStd(b *testing.B) {
	raw := buildDeepNoDefsCRDJSON()
	b.SetBytes(int64(len(raw)))
	b.ReportAllocs()
	for b.Loop() {
		if _, err := fallbackCompile("urn:bench:deep2mb", raw); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkCompileDeepNoDefs2MBFast(b *testing.B) {
	raw := buildDeepNoDefsCRDJSON()
	b.SetBytes(int64(len(raw)))
	b.ReportAllocs()
	for b.Loop() {
		if _, err := Compile("urn:bench:deep2mb", raw); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkCompileDeepNoDefs2MBDedup(b *testing.B) {
	raw := buildDeepNoDefsCRDJSON()
	b.SetBytes(int64(len(raw)))
	b.ReportAllocs()
	for b.Loop() {
		if _, err := CompileWithOptions("urn:bench:deep2mb", raw, Options{DeduplicateSubtrees: true}); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkCompileAuto18With300DefsColdDedup(b *testing.B) {
	raw := buildLargeCRDJSON(18, 300)
	b.SetBytes(int64(len(raw)))
	b.ReportAllocs()
	for b.Loop() {
		if _, err := CompileWithOptions("urn:bench:auto18", raw, Options{DeduplicateSubtrees: true}); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkCompileDeepNoDefs2MBValue(b *testing.B) {
	raw := buildDeepNoDefsCRDJSON()
	decoded, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		b.Fatal(err)
	}
	b.SetBytes(int64(len(raw)))
	b.ReportAllocs()
	for b.Loop() {
		if _, err := CompileValue("urn:bench:deep2mb", decoded); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkCompileAuto18With300DefsStd(b *testing.B) {
	raw := buildLargeCRDJSON(18, 300)
	b.SetBytes(int64(len(raw)))
	b.ReportAllocs()
	for b.Loop() {
		if _, err := fallbackCompile("urn:bench:auto18", raw); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkCompileAuto18With300DefsCold(b *testing.B) {
	raw := buildLargeCRDJSON(18, 300)
	b.SetBytes(int64(len(raw)))
	b.ReportAllocs()
	for b.Loop() {
		if _, err := Compile("urn:bench:auto18", raw); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkCompileAuto18With300DefsWarmCache(b *testing.B) {
	raw := buildLargeCRDJSON(18, 300)
	cache := NewCache()
	if _, err := cache.Compile("urn:bench:auto18:warm", raw); err != nil {
		b.Fatal(err)
	}
	b.SetBytes(int64(len(raw)))
	b.ReportAllocs()
	for b.Loop() {
		if _, err := cache.Compile("urn:bench:auto18", raw); err != nil {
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
		`{"type":"object","properties":{"a/b~c d":{"type":"string","description":"hi\\n\\uD83D\\uDE00"}}}`,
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
		got, fastOK := (*Cache)(nil).tryFastCompile("urn:fuzz", []byte(raw), Options{})
		if !fastOK {
			return
		}
		gotDedup, dedupOK := (*Cache)(nil).tryFastCompile("urn:fuzz", []byte(raw), Options{DeduplicateSubtrees: true})
		if !dedupOK {
			t.Fatalf("dedup fast compile failed where non-dedup succeeded on %s", raw)
		}
		want, err := fallbackCompile("urn:fuzz", []byte(raw))
		if err != nil {
			t.Fatalf("fast compile succeeded on %s but standard compiler failed: %v", raw, err)
		}
		assertSchemaLocationsMatch(t, "fuzz", got, want, map[*jsonschema.Schema]bool{})
		for _, v := range probes {
			ww := want.Validate(v) == nil
			if (got.Validate(v) == nil) != ww || (gotDedup.Validate(v) == nil) != ww {
				t.Fatalf("validation mismatch on schema=%s val=%#v: got=%v dedup=%v want=%v", raw, v, got.Validate(v), gotDedup.Validate(v), want.Validate(v))
			}
		}
	})
}

func TestDuplicateRefLastKeyWins(t *testing.T) {
	cases := []struct {
		name string
		raw  string
	}{
		{
			name: "pending-then-root-self",
			raw:  `{"type":"object","properties":{"x":{"$ref":"#/$defs/A","$ref":"#"}},"$defs":{"A":{"type":"string"}}}`,
		},
		{
			name: "defs-pending-then-compiled",
			raw:  `{"$defs":{"B":{"type":"integer"},"C":{"$ref":"#/$defs/A","$ref":"#/$defs/B"},"A":{"type":"string"}},"$ref":"#/$defs/C"}`,
		},
		{
			name: "pending-missing-then-compiled",
			raw:  `{"$defs":{"B":{"type":"integer"},"C":{"$ref":"#/$defs/Missing","$ref":"#/$defs/B"}},"$ref":"#/$defs/C"}`,
		},
		{
			name: "root-pending-before-defs-then-compiled-after-defs",
			raw:  `{"$ref":"#/$defs/A","$defs":{"A":{"type":"string"},"B":{"type":"integer"}},"$ref":"#/$defs/B"}`,
		},
	}
	probes := []any{
		"abc",
		json.Number("42"),
		map[string]any{"x": map[string]any{}},
		map[string]any{"x": "abc"},
		map[string]any{},
	}
	cache := NewCache()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			url := "urn:test:dupref:" + tc.name
			want, werr := fallbackCompile(url, []byte(tc.raw))
			if werr != nil {
				t.Fatalf("fallbackCompile failed unexpectedly: %v", werr)
			}
			got, err := Compile(url, []byte(tc.raw))
			if err != nil {
				t.Fatalf("Compile failed: %v", err)
			}
			gotDedup, err := CompileWithOptions(url, []byte(tc.raw), Options{DeduplicateSubtrees: true})
			if err != nil {
				t.Fatalf("CompileWithOptions(dedup) failed: %v", err)
			}
			gotCached, err := cache.Compile(url, []byte(tc.raw))
			if err != nil {
				t.Fatalf("cache.Compile failed: %v", err)
			}
			for _, p := range probes {
				wv := want.Validate(p) == nil
				if gv := got.Validate(p) == nil; gv != wv {
					t.Fatalf("Compile mismatch on %#v: got=%v want=%v", p, gv, wv)
				}
				if dv := gotDedup.Validate(p) == nil; dv != wv {
					t.Fatalf("CompileWithOptions(dedup) mismatch on %#v: got=%v want=%v", p, dv, wv)
				}
				if cv := gotCached.Validate(p) == nil; cv != wv {
					t.Fatalf("cache.Compile mismatch on %#v: got=%v want=%v", p, cv, wv)
				}
			}
		})
	}
}

func TestURLAndIDValidationParity(t *testing.T) {
	badURLs := []struct {
		name string
		url  string
	}{
		{"nul-ctrl", "http://example.com/\x00"},
		{"lf-ctrl", "http://example.com/\n"},
		{"del-ctrl", "http://example.com/\x7f"},
		{"bad-port", "http://example.com:badport/schema.json"},
		{"malformed-ipv6", "http://[::1/schema.json"},
		{"builtin-meta-2020", "https://json-schema.org/draft/2020-12/schema"},
		{"builtin-meta-draft7", "http://json-schema.org/draft-07/schema"},
		{"builtin-meta-latest", "https://json-schema.org/schema"},
	}
	raw := []byte(`{"type":"string"}`)
	doc := map[string]any{"type": "string"}
	for _, tc := range badURLs {
		t.Run("url/"+tc.name, func(t *testing.T) {
			_, wantErr := fallbackCompile(tc.url, raw)
			if wantErr == nil {
				t.Fatalf("expected jsonschema/v6 to reject URL %q", tc.url)
			}
			if _, err := Compile(tc.url, raw); err == nil {
				t.Fatalf("Compile accepted URL %q that jsonschema/v6 rejected (%v)", tc.url, wantErr)
			}
			if _, err := CompileValue(tc.url, doc); err == nil {
				t.Fatalf("CompileValue accepted URL %q that jsonschema/v6 rejected (%v)", tc.url, wantErr)
			}
		})
	}

	badIDs := []struct {
		name string
		id   string
	}{
		{"bad-port", "http://example.com:badport/s.json"},
		{"malformed-ipv6", "http://[::1/s.json"},
		{"invalid-ipv6", "http://[not-ipv6]/s.json"},
		{"backslash", `a\b`},
		{"leading-colon", ":missing-scheme"},
		{"colon-in-first-seg", "1:bad-first-seg"},
	}
	for _, tc := range badIDs {
		t.Run("id/"+tc.name, func(t *testing.T) {
			idJSON, _ := json.Marshal(tc.id)
			sraw := []byte(`{"$id":` + string(idJSON) + `,"type":"string"}`)
			sdoc := map[string]any{"$id": tc.id, "type": "string"}
			_, wantErr := fallbackCompile("urn:test:badid", sraw)
			if wantErr == nil {
				t.Fatalf("expected jsonschema/v6 to reject $id %q", tc.id)
			}
			if _, err := Compile("urn:test:badid", sraw); err == nil {
				t.Fatalf("Compile accepted $id %q that jsonschema/v6 rejected (%v)", tc.id, wantErr)
			}
			if _, err := CompileValue("urn:test:badid", sdoc); err == nil {
				t.Fatalf("CompileValue accepted $id %q that jsonschema/v6 rejected (%v)", tc.id, wantErr)
			}
		})
	}
}

func TestDifferentialCompileVsJSONSchemaV6(t *testing.T) {
	rng := rand.New(rand.NewPCG(2026, 7004))
	leaves := []string{
		`{"type":"string","minLength":1,"maxLength":6}`,
		`{"type":"integer","minimum":0,"maximum":10}`,
		`{"type":"number","multipleOf":0.5}`,
		`{"type":["string","null"]}`,
		`{"enum":["a","b",1,true,null]}`,
		`{"const":"a"}`,
		`{"type":"boolean"}`,
		`true`,
		`false`,
		`{"$ref":"#/$defs/leaf~1a%20b"}`,
		`{"$ref":"#/$defs/cyc"}`,
	}
	urls := []string{
		"urn:diff:schema",
		"https://example.com/schemas/v1.json",
		"http://localhost:8080/crd.json",
		"file:///tmp/crd.json",
		"http://example.com:bad/x",
		"http://[::1/x",
		"https://json-schema.org/draft/2020-12/schema",
	}
	probes := []any{
		nil, true, false, "", "a", "ab", "toolongstring",
		json.Number("0"), json.Number("1"), json.Number("2.5"), json.Number("-1"),
		[]any{"a", json.Number("1")},
		map[string]any{"p0": "a", "p1": json.Number("2")},
		map[string]any{"p0": "a", "extra": true},
		map[string]any{},
	}
	cache := NewCache()
	for i := range 120 {
		u := urls[i%len(urls)]
		if i >= 20 {
			u = fmt.Sprintf("https://example.com/diff/%d.json", i)
		}
		var sb strings.Builder
		sb.WriteString(`{"type":"object","properties":{`)
		nProps := 1 + rng.IntN(3)
		for p := range nProps {
			if p > 0 {
				sb.WriteByte(',')
			}
			fmt.Fprintf(&sb, `"p%d":`, p)
			switch rng.IntN(4) {
			case 0:
				sb.WriteString(leaves[rng.IntN(len(leaves))])
			case 1:
				sb.WriteString(`{"anyOf":[` + leaves[rng.IntN(len(leaves))] + `,` + leaves[rng.IntN(len(leaves))] + `]}`)
			case 2:
				sb.WriteString(`{"oneOf":[` + leaves[rng.IntN(len(leaves))] + `,` + leaves[rng.IntN(len(leaves))] + `]}`)
			case 3:
				sb.WriteString(`{"type":"array","prefixItems":[` + leaves[rng.IntN(len(leaves))] + `],"items":` + leaves[rng.IntN(len(leaves))] + `}`)
			}
		}
		sb.WriteString(`}`)
		if rng.IntN(2) == 0 {
			sb.WriteString(`,"additionalProperties":false`)
		}
		if rng.IntN(3) == 0 {
			sb.WriteString(`,"required":["p0"]`)
		}
		sb.WriteString(`,"$defs":{"leaf/a b":{"type":"string"},"cyc":{"type":"object","properties":{"next":{"$ref":"#/$defs/cyc"}}}}}`)

		raw := []byte(sb.String())
		want, werr := fallbackCompile(u, raw)
		got, gerr := Compile(u, raw)
		gotDedup, derr := CompileWithOptions(u, raw, Options{DeduplicateSubtrees: true})
		gotCached, cerr := cache.Compile(u, raw)

		var dec any
		if uerr := json.Unmarshal(raw, &dec); uerr != nil {
			t.Fatalf("case %d: unmarshal generated schema: %v", i, uerr)
		}
		valDec, _ := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
		gotVal, verr := CompileValue(u, valDec)

		if (gerr == nil) != (werr == nil) || (derr == nil) != (werr == nil) ||
			(cerr == nil) != (werr == nil) || (verr == nil) != (werr == nil) {
			t.Fatalf("case %d url=%q: err parity mismatch want=%v got=%v dedup=%v cache=%v val=%v",
				i, u, werr, gerr, derr, cerr, verr)
		}
		if werr != nil {
			continue
		}
		assertSchemaLocationsMatch(t, fmt.Sprintf("diff/%d", i), got, want, map[*jsonschema.Schema]bool{})
		assertSchemaLocationsMatch(t, fmt.Sprintf("diffVal/%d", i), gotVal, want, map[*jsonschema.Schema]bool{})
		for _, p := range probes {
			ww := want.Validate(p) == nil
			if (got.Validate(p) == nil) != ww ||
				(gotDedup.Validate(p) == nil) != ww ||
				(gotCached.Validate(p) == nil) != ww ||
				(gotVal.Validate(p) == nil) != ww ||
				schemavalidate.Valid(got, p) != ww {
				t.Fatalf("case %d val=%#v: validation mismatch vs jsonschema/v6 (%v)", i, p, ww)
			}
		}
	}
}
