package tla_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lazysnail1024/k8s-crd-toolkit/schemacompile"
	"github.com/lazysnail1024/k8s-crd-toolkit/schemaquery"
	"github.com/lazysnail1024/k8s-crd-toolkit/schemavalidate"
	"github.com/lazysnail1024/k8s-crd-toolkit/source"
	"github.com/lazysnail1024/k8s-crd-toolkit/workspace"
	"github.com/lazysnail1024/k8s-crd-toolkit/yamlvalue"
	"github.com/lazysnail1024/k8s-crd-toolkit/yamlview"
	jsonschema "github.com/santhosh-tekuri/jsonschema/v6"
	sigyaml "sigs.k8s.io/yaml"
)

func compileRefSchema(t *testing.T, url, raw string) *jsonschema.Schema {
	t.Helper()
	doc, err := jsonschema.UnmarshalJSON(strings.NewReader(raw))
	if err != nil {
		t.Fatalf("UnmarshalJSON: %v", err)
	}
	c := jsonschema.NewCompiler()
	if err := c.AddResource(url, doc); err != nil {
		t.Fatalf("AddResource: %v", err)
	}
	s, err := c.Compile(url)
	if err != nil {
		t.Fatalf("jsonschema.Compile: %v", err)
	}
	return s
}

// ============================================================================
// T-15: workspace.Scanner.Prioritize on active or paused directory must never
// corrupt intrusiveList s.pending, drop sibling roots, or emit duplicates.
// ============================================================================
func TestFinding_T15_ScannerPrioritizeActiveAndPaused(t *testing.T) {
	t.Run("prioritize_active", func(t *testing.T) {
		tmp := t.TempDir()
		rootA := filepath.Join(tmp, "rootA")
		rootC := filepath.Join(tmp, "rootC")
		for _, d := range []string{rootA, rootC} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		fileA := filepath.Join(rootA, "a.yaml")
		fileC := filepath.Join(rootC, "c.yaml")
		if err := os.WriteFile(fileA, []byte("a: 1\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(fileC, []byte("c: 1\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		sc, err := workspace.NewScanner([]string{rootA, rootC}, workspace.ScanOptions{
			Extensions:     []string{".yaml"},
			MaxDirectories: 10,
		})
		if err != nil {
			t.Fatalf("NewScanner: %v", err)
		}
		defer sc.Close()

		ctx := context.Background()
		var emitted []string
		b1, err := sc.Next(ctx, 1)
		if err != nil {
			t.Fatalf("Next(1): %v", err)
		}
		emitted = append(emitted, b1.Files...)

		// Prioritize rootA while rootA is s.active.
		if err := sc.Prioritize(rootA); err != nil {
			t.Fatalf("Prioritize(rootA): %v", err)
		}

		var lastBatch workspace.Batch
		for range 20 {
			b, err := sc.Next(ctx, 10)
			if err != nil {
				t.Fatalf("Next drain: %v", err)
			}
			emitted = append(emitted, b.Files...)
			lastBatch = b
			if b.Done {
				break
			}
		}
		countA, countC := 0, 0
		for _, f := range emitted {
			if f == fileA {
				countA++
			}
			if f == fileC {
				countC++
			}
		}
		if countA != 1 || countC != 1 || !lastBatch.Done || !lastBatch.Complete {
			t.Fatalf("expected each file once with Done=Complete=true; got countA=%d countC=%d batch=%+v emitted=%v",
				countA, countC, lastBatch, emitted)
		}
	})

	t.Run("prioritize_paused", func(t *testing.T) {
		tmp := t.TempDir()
		rootA := filepath.Join(tmp, "rootA")
		rootB := filepath.Join(tmp, "rootB")
		rootC := filepath.Join(tmp, "rootC")
		for _, d := range []string{rootA, rootB, rootC} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		files := []string{
			filepath.Join(rootA, "a.yaml"),
			filepath.Join(rootB, "b.yaml"),
			filepath.Join(rootC, "c.yaml"),
		}
		for _, f := range files {
			if err := os.WriteFile(f, []byte("k: 1\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}

		sc, err := workspace.NewScanner([]string{rootA, rootB, rootC}, workspace.ScanOptions{
			Extensions:     []string{".yaml"},
			MaxDirectories: 10,
		})
		if err != nil {
			t.Fatal(err)
		}
		defer sc.Close()
		ctx := context.Background()
		var emitted []string

		// Open rootA as active.
		b1, err := sc.Next(ctx, 1)
		if err != nil {
			t.Fatal(err)
		}
		emitted = append(emitted, b1.Files...)

		// Prioritize rootB -> Next(1) preempts rootA into s.paused and activates rootB.
		if err := sc.Prioritize(rootB); err != nil {
			t.Fatal(err)
		}
		b2, err := sc.Next(ctx, 1)
		if err != nil {
			t.Fatal(err)
		}
		emitted = append(emitted, b2.Files...)

		// Prioritize rootA while rootA is s.paused (rootC is still in s.pending).
		if err := sc.Prioritize(rootA); err != nil {
			t.Fatal(err)
		}

		var last workspace.Batch
		for range 30 {
			b, err := sc.Next(ctx, 10)
			if err != nil {
				t.Fatal(err)
			}
			emitted = append(emitted, b.Files...)
			last = b
			if b.Done {
				break
			}
		}
		counts := map[string]int{}
		for _, f := range emitted {
			counts[f]++
		}
		for _, want := range files {
			if counts[want] != 1 {
				t.Fatalf("expected %s once, got %d (emitted=%v, last=%+v)", want, counts[want], emitted, last)
			}
		}
		if !last.Complete {
			t.Fatalf("expected Complete=true, got %+v", last)
		}
	})
}

// ============================================================================
// T-01: yamlview Node.MemberAt / ElementAt return zero values out-of-range
// without panicking (CONTRACT.md:L83).
// ============================================================================
func TestFinding_T01_YAMLViewMemberElementAtOutOfRangeZeroValue(t *testing.T) {
	snap, err := source.New("test.yaml", 1, "a: [1]\n")
	if err != nil {
		t.Fatal(err)
	}
	view, err := yamlview.Parse(context.Background(), snap)
	if err != nil {
		t.Fatal(err)
	}
	root := view.Documents()[0].Root()
	seq := root.MemberAt(0).Value

	if m := root.MemberAt(-1); m != (yamlview.Member{}) {
		t.Fatalf("MemberAt(-1) = %+v, want zero", m)
	}
	if m := root.MemberAt(1); m != (yamlview.Member{}) {
		t.Fatalf("MemberAt(1) = %+v, want zero", m)
	}
	if e := seq.ElementAt(-1); e != (yamlview.Node{}) {
		t.Fatalf("ElementAt(-1) = %+v, want zero", e)
	}
	if e := seq.ElementAt(1); e != (yamlview.Node{}) {
		t.Fatalf("ElementAt(1) = %+v, want zero", e)
	}
}

// ============================================================================
// T-02: yamlvalue non-specific `!` tag handling under RejectExplicitTags and
// graph/anchor mode.
// ============================================================================
func TestFinding_T02_YAMLValueNonSpecificBangTag(t *testing.T) {
	ctx := context.Background()

	// RejectExplicitTags=true must reject `! on`, `&a ! on`, `! &a on`, and `! [1]`.
	for _, raw := range []string{
		"k: ! on\n",
		"k: &a ! on\n",
		"k: ! &a on\n",
		"k: ! [1, 2]\n",
	} {
		snap, err := source.New("t02_reject.yaml", 1, raw)
		if err != nil {
			t.Fatal(err)
		}
		view, err := yamlview.Parse(ctx, snap)
		if err != nil {
			t.Fatal(err)
		}
		if res, err := yamlvalue.Project(ctx, snap, view.Documents()[0], yamlvalue.Options{MaxNodes: 1000, RejectExplicitTags: true}); err == nil {
			t.Fatalf("expected RejectExplicitTags=true to reject %q, got %#v", raw, res.Value)
		}
	}

	// Quoted literal "!" is NOT a tag and must remain allowed under RejectExplicitTags=true.
	snapLit, err := source.New("t02_lit.yaml", 1, "k: \"!\"\n")
	if err != nil {
		t.Fatal(err)
	}
	viewLit, err := yamlview.Parse(ctx, snapLit)
	if err != nil {
		t.Fatal(err)
	}
	resLit, err := yamlvalue.Project(ctx, snapLit, viewLit.Documents()[0], yamlvalue.Options{RejectExplicitTags: true})
	if err != nil || resLit.Value.(map[string]any)["k"] != "!" {
		t.Fatalf("expected quoted \"!\" accepted under RejectExplicitTags=true, got val=%#v err=%v", resLit.Value, err)
	}

	// With `&a`/`*a` anchor (graph mode), `! on`, `! 123`, and `&p ! true` must project as strings!
	snapB, err := source.New("t02b.yaml", 1, "a: &a 1\nb: *a\nk: ! on\nnum: ! 123\np: &p ! true\n")
	if err != nil {
		t.Fatal(err)
	}
	viewB, err := yamlview.Parse(ctx, snapB)
	if err != nil {
		t.Fatal(err)
	}
	resB, err := yamlvalue.Project(ctx, snapB, viewB.Documents()[0], yamlvalue.Options{MaxNodes: 1000})
	if err != nil {
		t.Fatalf("Project t02b: %v", err)
	}
	m := resB.Value.(map[string]any)
	if s, ok := m["k"].(string); !ok || s != "on" {
		t.Fatalf("expected k=string(\"on\"), got %T(%#v)", m["k"], m["k"])
	}
	if s, ok := m["num"].(string); !ok || s != "123" {
		t.Fatalf("expected num=string(\"123\"), got %T(%#v)", m["num"], m["num"])
	}
	if s, ok := m["p"].(string); !ok || s != "true" {
		t.Fatalf("expected p=string(\"true\"), got %T(%#v)", m["p"], m["p"])
	}

	// Non-specific `!` on a YAML 1.1 boolean mapping key remains rejected in
	// both ordinary and graph/aliased modes (preserving native-contract `mapping-key-reject-! on`).
	for _, badKey := range []string{
		"! on: value\n",
		"a: &a 1\nb: *a\n! on: value\n",
		"val: &k ! on\n? *k\n: value\n",
	} {
		snapK, err := source.New("t02_key.yaml", 1, badKey)
		if err != nil {
			t.Fatal(err)
		}
		viewK, err := yamlview.Parse(ctx, snapK)
		if err != nil {
			t.Fatal(err)
		}
		if res, err := yamlvalue.Project(ctx, snapK, viewK.Documents()[0], yamlvalue.Options{MaxNodes: 1000}); err == nil {
			t.Fatalf("expected non-string mapping key %q to fail, got %#v", badKey, res.Value)
		}
	}
}

// ============================================================================
// T-03: yamlvalue graph-mode strictScalarSlow preserves multiline plain scalars
// and single-line `---`/`...` values verbatim without folding or truncation.
// ============================================================================
func TestFinding_T03_YAMLValueGraphMultilinePlainScalar(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{"newline_dash", "a: &a 1\nb: *a\nc: 1\n\n  - bar\n", "1\n- bar"},
		{"newline_docsep", "a: &a 1\nb: *a\nc: 1\n\n  ---\n\n  2\n", "1\n---\n2"},
		{"single_docsep", "a: &a 1\nb: *a\nc: ---\n", "---"},
		{"single_docend", "a: &a 1\nb: *a\nc: ...\n", "..."},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := sigyaml.YAMLToJSONStrict([]byte(tc.raw)); err != nil {
				t.Fatalf("YAMLToJSONStrict rejected valid case %s: %v", tc.name, err)
			}
			snap, err := source.New("t03.yaml", 1, tc.raw)
			if err != nil {
				t.Fatal(err)
			}
			view, err := yamlview.Parse(ctx, snap)
			if err != nil {
				t.Fatal(err)
			}
			res, err := yamlvalue.Project(ctx, snap, view.Documents()[0], yamlvalue.Options{MaxNodes: 1000})
			if err != nil {
				t.Fatalf("Project(%s) failed: %v", tc.name, err)
			}
			got := res.Value.(map[string]any)["c"]
			if got != tc.want {
				t.Fatalf("Project(%s) c = %T(%#v), want %q", tc.name, got, got, tc.want)
			}
		})
	}
}

// ============================================================================
// T-04: yamlvalue fastProjectFromView rejects implicit mapping keys > 1024
// bytes consistently with YAMLToJSONStrict (yaml.v2).
// ============================================================================
func TestFinding_T04_YAMLValueLongSimpleKeyParity(t *testing.T) {
	ctx := context.Background()
	raw := strings.Repeat("a", 1025) + ": 1\n"
	if _, refErr := sigyaml.YAMLToJSONStrict([]byte(raw)); refErr == nil {
		t.Fatalf("expected YAMLToJSONStrict to reject 1025-byte simple key")
	}
	snap, err := source.New("t04.yaml", 1, raw)
	if err != nil {
		t.Fatal(err)
	}
	view, err := yamlview.Parse(ctx, snap)
	if err != nil {
		t.Fatal(err)
	}
	if res, perr := yamlvalue.Project(ctx, snap, view.Documents()[0], yamlvalue.Options{}); perr == nil {
		t.Fatalf("expected Project to reject >1024-byte key matching YAMLToJSONStrict, got %#v", res.Value)
	}
}

// ============================================================================
// T-05: yamlview fastParse rejects auto-indented block scalar with over-indented
// leading blank line consistently with Tree-sitter fallback.
// ============================================================================
func TestFinding_T05_YAMLViewBlockScalarOverIndentedLeadingBlank(t *testing.T) {
	ctx := context.Background()
	raw := "a: |\n    \n  hello\n"
	snapFast, err := source.New("t05_fast.yaml", 1, raw)
	if err != nil {
		t.Fatal(err)
	}
	snapFB, err := source.New("t05_fb.yaml", 1, "%YAML 1.2\n---\n"+raw)
	if err != nil {
		t.Fatal(err)
	}
	vFast, err := yamlview.Parse(ctx, snapFast)
	if err != nil {
		t.Fatal(err)
	}
	vFB, err := yamlview.Parse(ctx, snapFB)
	if err != nil {
		t.Fatal(err)
	}
	fastComplete := len(vFast.Documents()) == 1 && vFast.Documents()[0].Complete() && len(vFast.Issues()) == 0
	fbComplete := len(vFB.Documents()) == 1 && vFB.Documents()[0].Complete() && len(vFB.Issues()) == 0
	if fastComplete || fastComplete != fbComplete {
		t.Fatalf("expected both fastParse and fallback to reject over-indented blank line; fast=%v fb=%v", fastComplete, fbComplete)
	}
}

// ============================================================================
// T-06: yamlview fastParse rejects multiline flow collection violating minCol
// inside an indented block mapping, matching Tree-sitter fallback.
// ============================================================================
func TestFinding_T06_YAMLViewFastParseMultilineFlowMinCol(t *testing.T) {
	ctx := context.Background()
	raw := "root:\n  a: [\n1\n]\n"
	sFast, err := source.New("fast.yaml", 1, raw)
	if err != nil {
		t.Fatal(err)
	}
	sFB, err := source.New("fb.yaml", 1, raw+"---\n!!str x\n")
	if err != nil {
		t.Fatal(err)
	}
	vFast, err := yamlview.Parse(ctx, sFast)
	if err != nil {
		t.Fatal(err)
	}
	vFB, err := yamlview.Parse(ctx, sFB)
	if err != nil {
		t.Fatal(err)
	}
	fastComplete := vFast.Documents()[0].Complete() && len(vFast.Issues()) == 0
	fbComplete := vFB.Documents()[0].Complete() && len(vFB.Issues()) == 0
	if fastComplete || fastComplete != fbComplete {
		t.Fatalf("expected both fastParse and fallback to reject under-indented multiline flow; fast=%v fb=%v", fastComplete, fbComplete)
	}
}

// ============================================================================
// T-07: yamlview native parser worker pool observes caller ctx cancellation on
// slice 2+ resubmission without leaking native parser resources.
// ============================================================================
func TestFinding_T07_ParserWorkerPoolSliceResubmitObservesCancel(t *testing.T) {
	var sb strings.Builder
	sb.WriteString("%YAML 1.2\n---\n")
	for i := range 6000 {
		sb.WriteString("k")
		sb.WriteString(strings.Repeat("x", i%7+1))
		sb.WriteString(": [1, 2, 3, {a: b, c: d}]\n")
	}
	bigSnap, err := source.New("big.yaml", 1, sb.String())
	if err != nil {
		t.Fatal(err)
	}

	satCtx, satCancel := context.WithCancel(context.Background())
	defer satCancel()
	var satWG sync.WaitGroup
	for range 4 {
		satWG.Add(1)
		go func() {
			defer satWG.Done()
			for satCtx.Err() == nil {
				_, _ = yamlview.Parse(satCtx, bigSnap)
			}
		}()
	}

	for range 5 {
		vCtx, vCancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() {
			_, err := yamlview.Parse(vCtx, bigSnap)
			done <- err
		}()
		time.Sleep(11 * time.Millisecond)
		vCancel()
		err := <-done
		if err != nil && !errors.Is(err, context.Canceled) {
			t.Fatalf("unexpected non-cancel error: %v", err)
		}
	}
	satCancel()
	satWG.Wait()
}

// ============================================================================
// T-08: schemacompile.CompileValue converts float64 via decimal representation
// so minimum: 0.1 and multipleOf: 0.1 accept json.Number("0.1").
// ============================================================================
func TestFinding_T08_SchemaCompileValueFloat64Precision(t *testing.T) {
	schMin, err := schemacompile.CompileValue("urn:t08:min", map[string]any{
		"type":    "number",
		"minimum": float64(0.1),
	})
	if err != nil {
		t.Fatalf("CompileValue minimum: %v", err)
	}
	schMult, err := schemacompile.CompileValue("urn:t08:mult", map[string]any{
		"type":       "number",
		"multipleOf": float64(0.1),
	})
	if err != nil {
		t.Fatalf("CompileValue multipleOf: %v", err)
	}
	if err := schMin.Validate(json.Number("0.1")); err != nil {
		t.Fatalf("expected 0.1 to satisfy minimum:0.1, got %v", err)
	}
	if err := schMult.Validate(json.Number("0.1")); err != nil {
		t.Fatalf("expected 0.1 to satisfy multipleOf:0.1, got %v", err)
	}
}

// ============================================================================
// T-09: schemacompile.Cache is immune to cross-document poisoning via escaped
// "\u0024ref" keys.
// ============================================================================
func TestFinding_T09_SchemaCompileCacheEscapedRefIsolation(t *testing.T) {
	doc1 := []byte(`{"$defs":{"Target":{"type":"string"},"Foo":{"\u0024ref":"#/$defs/Target"}},"$ref":"#/$defs/Foo"}`)
	doc2 := []byte(`{"$defs":{"Target":{"type":"integer"},"Foo":{"\u0024ref":"#/$defs/Target"}},"$ref":"#/$defs/Foo"}`)

	for range 64 {
		cache := schemacompile.NewCache()
		s1, err := cache.Compile("urn:t09:doc1", doc1)
		if err != nil {
			t.Fatalf("Compile doc1: %v", err)
		}
		s2, err := cache.Compile("urn:t09:doc2", doc2)
		if err != nil {
			t.Fatalf("Compile doc2: %v", err)
		}
		if s1.Validate("hello") != nil || s1.Validate(json.Number("42")) == nil {
			t.Fatalf("doc1 validation broke")
		}
		if s2.Validate(json.Number("42")) != nil || s2.Validate("hello") == nil {
			t.Fatalf("doc2 was poisoned by doc1 through Cache!")
		}
	}
}

// ============================================================================
// T-10: schemaquery.SelectShapes rejects false schemas (direct, allOf,
// properties.x: false, and items: false) on both single and grouped paths.
// ============================================================================
func TestFinding_T10_SchemaQuerySelectShapesRejectsFalse(t *testing.T) {
	ctx := context.Background()
	sFalse := compileRefSchema(t, "urn:t10:false", `false`)
	sAllOfFalse := compileRefSchema(t, "urn:t10:allof", `{"allOf":[false]}`)
	sPropFalse := compileRefSchema(t, "urn:t10:prop", `{"type":"object","properties":{"a":false}}`)
	sItemsFalse := compileRefSchema(t, "urn:t10:items", `{"type":"array","items":false}`)

	// Single-branch and multi-branch object tests
	for _, list := range [][]*jsonschema.Schema{
		{sFalse},
		{sAllOfFalse},
		{sPropFalse},
		{sFalse, sAllOfFalse, sPropFalse},
	} {
		got, err := schemaquery.SelectShapes(ctx, list, map[string]any{"a": 1}, nil, schemaquery.Limits{})
		if err != nil {
			t.Fatalf("SelectShapes(obj): %v", err)
		}
		if len(got) != 0 {
			t.Fatalf("expected 0 matches for false object schemas, got %d", len(got))
		}
	}

	// Single-branch and multi-branch array tests
	for _, list := range [][]*jsonschema.Schema{
		{sItemsFalse},
		{sFalse, sItemsFalse},
	} {
		got, err := schemaquery.SelectShapes(ctx, list, []any{1}, nil, schemaquery.Limits{})
		if err != nil {
			t.Fatalf("SelectShapes(arr): %v", err)
		}
		if len(got) != 0 {
			t.Fatalf("expected 0 matches for false array schemas, got %d", len(got))
		}
	}
}

// ============================================================================
// T-11: schemaquery does NOT apply additionalProperties: false when stepping
// JSON arrays across AllowsKey, Type, SelectShapes, and Prepared.Cursor.
// ============================================================================
func TestFinding_T11_SchemaQueryClosedAddlDoesNotBreakArrays(t *testing.T) {
	ctx := context.Background()
	raw := `{"type":["array","object"],"additionalProperties":false}`
	s := compileRefSchema(t, "urn:t11:arr", raw)
	arr := []any{"hello"}

	if err := s.Validate(arr); err != nil {
		t.Fatalf("reference schema should validate array: %v", err)
	}
	allow, err := schemaquery.AllowsKey(ctx, s, []string{"0"}, arr, schemaquery.Limits{})
	if err != nil || !allow {
		t.Fatalf("AllowsKey(arr) = (%v, %v), want (true, nil)", allow, err)
	}
	typ, err := schemaquery.Type(ctx, s, []string{"0"}, arr, schemaquery.Limits{})
	if err != nil || typ != "unspecified" {
		t.Fatalf("Type(arr) = (%q, %v), want (\"unspecified\", nil)", typ, err)
	}
	for _, branches := range [][]*jsonschema.Schema{{s}, {s, s}} {
		shapes, err := schemaquery.SelectShapes(ctx, branches, arr, nil, schemaquery.Limits{})
		if err != nil || len(shapes) != len(branches) {
			t.Fatalf("SelectShapes(arr) = (%d, %v), want (%d, nil)", len(shapes), err, len(branches))
		}
	}

	prep := schemaquery.Prepare(s)
	rootCur, err := prep.Root(ctx, arr, schemaquery.Limits{})
	if err != nil {
		t.Fatalf("Prepare.Root: %v", err)
	}
	pAllow, err := rootCur.AllowsKey(ctx, "0", schemaquery.Limits{})
	if err != nil || !pAllow {
		t.Fatalf("Cursor.AllowsKey(arr) = (%v, %v), want (true, nil)", pAllow, err)
	}
	itemCur, err := rootCur.StepItem(ctx, 0, "hello", schemaquery.Limits{})
	if err != nil {
		t.Fatalf("Cursor.StepItem: %v", err)
	}
	itemType, err := itemCur.Type(ctx, schemaquery.Limits{})
	if err != nil || itemType != "unspecified" {
		t.Fatalf("itemCur.Type = (%q, %v), want (\"unspecified\", nil)", itemType, err)
	}
}

// ============================================================================
// T-12: schemaquery.Prepared preserves inner union nodes for nested
// isPureSingleUnion matching stateless Lookup.
// ============================================================================
func TestFinding_T12_SchemaQueryPreparedNestedPureUnionPreservesNodes(t *testing.T) {
	ctx := context.Background()
	s := compileRefSchema(t, "urn:t12:nested", `{"anyOf":[{"anyOf":[{"type":"string"}]}]}`)

	stateless, err := schemaquery.Lookup(ctx, s, nil, "x", schemaquery.Limits{})
	if err != nil {
		t.Fatalf("Lookup: %v", err)
	}
	prep := schemaquery.Prepare(s)
	prepared, err := prep.Lookup(ctx, nil, "x", schemaquery.Limits{})
	if err != nil {
		t.Fatalf("Prepared.Lookup: %v", err)
	}
	if len(stateless.Nodes) != len(prepared.Nodes) {
		t.Fatalf("Prepared.Lookup nodes (%d) != stateless Lookup nodes (%d)", len(prepared.Nodes), len(stateless.Nodes))
	}
}

// ============================================================================
// T-13: schemaquery.Prepared prunes dead cyclic branches via finite
// discriminators before failing with ErrBudget, matching stateless Lookup.
// ============================================================================
func TestFinding_T13_SchemaQueryPreparedDeadBranchCyclicPruned(t *testing.T) {
	ctx := context.Background()
	raw := `{
		"$defs": {
			"Cycle": { "$ref": "#/$defs/Cycle" }
		},
		"anyOf": [
			{ "type": "object", "properties": { "kind": { "const": "a" }, "v": { "type": "string" } } },
			{ "type": "object", "properties": { "kind": { "const": "b" } }, "allOf": [{ "$ref": "#/$defs/Cycle" }] }
		]
	}`
	s := compileRefSchema(t, "urn:t13:cyclic", raw)
	prep := schemaquery.Prepare(s)

	// Matching live branch "a" prunes dead cyclic branch "b" cleanly.
	docA := map[string]any{"kind": "a", "v": "ok"}
	stRes, stErr := schemaquery.Lookup(ctx, s, []string{"v"}, docA, schemaquery.Limits{})
	prRes, prErr := prep.Lookup(ctx, []string{"v"}, docA, schemaquery.Limits{})
	if stErr != nil || prErr != nil || len(stRes.Nodes) != len(prRes.Nodes) {
		t.Fatalf("expected both stateless and Prepared to succeed identically on docA; st=(%d,%v) pr=(%d,%v)",
			len(stRes.Nodes), stErr, len(prRes.Nodes), prErr)
	}

	// Matching cyclic branch "b" still returns ErrBudget consistently in both!
	docB := map[string]any{"kind": "b", "v": "ok"}
	_, stErrB := schemaquery.Lookup(ctx, s, []string{"v"}, docB, schemaquery.Limits{})
	_, prErrB := prep.Lookup(ctx, []string{"v"}, docB, schemaquery.Limits{})
	if !errors.Is(stErrB, schemaquery.ErrBudget) || !errors.Is(prErrB, schemaquery.ErrBudget) {
		t.Fatalf("expected ErrBudget on cyclic branch docB; stErr=%v prErr=%v", stErrB, prErrB)
	}
}

// ============================================================================
// T-14: schemaquery Cursor preserves stateless DFS metadata order and enforces
// Limits.Work < 0 on StepProperty / StepItem even when child == nil.
// ============================================================================
func TestFinding_T14_SchemaQueryCursorOrderAndNegativeWork(t *testing.T) {
	ctx := context.Background()

	rawA := `{
		"$defs": {
			"FirstDef":  { "properties": { "x": { "type": "string", "description": "from-first-def" } } },
			"SecondDef": { "properties": { "x": { "type": "string", "description": "from-second-def" } } }
		},
		"allOf": [
			{ "properties": { "anchor": { "$ref": "#/$defs/FirstDef" } } },
			{ "properties": { "target": {
				"allOf": [
					{ "$ref": "#/$defs/SecondDef" },
					{ "$ref": "#/$defs/FirstDef" }
				]
			} } }
		]
	}`
	sA := compileRefSchema(t, "urn:t14a:order", rawA)
	docA := map[string]any{"target": map[string]any{}}
	stProps, _, err := schemaquery.Properties(ctx, sA, []string{"target"}, docA, schemaquery.Limits{})
	if err != nil {
		t.Fatalf("stateless Properties: %v", err)
	}
	prepA := schemaquery.Prepare(sA)
	prProps, _, err := prepA.Properties(ctx, []string{"target"}, docA, schemaquery.Limits{})
	if err != nil {
		t.Fatalf("Prepared Properties: %v", err)
	}
	if stProps[0].Description != prProps[0].Description {
		t.Fatalf("T-14a: description mismatch stateless=%q prepared=%q", stProps[0].Description, prProps[0].Description)
	}

	sB := compileRefSchema(t, "urn:t14b:work", `{"type":"object","properties":{"x":{"type":"string"}}}`)
	prepB := schemaquery.Prepare(sB)
	curB, err := prepB.Root(ctx, map[string]any{}, schemaquery.Limits{})
	if err != nil {
		t.Fatalf("Root: %v", err)
	}
	if _, err := curB.StepProperty(ctx, "unknown", nil, schemaquery.Limits{Work: -1}); !errors.Is(err, schemaquery.ErrBudget) {
		t.Fatalf("T-14b StepProperty(Work:-1) = %v, want ErrBudget", err)
	}
	if _, err := curB.StepItem(ctx, 0, nil, schemaquery.Limits{Work: -1}); !errors.Is(err, schemaquery.ErrBudget) {
		t.Fatalf("T-14b StepItem(Work:-1) = %v, want ErrBudget", err)
	}
}

// ============================================================================
// T-16: schemacompile.Compile rejects malformed percent-escaped URLs (%ZZ)
// matching jsonschema/v6.
// ============================================================================
func TestFinding_T16_SchemaCompileMalformedPercentURL(t *testing.T) {
	badURL := "https://example.com/%ZZ"
	raw := `{"type":"string"}`
	if _, err := schemacompile.Compile(badURL, []byte(raw)); err == nil {
		t.Fatalf("expected schemacompile.Compile to reject malformed URL %q", badURL)
	}
}

// ============================================================================
// T-17: schemacompile uncached duplicate $defs key follows last-key-wins
// matching jsonschema/v6.
// ============================================================================
func TestFinding_T17_SchemaCompileDuplicateDefsOrder(t *testing.T) {
	raw := `{"$defs":{"A":{"type":"string"},"UseA":{"$ref":"#/$defs/A"},"A":{"type":"integer"}},"$ref":"#/$defs/UseA"}`
	refS := compileRefSchema(t, "urn:t17:ref", raw)
	fastS, err := schemacompile.Compile("urn:t17:fast", []byte(raw))
	if err != nil {
		t.Fatalf("schemacompile.Compile: %v", err)
	}
	if (refS.Validate(json.Number("42")) == nil) != (fastS.Validate(json.Number("42")) == nil) {
		t.Fatalf("duplicate $defs parity mismatch for int")
	}
	if (refS.Validate("str") == nil) != (fastS.Validate("str") == nil) {
		t.Fatalf("duplicate $defs parity mismatch for string")
	}
}

// ============================================================================
// T-18: schemavalidate matches jsonschema/v6 on synthetic DraftVersion==0
// schemas with $ref + sibling keywords.
// ============================================================================
func TestFinding_T18_SchemaValidateSyntheticDraftVersionZero(t *testing.T) {
	strType := new(jsonschema.Types)
	strType.Add("string")
	target := &jsonschema.Schema{Types: strType}
	minLen := 10
	syn := &jsonschema.Schema{
		DraftVersion: 0,
		Ref:          target,
		MinLength:    &minLen,
	}
	refValid := syn.Validate("short") == nil
	fastValid := schemavalidate.Valid(syn, "short")
	if refValid != fastValid {
		t.Fatalf("synthetic DraftVersion==0 parity mismatch: ref=%v fast=%v", refValid, fastValid)
	}
}
