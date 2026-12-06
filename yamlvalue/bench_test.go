package yamlvalue

import (
	"context"
	"strings"
	"testing"

	"github.com/lazysnail1024/k8s-crd-toolkit/source"
	"github.com/lazysnail1024/k8s-crd-toolkit/yamlview"
)

func BenchmarkProject500Records(b *testing.B) {
	ctx := context.Background()
	row := "- {name: example, source: input, metadata: label, enabled: true, count: 2}\n"
	snap, err := source.New("file:///proj.yaml", 1, strings.Repeat(row, 500))
	if err != nil {
		b.Fatal(err)
	}
	view, err := yamlview.Parse(ctx, snap)
	if err != nil {
		b.Fatal(err)
	}
	doc := view.Documents()[0]
	opts := Options{MaxNodes: 100000}
	b.ReportAllocs()
	for b.Loop() {
		r, err := Project(ctx, snap, doc, opts)
		if err != nil || r.Value == nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkProjectAnchors200(b *testing.B) {
	ctx := context.Background()
	text := "base: &base\n  env: prod\n  retries: 3\n  timeout: 30\nitems:\n" +
		strings.Repeat("  - <<: *base\n    name: item\n    enabled: true\n", 200)
	snap, err := source.New("file:///anchor.yaml", 1, text)
	if err != nil {
		b.Fatal(err)
	}
	view, err := yamlview.Parse(ctx, snap)
	if err != nil {
		b.Fatal(err)
	}
	doc := view.Documents()[0]
	opts := Options{MaxNodes: 100000}
	b.ReportAllocs()
	for b.Loop() {
		r, err := Project(ctx, snap, doc, opts)
		if err != nil || r.Value == nil {
			b.Fatal(err)
		}
	}
}
