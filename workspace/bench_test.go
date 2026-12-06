package workspace

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/lazysnail1024/k8s-crd-toolkit/source"
)

func BenchmarkWorkQueue1000Ops(b *testing.B) {
	wq, err := NewWorkQueue(64, 1024)
	if err != nil {
		b.Fatal(err)
	}
	jobs := make([]Job, 500)
	for i := range jobs {
		jobs[i] = Job{URI: source.URI(fmt.Sprintf("file:///f%d.yaml", i)), Priority: Priority(i % 3)}
	}
	// Warm the freelist once.
	for _, j := range jobs {
		_ = wq.Put(j)
	}
	for range jobs {
		if t, ok := wq.Pop(); ok {
			wq.Complete(t)
		}
	}
	b.ReportAllocs()
	for b.Loop() {
		for _, j := range jobs {
			if err := wq.Put(j); err != nil {
				b.Fatal(err)
			}
		}
		for range jobs {
			t, ok := wq.Pop()
			if !ok || !wq.Complete(t) {
				b.Fatal("unexpected pop/complete failure")
			}
		}
	}
}

func BenchmarkScanner2500Files(b *testing.B) {
	root := b.TempDir()
	for d := range 100 {
		dir := filepath.Join(root, fmt.Sprintf("g%02d", d/25), fmt.Sprintf("s%02d", (d/5)%5), fmt.Sprintf("leaf%02d", d))
		if err := os.MkdirAll(dir, 0o700); err != nil {
			b.Fatal(err)
		}
		for f := range 5 {
			if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("res%d.yaml", f)), []byte("a: 1\n"), 0o600); err != nil {
				b.Fatal(err)
			}
		}
		for f := range 20 {
			if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("noise%d.txt", f)), []byte("x"), 0o600); err != nil {
				b.Fatal(err)
			}
		}
	}
	ctx := context.Background()
	opts := ScanOptions{Extensions: []string{".yaml", ".yml"}, ExcludeDirs: []string{".git", "vendor"}, MaxDirectories: 500}
	b.ReportAllocs()
	for b.Loop() {
		sc, err := NewScanner([]string{root}, opts)
		if err != nil {
			b.Fatal(err)
		}
		for {
			batch, err := sc.Next(ctx, 256)
			if err != nil {
				b.Fatal(err)
			}
			if batch.Done {
				break
			}
		}
		_ = sc.Close()
	}
}
