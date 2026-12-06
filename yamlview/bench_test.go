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

func BenchmarkTraverseReadOnly2000(b *testing.B) {
	var sb strings.Builder
	for i := range 2000 {
		fmt.Fprintf(&sb, "key_%04d: [a, b, c]\n", i)
	}
	snap, _ := source.New("file:///big.yaml", 1, sb.String())
	v, err := Parse(context.Background(), snap)
	if err != nil {
		b.Fatal(err)
	}
	root := v.Documents()[0].Root()
	b.ReportAllocs()
	for b.Loop() {
		total := 0
		for i := range root.MemberCount() {
			m := root.MemberAt(i)
			total += len(m.Key.Raw())
			for j := range m.Value.ElementCount() {
				total += len(m.Value.ElementAt(j).Raw())
			}
		}
		if total == 0 {
			b.Fatal("empty")
		}
	}
}
