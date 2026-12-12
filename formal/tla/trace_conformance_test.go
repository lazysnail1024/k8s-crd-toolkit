package tla_test

import (
	"context"
	"encoding/json"
	"errors"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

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

func cloneTrace(src []map[string]any) []map[string]any {
	out := make([]map[string]any, len(src))
	for i, rec := range src {
		b, err := json.Marshal(rec)
		if err != nil {
			panic(err)
		}
		var cp map[string]any
		if err := json.Unmarshal(b, &cp); err != nil {
			panic(err)
		}
		out[i] = cp
	}
	return out
}

func runTraceValidator(t *testing.T, tc tla.Toolchain, spec, cfg string, records []map[string]any) tla.TLCResult {
	t.Helper()
	tracePath := writeNDJSON(t, records)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	res, err := tc.RunTLC(ctx, spec, cfg, tla.TLCOptions{
		CheckDeadlock: true,
		Workers:       "2",
		Env:           []string{"TRACE_PATH=" + tracePath},
	})
	if err != nil {
		t.Fatalf("RunTLC %s: %v", spec, err)
	}
	return res
}

func assertTraceRejected(t *testing.T, tc tla.Toolchain, spec, cfg, label string, badTrace []map[string]any, wantInv string) {
	t.Helper()
	res := runTraceValidator(t, tc, spec, cfg, badTrace)
	if res.Passed {
		t.Fatalf("negative control %s: TLC unexpectedly PASSED on corrupted trace!\n%s", label, res.Output)
	}
	if wantInv != "" && res.ViolatedInvariant != wantInv {
		t.Fatalf("negative control %s: violated=%q, want %q\n%s", label, res.ViolatedInvariant, wantInv, res.Output)
	}
	t.Logf("negative control %s rejected as expected (violated=%q states=%d)", label, res.ViolatedInvariant, res.DistinctStates)
}

// ============================================================================
// Reflection helpers to inspect live runtime counters & ticket serials without
// mutating public library APIs.
// ============================================================================

func indexInternalCounters(idx *index.Index) (symbols, uses, strBytes int) {
	rv := reflect.ValueOf(idx).Elem()
	return int(rv.FieldByName("symbols").Int()),
		int(rv.FieldByName("uses").Int()),
		int(rv.FieldByName("strings").Int())
}

func indexTicketInfo(tk index.Ticket, owner *index.Index) (ownerTag, uri string, serial int) {
	rv := reflect.ValueOf(tk)
	ownerPtr := rv.FieldByName("owner").Pointer()
	wantPtr := reflect.ValueOf(owner).Elem().FieldByName("owner").Pointer()
	switch ownerPtr {
	case 0:
		ownerTag = "NIL"
	case wantPtr:
		ownerTag = "SELF"
	default:
		ownerTag = "FOREIGN"
	}
	return ownerTag, rv.FieldByName("uri").String(), int(rv.FieldByName("serial").Uint())
}

func documentsInternalSerial(docs *workspace.Documents) int {
	return int(reflect.ValueOf(docs).Elem().FieldByName("serial").Uint())
}

func readTicketInfo(rt workspace.ReadTicket, owner *workspace.Documents) (ownerTag, uri string, readRev int) {
	rv := reflect.ValueOf(rt)
	ownerPtr := rv.FieldByName("owner").Pointer()
	wantPtr := reflect.ValueOf(owner).Pointer()
	switch ownerPtr {
	case 0:
		ownerTag = "NIL"
	case wantPtr:
		ownerTag = "SELF"
	default:
		ownerTag = "FOREIGN"
	}
	return ownerTag, rv.FieldByName("uri").String(), int(rv.FieldByName("read").Uint())
}

func workTicketInfo(tk workspace.WorkTicket, owner *workspace.WorkQueue) (ownerTag string, run int) {
	rv := reflect.ValueOf(tk)
	ownerPtr := rv.FieldByName("owner").Pointer()
	wantPtr := reflect.ValueOf(owner).Pointer()
	switch ownerPtr {
	case 0:
		ownerTag = "NIL"
	case wantPtr:
		ownerTag = "SELF"
	default:
		ownerTag = "FOREIGN"
	}
	return ownerTag, int(rv.FieldByName("run").Uint())
}

// ============================================================================
// Index Trace Conformance (single-threaded + concurrent linearized + negatives)
// ============================================================================

func encodeIndexFacts(f index.Facts, valid bool) map[string]any {
	syms := make([]map[string]any, 0, len(f.Symbols))
	dataBytes := 0
	for _, s := range f.Symbols {
		syms = append(syms, map[string]any{
			"id":   string(s.ID),
			"key":  string(s.Key),
			"name": s.Name,
			"kind": s.Kind,
			"span": s.Span.Start,
		})
		dataBytes += len(s.ID) + len(s.Key) + len(s.Name) + len(s.Kind)
	}
	refs := make([]string, 0, len(f.References))
	for _, r := range f.References {
		refs = append(refs, string(r.Target))
		dataBytes += len(r.Target)
	}
	deps := make([]string, 0, len(f.Dependencies))
	for _, d := range f.Dependencies {
		deps = append(deps, string(d))
		dataBytes += len(d)
	}
	return map[string]any{
		"digest": int(f.SemanticDigest[0]),
		"syms":   syms,
		"refs":   refs,
		"deps":   deps,
		"bytes":  dataBytes,
		"valid":  valid,
	}
}

func classifyIndexErr(err error) string {
	if err == nil {
		return "NIL"
	}
	switch {
	case errors.Is(err, index.ErrStaleTicket):
		return "ErrStale"
	case errors.Is(err, index.ErrLimit):
		return "ErrLimit"
	case errors.Is(err, index.ErrNoPrevious):
		return "ErrNoPrevious"
	default:
		return "ErrInvalid"
	}
}

func uriSliceToStrings(in []source.URI) []string {
	out := make([]string, len(in))
	for i, u := range in {
		out[i] = string(u)
	}
	return out
}

type indexTraceHarness struct {
	idx         *index.Index
	foreignIdx  *index.Index
	foreignTick index.Ticket
	uris        []source.URI
	scopes      []index.Scope
	lim         index.Limits
	maxGen      int

	linMu      sync.Mutex
	revs       map[source.URI]source.Revision
	allTickets []index.Ticket
	trace      []map[string]any
	stepNum    int
}

func newIndexTraceHarness(t *testing.T, lim index.Limits) *indexTraceHarness {
	t.Helper()
	idx, err := index.New(lim)
	if err != nil {
		t.Fatalf("index.New: %v", err)
	}
	fIdx, err := index.New(index.Limits{Files: 2, Symbols: 4, References: 4, Bytes: 256})
	if err != nil {
		t.Fatalf("foreign index.New: %v", err)
	}
	fTick, err := fIdx.Begin("u1", "s1", 1)
	if err != nil {
		t.Fatalf("foreign Begin: %v", err)
	}
	uris := []source.URI{"u1", "u2", "u3", "u4"}
	scopes := []index.Scope{"s1", "s2", "s3"}
	uriLen := map[string]int{}
	uriStrs := make([]string, len(uris))
	for i, u := range uris {
		uriLen[string(u)] = len(u)
		uriStrs[i] = string(u)
	}
	scopeLen := map[string]int{}
	scopeStrs := make([]string, len(scopes))
	for i, sc := range scopes {
		scopeLen[string(sc)] = len(sc)
		scopeStrs[i] = string(sc)
	}
	h := &indexTraceHarness{
		idx:         idx,
		foreignIdx:  fIdx,
		foreignTick: fTick,
		uris:        uris,
		scopes:      scopes,
		lim:         lim,
		maxGen:      10000,
		revs:        map[source.URI]source.Revision{},
	}
	h.trace = append(h.trace, map[string]any{
		"step":       0,
		"op":         "init",
		"uris":       uriStrs,
		"scopes":     scopeStrs,
		"uriLen":     uriLen,
		"scopeLen":   scopeLen,
		"limFiles":   lim.Files,
		"limSymbols": lim.Symbols,
		"limRefs":    lim.References,
		"limBytes":   lim.Bytes,
		"maxGen":     h.maxGen,
	})
	return h
}

func (h *indexTraceHarness) globalGen() int {
	_, _, st := h.idx.GetFile("__absent_probe__")
	return int(st.Generation)
}

func (h *indexTraceHarness) countFiles() int {
	n := 0
	for _, u := range h.uris {
		if _, ok, _ := h.idx.GetFile(u); ok {
			n++
		}
	}
	return n
}

func (h *indexTraceHarness) scopePending(sc index.Scope) int {
	_, st := h.idx.Definitions(sc, "k1")
	return st.Pending
}

func (h *indexTraceHarness) doStep(rng *rand.Rand, workerID int) {
	u := h.uris[rng.IntN(len(h.uris))]
	sc := h.scopes[rng.IntN(len(h.scopes))]
	action := rng.IntN(4)

	// Prepare candidate facts outside the linearization lock.
	var facts index.Facts
	factsValid := true
	switch rng.IntN(6) {
	case 0:
		facts = index.Facts{}
	case 1:
		facts = index.Facts{
			Symbols:      []index.Symbol{{ID: "id1", Key: "k1", Name: "n", Kind: "k", Span: source.Span{Start: 0, End: 1}, Selection: source.Span{Start: 0, End: 1}}},
			References:   []index.Reference{{Target: "k2", Span: source.Span{Start: 0, End: 1}}},
			Dependencies: []index.Key{"k2"},
		}
	case 2:
		// Position-only shift of same symbol -> SemanticChanged = false when re-committed.
		facts = index.Facts{
			Symbols:      []index.Symbol{{ID: "id1", Key: "k1", Name: "n", Kind: "k", Span: source.Span{Start: 5, End: 6}, Selection: source.Span{Start: 5, End: 6}}},
			References:   []index.Reference{{Target: "k2", Span: source.Span{Start: 2, End: 3}}},
			Dependencies: []index.Key{"k2"},
		}
	case 3:
		// Digest shift + symbol k2 referencing k1 (triggers Affected propagation!).
		facts = index.Facts{
			SemanticDigest: [32]byte{1},
			Symbols:        []index.Symbol{{ID: "id2", Key: "k2", Name: "m", Kind: "k", Span: source.Span{Start: 0, End: 2}, Selection: source.Span{Start: 0, End: 2}}},
			References:     []index.Reference{{Target: "k1", Span: source.Span{Start: 0, End: 1}}},
			Dependencies:   []index.Key{"k1"},
		}
	case 4:
		// Exceeds tight Symbols/Bytes limit -> ErrLimit.
		facts = index.Facts{
			Symbols: []index.Symbol{
				{ID: "id1", Key: "k1", Name: strings.Repeat("x", 40), Kind: "k", Span: source.Span{Start: 0, End: 1}, Selection: source.Span{Start: 0, End: 1}},
				{ID: "id2", Key: "k2", Name: strings.Repeat("y", 40), Kind: "k", Span: source.Span{Start: 0, End: 1}, Selection: source.Span{Start: 0, End: 1}},
				{ID: "id3", Key: "k3", Name: strings.Repeat("z", 40), Kind: "k", Span: source.Span{Start: 0, End: 1}, Selection: source.Span{Start: 0, End: 1}},
			},
		}
	case 5:
		// Invalid facts (empty symbol key) -> ErrInvalid.
		facts = index.Facts{
			Symbols: []index.Symbol{{ID: "id1", Key: "", Name: "bad", Kind: "k", Span: source.Span{Start: 0, End: 1}, Selection: source.Span{Start: 0, End: 1}}},
		}
		factsValid = false
	}

	h.linMu.Lock()
	defer h.linMu.Unlock()
	h.stepNum++
	step := h.stepNum

	switch action {
	case 0: // Begin
		rev := h.revs[u]
		r := rng.IntN(5)
		if r == 0 {
			rev++
		} else if r == 1 && rev > 0 {
			rev-- // intentionally trigger ErrStale
		}
		tick, berr := h.idx.Begin(u, sc, rev)
		ok := berr == nil
		serial := 0
		if ok {
			h.revs[u] = rev
			h.allTickets = append(h.allTickets, tick)
			_, _, serial = indexTicketInfo(tick, h.idx)
		}
		syms, uses, strs := indexInternalCounters(h.idx)
		h.trace = append(h.trace, map[string]any{
			"step":         step,
			"worker":       workerID,
			"op":           "begin",
			"uri":          string(u),
			"scope":        string(sc),
			"rev":          int(rev),
			"ok":           ok,
			"errKind":      classifyIndexErr(berr),
			"serial":       serial,
			"gen":          h.globalGen(),
			"files":        h.countFiles(),
			"scopePending": h.scopePending(sc),
			"symbolsCount": syms,
			"usesCount":    uses,
			"stringsCount": strs,
		})
	case 1: // Commit
		var tick index.Ticket
		pick := rng.IntN(10)
		switch {
		case pick == 0:
			tick = h.foreignTick
		case pick == 1 || len(h.allTickets) == 0:
			tick = index.Ticket{}
		case pick < 7:
			// Bias toward most recent ticket to exercise rich commit sequences.
			tick = h.allTickets[len(h.allTickets)-1]
		default:
			tick = h.allTickets[rng.IntN(len(h.allTickets))]
		}
		tOwner, tURI, tSerial := indexTicketInfo(tick, h.idx)
		chg, cerr := h.idx.Commit(tick, facts)
		ok := cerr == nil
		syms, uses, strs := indexInternalCounters(h.idx)
		gen := h.globalGen()
		scPend := 0
		if ok {
			gen = int(chg.Generation)
			if f, exists, _ := h.idx.GetFile(source.URI(tURI)); exists {
				scPend = h.scopePending(f.Scope)
			}
		}
		h.trace = append(h.trace, map[string]any{
			"step":            step,
			"worker":          workerID,
			"op":              "commit",
			"ticketOwner":     tOwner,
			"ticketUri":       tURI,
			"ticketSerial":    tSerial,
			"facts":           encodeIndexFacts(facts, factsValid),
			"ok":              ok,
			"errKind":         classifyIndexErr(cerr),
			"gen":             gen,
			"files":           h.countFiles(),
			"scopePending":    scPend,
			"symbolsCount":    syms,
			"usesCount":       uses,
			"stringsCount":    strs,
			"semanticChanged": chg.SemanticChanged,
			"affected":        uriSliceToStrings(chg.Affected),
		})
	case 2: // Reuse
		var tick index.Ticket
		pick := rng.IntN(8)
		switch {
		case pick == 0:
			tick = h.foreignTick
		case pick == 1 || len(h.allTickets) == 0:
			tick = index.Ticket{}
		case pick < 6:
			tick = h.allTickets[len(h.allTickets)-1]
		default:
			tick = h.allTickets[rng.IntN(len(h.allTickets))]
		}
		tOwner, tURI, tSerial := indexTicketInfo(tick, h.idx)
		chg, rerr := h.idx.Reuse(tick)
		ok := rerr == nil
		syms, uses, strs := indexInternalCounters(h.idx)
		gen := h.globalGen()
		scPend := 0
		if ok {
			gen = int(chg.Generation)
			if f, exists, _ := h.idx.GetFile(source.URI(tURI)); exists {
				scPend = h.scopePending(f.Scope)
			}
		}
		h.trace = append(h.trace, map[string]any{
			"step":            step,
			"worker":          workerID,
			"op":              "reuse",
			"ticketOwner":     tOwner,
			"ticketUri":       tURI,
			"ticketSerial":    tSerial,
			"ok":              ok,
			"errKind":         classifyIndexErr(rerr),
			"gen":             gen,
			"files":           h.countFiles(),
			"scopePending":    scPend,
			"symbolsCount":    syms,
			"usesCount":       uses,
			"stringsCount":    strs,
			"semanticChanged": chg.SemanticChanged,
			"affected":        uriSliceToStrings(chg.Affected),
		})
	case 3: // Remove
		chg, rerr := h.idx.Remove(u)
		ok := rerr == nil
		if ok {
			h.revs[u] = 0
		}
		syms, uses, strs := indexInternalCounters(h.idx)
		h.trace = append(h.trace, map[string]any{
			"step":            step,
			"worker":          workerID,
			"op":              "remove",
			"uri":             string(u),
			"ok":              ok,
			"errKind":         classifyIndexErr(rerr),
			"gen":             int(chg.Generation),
			"files":           h.countFiles(),
			"symbolsCount":    syms,
			"usesCount":       uses,
			"stringsCount":    strs,
			"semanticChanged": chg.SemanticChanged,
			"affected":        uriSliceToStrings(chg.Affected),
		})
	}
}

func TestTraceConformanceIndex(t *testing.T) {
	tc := requireToolchain(t)
	lim := index.Limits{Files: 3, Symbols: 6, References: 8, Bytes: 96}

	var goodTrace []map[string]any
	t.Run("single_threaded", func(t *testing.T) {
		h := newIndexTraceHarness(t, lim)
		rng := rand.New(rand.NewPCG(42, 1001))
		for range 140 {
			h.doStep(rng, 0)
		}
		goodTrace = h.trace
		res := runTraceValidator(t, tc, "trace/IndexTraceValidate.tla", "trace/IndexTraceValidate.cfg", h.trace)
		if !res.Passed {
			t.Fatalf("Go index.Index single-threaded trace diverged from TLA+ IndexLifecycle:\n%s", res.Output)
		}
		t.Logf("IndexTraceValidate single_threaded conformed across %d ops (%d TLC states)", len(h.trace)-1, res.DistinctStates)
	})

	t.Run("concurrent_linearized", func(t *testing.T) {
		h := newIndexTraceHarness(t, lim)
		stopReads := make(chan struct{})
		var readerWG sync.WaitGroup
		readerWG.Add(1)
		go func() {
			defer readerWG.Done()
			for {
				select {
				case <-stopReads:
					return
				default:
					_, _, _ = h.idx.GetFile("u1")
					_, _ = h.idx.Definitions("s1", "k1")
					_, _ = h.idx.Dependents("s1", "k1")
				}
			}
		}()

		var wg sync.WaitGroup
		for wid := range 4 {
			wg.Add(1)
			go func(id int) {
				defer wg.Done()
				rng := rand.New(rand.NewPCG(uint64(100+id), uint64(5001+id)))
				for range 40 {
					h.doStep(rng, id)
				}
			}(wid)
		}
		wg.Wait()
		close(stopReads)
		readerWG.Wait()

		res := runTraceValidator(t, tc, "trace/IndexTraceValidate.tla", "trace/IndexTraceValidate.cfg", h.trace)
		if !res.Passed {
			t.Fatalf("Go index.Index concurrent trace diverged from TLA+ IndexLifecycle:\n%s", res.Output)
		}
		t.Logf("IndexTraceValidate concurrent_linearized (4 workers) conformed across %d ops (%d TLC states)", len(h.trace)-1, res.DistinctStates)
	})

	t.Run("negative_control/flip_begin_ok_false", func(t *testing.T) {
		bad := cloneTrace(goodTrace)
		mutated := false
		for _, rec := range bad {
			if rec["op"] == "begin" && rec["ok"] == true {
				rec["ok"] = false
				rec["errKind"] = "ErrStale"
				mutated = true
			}
		}
		if !mutated {
			t.Fatal("failed to find successful begin event to corrupt")
		}
		assertTraceRejected(t, tc, "trace/IndexTraceValidate.tla", "trace/IndexTraceValidate.cfg",
			"index/flip_begin_ok_false", bad, "TraceConformsInv")
	})

	t.Run("negative_control/forge_stale_ticket_commit_ok", func(t *testing.T) {
		bad := cloneTrace(goodTrace)
		mutated := false
		for _, rec := range bad {
			if rec["op"] == "commit" && rec["ok"] == false && rec["errKind"] == "ErrStale" {
				rec["ok"] = true
				rec["errKind"] = "NIL"
				mutated = true
				break
			}
		}
		if !mutated {
			t.Fatal("failed to find ErrStale commit event to corrupt")
		}
		assertTraceRejected(t, tc, "trace/IndexTraceValidate.tla", "trace/IndexTraceValidate.cfg",
			"index/forge_stale_ticket_commit_ok", bad, "TraceConformsInv")
	})

	t.Run("negative_control/corrupt_strings_count", func(t *testing.T) {
		bad := cloneTrace(goodTrace)
		mutated := false
		for _, rec := range bad {
			if rec["op"] == "commit" && rec["ok"] == true {
				rec["stringsCount"] = int(rec["stringsCount"].(float64)) + 1
				mutated = true
				break
			}
		}
		if !mutated {
			t.Fatal("failed to find successful commit event to corrupt stringsCount")
		}
		assertTraceRejected(t, tc, "trace/IndexTraceValidate.tla", "trace/IndexTraceValidate.cfg",
			"index/corrupt_strings_count", bad, "TraceConformsInv")
	})

	t.Run("negative_control/omit_removed_uri_from_affected", func(t *testing.T) {
		bad := cloneTrace(goodTrace)
		mutated := false
		for _, rec := range bad {
			if rec["op"] == "remove" {
				aff, _ := rec["affected"].([]any)
				if len(aff) > 0 {
					rec["affected"] = []string{}
					mutated = true
					break
				}
			}
		}
		if !mutated {
			t.Fatal("failed to find non-empty remove event to corrupt affected")
		}
		assertTraceRejected(t, tc, "trace/IndexTraceValidate.tla", "trace/IndexTraceValidate.cfg",
			"index/omit_removed_uri_from_affected", bad, "TraceConformsInv")
	})
}

// ============================================================================
// Documents Trace Conformance (single-threaded + concurrent + negatives)
// ============================================================================

func classifyDocumentsErr(err error) string {
	if err == nil {
		return "NIL"
	}
	switch {
	case errors.Is(err, workspace.ErrLimit):
		return "ErrLimit"
	case errors.Is(err, workspace.ErrOverlay):
		return "ErrOverlay"
	case errors.Is(err, workspace.ErrStale):
		return "ErrStale"
	case strings.Contains(err.Error(), "invalid change range"):
		return "ErrInvalidRange"
	default:
		return "ErrUTF8"
	}
}

type docsTraceHarness struct {
	docs        *workspace.Documents
	foreignDocs *workspace.Documents
	foreignRT   workspace.ReadTicket
	uris        []source.URI
	lim         workspace.DocumentLimits
	maxSerial   int

	linMu       sync.Mutex
	readTickets []workspace.ReadTicket
	trace       []map[string]any
	stepNum     int
}

func newDocsTraceHarness(t *testing.T, lim workspace.DocumentLimits) *docsTraceHarness {
	t.Helper()
	docs, err := workspace.NewDocuments(lim)
	if err != nil {
		t.Fatalf("NewDocuments: %v", err)
	}
	fDocs, err := workspace.NewDocuments(lim)
	if err != nil {
		t.Fatalf("foreign NewDocuments: %v", err)
	}
	fRT, err := fDocs.BeginRead("u1")
	if err != nil {
		t.Fatalf("foreign BeginRead: %v", err)
	}
	uris := []source.URI{"u1", "u2", "u3", "u4"}
	uriStrs := make([]string, len(uris))
	for i, u := range uris {
		uriStrs[i] = string(u)
	}
	h := &docsTraceHarness{
		docs:        docs,
		foreignDocs: fDocs,
		foreignRT:   fRT,
		uris:        uris,
		lim:         lim,
		maxSerial:   10000,
	}
	h.trace = append(h.trace, map[string]any{
		"step":         0,
		"op":           "init",
		"uris":         uriStrs,
		"limEntries":   lim.Entries,
		"limFileBytes": lim.FileBytes,
		"limOpenBytes": lim.OpenBytes,
		"maxSerial":    h.maxSerial,
	})
	return h
}

func (h *docsTraceHarness) openCount() int {
	n := 0
	for _, u := range h.uris {
		if _, ok := h.docs.Snapshot(u); ok {
			n++
		}
	}
	return n
}

func (h *docsTraceHarness) doStep(rng *rand.Rand, workerID int) {
	u := h.uris[rng.IntN(len(h.uris))]
	op := rng.IntN(7)

	h.linMu.Lock()
	defer h.linMu.Unlock()
	h.stepNum++
	step := h.stepNum

	switch op {
	case 0: // Open
		texts := []string{"hello", "world!!", "0123456789abcdefX", string([]byte{0xff, 0xfe}), ""}
		txt := texts[rng.IntN(len(texts))]
		snap, oerr := h.docs.Open(u, txt)
		ok := oerr == nil
		rev := 0
		if ok {
			rev = int(snap.Revision())
		}
		h.trace = append(h.trace, map[string]any{
			"step":      step,
			"worker":    workerID,
			"op":        "open",
			"uri":       string(u),
			"len":       len(txt),
			"utf8":      utf8.ValidString(txt),
			"ok":        ok,
			"errKind":   classifyDocumentsErr(oerr),
			"rev":       rev,
			"serial":    documentsInternalSerial(h.docs),
			"openBytes": h.docs.OpenBytes(),
			"openCount": h.openCount(),
		})
	case 1: // Change
		snap, isOpen := h.docs.Snapshot(u)
		baseRev := source.Revision(0)
		curLen := 0
		if isOpen {
			baseRev = snap.Revision()
			curLen = len(snap.Text())
		}
		if rng.IntN(4) == 0 {
			baseRev += 5 // intentionally stale base
		}
		var changes []source.Change
		var chRecords []map[string]any
		switch rng.IntN(5) {
		case 0: // Valid small insert at 0
			changes = []source.Change{{Range: source.Span{Start: 0, End: 0}, Text: "ab"}}
			chRecords = []map[string]any{{"del": 0, "ins": 2, "validRange": true, "utf8": true}}
		case 1: // Exceed FileBytes
			ins := "0123456789abcdefghijk"
			changes = []source.Change{{Range: source.Span{Start: 0, End: 0}, Text: ins}}
			chRecords = []map[string]any{{"del": 0, "ins": len(ins), "validRange": true, "utf8": true}}
		case 2: // Invalid UTF-8
			bad := string([]byte{0xff})
			changes = []source.Change{{Range: source.Span{Start: 0, End: 0}, Text: bad}}
			chRecords = []map[string]any{{"del": 0, "ins": len(bad), "validRange": true, "utf8": false}}
		case 3: // Out-of-bounds range
			changes = []source.Change{{Range: source.Span{Start: 0, End: curLen + 5}, Text: "x"}}
			chRecords = []map[string]any{{"del": curLen + 5, "ins": 1, "validRange": false, "utf8": true}}
		case 4: // Replace entire text with "xy"
			changes = []source.Change{{Range: source.Span{Start: 0, End: curLen}, Text: "xy"}}
			chRecords = []map[string]any{{"del": curLen, "ins": 2, "validRange": true, "utf8": true}}
		}
		ns, cerr := h.docs.Change(u, baseRev, changes)
		ok := cerr == nil
		rev, length := 0, 0
		if ok {
			rev = int(ns.Revision())
			length = len(ns.Text())
		}
		h.trace = append(h.trace, map[string]any{
			"step":      step,
			"worker":    workerID,
			"op":        "change",
			"uri":       string(u),
			"baseRev":   int(baseRev),
			"changes":   chRecords,
			"ok":        ok,
			"errKind":   classifyDocumentsErr(cerr),
			"rev":       rev,
			"len":       length,
			"serial":    documentsInternalSerial(h.docs),
			"openBytes": h.docs.OpenBytes(),
			"openCount": h.openCount(),
		})
	case 2: // BeginRead
		rt, berr := h.docs.BeginRead(u)
		ok := berr == nil
		rev := 0
		if ok {
			h.readTickets = append(h.readTickets, rt)
			_, _, rev = readTicketInfo(rt, h.docs)
		}
		h.trace = append(h.trace, map[string]any{
			"step":      step,
			"worker":    workerID,
			"op":        "beginRead",
			"uri":       string(u),
			"ok":        ok,
			"errKind":   classifyDocumentsErr(berr),
			"rev":       rev,
			"serial":    documentsInternalSerial(h.docs),
			"openBytes": h.docs.OpenBytes(),
			"openCount": h.openCount(),
		})
	case 3: // PublishRead
		var rt workspace.ReadTicket
		pick := rng.IntN(10)
		switch {
		case pick == 0:
			rt = h.foreignRT
		case pick == 1 || len(h.readTickets) == 0:
			rt = workspace.ReadTicket{}
		case pick < 7:
			rt = h.readTickets[len(h.readTickets)-1]
		default:
			rt = h.readTickets[rng.IntN(len(h.readTickets))]
		}
		tOwner, tURI, tRev := readTicketInfo(rt, h.docs)
		if tURI == "" {
			tURI = string(u)
		}
		texts := []string{"disk", "0123456789abcdefghijk", string([]byte{0xff, 0xfe}), "ok"}
		txt := texts[rng.IntN(len(texts))]
		snap, perr := h.docs.PublishRead(rt, txt)
		ok := perr == nil
		pubRev := 0
		if ok {
			pubRev = int(snap.Revision())
		}
		h.trace = append(h.trace, map[string]any{
			"step":        step,
			"worker":      workerID,
			"op":          "publishRead",
			"ticketOwner": tOwner,
			"uri":         tURI,
			"rev":         tRev,
			"len":         len(txt),
			"utf8":        utf8.ValidString(txt),
			"ok":          ok,
			"errKind":     classifyDocumentsErr(perr),
			"pubRev":      pubRev,
			"serial":      documentsInternalSerial(h.docs),
			"openBytes":   h.docs.OpenBytes(),
			"openCount":   h.openCount(),
		})
	case 4: // DiscardRead
		var rt workspace.ReadTicket
		pick := rng.IntN(8)
		switch {
		case pick == 0:
			rt = h.foreignRT
		case pick == 1 || len(h.readTickets) == 0:
			rt = workspace.ReadTicket{}
		default:
			rt = h.readTickets[rng.IntN(len(h.readTickets))]
		}
		tOwner, tURI, tRev := readTicketInfo(rt, h.docs)
		if tURI == "" {
			tURI = string(u)
		}
		ok := h.docs.DiscardRead(rt)
		h.trace = append(h.trace, map[string]any{
			"step":        step,
			"worker":      workerID,
			"op":          "discardRead",
			"ticketOwner": tOwner,
			"uri":         tURI,
			"rev":         tRev,
			"ok":          ok,
			"serial":      documentsInternalSerial(h.docs),
			"openBytes":   h.docs.OpenBytes(),
			"openCount":   h.openCount(),
		})
	case 5: // Invalidate
		h.docs.Invalidate(u)
		h.trace = append(h.trace, map[string]any{
			"step":      step,
			"worker":    workerID,
			"op":        "invalidate",
			"uri":       string(u),
			"ok":        true,
			"serial":    documentsInternalSerial(h.docs),
			"openBytes": h.docs.OpenBytes(),
			"openCount": h.openCount(),
		})
	case 6: // Close
		ok := h.docs.Close(u)
		h.trace = append(h.trace, map[string]any{
			"step":      step,
			"worker":    workerID,
			"op":        "close",
			"uri":       string(u),
			"ok":        ok,
			"serial":    documentsInternalSerial(h.docs),
			"openBytes": h.docs.OpenBytes(),
			"openCount": h.openCount(),
		})
	}
}

func TestTraceConformanceDocuments(t *testing.T) {
	tc := requireToolchain(t)
	lim := workspace.DocumentLimits{Entries: 3, FileBytes: 16, OpenBytes: 24}

	var goodTrace []map[string]any
	t.Run("single_threaded", func(t *testing.T) {
		h := newDocsTraceHarness(t, lim)
		rng := rand.New(rand.NewPCG(77, 2002))
		for range 140 {
			h.doStep(rng, 0)
		}
		goodTrace = h.trace
		res := runTraceValidator(t, tc, "trace/DocumentsTraceValidate.tla", "trace/DocumentsTraceValidate.cfg", h.trace)
		if !res.Passed {
			t.Fatalf("Go workspace.Documents single-threaded trace diverged from TLA+ WorkspaceDocuments:\n%s", res.Output)
		}
		t.Logf("DocumentsTraceValidate single_threaded conformed across %d ops (%d TLC states)", len(h.trace)-1, res.DistinctStates)
	})

	t.Run("concurrent_linearized", func(t *testing.T) {
		h := newDocsTraceHarness(t, lim)
		stopReads := make(chan struct{})
		var readerWG sync.WaitGroup
		readerWG.Add(1)
		go func() {
			defer readerWG.Done()
			for {
				select {
				case <-stopReads:
					return
				default:
					_, _ = h.docs.Snapshot("u1")
					_ = h.docs.OpenBytes()
				}
			}
		}()

		var wg sync.WaitGroup
		for wid := range 4 {
			wg.Add(1)
			go func(id int) {
				defer wg.Done()
				rng := rand.New(rand.NewPCG(uint64(200+id), uint64(6001+id)))
				for range 40 {
					h.doStep(rng, id)
				}
			}(wid)
		}
		wg.Wait()
		close(stopReads)
		readerWG.Wait()

		res := runTraceValidator(t, tc, "trace/DocumentsTraceValidate.tla", "trace/DocumentsTraceValidate.cfg", h.trace)
		if !res.Passed {
			t.Fatalf("Go workspace.Documents concurrent trace diverged from TLA+ WorkspaceDocuments:\n%s", res.Output)
		}
		t.Logf("DocumentsTraceValidate concurrent_linearized (4 workers) conformed across %d ops (%d TLC states)", len(h.trace)-1, res.DistinctStates)
	})

	t.Run("negative_control/flip_open_ok_false", func(t *testing.T) {
		bad := cloneTrace(goodTrace)
		mutated := false
		for _, rec := range bad {
			if rec["op"] == "open" && rec["ok"] == true {
				rec["ok"] = false
				rec["errKind"] = "ErrLimit"
				mutated = true
			}
		}
		if !mutated {
			t.Fatal("failed to find successful open event to corrupt")
		}
		assertTraceRejected(t, tc, "trace/DocumentsTraceValidate.tla", "trace/DocumentsTraceValidate.cfg",
			"documents/flip_open_ok_false", bad, "TraceConformsInv")
	})

	t.Run("negative_control/forge_publish_read_ok_on_errlimit", func(t *testing.T) {
		// Construct a focused valid trace where PublishRead hits ErrLimit, then forge ok=true.
		h := newDocsTraceHarness(t, lim)
		rt, err := h.docs.BeginRead("u1")
		if err != nil {
			t.Fatalf("BeginRead: %v", err)
		}
		tOwner, tURI, tRev := readTicketInfo(rt, h.docs)
		h.trace = append(h.trace, map[string]any{
			"step": 1, "op": "beginRead", "uri": "u1", "ok": true, "errKind": "NIL",
			"rev": tRev, "serial": documentsInternalSerial(h.docs), "openBytes": h.docs.OpenBytes(), "openCount": h.openCount(),
		})
		over := "0123456789abcdefghijk"
		_, perr := h.docs.PublishRead(rt, over)
		if !errors.Is(perr, workspace.ErrLimit) {
			t.Fatalf("expected ErrLimit, got %v", perr)
		}
		// Intentionally forge ok=true even though len(over) > FileBytes!
		h.trace = append(h.trace, map[string]any{
			"step": 2, "op": "publishRead", "ticketOwner": tOwner, "uri": tURI, "rev": tRev,
			"len": len(over), "utf8": true, "ok": true, "errKind": "NIL", "pubRev": tRev,
			"serial": documentsInternalSerial(h.docs), "openBytes": h.docs.OpenBytes(), "openCount": h.openCount(),
		})
		assertTraceRejected(t, tc, "trace/DocumentsTraceValidate.tla", "trace/DocumentsTraceValidate.cfg",
			"documents/forge_publish_read_ok_on_errlimit", h.trace, "TraceConformsInv")
	})

	t.Run("negative_control/forge_stale_read_ticket_ok", func(t *testing.T) {
		bad := cloneTrace(goodTrace)
		mutated := false
		for _, rec := range bad {
			if rec["op"] == "publishRead" && rec["ok"] == false && rec["errKind"] == "ErrStale" {
				rec["ok"] = true
				rec["errKind"] = "NIL"
				rec["pubRev"] = rec["rev"]
				mutated = true
				break
			}
		}
		if !mutated {
			t.Fatal("failed to find ErrStale publishRead event to corrupt")
		}
		assertTraceRejected(t, tc, "trace/DocumentsTraceValidate.tla", "trace/DocumentsTraceValidate.cfg",
			"documents/forge_stale_read_ticket_ok", bad, "TraceConformsInv")
	})
}

// ============================================================================
// WorkQueue Trace Conformance (single-threaded + concurrent + negatives)
// ============================================================================

type wqTraceHarness struct {
	wq        *workspace.WorkQueue
	foreignWQ *workspace.WorkQueue
	foreignTK workspace.WorkTicket
	uris      []source.URI
	prios     []workspace.Priority

	linMu   sync.Mutex
	allRuns []workspace.WorkTicket
	trace   []map[string]any
	stepNum int
}

func newWQTraceHarness(t *testing.T, readyCap, outCap int) *wqTraceHarness {
	t.Helper()
	wq, err := workspace.NewWorkQueue(readyCap, outCap)
	if err != nil {
		t.Fatalf("NewWorkQueue: %v", err)
	}
	fwq, err := workspace.NewWorkQueue(1, 2)
	if err != nil {
		t.Fatalf("foreign NewWorkQueue: %v", err)
	}
	if err := fwq.Put(workspace.Job{URI: "u1", Priority: workspace.Current}); err != nil {
		t.Fatalf("foreign Put: %v", err)
	}
	ftk, ok := fwq.Pop()
	if !ok {
		t.Fatal("foreign Pop failed")
	}
	uris := []source.URI{"u1", "u2", "u3", "u4", "u5"}
	uriStrs := make([]string, len(uris))
	for i, u := range uris {
		uriStrs[i] = string(u)
	}
	h := &wqTraceHarness{
		wq:        wq,
		foreignWQ: fwq,
		foreignTK: ftk,
		uris:      uris,
		prios:     []workspace.Priority{workspace.Current, workspace.Related, workspace.Background},
	}
	h.trace = append(h.trace, map[string]any{
		"step":     0,
		"op":       "init",
		"uris":     uriStrs,
		"readyCap": readyCap,
		"outCap":   outCap,
		"maxRuns":  10000,
	})
	return h
}

func (h *wqTraceHarness) doStep(rng *rand.Rand, workerID int) {
	u := h.uris[rng.IntN(len(h.uris))]
	p := h.prios[rng.IntN(len(h.prios))]
	op := rng.IntN(4)

	h.linMu.Lock()
	defer h.linMu.Unlock()
	h.stepNum++
	step := h.stepNum

	switch op {
	case 0: // Put
		perr := h.wq.Put(workspace.Job{URI: u, Priority: p})
		errKind := "NIL"
		if errors.Is(perr, workspace.ErrLimit) {
			errKind = "ErrLimit"
		} else if perr != nil {
			errKind = "ErrInvalid"
		}
		h.trace = append(h.trace, map[string]any{
			"step":    step,
			"worker":  workerID,
			"op":      "put",
			"uri":     string(u),
			"prio":    int(p),
			"ok":      perr == nil,
			"errKind": errKind,
			"len":     h.wq.Len(),
			"backlog": h.wq.Backlog(),
		})
	case 1: // Pop
		tk, ok := h.wq.Pop()
		run := 0
		if ok {
			h.allRuns = append(h.allRuns, tk)
			_, run = workTicketInfo(tk, h.wq)
		}
		h.trace = append(h.trace, map[string]any{
			"step":    step,
			"worker":  workerID,
			"op":      "pop",
			"uri":     string(tk.URI),
			"prio":    int(tk.Priority),
			"run":     run,
			"ok":      ok,
			"len":     h.wq.Len(),
			"backlog": h.wq.Backlog(),
		})
	case 2: // Complete
		var tk workspace.WorkTicket
		pick := rng.IntN(10)
		switch {
		case pick == 0:
			tk = h.foreignTK
		case pick == 1 || len(h.allRuns) == 0:
			tk = workspace.WorkTicket{URI: "u1"}
		case pick < 7:
			tk = h.allRuns[len(h.allRuns)-1]
		default:
			tk = h.allRuns[rng.IntN(len(h.allRuns))]
		}
		tOwner, run := workTicketInfo(tk, h.wq)
		ok := h.wq.Complete(tk)
		h.trace = append(h.trace, map[string]any{
			"step":        step,
			"worker":      workerID,
			"op":          "complete",
			"ticketOwner": tOwner,
			"uri":         string(tk.URI),
			"run":         run,
			"ok":          ok,
			"len":         h.wq.Len(),
			"backlog":     h.wq.Backlog(),
		})
	case 3: // Remove
		h.wq.Remove(u)
		h.trace = append(h.trace, map[string]any{
			"step":    step,
			"worker":  workerID,
			"op":      "remove",
			"uri":     string(u),
			"ok":      true,
			"len":     h.wq.Len(),
			"backlog": h.wq.Backlog(),
		})
	}
}

func TestTraceConformanceWorkQueue(t *testing.T) {
	tc := requireToolchain(t)
	const readyCap, outCap = 2, 4

	var goodTrace []map[string]any
	t.Run("single_threaded", func(t *testing.T) {
		h := newWQTraceHarness(t, readyCap, outCap)
		rng := rand.New(rand.NewPCG(99, 3003))
		for range 150 {
			h.doStep(rng, 0)
		}
		goodTrace = h.trace
		res := runTraceValidator(t, tc, "trace/WorkQueueTraceValidate.tla", "trace/WorkQueueTraceValidate.cfg", h.trace)
		if !res.Passed {
			t.Fatalf("Go workspace.WorkQueue single-threaded trace diverged from TLA+ WorkspaceQueues:\n%s", res.Output)
		}
		t.Logf("WorkQueueTraceValidate single_threaded conformed across %d ops (%d TLC states)", len(h.trace)-1, res.DistinctStates)
	})

	t.Run("concurrent_linearized", func(t *testing.T) {
		h := newWQTraceHarness(t, readyCap, outCap)
		stopReads := make(chan struct{})
		var readerWG sync.WaitGroup
		readerWG.Add(1)
		go func() {
			defer readerWG.Done()
			for {
				select {
				case <-stopReads:
					return
				default:
					_ = h.wq.Len()
					_ = h.wq.Backlog()
					_ = h.wq.Pending("u1")
					_ = h.wq.Running("u1")
				}
			}
		}()

		var wg sync.WaitGroup
		for wid := range 4 {
			wg.Add(1)
			go func(id int) {
				defer wg.Done()
				rng := rand.New(rand.NewPCG(uint64(300+id), uint64(7001+id)))
				for range 40 {
					h.doStep(rng, id)
				}
			}(wid)
		}
		wg.Wait()
		close(stopReads)
		readerWG.Wait()

		res := runTraceValidator(t, tc, "trace/WorkQueueTraceValidate.tla", "trace/WorkQueueTraceValidate.cfg", h.trace)
		if !res.Passed {
			t.Fatalf("Go workspace.WorkQueue concurrent trace diverged from TLA+ WorkspaceQueues:\n%s", res.Output)
		}
		t.Logf("WorkQueueTraceValidate concurrent_linearized (4 workers) conformed across %d ops (%d TLC states)", len(h.trace)-1, res.DistinctStates)
	})

	t.Run("negative_control/flip_put_ok_false", func(t *testing.T) {
		bad := cloneTrace(goodTrace)
		mutated := false
		for _, rec := range bad {
			if rec["op"] == "put" && rec["ok"] == true {
				rec["ok"] = false
				rec["errKind"] = "ErrLimit"
				mutated = true
				break
			}
		}
		if !mutated {
			t.Fatal("failed to find successful put event to corrupt")
		}
		assertTraceRejected(t, tc, "trace/WorkQueueTraceValidate.tla", "trace/WorkQueueTraceValidate.cfg",
			"workqueue/flip_put_ok_false", bad, "TraceConformsInv")
	})

	t.Run("negative_control/forge_stale_complete_ok", func(t *testing.T) {
		bad := cloneTrace(goodTrace)
		mutated := false
		for _, rec := range bad {
			if rec["op"] == "complete" && rec["ok"] == false {
				rec["ok"] = true
				mutated = true
				break
			}
		}
		if !mutated {
			t.Fatal("failed to find failed complete event to corrupt")
		}
		assertTraceRejected(t, tc, "trace/WorkQueueTraceValidate.tla", "trace/WorkQueueTraceValidate.cfg",
			"workqueue/forge_stale_complete_ok", bad, "TraceConformsInv")
	})

	t.Run("negative_control/wrong_pop_run_serial", func(t *testing.T) {
		bad := cloneTrace(goodTrace)
		mutated := false
		for _, rec := range bad {
			if rec["op"] == "pop" && rec["ok"] == true {
				rec["run"] = int(rec["run"].(float64)) + 99
				mutated = true
				break
			}
		}
		if !mutated {
			t.Fatal("failed to find successful pop event to corrupt run serial")
		}
		assertTraceRejected(t, tc, "trace/WorkQueueTraceValidate.tla", "trace/WorkQueueTraceValidate.cfg",
			"workqueue/wrong_pop_run_serial", bad, "TraceConformsInv")
	})
}
