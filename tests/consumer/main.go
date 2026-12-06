package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"reflect"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lazysnail1024/k8s-crd-toolkit/edit"
	"github.com/lazysnail1024/k8s-crd-toolkit/schemaquery"
	"github.com/lazysnail1024/k8s-crd-toolkit/source"
	"github.com/lazysnail1024/k8s-crd-toolkit/workspace"
	"github.com/lazysnail1024/k8s-crd-toolkit/yamlvalue"
	"github.com/lazysnail1024/k8s-crd-toolkit/yamlview"
	jsonschema "github.com/santhosh-tekuri/jsonschema/v6"
)

//go:embed deep.yaml
var reportedDeepInput string

type kv struct {
	k string
	v bool
}

var results = map[string]bool{}

func check(name string, ok bool) { prev, ex := results[name]; results[name] = ok && (!ex || prev) }
func chk(xs ...kv) {
	for _, x := range xs {
		check(x.k, x.v)
	}
}
func rec[T any](v T, err error) func(string) T {
	return func(name string) T { check(name, err == nil); return v }
}
func fst[A, B any](a A, _ B) A { return a }
func snd[A, B any](_ A, b B) B { return b }
func isErr[T any](_ T, err error) func(error) bool {
	return func(tgt error) bool { return errors.Is(err, tgt) }
}
func emitErr(v any) bool           { return json.NewEncoder(os.Stderr).Encode(v) == nil }
func canceledCtx() context.Context { c, f := context.WithCancel(context.Background()); f(); return c }
func jsonEqual(val any, want string) bool {
	b, err := json.Marshal(val)
	return err == nil && string(b) == want
}
func snap(t string) source.Snapshot {
	s, e := source.New("file:demo", 7, t)
	if e != nil {
		panic(e)
	}
	return s
}
func parallel(n int, fn func(int)) {
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() { defer wg.Done(); fn(i) }()
	}
	wg.Wait()
}
func measureAlloc(fn func()) uint64 {
	var b, a runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&b)
	fn()
	runtime.ReadMemStats(&a)
	return a.TotalAlloc - b.TotalAlloc
}
func heapDelta(fn func()) int64 {
	var b, a runtime.MemStats
	runtime.GC()
	runtime.GC()
	runtime.ReadMemStats(&b)
	fn()
	runtime.GC()
	runtime.GC()
	runtime.ReadMemStats(&a)
	return int64(a.HeapAlloc) - int64(b.HeapAlloc)
}
func parseComplete(ctx context.Context, text string) (yamlview.Document, bool) {
	if v, err := yamlview.Parse(ctx, snap(text)); err == nil && len(v.Documents()) == 1 && v.Documents()[0].Complete() {
		return v.Documents()[0], true
	}
	return yamlview.Document{}, false
}
func projectDoc(ctx context.Context, text string, opts yamlvalue.Options) (source.Snapshot, yamlview.Document, yamlvalue.Result, error) {
	s := snap(text)
	if v, err := yamlview.Parse(ctx, s); err != nil || len(v.Documents()) != 1 || !v.Documents()[0].Complete() {
		return s, yamlview.Document{}, yamlvalue.Result{}, errors.New("fixture must contain one complete document")
	} else {
		res, err := yamlvalue.Project(ctx, s, v.Documents()[0], opts)
		return s, v.Documents()[0], res, err
	}
}
func proj(text string, opts yamlvalue.Options) (yamlvalue.Result, error) {
	_, _, r, e := projectDoc(context.Background(), text, opts)
	return r, e
}
func main() {
	if fn := map[string]func(){"properties": propertyCases, "source": sourceCases, "edit": editCases, "resume": resumeCases, "retention": retentionCases, "budget": budgetCases, "audit": auditCases, "resources": resourceCases, "yaml": yamlCases, "yamlvalue": yamlValueCases, "schemaquery": schemaQueryCases, "index": indexCases, "workspace": workspaceCases}[os.Args[1]]; fn != nil {
		fn()
	} else {
		check("known-stage", false)
	}
	json.NewEncoder(os.Stdout).Encode(results)
	for _, ok := range results {
		if !ok {
			os.Exit(1)
		}
	}
	if len(results) == 0 {
		os.Exit(2)
	}
}
func sourceCases() {
	s, a := snap("\ufeff\u4e2d\U0001f600\r\nx\ny"), snap("abc")
	for _, c := range []struct {
		b int
		p source.Position
	}{{0, source.Position{0, 0}}, {3, source.Position{0, 1}}, {6, source.Position{0, 2}}, {10, source.Position{0, 4}}, {12, source.Position{1, 0}}, {14, source.Position{2, 0}}, {15, source.Position{2, 1}}} {
		p, e := s.Position(c.b)
		b, f := s.Offset(c.p)
		check("coordinate-"+string(rune('A'+c.b)), e == nil && f == nil && p == c.p && b == c.b)
	}
	for _, b := range []int{-1, 1, 4, 7, 11, 16} {
		check("reject-byte-"+string(rune('A'+b)), snd(s.Position(b)) != nil)
	}
	v, e := s.Slice(source.Span{10, 11})
	n, en := a.Apply(8, []source.Change{{source.Span{0, 1}, "XY"}, {source.Span{2, 3}, "!"}})
	var z source.Snapshot
	zp, ez := z.Position(0)
	chk(kv{"reject-surrogate", snd(s.Offset(source.Position{0, 3})) != nil}, kv{"reject-line", snd(s.Offset(source.Position{5, 0})) != nil}, kv{"invalid-utf8", snd(source.New("", 0, "\xff")) != nil}, kv{"slice-crlf", e == nil && v == "\r"}, kv{"sequential", en == nil && n.Text() == "XY!c" && a.Text() == "abc" && n.Revision() == 8}, kv{"revision", snd(a.Apply(7, nil)) != nil}, kv{"atomic", snd(a.Apply(8, []source.Change{{source.Span{0, 1}, "z"}, {source.Span{9, 10}, "!"}})) != nil && a.Text() == "abc"}, kv{"zero", ez == nil && zp == (source.Position{})})
}
func editCases() {
	s, rs := snap("abcdef"), []edit.Replacement{{source.Span{4, 6}, "ef", "Z"}, {source.Span{0, 2}, "ab", "X"}, {source.Span{2, 2}, "", "!"}, {source.Span{2, 4}, "cd", "Y"}}
	before := append([]edit.Replacement(nil), rs...)
	n, e := edit.Apply(s, 8, edit.Plan{7, rs})
	chk(kv{"same-snapshot-boundaries", e == nil && n.Text() == "X!YZ" && reflect.DeepEqual(rs, before)}, kv{"next-revision", snd(edit.Apply(s, 7, edit.Plan{7, nil})) != nil})
	for k, p := range map[string]edit.Plan{"revision": {6, nil}, "expected": {7, []edit.Replacement{{source.Span{0, 1}, "q", "z"}}}, "overlap": {7, []edit.Replacement{{source.Span{0, 3}, "abc", ""}, {source.Span{2, 4}, "cd", ""}}}, "same-point": {7, []edit.Replacement{{source.Span{2, 2}, "", "x"}, {source.Span{2, 2}, "", "y"}}}, "interior": {7, []edit.Replacement{{source.Span{0, 3}, "abc", ""}, {source.Span{2, 2}, "", "x"}}}, "utf8": {7, []edit.Replacement{{source.Span{0, 1}, "a", "\xff"}}}} {
		check(k, snd(edit.Apply(s, 8, p)) != nil && s.Text() == "abcdef")
	}
}
func propertyCases() {
	for seed := int64(0); seed < 16; seed++ {
		rng, uri, pfx := rand.New(rand.NewSource(seed)), source.URI("file:///property.yaml"), fmt.Sprintf("property-%d-", seed)
		docs, _ := workspace.NewDocuments(workspace.DocumentLimits{Entries: 4, FileBytes: 4096, OpenBytes: 8192})
		old, _ := docs.BeginRead(uri)
		snapshot, _ := docs.Open(uri, "key: initial\n")
		expected := "key: initial\n"
		for n := range 12 {
			rep := fmt.Sprintf("key: value%d\n", rng.Intn(10000))
			next, err := docs.Change(uri, snapshot.Revision(), []source.Change{{Range: source.Span{End: len(expected)}, Text: rep}})
			check(fmt.Sprintf("%schange-%d", pfx, n), err == nil && next.Text() == rep && snapshot.Text() == expected)
			snapshot, expected = next, rep
		}
		fresh, _ := source.New(uri, snapshot.Revision(), expected)
		docs.Invalidate(uri)
		kept, ok := docs.Snapshot(uri)
		docs.Close(uri)
		t, _ := docs.BeginRead(uri)
		disk, dErr := docs.PublishRead(t, "key: disk\n")
		i, j := generousIndex(fmt.Sprintf("property-%d", seed)), generousIndex(fmt.Sprintf("property-fresh-%d", seed))
		cErr := snd(commitIndexFile(i, uri, "a", 1, defFacts("target", "payload", 0)))
		t2, e1 := i.Begin(uri, "a", 2)
		e2, e3 := snd(i.Reuse(t2)), snd(commitIndexFile(j, uri, "a", 2, defFacts("target", "payload", 0)))
		x, xs := i.Definitions("a", "target")
		y, ys := j.Definitions("a", "target")
		chk(kv{pfx + "overlay-fence", snd(docs.PublishRead(old, "key: obsolete\n")) != nil}, kv{pfx + "final-load", reflect.DeepEqual(snapshot, fresh)}, kv{pfx + "delete-overlay", ok && kept.Text() == expected}, kv{pfx + "close-fresh-disk", dErr == nil && disk.Text() == "key: disk\n"}, kv{pfx + "index-commit", cErr == nil}, kv{pfx + "warm-cold", e1 == nil && e2 == nil && e3 == nil && reflect.DeepEqual(x, y) && xs.Pending == ys.Pending}, kv{pfx + "delete-index", snd(i.Remove(uri)) == nil && len(fst(i.Definitions("a", "target"))) == 0}, kv{pfx + "scope-isolation", snd(commitIndexFile(i, uri, "b", 3, defFacts("target", "different", 0))) == nil && len(fst(i.Definitions("a", "target"))) == 0 && len(fst(i.Definitions("b", "target"))) == 1})
	}
}
func yamlCases() {
	ctx := context.Background()
	v := rec(yamlview.Parse(ctx, snap("---\na: 1\na: 2\nblock: |\n  ---\n  hi\nref: *x\n---\n- \u4e2d\n- \U0001f600\n---\n")))("parse")
	ds := v.Documents()
	if check("documents", len(ds) == 3); len(ds) == 3 {
		r, els := ds[0].Root(), ds[1].Root().Elements()
		ms := r.Members()
		chk(kv{"duplicate", len(ms) == 4 && ms[0].Key.Raw() == "a" && ms[1].Value.Raw() == "2"}, kv{"mapping", r.Kind() == yamlview.Mapping && ds[0].Complete()}, kv{"sequence", len(els) == 2 && els[0].Raw() == "\u4e2d" && els[1].Raw() == "\U0001f600"}, kv{"empty-document", ds[2].Root().Kind() == yamlview.Empty && ds[2].Complete()})
		if len(ms) == 4 {
			ms[0] = yamlview.Member{}
			chk(kv{"block", ms[2].Value.Kind() == yamlview.Scalar && strings.Contains(ms[2].Value.Raw(), "---")}, kv{"alias", ms[3].Value.Kind() == yamlview.Alias}, kv{"exact-span", ms[1].Value.Span().Start == 12 && ms[1].Value.Span().End == 13}, kv{"members-copy", r.Members()[0].Key.Raw() == "a"})
		}
		if len(els) > 0 {
			els[0] = yamlview.Node{}
			check("elements-copy", ds[1].Root().Elements()[0].Raw() == "\u4e2d")
		}
		ds[0] = yamlview.Document{}
		check("documents-copy", v.Documents()[0].Root().Kind() == yamlview.Mapping)
	}
	bad, e := yamlview.Parse(ctx, snap("---\na: [broken\n---\ngood: yes\n"))
	recovered, lifeOK := false, true
	for _, d := range bad.Documents() {
		recovered = recovered || (d.Complete() && strings.Contains(d.Root().Raw(), "good: yes"))
	}
	for i, input := range []string{"a: [1, 2\n", "a: {b: c\n", "a: \"open\n"} {
		broken, err := yamlview.Parse(ctx, snap(input))
		damaged := false
		for _, d := range broken.Documents() {
			damaged = damaged || !d.Complete()
		}
		check("missing-delimiter-"+string(rune('A'+i)), err == nil && damaged && len(broken.Issues()) > 0)
	}
	for range 300 {
		lifeOK = lifeOK && snd(parseComplete(ctx, "x: [1, 2]\n"))
	}
	chk(kv{"damaged", e == nil && len(bad.Issues()) > 0}, kv{"recovery", recovered}, kv{"cancel", isErr(yamlview.Parse(canceledCtx(), snap("a: 1")))(context.Canceled)}, kv{"bytes-limit", snd(yamlview.Parse(ctx, snap(strings.Repeat("x", 5*1024*1024+1)))) != nil}, kv{"document-limit", snd(yamlview.Parse(ctx, snap(strings.Repeat("---\n", 2001)))) != nil}, kv{"depth-limit", snd(yamlview.Parse(ctx, snap(strings.Repeat("[", 257)+"0"+strings.Repeat("]", 257)))) != nil}, kv{"lifecycle", lifeOK})
}
func auditCases() {
	ctx := context.Background()
	v2, e2 := yamlview.Parse(ctx, snap(strings.Repeat("---\n", 2000)))
	v, e := yamlview.Parse(ctx, snap("---\nok: 1\n---\nbad: [\n---\nok: 2\n"))
	ds, issues := v.Documents(), v.Issues()
	if len(issues) > 0 {
		issues[0].Message = "changed"
	}
	if len(ds) == 3 {
		m := ds[2].Root().Members()
		check("recovered-global-span", len(m) == 1 && m[0].Value.Raw() == "2" && m[0].Value.Span().Start == 29)
	}
	doc, ok := parseComplete(ctx, "base: &x {a: 1}\ncopy: *x\nmerge: {<<: *x, a: 2, a: 3}\nquoted: \"x\\ny\"\n")
	if ok {
		if m := doc.Root().Members(); len(m) == 4 {
			mm := m[2].Value.Members()
			chk(kv{"alias-unexpanded", m[1].Value.Kind() == yamlview.Alias && m[1].Value.Raw() == "*x" && len(m[1].Value.Members()) == 0}, kv{"merge-duplicate-preserved", len(mm) == 3 && mm[0].Key.Raw() == "<<" && mm[0].Value.Kind() == yamlview.Alias && mm[1].Value.Raw() == "2" && mm[2].Value.Raw() == "3"}, kv{"quoted-not-decoded", m[3].Value.Raw() == "\"x\\ny\""})
		} else {
			check("structure-members", false)
		}
	}
	c, cancel := context.WithTimeout(ctx, time.Millisecond)
	start := time.Now()
	_, eTo := yamlview.Parse(c, snap(strings.Repeat("item: [1, 2, 3, 4]\n", 200000)))
	cancel()
	chk(kv{"depth-boundary", snd(parseComplete(ctx, strings.Repeat("[", 256)+"0"+strings.Repeat("]", 256)))}, kv{"document-boundary", e2 == nil && len(v2.Documents()) == 2000}, kv{"recovery-three", e == nil && len(ds) == 3 && ds[0].Complete() && !ds[1].Complete() && ds[2].Complete()}, kv{"issues-copy", len(issues) > 0 && v.Issues()[0].Message != "changed"}, kv{"raw-structure-parse", ok}, kv{"in-flight-deadline", errors.Is(eTo, context.DeadlineExceeded)}, kv{"cancel-return-bounded", time.Since(start) < 5*time.Second})
}
func resourceCases() {
	fastPayload := snap(strings.Repeat("a: [1, 2, 3]\n", 256))
	nativePayload := snap("? a\n: [1, 2, 3]\n" + strings.Repeat("a: [1, 2, 3]\n", 255))
	parse := func() bool {
		v1, e1 := yamlview.Parse(context.Background(), fastPayload)
		v2, e2 := yamlview.Parse(context.Background(), nativePayload)
		return e1 == nil && len(v1.Documents()) == 1 && len(v1.Documents()[0].Root().Members()) == 256 &&
			e2 == nil && len(v2.Documents()) == 1 && len(v2.Documents()[0].Root().Members()) == 256
	}
	for range 100 {
		if !parse() {
			check("resource-input", false)
			return
		}
	}
	runtime.GC()
	before := rss()
	samples, ok, valid := []int64{before}, true, true
	for i := range 2000 {
		if ok = parse() && ok; (i+1)%250 == 0 {
			runtime.GC()
			samples = append(samples, rss())
		}
	}
	after := rss()
	for _, s := range append(samples, after) {
		valid = valid && s > 0
	}
	chk(kv{"repeated-structure", ok}, kv{"resident-growth", valid && after-before < 64*1024*1024})
	emitErr(map[string]any{"warmup": 100, "iterations": 2000, "rssBytes": append(samples, after), "growthLimitBytes": 64 * 1024 * 1024, "growthBytes": after - before, "platform": runtime.GOOS + "/" + runtime.GOARCH})
}
func nested(n int, tok string, tail bool) string {
	var b strings.Builder
	for i := range n {
		b.WriteString(strings.Repeat("  ", i) + tok)
	}
	if tail {
		b.WriteString(strings.Repeat("  ", n) + "ok\n")
	}
	return b.String()
}
func budgetCases() {
	ctx := context.Background()
	var parFail atomic.Bool
	parallel(16, func(int) {
		if snd(yamlview.Parse(ctx, snap(nested(1000, "x:\n", true)))) == nil || !snd(parseComplete(ctx, "ok: true\n")) {
			parFail.Store(true)
		}
	})
	for _, n := range []int{1000, 300, 257, 256} {
		for _, pair := range [][2]string{{"mapping", "x:\n"}, {"sequence", "-\n"}} {
			if n > 256 {
				check(pair[0]+strconv.Itoa(n)+"-rejected", snd(yamlview.Parse(ctx, snap(nested(n, pair[1], true)))) != nil)
			} else {
				check(pair[0]+"-256-complete", snd(parseComplete(ctx, nested(n, pair[1], true))))
			}
		}
	}
	var wide strings.Builder
	for i := range 256 {
		wide.WriteString(strings.Repeat(" ", i*128) + "x:\n")
	}
	wide.WriteString(strings.Repeat(" ", 256*128) + "ok\n")
	repOK, recOK := true, true
	for range 10 {
		repOK, recOK = repOK && snd(yamlview.Parse(ctx, snap(nested(300, "x:\n", true)))) != nil, recOK && snd(parseComplete(ctx, "x: [1, 2]\n"))
	}
	chk(kv{"reported-cd-input-rejected", snd(yamlview.Parse(ctx, snap(reportedDeepInput))) != nil}, kv{"concurrent-budget-isolation", !parFail.Load()}, kv{"deep-missing-value-rejected", snd(yamlview.Parse(ctx, snap(nested(300, "x:\n", false)))) != nil}, kv{"wide-depth-256", snd(parseComplete(ctx, wide.String()))}, kv{"wide-shallow", snd(parseComplete(ctx, "x:\n"+strings.Repeat(" ", 40000)+"y: ok\n"))}, kv{"quoted-lines", snd(parseComplete(ctx, "x: \"start\n"+strings.Repeat("  literal [ { : text\n", 300)+"  end\"\n"))}, kv{"block-lines", snd(parseComplete(ctx, "x: |\n"+strings.Repeat("  literal [ { : text\n", 300)))}, kv{"flow-256", snd(parseComplete(ctx, strings.Repeat("[", 256)+"0"+strings.Repeat("]", 256)))}, kv{"repeat-budget", repOK}, kv{"recovery-after-budget", recOK})
}
func resumeCases() {
	var text strings.Builder
	for i := range 8000 {
		fmt.Fprintf(&text, "key%d: value%d\n", i, i)
	}
	doc, valid := parseComplete(context.Background(), text.String())
	if valid {
		m := doc.Root().Members()
		valid = len(m) == 8000
		for i, x := range m {
			sp := x.Value.Span()
			valid = valid && x.Key.Raw() == fmt.Sprint("key", i) && x.Value.Raw() == fmt.Sprint("value", i) && text.String()[sp.Start:sp.End] == x.Value.Raw()
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	start := time.Now()
	_, e := yamlview.Parse(ctx, snap("? head\n: ok\n"+strings.Repeat("# comment!\n", 250000)+"tail: end\n"))
	cancel()
	elapsed := time.Since(start)
	chk(kv{"resumed-exact-structure", valid}, kv{"comments-deadline", errors.Is(e, context.DeadlineExceeded)}, kv{"comments-cancel-prompt", elapsed < 3*time.Second})
	emitErr(map[string]any{"commentLines": 250000, "cancelElapsedMS": elapsed.Milliseconds()})
}
func retentionCases() {
	type retentionKey struct{}
	type retainedBlob struct{ Data []byte }
	newBlob := func(fin *atomic.Int64, fill byte) *retainedBlob {
		val := &retainedBlob{Data: make([]byte, 1024*1024)}
		for j := 0; j < len(val.Data); j += 4096 {
			val.Data[j] = fill
		}
		runtime.SetFinalizer(val, func(*retainedBlob) { fin.Add(1) })
		return val
	}
	waitFin := func(counter *atomic.Int64, want int64) {
		for until := time.Now().Add(2 * time.Second); counter.Load() < want && time.Now().Before(until); time.Sleep(10 * time.Millisecond) {
			runtime.GC()
		}
	}
	const calls, comment, framing = 24, "# comment!\n", "? head\n: ok\ntail: end\n"
	var fin atomic.Int64
	bg, commentInput, start, resCh := context.Background(), snap("? head\n: ok\n"+strings.Repeat(comment, 120000)+"tail: end\n"), make(chan struct{}), make(chan bool, calls)
	go func() { time.Sleep(time.Millisecond); close(start) }()
	began := time.Now()
	parallel(calls, func(int) {
		val := newBlob(&fin, 1)
		<-start
		ctx, cancel := context.WithTimeout(context.WithValue(bg, retentionKey{}, val), 10*time.Millisecond)
		resCh <- isErr(yamlview.Parse(ctx, commentInput))(context.DeadlineExceeded)
		cancel()
	})
	elapsed, valid := time.Since(began), true
	for range calls {
		valid = <-resCh && valid
	}
	waitFin(&fin, calls)
	doc, healthy := parseComplete(bg, "ready: recovered\n")
	chk(kv{"concurrent-cancellation-results", valid}, kv{"concurrent-cancellation-prompt", elapsed < 3*time.Second}, kv{"idle-parser-contexts-released", fin.Load() == calls}, kv{"parser-usable-after-concurrent-cancellation", healthy && len(doc.Root().Members()) == 1 && doc.Root().Members()[0].Key.Raw() == "ready" && doc.Root().Members()[0].Value.Raw() == "recovered"})
	emitErr(map[string]any{"concurrentCalls": calls, "cancelElapsedMS": elapsed.Milliseconds(), "finalized": fin.Load()})
	big := snap("? head\n: ok\n" + strings.Repeat(comment, (5*1024*1024-len(framing))/len(comment)) + "tail: end\n")
	bgCtx, bgCancel := context.WithTimeout(bg, 2*time.Second)
	started, completed := make(chan struct{}, 2), make(chan bool, 2)
	for range 2 {
		go func() {
			started <- struct{}{}
			view, err := yamlview.Parse(bgCtx, big)
			ok := errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
			if err == nil && len(view.Documents()) == 1 && view.Documents()[0].Complete() {
				m := view.Documents()[0].Root().Members()
				ok = len(m) == 2 && m[0].Key.Raw() == "head" && m[0].Value.Raw() == "ok" && m[1].Key.Raw() == "tail" && m[1].Value.Raw() == "end"
			}
			completed <- ok
		}()
	}
	<-started
	<-started
	time.Sleep(200 * time.Millisecond)
	pending, fgStart := 2-len(completed), time.Now()
	fg, stop := context.WithTimeout(bg, 500*time.Millisecond)
	fgDoc, fgOK := parseComplete(fg, "foreground: available\n")
	fgElapsed := time.Since(fgStart)
	stop()
	bgCancel()
	chk(kv{"independent-small-parse-remains-available", fgOK && len(fgDoc.Root().Members()) == 1 && fgDoc.Root().Members()[0].Key.Raw() == "foreground" && fgDoc.Root().Members()[0].Value.Raw() == "available"}, kv{"independent-small-parse-latency", fgElapsed < 100*time.Millisecond}, kv{"concurrent-background-parses-terminate", <-completed && <-completed})
	emitErr(map[string]any{"backgroundCalls": 2, "inputBytes": len(big.Text()), "pendingAtQuery": pending, "foregroundElapsedMS": fgElapsed.Milliseconds()})
	for _, mode := range []string{"success", "error", "cancel"} {
		var mFin atomic.Int64
		for range 20 {
			yamlview.Parse(bg, snap("warm: up\n"))
		}
		ok := true
		delta := heapDelta(func() {
			for i := range 96 {
				ctx, cancel, input := context.WithValue(bg, retentionKey{}, newBlob(&mFin, byte(i))), func() {}, "value: released\n"
				if mode == "error" {
					input = strings.Repeat("[", 600) + "0" + strings.Repeat("]", 600)
				} else if mode == "cancel" {
					input = "? items\n:\n" + strings.Repeat("  - [a,b,c,d,e,f,g,h,i,j]\n", 20000)
					ctx, cancel = context.WithTimeout(ctx, time.Millisecond)
				}
				_, e := yamlview.Parse(ctx, snap(input))
				if mode == "success" && e == nil {
					_, e = yamlview.Parse(ctx, snap("? value\n: released\n"))
				}
				cancel()
				ok = ok && ((mode == "success" && e == nil) || (mode == "error" && e != nil) || (mode == "cancel" && errors.Is(e, context.DeadlineExceeded)))
			}
			runtime.GC()
			time.Sleep(20 * time.Millisecond)
			waitFin(&mFin, 96)
		})
		chk(kv{mode + "-result", ok}, kv{mode + "-context-released", delta < 8*1024*1024}, kv{mode + "-all-contexts-finalized-while-idle", mFin.Load() == 96})
		emitErr(map[string]any{"mode": mode, "parses": 96, "retainedBytes": delta, "finalized": mFin.Load(), "threshold": 8 * 1024 * 1024})
	}
}
func yamlValueCases() {
	ctx, opts := context.Background(), yamlvalue.Options{MaxNodes: 100000, Fields: []string{"apiVersion", "kind"}}
	plain, err := proj("apiVersion: example.io/v1\nkind: Widget\ncount: 2\n", opts)
	chk(kv{"ordinary-value", err == nil && plain.Value.(map[string]any)["count"] == json.Number("2")}, kv{"ordinary-retention", plain.Origin == nil && plain.Nodes == 0 && plain.LogicalNodes == 0 && len(plain.Shared) == 0}, kv{"caller-selected-fields", plain.Fields["apiVersion"] == "example.io/v1" && plain.Fields["kind"] == "Widget"})
	text := "label: \U0001f600\r\nfirst: &first {name: first, selected: 1}\r\nsecond: &second {name: second, extra: 2}\r\nmerged: {<<: [*first, *second], selected: 3}\r\nuse: *first\r\nindependent: yes\r\n"
	snapshot, _, graph, err := projectDoc(ctx, text, opts)
	if check("graph-projects", err == nil); err == nil {
		root := graph.Value.(map[string]any)
		merged := root["merged"].(map[string]any)
		derived, shared, exact := graph.Origin.At([]string{"use", "name"}), graph.Origin.At([]string{"first", "name"}), graph.Origin.At([]string{"merged", "selected"})
		pos, posErr := snapshot.Position(derived.Node.Span().Start)
		chk(kv{"merge-precedence", merged["name"] == "first" && merged["selected"] == json.Number("3") && merged["extra"] == json.Number("2")}, kv{"pinned-yaml11-scalar", root["independent"] == true}, kv{"derived-use-location", derived.Kind == "derived" && derived.Node.Raw() == "*first" && posErr == nil && pos == (source.Position{Line: 4, UTF16Column: 5})}, kv{"shared-anchor", shared.Kind == "ambiguous" && yamlvalue.Shared(graph.Shared, shared.Node.Span())}, kv{"independent-exact", exact.Kind == "exact" && exact.Node.Raw() == "3" && !yamlvalue.Shared(graph.Shared, exact.Node.Span())}, kv{"bounded-cost", graph.Nodes > graph.LogicalNodes && graph.LogicalNodes > 0}, kv{"expansion-budget", snd(proj(text, yamlvalue.Options{MaxNodes: graph.Nodes - 1})) != nil}, kv{"expansion-boundary", snd(proj(text, yamlvalue.Options{MaxNodes: graph.Nodes})) == nil})
	}
	for _, bad := range []string{"key: one\nkey: two\n", "'key': one\n\"key\": two\n", "item: *missing\n", "item: &loop [*loop]\n", "item: {<<: 2}\n"} {
		check("reject-invalid-"+bad, snd(proj(bad, opts)) != nil)
	}
	eVis5, eVis6 := snd(proj("x: &x one\ncopy: *x\n", yamlvalue.Options{MaxNodes: 100, MaxVisits: 5})), snd(proj("x: &x one\ncopy: *x\n", yamlvalue.Options{MaxNodes: 100, MaxVisits: 6}))
	partial, ePart := proj("api: &api example.io/v1\napiVersion: *api\nkind: Widget\nvalue: *missing\n", opts)
	unknown, eUnk := proj("apiVersion: !custom example.io/v1\nkind: Widget\n", opts)
	tagged, eTag := proj("value: &value !!str on\nuse: *value\n", opts)
	eExp, stream := snd(proj("value: !!str on\n", yamlvalue.Options{MaxNodes: 100000, RejectExplicitTags: true})), snap("a: &a one\n---\nb: *a\n")
	view, err := yamlview.Parse(ctx, stream)
	chk(kv{"alias-visit-budget", eVis5 != nil && strings.Contains(eVis5.Error(), "alias expansion exceeds 5 nodes")}, kv{"alias-visit-boundary", eVis6 == nil}, kv{"partial-fields-not-values", ePart != nil && partial.Value == nil && partial.Fields["apiVersion"] == "example.io/v1" && partial.Fields["kind"] == "Widget"}, kv{"custom-tag-not-known", eUnk != nil && unknown.Fields["apiVersion"] == ""}, kv{"standard-tag-preserved", eTag == nil && tagged.Value.(map[string]any)["use"] == "on"}, kv{"explicit-tag-policy", eExp != nil && strings.Contains(eExp.Error(), "explicit YAML tag")}, kv{"stream-view", err == nil && len(view.Documents()) == 2}, kv{"projection-cancel", isErr(yamlvalue.Project(canceledCtx(), stream, view.Documents()[0], opts))(context.Canceled)})
	if err == nil && len(view.Documents()) == 2 {
		check("document-anchor-isolation", snd(yamlvalue.Project(ctx, stream, view.Documents()[0], opts)) == nil && snd(yamlvalue.Project(ctx, stream, view.Documents()[1], opts)) != nil)
	}
	opts = yamlvalue.Options{MaxNodes: 100000}
	for _, tc := range [][3]string{{"inline", "a: one # tail\n", `{"a":"one"}`}, {"suffix", "a: one\n# tail\n  \n# last\n", `{"a":"one"}`}, {"comment-tab", "a: one\n# tail\t\n", `{"a":"one"}`}, {"null", "a: # tail\n", `{"a":null}`}, {"flow-map", "{a: one, # inside\nb: two} # tail\n", `{"a":"one","b":"two"}`}, {"flow-sequence", "[one, # inside\ntwo] # tail\n", `["one","two"]`}, {"literal-keep", "a: |+\n  line\n  # literal\n\n# tail\n", `{"a":"line\n# literal\n\n"}`}, {"literal-indent", "a: |2+\n  line\n\n # tail\n", `{"a":"line\n\n"}`}, {"literal-first-hash", "a: |+\n # literal\n\n", `{"a":"# literal\n\n"}`}, {"literal-strip", "a: |-\n  line\n\n# tail\n", `{"a":"line"}`}, {"folded-keep", "a: >+\n  line\n  # literal\n\n# tail\n", `{"a":"line # literal\n\n"}`}, {"quoted", "a: \"first\n  # literal\n  last\" # tail\n", `{"a":"first # literal last"}`}, {"standard-tag", "a: !!str on # tail\n", `{"a":"on"}`}, {"anchor-merge", "base: &base {a: one}\nuse: {<<: *base, b: two} # tail\n", `{"base":{"a":"one"},"use":{"a":"one","b":"two"}}`}, {"end-marker", "---\na: one # inside\n... # tail\n", `{"a":"one"}`}, {"crlf", "a: |+\r\n  line\r\n\r\n# tail\r\n", `{"a":"line\n\n"}`}, {"unicode-comment", "a: one\n# \u6ce8\u91ca\U0001f600\n", `{"a":"one"}`}} {
		s, doc, res, err := projectDoc(ctx, tc[1], opts)
		if tc[0] == "comment-tab" {
			cs, cerr := doc.ContentSpan(s)
			check("comment-tab-keeps-full-span", cerr == nil && cs == doc.Span())
		}
		check("comment-value-"+tc[0], err == nil && jsonEqual(res.Value, tc[2]))
	}
	for _, sep := range []rune{'\u0085', '\u2028', '\u2029'} {
		res, err := proj("a: one\n# comment"+string(sep)+"extra: two\n", opts)
		check(fmt.Sprintf("comment-unicode-break-%04X", sep), err == nil && jsonEqual(res.Value, `{"a":"one","extra":"two"}`))
	}
	for _, ctrl := range []rune{1, 7, 11, 12, 27, 127, 128, 159, '\ufffe', '\uffff'} {
		check(fmt.Sprintf("comment-invalid-character-%04X", ctrl), snd(proj("a: one\n# comment"+string(ctrl)+"tail\n", opts)) != nil)
	}
	for _, tc := range [][2]string{{"blank", "a: one\n# tail\n \t\n# last\n"}, {"indent", "a: one\n# tail\n\t# last\n"}, {"blank-indent", "a: one\n# tail\n\n \t# last\n"}} {
		check("comment-invalid-tab-gap-"+tc[0], snd(proj(tc[1], opts)) != nil)
	}
	st2, directed := snap("a: \U0001f600\r\n# first\r\n---\r\nbase: &base one\r\nuse: *base # last\r\n"), snap("%YAML 1.1\n---\na: one # inside\n... # tail\n")
	v1, e1 := yamlview.Parse(ctx, st2)
	ok1 := e1 == nil && len(v1.Documents()) == 2
	if ok1 {
		r1, er1 := yamlvalue.Project(ctx, st2, v1.Documents()[0], opts)
		r2, er2 := yamlvalue.Project(ctx, st2, v1.Documents()[1], opts)
		o := r2.Origin.At([]string{"use"})
		pos, pe := st2.Position(o.Node.Span().Start)
		ok1 = er1 == nil && er2 == nil && jsonEqual(r1.Value, "{\"a\":\"\U0001f600\"}") && jsonEqual(r2.Value, `{"base":"one","use":"one"}`) && o.Kind == "derived" && o.Node.Raw() == "*base" && pe == nil && pos == (source.Position{Line: 4, UTF16Column: 5})
	}
	v2, e2 := yamlview.Parse(ctx, directed)
	ok2 := e2 == nil && len(v2.Documents()) == 2
	if ok2 {
		d0, d1 := v2.Documents()[0], v2.Documents()[1]
		cs, se := d0.ContentSpan(directed)
		r2, er2 := yamlvalue.Project(ctx, directed, d1, opts)
		ok2 = se == nil && cs == d0.Span() && snd(yamlvalue.Project(ctx, directed, d0, opts)) != nil && er2 == nil && jsonEqual(r2.Value, `{"a":"one"}`)
	}
	v3, e3 := yamlview.Parse(ctx, snap("{a: one} # inside\n... # tail\n"))
	chk(kv{"comment-stream-source-positions", ok1}, kv{"comment-directive-recovery-unchanged", ok2}, kv{"comment-source-mismatch-rejected", e3 == nil && len(v3.Documents()) == 1 && snd(yamlvalue.Project(ctx, snap("{a: one} # inside\nbad # tail\n"), v3.Documents()[0], opts)) != nil})
	prefix := "a: one\n"
	large := snap(prefix + "#" + strings.Repeat("x", 5*1024*1024-len(prefix)-1))
	if view, err := yamlview.Parse(ctx, large); err != nil || len(view.Documents()) != 1 {
		check("trailing-comments-view", false)
	} else {
		doc, ok := view.Documents()[0], true
		cs, cerr := doc.ContentSpan(large)
		alloc := measureAlloc(func() {
			for range 3 {
				res, perr := yamlvalue.Project(ctx, large, doc, opts)
				ok = ok && perr == nil && jsonEqual(res.Value, `{"a":"one"}`)
			}
		})
		chk(kv{"trailing-comments-full-source", cerr == nil && cs.End == len(prefix) && doc.Span().End == len(large.Text()) && doc.Root().Raw() == large.Text()}, kv{"trailing-comments-projected-value", ok}, kv{"trailing-comments-project-allocation", alloc < 3*1024*1024})
		runtime.KeepAlive(large)
	}
	for _, tc := range [][3]string{{"ordinary", "apiVersion: value\nname: value\nfalsePositive: value\nKey_2-tail: value\n", `{"Key_2-tail":"value","apiVersion":"value","falsePositive":"value","name":"value"}`}, {"mixed-case-strings", "oN: value\nyEs: value\nnUlL: value\n", `{"nUlL":"value","oN":"value","yEs":"value"}`}, {"date", "2001-12-14: value\n", `{"2001-12-14":"value"}`}, {"punctuation", "path/to.key: value\n_under: value\n? ! plain\n: value\n", `{"_under":"value","path/to.key":"value","plain":"value"}`}, {"unicode", "caf\u00e9: value\n\U0001f600: value\n", "{\"caf\u00e9\":\"value\",\"\U0001f600\":\"value\"}"}, {"quoted", "'yes': value\n\"on\": value\n'42': value\n", `{"42":"value","on":"value","yes":"value"}`}, {"explicit-string", "!!str yes: value\n", `{"yes":"value"}`}, {"explicit-binary", "!!binary a2V5: value\n", `{"key":"value"}`}, {"alias-key", "? &k actual-key\n: first\nother:\n  ? *k\n  : second\n", `{"actual-key":"first","other":{"actual-key":"second"}}`}} {
		res, err := proj(tc[1], opts)
		ok := err == nil && jsonEqual(res.Value, tc[2])
		if tc[0] == "alias-key" && ok {
			o := res.Origin.At([]string{"other", "actual-key"})
			ok = o.Kind == "derived" && o.Node.Raw() == "*k" && o.Key.Raw() == "*k"
		}
		check("mapping-key-value-"+tc[0], ok)
	}
	checkReject := func(name, text string) {
		res, err := proj(text, opts)
		f, typed := err.(*yamlvalue.Error)
		check(name, typed && f.Code == "YAML_PROJECTION_INCOMPLETE" && res.Value == nil)
	}
	for _, key := range []string{"y", "Y", "yes", "Yes", "YES", "n", "N", "no", "No", "NO", "on", "On", "ON", "off", "Off", "OFF", "true", "True", "TRUE", "false", "False", "FALSE", "null", "Null", "NULL", "~", "42", "0x20", ".nan", "! on", "!!bool true", "!custom actual-key"} {
		checkReject("mapping-key-reject-"+key, key+": value\n")
	}
	for _, tc := range [][2]string{{"mixed-quote", "actual-key: first\n\"actual-key\": second\n"}, {"binary", "actual-key: first\n!!binary YWN0dWFsLWtleQ==: second\n"}, {"alias", "? &k actual-key\n: first\n? *k\n: second\n"}} {
		checkReject("mapping-key-duplicate-"+tc[0], tc[1])
	}
	const records, row = 500, "- {name: example, source: input, metadata: label, enabled: true, count: 2}\n"
	kSnap := snap(strings.Repeat(row, records))
	kView, kErr := yamlview.Parse(ctx, kSnap)
	kOK := kErr == nil && len(kView.Documents()) == 1 && kView.Documents()[0].Complete()
	if check("mapping-key-allocation-input", kOK); kOK {
		var res yamlvalue.Result
		var perr error
		allocated := measureAlloc(func() { res, perr = yamlvalue.Project(ctx, kSnap, kView.Documents()[0], opts) })
		rows, ok := res.Value.([]any)
		ok = ok && perr == nil && len(rows) == records && res.Origin == nil
		for _, r := range rows {
			m, isMap := r.(map[string]any)
			ok = ok && isMap && len(m) == 5 && m["name"] == "example" && m["source"] == "input" && m["metadata"] == "label" && m["enabled"] == true && m["count"] == json.Number("2")
		}
		chk(kv{"mapping-key-allocation-values", ok}, kv{"mapping-key-allocation-budget", allocated < 12*1024*1024})
		fmt.Fprintf(os.Stderr, "ordinary mapping projection: %d allocated bytes for %d records\n", allocated, records)
	}
}
func schemaQueryCases() {
	comp := func(raw string) *jsonschema.Schema {
		var val any
		c := jsonschema.NewCompiler()
		if json.Unmarshal([]byte(raw), &val) != nil || c.AddResource("urn:toolkit:delivery-policy", val) != nil {
			panic("invalid schema fixture")
		}
		if s, err := c.Compile("urn:toolkit:delivery-policy"); err != nil {
			panic(err)
		} else {
			return s
		}
	}
	ctx, lim := context.Background(), schemaquery.Limits{}
	root := comp(`{"$schema":"https://json-schema.org/draft/2020-12/schema","type":"object","properties":{"apiVersion":{"const":"delivery.example.test/v1"},"kind":{"const":"DeliveryPolicy"},"spec":{"$ref":"#/$defs/policy"},"payload":{"type":"object","x-kubernetes-preserve-unknown-fields":true,"properties":{"enabled":{"type":"boolean"}}},"tuple":{"type":"array","prefixItems":[{"enum":["header"]}],"items":{"enum":["tail"]}},"channel":{"allOf":[{"enum":["stable","unsafe","alpha"]},{"pattern":"^(stable|alpha)$"}]},"count":{"allOf":[{"type":"number"},{"type":"integer"}]}},"$defs":{"policy":{"oneOf":[{"type":"object","properties":{"mode":{"const":"http"},"endpoint":{"type":"string"},"scheme":{"enum":["http","https"]}},"required":["mode","endpoint"],"additionalProperties":false},{"type":"object","properties":{"mode":{"const":"queue"},"queueName":{"type":"string"},"scheme":{"enum":["amqp"]}},"required":["mode","queueName"],"additionalProperties":false}]}}}`)
	dup := comp(`{"type":"object","oneOf":[{"properties":{"value":{"enum":["same"]}}},{"properties":{"value":{"enum":["same"]}}}]}`)
	branches := comp(`{"anyOf":[{"type":"object","properties":{"left":{"type":"string"}},"additionalProperties":false},{"type":"object","properties":{"right":{"type":"string"}},"additionalProperties":false}]}`)
	cond := comp(`{"type":"object","properties":{"mode":{"enum":["on","off"]}},"if":{"properties":{"mode":{"const":"on"}}},"then":{"properties":{"extra":{"type":"string"}}}}`)
	neg := comp(`{"type":"object","properties":{"name":{"type":"string"},"options":{"type":"object","properties":{"left":{"type":"integer"},"right":{"type":"integer"}},"additionalProperties":false,"allOf":[{"not":{"required":["left","right"]}}]}},"additionalProperties":false}`)
	legacy := comp(`{"$schema":"http://json-schema.org/draft-07/schema#","type":"array","items":[{"enum":["first"]}],"additionalItems":{"enum":["rest"]}}`)
	valEq := func(s *jsonschema.Schema, p []string, v any, want []any) bool {
		got, err := schemaquery.Values(ctx, s, p, v, lim)
		return err == nil && ((len(got) == 0 && len(want) == 0) || reflect.DeepEqual(got, want))
	}
	lkErr := func(c context.Context, s *jsonschema.Schema, p []string, v any, l schemaquery.Limits, want error, empty bool) bool {
		r, e := schemaquery.Lookup(c, s, p, v, l)
		return errors.Is(e, want) && !r.Complete && (!empty || len(r.Nodes) == 0)
	}
	value := map[string]any{"apiVersion": "delivery.example.test/v1", "kind": "DeliveryPolicy", "spec": map[string]any{"mode": "http", "endpoint": 12}}
	q, err := schemaquery.Lookup(ctx, root, []string{"spec"}, value, lim)
	names := map[string]bool{}
	for _, s := range q.Nodes {
		for n := range s.Properties {
			names[n] = true
		}
	}
	aQ, eQ := schemaquery.AllowsKey(ctx, root, []string{"spec", "queueName"}, value, lim)
	value["spec"].(map[string]any)["scheme"] = "unfinished"
	kind, eKind := schemaquery.Type(ctx, root, []string{"count"}, value, lim)
	aOpen, eOpen := schemaquery.AllowsKey(ctx, root, []string{"payload", "unknown"}, value, lim)
	qAmb, eAmb := schemaquery.Lookup(ctx, root, []string{"spec"}, map[string]any{"spec": map[string]any{}}, lim)
	before := append([]*jsonschema.Schema(nil), branches.AnyOf...)
	s1, es1 := schemaquery.SelectShapes(ctx, branches.AnyOf, map[string]any{"left": nil}, []string{"unknown"}, lim)
	s2, es2 := schemaquery.SelectShapes(ctx, branches.AnyOf, map[string]any{"left": nil}, []string{"left"}, lim)
	s3, es3 := schemaquery.SelectShapes(ctx, branches.AnyOf, map[string]any{"neither": nil}, nil, lim)
	sCond, esCond := schemaquery.SelectShapes(ctx, []*jsonschema.Schema{cond}, map[string]any{}, nil, lim)
	conflict := map[string]any{"name": "policy", "options": map[string]any{"left": 1, "right": 2}}
	sNeg, esNeg := schemaquery.SelectShapes(ctx, []*jsonschema.Schema{neg}, conflict, []string{"name"}, lim)
	vOrd, eOrd := schemaquery.Values(ctx, root, []string{"channel"}, nil, lim)
	ordered := make([]string, len(vOrd))
	for i, v := range vOrd {
		ordered[i] = v.(string)
	}
	tv := map[string]any{"tuple": []any{"bad", "bad"}}
	chk(kv{"schemaquery-non-argo-ref-and-finite-sibling", err == nil && q.Complete && names["endpoint"] && names["scheme"] && !names["queueName"]}, kv{"schemaquery-ordinary-invalid-sibling-keeps-candidates", err == nil && len(names) == 3}, kv{"schemaquery-enclosing-closure", eQ == nil && !aQ}, kv{"schemaquery-active-value-excluded", valEq(root, []string{"spec", "scheme"}, value, []any{"http", "https"})}, kv{"schemaquery-leaf-validation", valEq(root, []string{"channel"}, value, []any{"alpha", "stable"})}, kv{"schemaquery-type-intersection", eKind == nil && kind == "integer"}, kv{"schemaquery-preserved-open-object", eOpen == nil && aOpen}, kv{"schemaquery-prefix-and-tail-items", valEq(root, []string{"tuple", "0"}, tv, []any{"header"}) && valEq(root, []string{"tuple", "1"}, tv, []any{"tail"})}, kv{"schemaquery-oneof-cardinality", valEq(dup, []string{"value"}, map[string]any{"value": "broken"}, nil)}, kv{"schemaquery-incomplete-input-ambiguous", eAmb == nil && qAmb.Complete && qAmb.Ambiguous}, kv{"schemaquery-budget-not-empty-success", lkErr(ctx, root, []string{"spec", "scheme"}, value, schemaquery.Limits{Work: 1}, schemaquery.ErrBudget, true)}, kv{"schemaquery-cancellation-not-empty-success", lkErr(canceledCtx(), root, nil, value, lim, context.Canceled, true)}, kv{"schemaquery-depth-not-empty-success", lkErr(ctx, root, []string{"spec", "scheme"}, value, schemaquery.Limits{Depth: 1}, schemaquery.ErrBudget, false)}, kv{"schemaquery-shape-selection-is-immutable", es1 == nil && len(s1) == 1 && s1[0] == before[0] && reflect.DeepEqual(branches.AnyOf, before)}, kv{"schemaquery-shape-excludes-active-field", es2 == nil && len(s2) == 2}, kv{"schemaquery-empty-selection-is-caller-policy", es3 == nil && len(s3) == 0}, kv{"schemaquery-unsupported-is-explicit", lkErr(ctx, cond, nil, map[string]any{}, lim, schemaquery.ErrUnsupported, true)}, kv{"schemaquery-conditional-shape-remains-unsupported", errors.Is(esCond, schemaquery.ErrUnsupported) && len(sCond) == 0}, kv{"schemaquery-shape-ignores-unrelated-negative-assertion", esNeg == nil && len(sNeg) == 1 && sNeg[0] == neg}, kv{"schemaquery-negative-assertion-still-validates", neg.Validate(conflict) != nil}, kv{"schemaquery-active-negative-assertion-remains-unsupported", lkErr(ctx, neg, []string{"options", "left"}, conflict, lim, schemaquery.ErrUnsupported, true)}, kv{"schemaquery-legacy-tuple", valEq(legacy, []string{"0"}, []any{"bad", "bad"}, []any{"first"}) && valEq(legacy, []string{"1"}, []any{"bad", "bad"}, []any{"rest"})}, kv{"schemaquery-stable-order", eOrd == nil && sort.StringsAreSorted(ordered) && strings.Join(ordered, ",") == "alpha,stable"})
}
