package yamlview

import (
	"context"
	"testing"

	"github.com/lazysnail1024/k8s-crd-toolkit/source"
)

func TestZeroAllocChildAccessors(t *testing.T) {
	var zero Node
	if zero.MemberCount() != 0 || zero.ElementCount() != 0 {
		t.Fatalf("zero node counts must be 0")
	}
	snap, err := source.New("file:///doc.yaml", 1, "a: [1, 2]\nb: {x: y}\n")
	if err != nil {
		t.Fatal(err)
	}
	v, err := Parse(context.Background(), snap)
	if err != nil {
		t.Fatal(err)
	}
	root := v.Documents()[0].Root()
	if root.MemberCount() != 2 || root.ElementCount() != 0 {
		t.Fatalf("unexpected root counts: m=%d e=%d", root.MemberCount(), root.ElementCount())
	}
	ms := root.Members()
	for i := range root.MemberCount() {
		got := root.MemberAt(i)
		if got.Key.Raw() != ms[i].Key.Raw() || got.Value.Raw() != ms[i].Value.Raw() {
			t.Fatalf("MemberAt(%d) mismatch", i)
		}
	}
	arr := root.MemberAt(0).Value
	els := arr.Elements()
	if arr.ElementCount() != len(els) || arr.MemberCount() != 0 {
		t.Fatalf("unexpected array counts")
	}
	for i := range arr.ElementCount() {
		if arr.ElementAt(i).Raw() != els[i].Raw() {
			t.Fatalf("ElementAt(%d) mismatch", i)
		}
	}
	allocs := testing.AllocsPerRun(100, func() {
		for i := range root.MemberCount() {
			m := root.MemberAt(i)
			for j := range m.Value.ElementCount() {
				_ = m.Value.ElementAt(j).Raw()
			}
			for j := range m.Value.MemberCount() {
				_ = m.Value.MemberAt(j).Key.Raw()
			}
		}
	})
	if allocs != 0 {
		t.Fatalf("expected 0 allocs for read-only traversal, got %v", allocs)
	}
}
