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
	"sync/atomic"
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
	if len(res.Warnings) > 0 {
		t.Fatalf("RunTLC %s emitted unexpected TLC warnings (%d): %v\n%s", spec, len(res.Warnings), res.Warnings, res.Output)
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

	// linMu serializes only the test harness's write+snapshot step so that
	// multi-worker Go executions record a deterministic linearization order
	// and consistent internal-counter snapshots for TLC trace replay without
	// adding instrumentation hooks to production packages. Background readers
	// in concurrent_linearized do NOT acquire linMu, and unserialized
	// multi-writer write-write races are covered under -race by the sibling
	// concurrent_race_stress subtest.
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

func assertSortedUniqueURIs(t *testing.T, uris []source.URI) {
	t.Helper()
	for i := 1; i < len(uris); i++ {
		if uris[i-1] >= uris[i] {
			t.Errorf("Affected URIs not strictly sorted/unique: %v", uris)
			return
		}
	}
}

func runIndexConcurrentRaceStress(t *testing.T, lim index.Limits) {
	t.Helper()
	idx, err := index.New(lim)
	if err != nil {
		t.Fatalf("index.New: %v", err)
	}
	fIdx, err := index.New(index.Limits{Files: 2, Symbols: 4, References: 4, Bytes: 256})
	if err != nil {
		t.Fatalf("foreign index.New: %v", err)
	}
	foreignTick, err := fIdx.Begin("u1", "s1", 1)
	if err != nil {
		t.Fatalf("foreign Begin: %v", err)
	}

	uris := []source.URI{"u1", "u2", "u3", "u4"}
	scopes := []index.Scope{"s1", "s2", "s3"}
	uriRevs := make([]atomic.Uint64, len(uris))

	// Shared ticket ring buffer for cross-goroutine Commit/Reuse contention.
	// poolMu guards ONLY the test slice and is NEVER held across any idx.* call.
	var poolMu sync.Mutex
	ticketPool := make([]index.Ticket, 0, 64)
	pushTicket := func(tk index.Ticket) {
		poolMu.Lock()
		if len(ticketPool) < 64 {
			ticketPool = append(ticketPool, tk)
		} else {
			_, _, serial := indexTicketInfo(tk, idx)
			ticketPool[serial%len(ticketPool)] = tk
		}
		poolMu.Unlock()
	}
	pickTicket := func(rng *rand.Rand) (index.Ticket, bool) {
		poolMu.Lock()
		defer poolMu.Unlock()
		if len(ticketPool) == 0 {
			return index.Ticket{}, false
		}
		return ticketPool[rng.IntN(len(ticketPool))], true
	}

	const numWriters = 8
	const opsPerWriter = 250
	genPerWorker := make([][]uint64, numWriters)

	start := make(chan struct{})
	stopReads := make(chan struct{})
	readerCtx, cancelReaders := context.WithCancel(context.Background())
	defer cancelReaders()

	var readerWG sync.WaitGroup
	for rid := range 2 {
		readerWG.Add(1)
		go func(id int) {
			defer readerWG.Done()
			<-start
			rng := rand.New(rand.NewPCG(uint64(900+id), uint64(9001+id)))
			for {
				select {
				case <-stopReads:
					return
				default:
					u := uris[rng.IntN(len(uris))]
					sc := scopes[rng.IntN(len(scopes))]
					_, _, _ = idx.GetFile(u)
					_, _ = idx.Definitions(sc, "k1")
					_, _ = idx.References(sc, "k2")
					_, _ = idx.Dependents(sc, "k1")
					_, _ = idx.Symbols(sc, "", 4)
					if _, qerr := idx.SymbolsWithPrefixContext(readerCtx, sc, "k", "", 4, 32); qerr != nil &&
						!errors.Is(qerr, index.ErrQueryChanged) &&
						!errors.Is(qerr, index.ErrQueryBudget) &&
						!errors.Is(qerr, context.Canceled) {
						t.Errorf("SymbolsWithPrefixContext unexpected error: %v", qerr)
						return
					}
				}
			}
		}(rid)
	}

	var writerWG sync.WaitGroup
	for wid := range numWriters {
		writerWG.Add(1)
		go func(id int) {
			defer writerWG.Done()
			<-start
			rng := rand.New(rand.NewPCG(uint64(1100+id), uint64(15001+id)))
			localGens := make([]uint64, 0, opsPerWriter)
			var lastOwn index.Ticket
			var hasOwn bool

			for range opsPerWriter {
				ui := rng.IntN(len(uris))
				u := uris[ui]
				sc := scopes[rng.IntN(len(scopes))]

				switch rng.IntN(4) {
				case 0: // Begin (no external lock)
					var rev source.Revision
					switch rng.IntN(5) {
					case 0:
						rev = source.Revision(uriRevs[ui].Add(1))
					case 1:
						rev = 0 // intentionally trigger ErrStaleTicket when rev > 0
					default:
						rev = source.Revision(uriRevs[ui].Load())
					}
					tick, berr := idx.Begin(u, sc, rev)
					if berr == nil {
						lastOwn, hasOwn = tick, true
						pushTicket(tick)
						_, _, serial := indexTicketInfo(tick, idx)
						if serial <= 0 {
							t.Errorf("writer %d: Begin returned non-positive serial %d", id, serial)
						} else {
							localGens = append(localGens, uint64(serial))
						}
					} else if !errors.Is(berr, index.ErrStaleTicket) && !errors.Is(berr, index.ErrLimit) {
						t.Errorf("writer %d: unexpected Begin error: %v", id, berr)
					}

				case 1: // Commit (no external lock)
					var tick index.Ticket
					expectStale := false
					switch rng.IntN(10) {
					case 0:
						tick = foreignTick
						expectStale = true
					case 1:
						tick = index.Ticket{}
						expectStale = true
					case 2, 3, 4:
						if hasOwn {
							tick = lastOwn
						} else if pt, ok := pickTicket(rng); ok {
							tick = pt
						} else {
							expectStale = true
						}
					default:
						if pt, ok := pickTicket(rng); ok {
							tick = pt
						} else {
							expectStale = true
						}
					}
					var facts index.Facts
					expectFail := expectStale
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
						facts = index.Facts{
							Symbols:      []index.Symbol{{ID: "id1", Key: "k1", Name: "n", Kind: "k", Span: source.Span{Start: 5, End: 6}, Selection: source.Span{Start: 5, End: 6}}},
							References:   []index.Reference{{Target: "k2", Span: source.Span{Start: 2, End: 3}}},
							Dependencies: []index.Key{"k2"},
						}
					case 3:
						facts = index.Facts{
							SemanticDigest: [32]byte{1},
							Symbols:        []index.Symbol{{ID: "id2", Key: "k2", Name: "m", Kind: "k", Span: source.Span{Start: 0, End: 2}, Selection: source.Span{Start: 0, End: 2}}},
							References:     []index.Reference{{Target: "k1", Span: source.Span{Start: 0, End: 1}}},
							Dependencies:   []index.Key{"k1"},
						}
					case 4:
						expectFail = true
						facts = index.Facts{
							Symbols: []index.Symbol{
								{ID: "id1", Key: "k1", Name: strings.Repeat("x", 40), Kind: "k", Span: source.Span{Start: 0, End: 1}, Selection: source.Span{Start: 0, End: 1}},
								{ID: "id2", Key: "k2", Name: strings.Repeat("y", 40), Kind: "k", Span: source.Span{Start: 0, End: 1}, Selection: source.Span{Start: 0, End: 1}},
								{ID: "id3", Key: "k3", Name: strings.Repeat("z", 40), Kind: "k", Span: source.Span{Start: 0, End: 1}, Selection: source.Span{Start: 0, End: 1}},
							},
						}
					case 5:
						expectFail = true
						facts = index.Facts{
							Symbols: []index.Symbol{{ID: "id1", Key: "", Name: "bad", Kind: "k", Span: source.Span{Start: 0, End: 1}, Selection: source.Span{Start: 0, End: 1}}},
						}
					}
					chg, cerr := idx.Commit(tick, facts)
					if expectStale && !errors.Is(cerr, index.ErrStaleTicket) {
						t.Errorf("writer %d: foreign/zero Commit got %v, want ErrStaleTicket", id, cerr)
					}
					if expectFail && cerr == nil {
						t.Errorf("writer %d: expected Commit failure on invalid/over-limit/stale input", id)
					}
					if cerr == nil {
						if chg.Generation == 0 {
							t.Errorf("writer %d: successful Commit returned generation 0", id)
						}
						assertSortedUniqueURIs(t, chg.Affected)
						localGens = append(localGens, chg.Generation)
					} else if !expectFail && !errors.Is(cerr, index.ErrStaleTicket) && !errors.Is(cerr, index.ErrLimit) {
						t.Errorf("writer %d: unexpected Commit error: %v", id, cerr)
					}

				case 2: // Reuse (no external lock)
					var tick index.Ticket
					expectStale := false
					switch rng.IntN(8) {
					case 0:
						tick = foreignTick
						expectStale = true
					case 1:
						tick = index.Ticket{}
						expectStale = true
					case 2, 3, 4:
						if hasOwn {
							tick = lastOwn
						} else if pt, ok := pickTicket(rng); ok {
							tick = pt
						} else {
							expectStale = true
						}
					default:
						if pt, ok := pickTicket(rng); ok {
							tick = pt
						} else {
							expectStale = true
						}
					}
					chg, rerr := idx.Reuse(tick)
					if expectStale && !errors.Is(rerr, index.ErrStaleTicket) {
						t.Errorf("writer %d: foreign/zero Reuse got %v, want ErrStaleTicket", id, rerr)
					}
					if rerr == nil {
						if chg.Generation == 0 || len(chg.Affected) != 1 || chg.SemanticChanged {
							t.Errorf("writer %d: unexpected Reuse change: %+v", id, chg)
						}
						localGens = append(localGens, chg.Generation)
					} else if !errors.Is(rerr, index.ErrStaleTicket) && !errors.Is(rerr, index.ErrNoPrevious) {
						t.Errorf("writer %d: unexpected Reuse error: %v", id, rerr)
					}

				case 3: // Remove (no external lock)
					chg, rerr := idx.Remove(u)
					if rerr != nil {
						t.Errorf("writer %d: Remove(%s) failed: %v", id, u, rerr)
					} else if len(chg.Affected) > 0 {
						if chg.Generation == 0 {
							t.Errorf("writer %d: non-empty Remove returned generation 0", id)
						}
						assertSortedUniqueURIs(t, chg.Affected)
						localGens = append(localGens, chg.Generation)
					}
				}
			}
			genPerWorker[id] = localGens
		}(wid)
	}

	close(start)
	writerWG.Wait()
	cancelReaders()
	close(stopReads)
	readerWG.Wait()

	// Verify strict uniqueness of every generation emitted across all unserialized writers.
	seenGen := make(map[uint64]struct{}, numWriters*opsPerWriter)
	for wid, gens := range genPerWorker {
		for _, g := range gens {
			if _, dup := seenGen[g]; dup {
				t.Fatalf("duplicate index generation %d emitted under concurrent writers (worker %d)", g, wid)
			}
			seenGen[g] = struct{}{}
		}
	}

	// Verify quiescent bounds and full accounting drain back to zero.
	fileCount := 0
	for _, u := range uris {
		if _, ok, _ := idx.GetFile(u); ok {
			fileCount++
		}
	}
	syms, uses, strs := indexInternalCounters(idx)
	if fileCount < 0 || fileCount > lim.Files || syms < 0 || syms > lim.Symbols || uses < 0 || uses > lim.References || strs < 0 || strs > lim.Bytes {
		t.Fatalf("post-stress index bounds violated: files=%d syms=%d uses=%d strs=%d limits=%+v", fileCount, syms, uses, strs, lim)
	}
	for _, u := range uris {
		if _, rerr := idx.Remove(u); rerr != nil {
			t.Fatalf("quiescent drain Remove(%s): %v", u, rerr)
		}
	}
	syms, uses, strs = indexInternalCounters(idx)
	if syms != 0 || uses != 0 || strs != 0 {
		t.Fatalf("post-drain index counters leaked: syms=%d uses=%d strs=%d", syms, uses, strs)
	}
	for _, sc := range scopes {
		if _, st := idx.Definitions(sc, "k1"); st.Pending != 0 {
			t.Fatalf("post-drain scope %s still has pending=%d", sc, st.Pending)
		}
	}
	t.Logf("Index concurrent_race_stress (%d unserialized writers + 2 readers): %d unique generations, clean drain", numWriters, len(seenGen))
}

func TestTraceConformanceIndex(t *testing.T) {
	lim := index.Limits{Files: 3, Symbols: 6, References: 8, Bytes: 96}

	// True unserialized multi-writer + multi-reader stress under -race (no external lock).
	// Runs even when the external TLA+ toolchain is unavailable.
	t.Run("concurrent_race_stress", func(t *testing.T) {
		runIndexConcurrentRaceStress(t, lim)
	})

	tc := requireToolchain(t)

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

	// Multi-worker linearized trace check: h.linMu fixes the write linearization
	// order across 4 worker goroutines so TLC can replay exact post-op snapshots
	// without production trace hooks; the background reader runs without h.linMu.
	// Unserialized write-write contention is covered by concurrent_race_stress.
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

	// linMu serializes only the test harness's write+snapshot step so that
	// multi-worker Go executions record a deterministic linearization order
	// and consistent internal serial/OpenBytes snapshots for TLC trace replay
	// without adding instrumentation hooks to production packages. Background
	// readers in concurrent_linearized do NOT acquire linMu, and unserialized
	// multi-writer write-write races are covered under -race by the sibling
	// concurrent_race_stress subtest.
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

func runDocumentsConcurrentRaceStress(t *testing.T, lim workspace.DocumentLimits) {
	t.Helper()
	docs, err := workspace.NewDocuments(lim)
	if err != nil {
		t.Fatalf("NewDocuments: %v", err)
	}
	fDocs, err := workspace.NewDocuments(lim)
	if err != nil {
		t.Fatalf("foreign NewDocuments: %v", err)
	}
	foreignRT, err := fDocs.BeginRead("u1")
	if err != nil {
		t.Fatalf("foreign BeginRead: %v", err)
	}

	uris := []source.URI{"u1", "u2", "u3", "u4"}

	// poolMu guards ONLY the test ReadTicket ring buffer and is NEVER held across any docs.* call.
	var poolMu sync.Mutex
	rtPool := make([]workspace.ReadTicket, 0, 64)
	pushRT := func(rt workspace.ReadTicket) {
		poolMu.Lock()
		if len(rtPool) < 64 {
			rtPool = append(rtPool, rt)
		} else {
			_, _, rev := readTicketInfo(rt, docs)
			rtPool[rev%len(rtPool)] = rt
		}
		poolMu.Unlock()
	}
	pickRT := func(rng *rand.Rand) (workspace.ReadTicket, bool) {
		poolMu.Lock()
		defer poolMu.Unlock()
		if len(rtPool) == 0 {
			return workspace.ReadTicket{}, false
		}
		return rtPool[rng.IntN(len(rtPool))], true
	}

	const numWriters = 8
	const opsPerWriter = 250
	revsPerWorker := make([][]source.Revision, numWriters)

	start := make(chan struct{})
	stopReads := make(chan struct{})
	var readerWG sync.WaitGroup
	for rid := range 2 {
		readerWG.Add(1)
		go func(id int) {
			defer readerWG.Done()
			<-start
			rng := rand.New(rand.NewPCG(uint64(2100+id), uint64(21001+id)))
			for {
				select {
				case <-stopReads:
					return
				default:
					u := uris[rng.IntN(len(uris))]
					if snap, ok := docs.Snapshot(u); ok {
						if snap.Revision() == 0 || len(snap.Text()) > lim.FileBytes || !utf8.ValidString(snap.Text()) {
							t.Errorf("reader %d: invalid snapshot for %s: rev=%d len=%d", id, u, snap.Revision(), len(snap.Text()))
							return
						}
					}
					if ob := docs.OpenBytes(); ob < 0 || ob > lim.OpenBytes {
						t.Errorf("reader %d: OpenBytes out of range: %d (limit=%d)", id, ob, lim.OpenBytes)
						return
					}
				}
			}
		}(rid)
	}

	var writerWG sync.WaitGroup
	for wid := range numWriters {
		writerWG.Add(1)
		go func(id int) {
			defer writerWG.Done()
			<-start
			rng := rand.New(rand.NewPCG(uint64(2200+id), uint64(25001+id)))
			localRevs := make([]source.Revision, 0, opsPerWriter)
			var lastOwn workspace.ReadTicket
			var hasOwn bool

			for range opsPerWriter {
				u := uris[rng.IntN(len(uris))]
				switch rng.IntN(7) {
				case 0: // Open (no external lock)
					texts := []string{"hello", "world!!", "0123456789abcdefX", string([]byte{0xff, 0xfe}), ""}
					idxChoice := rng.IntN(len(texts))
					txt := texts[idxChoice]
					expectFail := len(txt) > lim.FileBytes || !utf8.ValidString(txt)
					snap, oerr := docs.Open(u, txt)
					if expectFail && oerr == nil {
						t.Errorf("writer %d: Open unexpectedly accepted invalid/oversized text", id)
					}
					if oerr == nil {
						if snap.Revision() == 0 || len(snap.Text()) != len(txt) {
							t.Errorf("writer %d: Open returned invalid snapshot rev=%d len=%d", id, snap.Revision(), len(snap.Text()))
						}
						localRevs = append(localRevs, snap.Revision())
					} else if !expectFail && !errors.Is(oerr, workspace.ErrLimit) && !errors.Is(oerr, workspace.ErrOverlay) {
						t.Errorf("writer %d: unexpected Open error: %v", id, oerr)
					}

				case 1: // Change (no external lock)
					snap, isOpen := docs.Snapshot(u)
					baseRev := source.Revision(0)
					curLen := 0
					if isOpen {
						baseRev = snap.Revision()
						curLen = len(snap.Text())
					}
					if rng.IntN(4) == 0 {
						baseRev += 5
					}
					var changes []source.Change
					expectFail := false
					switch rng.IntN(5) {
					case 0:
						changes = []source.Change{{Range: source.Span{Start: 0, End: 0}, Text: "ab"}}
					case 1:
						expectFail = true
						changes = []source.Change{{Range: source.Span{Start: 0, End: 0}, Text: "0123456789abcdefghijk"}}
					case 2:
						expectFail = true
						changes = []source.Change{{Range: source.Span{Start: 0, End: 0}, Text: string([]byte{0xff})}}
					case 3:
						expectFail = true
						changes = []source.Change{{Range: source.Span{Start: 0, End: lim.FileBytes + 5}, Text: "x"}}
					case 4:
						changes = []source.Change{{Range: source.Span{Start: 0, End: curLen}, Text: "xy"}}
					}
					ns, cerr := docs.Change(u, baseRev, changes)
					if expectFail && cerr == nil {
						t.Errorf("writer %d: Change unexpectedly accepted invalid/oversized/out-of-range edit", id)
					}
					if cerr == nil {
						if ns.Revision() <= baseRev || len(ns.Text()) > lim.FileBytes || !utf8.ValidString(ns.Text()) {
							t.Errorf("writer %d: Change produced invalid snapshot rev=%d base=%d len=%d", id, ns.Revision(), baseRev, len(ns.Text()))
						}
						localRevs = append(localRevs, ns.Revision())
					} else if !expectFail && !errors.Is(cerr, workspace.ErrStale) && !errors.Is(cerr, workspace.ErrLimit) {
						t.Errorf("writer %d: unexpected Change error: %v", id, cerr)
					}

				case 2: // BeginRead (no external lock)
					rt, berr := docs.BeginRead(u)
					if berr == nil {
						lastOwn, hasOwn = rt, true
						pushRT(rt)
					} else if !errors.Is(berr, workspace.ErrLimit) && !errors.Is(berr, workspace.ErrOverlay) {
						t.Errorf("writer %d: unexpected BeginRead error: %v", id, berr)
					}

				case 3: // PublishRead (no external lock)
					var rt workspace.ReadTicket
					expectStale := false
					switch rng.IntN(10) {
					case 0:
						rt = foreignRT
						expectStale = true
					case 1:
						rt = workspace.ReadTicket{}
						expectStale = true
					case 2, 3, 4:
						if hasOwn {
							rt = lastOwn
						} else if prt, ok := pickRT(rng); ok {
							rt = prt
						} else {
							expectStale = true
						}
					default:
						if prt, ok := pickRT(rng); ok {
							rt = prt
						} else {
							expectStale = true
						}
					}
					texts := []string{"disk", "0123456789abcdefghijk", string([]byte{0xff, 0xfe}), "ok"}
					txt := texts[rng.IntN(len(texts))]
					expectFail := expectStale || len(txt) > lim.FileBytes || !utf8.ValidString(txt)
					snap, perr := docs.PublishRead(rt, txt)
					if expectStale && !errors.Is(perr, workspace.ErrStale) {
						t.Errorf("writer %d: foreign/zero PublishRead got %v, want ErrStale", id, perr)
					}
					if expectFail && perr == nil {
						t.Errorf("writer %d: PublishRead unexpectedly succeeded on invalid/oversized/stale input", id)
					}
					if perr == nil {
						if snap.Revision() == 0 || len(snap.Text()) != len(txt) {
							t.Errorf("writer %d: PublishRead returned invalid snapshot rev=%d len=%d", id, snap.Revision(), len(snap.Text()))
						}
						localRevs = append(localRevs, snap.Revision())
					} else if !expectFail && !errors.Is(perr, workspace.ErrStale) {
						t.Errorf("writer %d: unexpected PublishRead error: %v", id, perr)
					}

				case 4: // DiscardRead (no external lock)
					var rt workspace.ReadTicket
					expectFalse := false
					switch rng.IntN(8) {
					case 0:
						rt = foreignRT
						expectFalse = true
					case 1:
						rt = workspace.ReadTicket{}
						expectFalse = true
					default:
						if prt, ok := pickRT(rng); ok {
							rt = prt
						} else {
							expectFalse = true
						}
					}
					if ok := docs.DiscardRead(rt); expectFalse && ok {
						t.Errorf("writer %d: foreign/zero DiscardRead unexpectedly returned true", id)
					}

				case 5: // Invalidate (no external lock)
					docs.Invalidate(u)

				case 6: // Close (no external lock)
					_ = docs.Close(u)
				}
			}
			revsPerWorker[id] = localRevs
		}(wid)
	}

	close(start)
	writerWG.Wait()
	close(stopReads)
	readerWG.Wait()

	// Verify every published snapshot revision across all unserialized writers is strictly unique.
	seenRev := make(map[source.Revision]struct{}, numWriters*opsPerWriter)
	for wid, revs := range revsPerWorker {
		for _, r := range revs {
			if _, dup := seenRev[r]; dup {
				t.Fatalf("duplicate Documents snapshot revision %d emitted under concurrent writers (worker %d)", r, wid)
			}
			seenRev[r] = struct{}{}
		}
	}

	// Verify quiescent OpenBytes accounting and clean drain to zero.
	sumBytes, openCount := 0, 0
	for _, u := range uris {
		if snap, ok := docs.Snapshot(u); ok {
			openCount++
			sumBytes += len(snap.Text())
		}
	}
	if openCount > lim.Entries || docs.OpenBytes() != sumBytes || sumBytes > lim.OpenBytes {
		t.Fatalf("post-stress Documents accounting mismatch: openCount=%d OpenBytes=%d sumBytes=%d limits=%+v",
			openCount, docs.OpenBytes(), sumBytes, lim)
	}
	for _, u := range uris {
		docs.Close(u)
		docs.Invalidate(u)
	}
	if docs.OpenBytes() != 0 {
		t.Fatalf("post-drain Documents OpenBytes=%d, want 0", docs.OpenBytes())
	}
	t.Logf("Documents concurrent_race_stress (%d unserialized writers + 2 readers): %d unique revisions, clean drain", numWriters, len(seenRev))
}

func TestTraceConformanceDocuments(t *testing.T) {
	lim := workspace.DocumentLimits{Entries: 3, FileBytes: 16, OpenBytes: 24}

	// True unserialized multi-writer + multi-reader stress under -race (no external lock).
	// Runs even when the external TLA+ toolchain is unavailable.
	t.Run("concurrent_race_stress", func(t *testing.T) {
		runDocumentsConcurrentRaceStress(t, lim)
	})

	tc := requireToolchain(t)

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

	// Multi-worker linearized trace check: h.linMu fixes the write linearization
	// order across 4 worker goroutines so TLC can replay exact post-op snapshots
	// without production trace hooks; the background reader runs without h.linMu.
	// Unserialized write-write contention is covered by concurrent_race_stress.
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

	// linMu serializes only the test harness's write+snapshot step so that
	// multi-worker Go executions record a deterministic linearization order
	// and consistent Len/Backlog snapshots for TLC trace replay without adding
	// instrumentation hooks to production packages. Background readers in
	// concurrent_linearized do NOT acquire linMu, and unserialized multi-writer
	// write-write races are covered under -race by the sibling
	// concurrent_race_stress subtest.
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

func runWorkQueueConcurrentRaceStress(t *testing.T, readyCap, outCap int) {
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
	foreignTK, ok := fwq.Pop()
	if !ok {
		t.Fatal("foreign Pop failed")
	}

	uris := []source.URI{"u1", "u2", "u3", "u4", "u5"}
	uriIdx := make(map[source.URI]int, len(uris))
	for i, u := range uris {
		uriIdx[u] = i
	}
	prios := []workspace.Priority{workspace.Current, workspace.Related, workspace.Background}
	inFlight := make([]atomic.Int32, len(uris))

	// staleMu guards ONLY the already-completed ticket buffer and is NEVER held across any wq.* call.
	var staleMu sync.Mutex
	stalePool := make([]workspace.WorkTicket, 0, 64)
	pushStale := func(tk workspace.WorkTicket) {
		staleMu.Lock()
		if len(stalePool) < 64 {
			stalePool = append(stalePool, tk)
		} else {
			_, run := workTicketInfo(tk, wq)
			stalePool[run%len(stalePool)] = tk
		}
		staleMu.Unlock()
	}
	pickStale := func(rng *rand.Rand) (workspace.WorkTicket, bool) {
		staleMu.Lock()
		defer staleMu.Unlock()
		if len(stalePool) == 0 {
			return workspace.WorkTicket{}, false
		}
		return stalePool[rng.IntN(len(stalePool))], true
	}

	const numWriters = 8
	const opsPerWriter = 250
	runsPerWorker := make([][]int, numWriters)

	start := make(chan struct{})
	stopReads := make(chan struct{})
	var readerWG sync.WaitGroup
	for rid := range 2 {
		readerWG.Add(1)
		go func(id int) {
			defer readerWG.Done()
			<-start
			rng := rand.New(rand.NewPCG(uint64(3100+id), uint64(31001+id)))
			for {
				select {
				case <-stopReads:
					return
				default:
					u := uris[rng.IntN(len(uris))]
					if l := wq.Len(); l < 0 || l > readyCap {
						t.Errorf("reader %d: WorkQueue Len out of bounds: %d (readyCap=%d)", id, l, readyCap)
						return
					}
					if b := wq.Backlog(); b < 0 || b > outCap {
						t.Errorf("reader %d: WorkQueue Backlog out of bounds: %d (outCap=%d)", id, b, outCap)
						return
					}
					_ = wq.Pending(u)
					_ = wq.Running(u)
					_ = wq.Waiting(u)
					select {
					case <-wq.Wake():
					default:
					}
				}
			}
		}(rid)
	}

	var writerWG sync.WaitGroup
	for wid := range numWriters {
		writerWG.Add(1)
		go func(id int) {
			defer writerWG.Done()
			<-start
			rng := rand.New(rand.NewPCG(uint64(3200+id), uint64(35001+id)))
			localRuns := make([]int, 0, opsPerWriter)

			for range opsPerWriter {
				u := uris[rng.IntN(len(uris))]
				p := prios[rng.IntN(len(prios))]

				switch rng.IntN(4) {
				case 0: // Put (no external lock)
					if rng.IntN(16) == 0 {
						if err := wq.Put(workspace.Job{URI: "", Priority: p}); err == nil {
							t.Errorf("writer %d: Put accepted empty URI", id)
						}
						continue
					}
					if err := wq.Put(workspace.Job{URI: u, Priority: p}); err != nil && !errors.Is(err, workspace.ErrLimit) {
						t.Errorf("writer %d: unexpected Put error: %v", id, err)
					}

				case 1: // Pop -> verify single-run-per-URI live -> Complete (no external lock)
					tk, ok := wq.Pop()
					if !ok {
						continue
					}
					ui, known := uriIdx[tk.URI]
					if !known {
						t.Errorf("writer %d: Pop returned unknown URI %q", id, tk.URI)
						continue
					}
					// Live mutual exclusion check: only this goroutine owns tk and will Complete(tk).
					if active := inFlight[ui].Add(1); active != 1 {
						t.Errorf("writer %d: URI %s dispatched concurrently (%d active runs)", id, tk.URI, active)
					}
					_, run := workTicketInfo(tk, wq)
					if run <= 0 {
						t.Errorf("writer %d: Pop returned non-positive run serial %d", id, run)
					} else {
						localRuns = append(localRuns, run)
					}
					// Interleave a concurrent Put or Remove while tk is running.
					switch rng.IntN(3) {
					case 0:
						_ = wq.Put(workspace.Job{URI: tk.URI, Priority: prios[rng.IntN(len(prios))]})
					case 1:
						wq.Remove(tk.URI)
					}
					inFlight[ui].Add(-1)
					_ = wq.Complete(tk)
					// A second Complete on the already-completed ticket must always be rejected.
					if wq.Complete(tk) {
						t.Errorf("writer %d: duplicate Complete succeeded for URI %s run %d", id, tk.URI, run)
					}
					pushStale(tk)

				case 2: // Complete on foreign / zero / already-completed stale ticket (no external lock)
					switch rng.IntN(3) {
					case 0:
						if wq.Complete(foreignTK) {
							t.Errorf("writer %d: foreign Complete unexpectedly returned true", id)
						}
					case 1:
						if wq.Complete(workspace.WorkTicket{URI: u}) {
							t.Errorf("writer %d: zero-ticket Complete unexpectedly returned true", id)
						}
					default:
						if stale, has := pickStale(rng); has {
							if wq.Complete(stale) {
								t.Errorf("writer %d: stale Complete unexpectedly returned true for %s", id, stale.URI)
							}
						}
					}

				case 3: // Remove (no external lock)
					wq.Remove(u)
				}
			}
			runsPerWorker[id] = localRuns
		}(wid)
	}

	close(start)
	writerWG.Wait()
	close(stopReads)
	readerWG.Wait()

	// Verify strict uniqueness of every popped run serial across all unserialized writers.
	seenRun := make(map[int]struct{}, numWriters*opsPerWriter)
	for wid, runs := range runsPerWorker {
		for _, r := range runs {
			if _, dup := seenRun[r]; dup {
				t.Fatalf("duplicate WorkQueue run serial %d emitted under concurrent writers (worker %d)", r, wid)
			}
			seenRun[r] = struct{}{}
		}
	}
	for i, u := range uris {
		if n := inFlight[i].Load(); n != 0 {
			t.Fatalf("URI %s left with non-zero inFlight count %d", u, n)
		}
	}

	// Verify quiescent bounds and clean drain back to empty.
	if l, b := wq.Len(), wq.Backlog(); l < 0 || l > readyCap || b < 0 || l+b > outCap {
		t.Fatalf("post-stress WorkQueue bounds violated: len=%d backlog=%d readyCap=%d outCap=%d", l, b, readyCap, outCap)
	}
	for _, u := range uris {
		wq.Remove(u)
	}
	if wq.Len() != 0 || wq.Backlog() != 0 {
		t.Fatalf("post-drain WorkQueue not empty: len=%d backlog=%d", wq.Len(), wq.Backlog())
	}
	for _, u := range uris {
		if wq.Pending(u) || wq.Running(u) || wq.Waiting(u) {
			t.Fatalf("post-drain URI %s still tracked: pending=%v running=%v waiting=%v",
				u, wq.Pending(u), wq.Running(u), wq.Waiting(u))
		}
	}
	t.Logf("WorkQueue concurrent_race_stress (%d unserialized writers + 2 readers): %d unique runs, clean drain", numWriters, len(seenRun))
}

func TestTraceConformanceWorkQueue(t *testing.T) {
	const readyCap, outCap = 2, 4

	// True unserialized multi-writer + multi-reader stress under -race (no external lock).
	// Runs even when the external TLA+ toolchain is unavailable.
	t.Run("concurrent_race_stress", func(t *testing.T) {
		runWorkQueueConcurrentRaceStress(t, readyCap, outCap)
	})

	tc := requireToolchain(t)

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

	// Multi-worker linearized trace check: h.linMu fixes the write linearization
	// order across 4 worker goroutines so TLC can replay exact post-op snapshots
	// without production trace hooks; the background reader runs without h.linMu.
	// Unserialized write-write contention is covered by concurrent_race_stress.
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
