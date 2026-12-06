package index

import (
	"context"
	"fmt"
	"testing"

	"github.com/lazysnail1024/k8s-crd-toolkit/source"
)

func buildBenchIndex(b *testing.B) *Index {
	b.Helper()
	idx, err := New(Limits{Files: 6000, Symbols: 6000, References: 6000, Bytes: 32 << 20})
	if err != nil {
		b.Fatal(err)
	}
	for i := range 5000 {
		uri := source.URI(fmt.Sprintf("file:///repo/dir%02d/item%04d.yaml", i%50, i))
		t, err := idx.Begin(uri, "main", 1)
		if err != nil {
			b.Fatal(err)
		}
		if _, err := idx.Commit(t, Facts{
			Symbols: []Symbol{{
				ID:        "s",
				Key:       Key(fmt.Sprintf("res/item%04d", i)),
				Name:      fmt.Sprintf("item%04d", i),
				Kind:      "Widget",
				Span:      source.Span{Start: 0, End: 4},
				Selection: source.Span{Start: 0, End: 4},
			}},
		}); err != nil {
			b.Fatal(err)
		}
	}
	return idx
}

func BenchmarkSymbolsWithPrefix5000(b *testing.B) {
	idx := buildBenchIndex(b)
	b.ReportAllocs()
	for b.Loop() {
		res, err := idx.SymbolsWithPrefix("main", "res/", "item00", 10)
		if err != nil || len(res.Items) != 10 {
			b.Fatal(err)
		}
	}
}

func BenchmarkSymbolsWithPrefixContext5000(b *testing.B) {
	ctx := context.Background()
	idx := buildBenchIndex(b)
	b.ReportAllocs()
	for b.Loop() {
		res, err := idx.SymbolsWithPrefixContext(ctx, "main", "res/", "item00", 10, 20000)
		if err != nil || len(res.Items) != 10 {
			b.Fatal(err)
		}
	}
}
