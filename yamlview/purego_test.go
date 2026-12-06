//go:build !cgo || purego

package yamlview

import (
	"context"
	"errors"
	"testing"

	"github.com/lazysnail1024/k8s-crd-toolkit/source"
	"github.com/lazysnail1024/k8s-crd-toolkit/yamlview/internal/parser"
)

func TestPureGoFastPathAndStubFallback(t *testing.T) {
	ctx := context.Background()
	snap, err := source.New("file:///doc.yaml", 1, "apiVersion: example.io/v1\nkind: Widget\nitems:\n  - name: a\n    ports: [80, 443]\n")
	if err != nil {
		t.Fatal(err)
	}
	v, err := Parse(ctx, snap)
	if err != nil {
		t.Fatalf("purego Parse failed on ordinary YAML: %v", err)
	}
	docs := v.Documents()
	if len(docs) != 1 || !docs[0].Complete() {
		t.Fatalf("unexpected docs: %d", len(docs))
	}
	ms := docs[0].Root().Members()
	if len(ms) != 3 || ms[0].Key.Raw() != "apiVersion" || ms[1].Value.Raw() != "Widget" {
		t.Fatalf("unexpected members: %+v", ms)
	}

	fallbackSnap, err := source.New("file:///fallback.yaml", 1, "? explicit\n: value\n")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Parse(ctx, fallbackSnap); !errors.Is(err, parser.ErrNativeUnavailable) {
		t.Fatalf("expected ErrNativeUnavailable in purego build, got %v", err)
	}
}
