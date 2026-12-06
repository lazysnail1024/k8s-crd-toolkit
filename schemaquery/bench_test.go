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
