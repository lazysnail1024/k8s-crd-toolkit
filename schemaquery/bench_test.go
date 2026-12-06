package schemaquery

import (
	"context"
	"encoding/json"
	"testing"

	jsonschema "github.com/santhosh-tekuri/jsonschema/v6"
)

func compileBenchSchema(b *testing.B) *jsonschema.Schema {
	b.Helper()
	const fixture = `{
      "$schema":"https://json-schema.org/draft/2020-12/schema",
      "type":"object",
      "properties":{
        "spec":{"$ref":"#/$defs/policy"},
        "count":{"allOf":[{"type":"number"},{"type":"integer"}]}
      },
      "$defs":{"policy":{"oneOf":[
        {"type":"object","properties":{"mode":{"const":"http"},"endpoint":{"type":"string"},"scheme":{"enum":["http","https"]}},"additionalProperties":false},
        {"type":"object","properties":{"mode":{"const":"queue"},"queueName":{"type":"string"},"scheme":{"enum":["amqp"]}},"additionalProperties":false}
      ]}}
    }`
	var sv any
	if err := json.Unmarshal([]byte(fixture), &sv); err != nil {
		b.Fatal(err)
	}
	c := jsonschema.NewCompiler()
	if err := c.AddResource("urn:bench", sv); err != nil {
		b.Fatal(err)
	}
	root, err := c.Compile("urn:bench")
	if err != nil {
		b.Fatal(err)
	}
	return root
}

func BenchmarkType(b *testing.B) {
	ctx := context.Background()
	root := compileBenchSchema(b)
	val := map[string]any{"spec": map[string]any{"mode": "http", "endpoint": "a"}}
	path := []string{"spec", "endpoint"}
	b.ReportAllocs()
	for b.Loop() {
		t, err := Type(ctx, root, path, val, Limits{})
		if err != nil || t != "string" {
			b.Fatal(err)
		}
	}
}

func BenchmarkValues(b *testing.B) {
	ctx := context.Background()
	root := compileBenchSchema(b)
	val := map[string]any{"spec": map[string]any{"mode": "http", "endpoint": "a"}}
	path := []string{"spec", "scheme"}
	b.ReportAllocs()
	for b.Loop() {
		v, err := Values(ctx, root, path, val, Limits{})
		if err != nil || len(v) != 2 {
			b.Fatal(err)
		}
	}
}

func BenchmarkSelectShapesSequentialAuto25_100(b *testing.B) {
	ctx := context.Background()
	root := compileFastSchema(b, buildAutoCRDSchemaJSON(25))
	doc := buildAutoDoc(100)
	active := []string{"spec", "items", "50", "name"}
	b.ReportAllocs()
	for b.Loop() {
		out, err := selectShapesSequential(ctx, root.AnyOf, doc, active, Limits{})
		if err != nil || len(out) != 25 {
			b.Fatal(err, len(out))
		}
	}
}

func BenchmarkSelectShapesAuto25_100(b *testing.B) {
	ctx := context.Background()
	root := compileFastSchema(b, buildAutoCRDSchemaJSON(25))
	doc := buildAutoDoc(100)
	active := []string{"spec", "items", "50", "name"}
	b.ReportAllocs()
	for b.Loop() {
		out, err := SelectShapes(ctx, root.AnyOf, doc, active, Limits{})
		if err != nil || len(out) != 25 {
			b.Fatal(err, len(out))
		}
	}
}

func BenchmarkUnknownFields500LookupAuto25(b *testing.B) {
	ctx := context.Background()
	root := compileFastSchema(b, buildAutoCRDSchemaJSON(25))
	doc := buildAutoDoc(500)
	items := doc["spec"].(map[string]any)["items"].([]any)
	lim := Limits{}
	b.ReportAllocs()
	for b.Loop() {
		var path [3]string
		path[0] = "spec"
		path[1] = "items"
		for i := range items {
			path[2] = smallItoa(i)
			res, err := Lookup(ctx, root, path[:], doc, lim)
			if err != nil || len(res.Nodes) == 0 {
				b.Fatal(err)
			}
		}
	}
}

func BenchmarkUnknownFields500CursorAuto25(b *testing.B) {
	ctx := context.Background()
	root := compileFastSchema(b, buildAutoCRDSchemaJSON(25))
	prep := Prepare(root)
	doc := buildAutoDoc(500)
	lim := Limits{}
	b.ReportAllocs()
	for b.Loop() {
		cur, err := prep.Root(ctx, doc, lim)
		if err != nil {
			b.Fatal(err)
		}
		specVal := doc["spec"].(map[string]any)
		specCur, err := cur.StepProperty(ctx, "spec", specVal, lim)
		if err != nil {
			b.Fatal(err)
		}
		itemsVal := specVal["items"].([]any)
		itemsCur, err := specCur.StepProperty(ctx, "items", itemsVal, lim)
		if err != nil {
			b.Fatal(err)
		}
		for i, iv := range itemsVal {
			itemCur, err := itemsCur.StepItem(ctx, i, iv, lim)
			if err != nil {
				b.Fatal(err)
			}
			for k := range iv.(map[string]any) {
				ok, err := itemCur.AllowsKey(ctx, k, lim)
				if err != nil || !ok {
					b.Fatal(err, ok)
				}
			}
		}
	}
}

func BenchmarkFieldCompletionsSeparateAuto25(b *testing.B) {
	ctx := context.Background()
	root := compileFastSchema(b, buildAutoCRDSchemaJSON(25))
	doc := buildAutoDoc(20)
	path := []string{"spec", "items", "0"}
	lim := Limits{}
	b.ReportAllocs()
	for b.Loop() {
		res, err := Lookup(ctx, root, path, doc, lim)
		if err != nil {
			b.Fatal(err)
		}
		seen := make(map[string]bool, 8)
		childPath := make([]string, len(path)+1)
		copy(childPath, path)
		for _, s := range res.Nodes {
			for k := range s.Properties {
				if seen[k] {
					continue
				}
				seen[k] = true
				childPath[len(path)] = k
				ok, err := AllowsKey(ctx, root, childPath, doc, lim)
				if err != nil || !ok {
					b.Fatal(err, ok)
				}
				if _, err := Type(ctx, root, childPath, doc, lim); err != nil {
					b.Fatal(err)
				}
			}
		}
	}
}

func BenchmarkFieldCompletionsPreparedAuto25(b *testing.B) {
	ctx := context.Background()
	root := compileFastSchema(b, buildAutoCRDSchemaJSON(25))
	prep := Prepare(root)
	doc := buildAutoDoc(20)
	path := []string{"spec", "items", "0"}
	lim := Limits{}
	b.ReportAllocs()
	for b.Loop() {
		props, _, err := prep.Properties(ctx, path, doc, lim)
		if err != nil || len(props) != 7 {
			b.Fatal(err, len(props))
		}
	}
}

func BenchmarkSmallAppStatelessAuto25(b *testing.B) {
	ctx := context.Background()
	root := compileFastSchema(b, buildAutoCRDSchemaJSON(25))
	doc := buildAutoDoc(1)
	lim := Limits{}
	paths := [][]string{
		{"metadata"},
		{"metadata", "name"},
		{"spec"},
		{"spec", "entrypoint"},
		{"spec", "items", "0"},
		{"spec", "policy"},
		{"spec", "policy", "url"},
	}
	b.ReportAllocs()
	for b.Loop() {
		for _, p := range paths {
			if res, err := Lookup(ctx, root, p, doc, lim); err != nil || !res.Complete {
				b.Fatal(err)
			}
		}
		if ok, err := AllowsKey(ctx, root, []string{"spec", "entrypoint"}, doc, lim); err != nil || !ok {
			b.Fatal(err, ok)
		}
		if typ, err := Type(ctx, root, []string{"spec", "policy", "url"}, doc, lim); err != nil || typ != "string" {
			b.Fatal(err, typ)
		}
	}
}

func BenchmarkSmallAppCursorAuto25(b *testing.B) {
	ctx := context.Background()
	root := compileFastSchema(b, buildAutoCRDSchemaJSON(25))
	prep := Prepare(root)
	doc := buildAutoDoc(1)
	lim := Limits{}
	b.ReportAllocs()
	for b.Loop() {
		cur, err := prep.Root(ctx, doc, lim)
		if err != nil {
			b.Fatal(err)
		}
		metaVal := doc["metadata"].(map[string]any)
		metaCur, err := cur.StepProperty(ctx, "metadata", metaVal, lim)
		if err != nil {
			b.Fatal(err)
		}
		for k := range metaVal {
			if ok, err := metaCur.AllowsKey(ctx, k, lim); err != nil || !ok {
				b.Fatal(err, ok)
			}
		}
		specVal := doc["spec"].(map[string]any)
		specCur, err := cur.StepProperty(ctx, "spec", specVal, lim)
		if err != nil {
			b.Fatal(err)
		}
		for k := range specVal {
			if ok, err := specCur.AllowsKey(ctx, k, lim); err != nil || !ok {
				b.Fatal(err, ok)
			}
		}
		itemsVal := specVal["items"].([]any)
		itemsCur, err := specCur.StepProperty(ctx, "items", itemsVal, lim)
		if err != nil {
			b.Fatal(err)
		}
		itemCur, err := itemsCur.StepItem(ctx, 0, itemsVal[0], lim)
		if err != nil {
			b.Fatal(err)
		}
		for k := range itemsVal[0].(map[string]any) {
			if ok, err := itemCur.AllowsKey(ctx, k, lim); err != nil || !ok {
				b.Fatal(err, ok)
			}
		}
		polVal := specVal["policy"].(map[string]any)
		polCur, err := specCur.StepProperty(ctx, "policy", polVal, lim)
		if err != nil {
			b.Fatal(err)
		}
		for k := range polVal {
			if ok, err := polCur.AllowsKey(ctx, k, lim); err != nil || !ok {
				b.Fatal(err, ok)
			}
		}
		_ = cur.Nodes()
	}
}
