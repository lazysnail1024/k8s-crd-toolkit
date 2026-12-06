package source

import (
	"strings"
	"testing"
)

func BenchmarkNew500KiB(b *testing.B) {
	large := strings.Repeat("apiVersion: example.io/v1alpha1\nkind: Widget\nmetadata:\n  name: demo-item\n  namespace: default\n  labels:\n    app: demo\n", 4000)
	b.ReportAllocs()
	for b.Loop() {
		s, err := New("file:///large.yaml", 1, large)
		if err != nil || len(s.Text()) == 0 {
			b.Fatal(err)
		}
	}
}

func BenchmarkPositionOffset1000(b *testing.B) {
	large := strings.Repeat("apiVersion: example.io/v1alpha1\nkind: Widget\nmetadata:\n  name: demo-item\n  namespace: default\n  labels:\n    app: demo\n", 4000)
	snap, err := New("file:///large.yaml", 1, large)
	if err != nil {
		b.Fatal(err)
	}
	n := len(large)
	b.ReportAllocs()
	for b.Loop() {
		for i := range 1000 {
			off := (i * 517) % n
			p, err := snap.Position(off)
			if err != nil {
				b.Fatal(err)
			}
			if _, err := snap.Offset(p); err != nil {
				b.Fatal(err)
			}
		}
	}
}
