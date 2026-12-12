package tla_test

import (
	"context"
	"encoding/json"
	"math/rand/v2"
	"os"
	"path/filepath"
	"testing"
	"time"

	tla "github.com/lazysnail1024/k8s-crd-toolkit/formal/tla"
	"github.com/lazysnail1024/k8s-crd-toolkit/index"
	"github.com/lazysnail1024/k8s-crd-toolkit/source"
	"github.com/lazysnail1024/k8s-crd-toolkit/workspace"
)

func writeNDJSON(t *testing.T, records []map[string]any) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "trace.ndjson")
	f, err := os.Create(path)
	if err != nil {
		t.Fatalf("create trace file: %v", err)
	}
	defer f.Close()
	enc := json.NewEncoder(f)
	for i, rec := range records {
		if err := enc.Encode(rec); err != nil {
			t.Fatalf("encode trace step %d: %v", i, err)
		}
	}
	return path
}

func TestTraceConformanceIndex(t *testing.T) {
	tc := requireToolchain(t)

	idx, err := index.New(index.Limits{Files: 4, Symbols: 20, References: 20, Bytes: 4096})
	if err != nil {
		t.Fatalf("index.New: %v", err)
	}

	uris := []source.URI{"u1", "u2", "u3"}
	scopes := []index.Scope{"s1", "s2", "s3"}
	rng := rand.New(rand.NewPCG(42, 1001))

	type liveInfo struct {
		ticket   index.Ticket
		hasTick  bool
		scope    index.Scope
		rev      source.Revision
		hasEntry bool
	}
	tracked := map[source.URI]*liveInfo{
		"u1": {}, "u2": {}, "u3": {},
	}
	var allTickets []index.Ticket
	var trace []map[string]any

	globalGen := func() uint64 {
		_, _, st := idx.GetFile("__absent_probe__")
		return st.Generation
	}
	countFiles := func() int {
		n := 0
		for _, u := range uris {
			if _, ok, _ := idx.GetFile(u); ok {
				n++
			}
		}
		return n
	}
	scopePending := func(sc index.Scope) int {
		_, st := idx.Definitions(sc, "k1")
		return st.Pending
	}

	for step := range 120 {
		u := uris[rng.IntN(len(uris))]
		info := tracked[u]
		action := rng.IntN(4)
		switch action {
		case 0: // Begin (including cross-scope migration, abandoned intermediate scope, and stale rev)
			sc := scopes[rng.IntN(len(scopes))]
			rev := info.rev
			if rng.IntN(3) == 0 {
				rev++
			} else if rng.IntN(5) == 0 && rev > 0 {
				rev-- // intentionally trigger stale rev rejection
			}
			oldScopeLen := len(info.scope)
			tick, berr := idx.Begin(u, sc, rev)
			ok := berr == nil
			if ok {
				info.ticket = tick
				info.hasTick = true
				info.scope = sc
				info.rev = rev
				info.hasEntry = true
				allTickets = append(allTickets, tick)
			}
			trace = append(trace, map[string]any{
				"step":         step,
				"op":           "begin",
				"uri":          string(u),
				"scope":        string(sc),
				"rev":          int(rev),
				"uriLen":       len(u),
				"scopeLen":     len(sc),
				"oldScopeLen":  oldScopeLen,
				"ok":           ok,
				"gen":          int(globalGen()),
				"files":        countFiles(),
				"scopePending": scopePending(sc),
			})
		case 1: // Commit (valid or stale ticket, valid or empty facts)
			var tick index.Ticket
			if info.hasTick && rng.IntN(4) != 0 {
				tick = info.ticket
			} else if len(allTickets) > 0 {
				tick = allTickets[rng.IntN(len(allTickets))]
			}
			facts := index.Facts{
				Symbols: []index.Symbol{
					{ID: "id1", Key: "k1", Name: "n", Kind: "k", Span: source.Span{Start: 0, End: 1}, Selection: source.Span{Start: 0, End: 1}},
				},
				References:   []index.Reference{{Target: "k2", Span: source.Span{Start: 0, End: 1}}},
				Dependencies: []index.Key{"k2"},
			}
			if rng.IntN(3) == 0 {
				facts = index.Facts{}
			}
			chg, cerr := idx.Commit(tick, facts)
			ok := cerr == nil
			commitURI := u
			commitScope := info.scope
			if ok {
				// Find which URI owned tick (may differ if picked from allTickets)
				for _, cand := range uris {
					if tracked[cand].hasTick && tracked[cand].ticket == tick {
						commitURI = cand
						commitScope = tracked[cand].scope
						tracked[cand].hasTick = false
						break
					}
				}
			}
			symCount := len(facts.Symbols)
			useCount := len(facts.References) + len(facts.Dependencies)
			dataBytes := len(commitScope)
			for _, s := range facts.Symbols {
				dataBytes += len(s.ID) + len(s.Key) + len(s.Name) + len(s.Kind)
			}
			for _, r := range facts.References {
				dataBytes += len(r.Target)
			}
			for _, d := range facts.Dependencies {
				dataBytes += len(d)
			}
			gen := int(globalGen())
			if ok {
				gen = int(chg.Generation)
			}
			trace = append(trace, map[string]any{
				"step":         step,
				"op":           "commit",
				"uri":          string(commitURI),
				"ok":           ok,
				"symCount":     symCount,
				"useCount":     useCount,
				"dataBytes":    dataBytes,
				"gen":          gen,
				"files":        countFiles(),
				"scopePending": scopePending(commitScope),
			})
		case 2: // Reuse
			var tick index.Ticket
			if info.hasTick {
				tick = info.ticket
			} else if len(allTickets) > 0 {
				tick = allTickets[rng.IntN(len(allTickets))]
			}
			chg, rerr := idx.Reuse(tick)
			ok := rerr == nil
			reuseURI := u
			reuseScope := info.scope
			if ok {
				for _, cand := range uris {
					if tracked[cand].hasTick && tracked[cand].ticket == tick {
						reuseURI = cand
						reuseScope = tracked[cand].scope
						tracked[cand].hasTick = false
						break
					}
				}
			}
			gen := int(globalGen())
			if ok {
				gen = int(chg.Generation)
			}
			trace = append(trace, map[string]any{
				"step":         step,
				"op":           "reuse",
				"uri":          string(reuseURI),
				"ok":           ok,
				"gen":          gen,
				"files":        countFiles(),
				"scopePending": scopePending(reuseScope),
			})
		case 3: // Remove
			oldScopeLen := len(info.scope)
			chg, _ := idx.Remove(u)
			info.hasTick = false
			info.hasEntry = false
			info.scope = ""
			info.rev = 0
			trace = append(trace, map[string]any{
				"step":        step,
				"op":          "remove",
				"uri":         string(u),
				"uriLen":      len(u),
				"oldScopeLen": oldScopeLen,
				"ok":          true,
				"gen":         int(chg.Generation),
				"files":       countFiles(),
			})
		}
	}

	tracePath := writeNDJSON(t, trace)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	res, err := tc.RunTLC(ctx, "trace/IndexTraceValidate.tla", "trace/IndexTraceValidate.cfg", tla.TLCOptions{
		Workers: "2",
		Env:     []string{"TRACE_PATH=" + tracePath},
	})
	if err != nil {
		t.Fatalf("RunTLC IndexTraceValidate: %v", err)
	}
	if !res.Passed {
		t.Fatalf("Go index.Index trace diverged from TLA+ specification:\n%s", res.Output)
	}
	t.Logf("IndexTraceValidate conformed across %d real Go operations (%d TLC states)", len(trace), res.DistinctStates)
}

func TestTraceConformanceDocuments(t *testing.T) {
	tc := requireToolchain(t)

	docs, err := workspace.NewDocuments(workspace.DocumentLimits{
		Entries:   3,
		FileBytes: 16,
		OpenBytes: 24,
	})
	if err != nil {
		t.Fatalf("NewDocuments: %v", err)
	}

	uris := []source.URI{"u1", "u2", "u3"}
	rng := rand.New(rand.NewPCG(77, 2002))

	type rtInfo struct {
		uri    source.URI
		ticket workspace.ReadTicket
		rev    uint64
	}
	var readTickets []rtInfo
	var trace []map[string]any

	openCount := func() int {
		n := 0
		for _, u := range uris {
			if _, ok := docs.Snapshot(u); ok {
				n++
			}
		}
		return n
	}

	var nextReadRev uint64
	for step := range 120 {
		u := uris[rng.IntN(len(uris))]
		switch rng.IntN(7) {
		case 0: // Open
			texts := []string{"hello", "world!!", "0123456789abcdefX", string([]byte{0xff, 0xfe})}
			txt := texts[rng.IntN(len(texts))]
			snap, oerr := docs.Open(u, txt)
			ok := oerr == nil
			rev := 0
			if ok {
				rev = int(snap.Revision())
			}
			trace = append(trace, map[string]any{
				"step": step, "op": "open", "uri": string(u),
				"ok": ok, "rev": rev, "len": len(txt),
				"openBytes": docs.OpenBytes(), "openCount": openCount(),
			})
		case 1: // Change
			snap, isOpen := docs.Snapshot(u)
			baseRev := source.Revision(0)
			if isOpen {
				baseRev = snap.Revision()
			}
			if rng.IntN(4) == 0 {
				baseRev += 5 // stale base
			}
			newText := "ab"
			if rng.IntN(4) == 0 {
				newText = "0123456789abcdefghijk" // exceed FileBytes
			}
			changes := []source.Change{{Range: source.Span{Start: 0, End: 0}, Text: newText}}
			ns, cerr := docs.Change(u, baseRev, changes)
			ok := cerr == nil
			rev, length := 0, 0
			if ok {
				rev = int(ns.Revision())
				length = len(ns.Text())
			}
			trace = append(trace, map[string]any{
				"step": step, "op": "change", "uri": string(u),
				"ok": ok, "rev": rev, "len": length,
				"openBytes": docs.OpenBytes(), "openCount": openCount(),
			})
		case 2: // BeginRead
			rt, berr := docs.BeginRead(u)
			ok := berr == nil
			rev := 0
			if ok {
				nextReadRev++
				rev = int(nextReadRev)
				readTickets = append(readTickets, rtInfo{uri: u, ticket: rt, rev: nextReadRev})
			}
			trace = append(trace, map[string]any{
				"step": step, "op": "beginRead", "uri": string(u),
				"ok": ok, "rev": rev,
				"openBytes": docs.OpenBytes(), "openCount": openCount(),
			})
		case 3: // PublishRead
			var picked rtInfo
			if len(readTickets) > 0 {
				picked = readTickets[rng.IntN(len(readTickets))]
			} else {
				picked.uri = u
			}
			txt := "disk"
			if rng.IntN(4) == 0 {
				txt = "0123456789abcdefghijk" // exceed FileBytes -> ticket STILL consumed!
			}
			_, perr := docs.PublishRead(picked.ticket, txt)
			trace = append(trace, map[string]any{
				"step": step, "op": "publishRead", "uri": string(picked.uri),
				"ok": perr == nil, "rev": int(picked.rev),
				"openBytes": docs.OpenBytes(), "openCount": openCount(),
			})
		case 4: // DiscardRead
			var picked rtInfo
			if len(readTickets) > 0 {
				picked = readTickets[rng.IntN(len(readTickets))]
			} else {
				picked.uri = u
			}
			ok := docs.DiscardRead(picked.ticket)
			trace = append(trace, map[string]any{
				"step": step, "op": "discardRead", "uri": string(picked.uri),
				"ok": ok, "rev": int(picked.rev),
				"openBytes": docs.OpenBytes(), "openCount": openCount(),
			})
		case 5: // Invalidate
			docs.Invalidate(u)
			trace = append(trace, map[string]any{
				"step": step, "op": "invalidate", "uri": string(u),
				"ok": true,
				"openBytes": docs.OpenBytes(), "openCount": openCount(),
			})
		case 6: // Close
			ok := docs.Close(u)
			trace = append(trace, map[string]any{
				"step": step, "op": "close", "uri": string(u),
				"ok": ok,
				"openBytes": docs.OpenBytes(), "openCount": openCount(),
			})
		}
	}

	tracePath := writeNDJSON(t, trace)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	res, err := tc.RunTLC(ctx, "trace/DocumentsTraceValidate.tla", "trace/DocumentsTraceValidate.cfg", tla.TLCOptions{
		Workers: "2",
		Env:     []string{"TRACE_PATH=" + tracePath},
	})
	if err != nil {
		t.Fatalf("RunTLC DocumentsTraceValidate: %v", err)
	}
	if !res.Passed {
		t.Fatalf("Go workspace.Documents trace diverged from TLA+ specification:\n%s", res.Output)
	}
	t.Logf("DocumentsTraceValidate conformed across %d real Go operations (%d TLC states)", len(trace), res.DistinctStates)
}

func TestTraceConformanceWorkQueue(t *testing.T) {
	tc := requireToolchain(t)

	const readyCap = 2
	const outCap = 4
	wq, err := workspace.NewWorkQueue(readyCap, outCap)
	if err != nil {
		t.Fatalf("NewWorkQueue: %v", err)
	}

	uris := []source.URI{"u1", "u2", "u3", "u4", "u5"}
	prios := []workspace.Priority{workspace.Current, workspace.Related, workspace.Background}
	rng := rand.New(rand.NewPCG(99, 3003))

	type runRec struct {
		ticket workspace.WorkTicket
		run    int
	}
	var allRuns []runRec
	nextRun := 0
	trace := []map[string]any{
		{"step": 0, "op": "init", "readyCap": readyCap, "outCap": outCap},
	}

	for step := 1; step <= 140; step++ {
		switch rng.IntN(4) {
		case 0: // Put
			u := uris[rng.IntN(len(uris))]
			p := prios[rng.IntN(len(prios))]
			perr := wq.Put(workspace.Job{URI: u, Priority: p})
			trace = append(trace, map[string]any{
				"step": step, "op": "put", "uri": string(u), "prio": int(p),
				"ok": perr == nil, "len": wq.Len(), "backlog": wq.Backlog(),
			})
		case 1: // Pop
			tk, ok := wq.Pop()
			if ok {
				nextRun++
				allRuns = append(allRuns, runRec{ticket: tk, run: nextRun})
			}
			trace = append(trace, map[string]any{
				"step": step, "op": "pop", "uri": string(tk.URI), "prio": int(tk.Priority),
				"ok": ok, "len": wq.Len(), "backlog": wq.Backlog(),
			})
		case 2: // Complete (valid or stale)
			var picked runRec
			if len(allRuns) > 0 {
				picked = allRuns[rng.IntN(len(allRuns))]
			} else {
				picked.ticket.URI = "u1"
			}
			ok := wq.Complete(picked.ticket)
			trace = append(trace, map[string]any{
				"step": step, "op": "complete", "uri": string(picked.ticket.URI), "run": picked.run,
				"ok": ok, "len": wq.Len(), "backlog": wq.Backlog(),
			})
		case 3: // Remove
			u := uris[rng.IntN(len(uris))]
			wq.Remove(u)
			trace = append(trace, map[string]any{
				"step": step, "op": "remove", "uri": string(u),
				"ok": true, "len": wq.Len(), "backlog": wq.Backlog(),
			})
		}
	}

	tracePath := writeNDJSON(t, trace)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	res, err := tc.RunTLC(ctx, "trace/WorkQueueTraceValidate.tla", "trace/WorkQueueTraceValidate.cfg", tla.TLCOptions{
		Workers: "2",
		Env:     []string{"TRACE_PATH=" + tracePath},
	})
	if err != nil {
		t.Fatalf("RunTLC WorkQueueTraceValidate: %v", err)
	}
	if !res.Passed {
		t.Fatalf("Go workspace.WorkQueue trace diverged from TLA+ specification:\n%s", res.Output)
	}
	t.Logf("WorkQueueTraceValidate conformed across %d real Go operations (%d TLC states)", len(trace)-1, res.DistinctStates)
}
