package yamlview

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/lazysnail1024/k8s-crd-toolkit/source"
)

func BenchmarkParse256Keys(b *testing.B) {
	snap, _ := source.New("file:///res.yaml", 1, strings.Repeat("a: [1, 2, 3]\n", 256))
	ctx := context.Background()
	b.ReportAllocs()
	for b.Loop() {
		v, err := Parse(ctx, snap)
		if err != nil || len(v.documents) != 1 {
			b.Fatal(err)
		}
	}
}

func BenchmarkParse2000Keys(b *testing.B) {
	var sb strings.Builder
	for i := range 2000 {
		fmt.Fprintf(&sb, "key_%04d: value_%04d\n", i, i)
	}
	snap, _ := source.New("file:///big.yaml", 1, sb.String())
	ctx := context.Background()
	b.ReportAllocs()
	for b.Loop() {
		v, err := Parse(ctx, snap)
		if err != nil || len(v.documents) != 1 {
			b.Fatal(err)
		}
	}
}
