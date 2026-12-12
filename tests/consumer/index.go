package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/lazysnail1024/k8s-crd-toolkit/index"
	"github.com/lazysnail1024/k8s-crd-toolkit/source"
	"github.com/lazysnail1024/k8s-crd-toolkit/yamlview"
)

const (
	applicationRelationYAML  = "apiVersion: argoproj.io/v1alpha1\nkind: Application\nmetadata:\n  name: portal\n  namespace: argocd\nspec:\n  project: platform\n  source:\n    repoURL: https://example.invalid/config.git\n    path: apps/portal\n  destination:\n    server: https://kubernetes.default.svc\n    namespace: portal\n"
	projectRelationYAML      = "apiVersion: argoproj.io/v1alpha1\nkind: AppProject\nmetadata:\n  name: platform\n  namespace: argocd\nspec:\n  sourceRepos: [\"https://example.invalid/config.git\"]\n  destinations:\n    - server: https://kubernetes.default.svc\n      namespace: portal\n"
	workflowRelationYAML     = "apiVersion: argoproj.io/v1alpha1\nkind: Workflow\nmetadata:\n  name: build\n  namespace: ci\nspec:\n  entrypoint: main\n  templates:\n    - name: main\n      steps:\n        - - name: invoke\n            templateRef:\n              name: shared\n              template: run\n            arguments:\n              parameters:\n                - name: image\n                  value: alpine\n"
	templateRelationYAML     = "apiVersion: argoproj.io/v1alpha1\nkind: WorkflowTemplate\nmetadata:\n  name: shared\n  namespace: ci\nspec:\n  templates:\n    - name: run\n      inputs:\n        parameters:\n          - name: image\n      outputs:\n        parameters:\n          - name: result\n            value: completed\n      container:\n        image: \"{{inputs.parameters.image}}\"\n"
	applicationReferenceOnly = "apiVersion: argoproj.io/v1alpha1\nkind: Application\nmetadata:\n  namespace: argocd\nspec:\n  project: platform\n"
	workflowReferenceOnly    = "apiVersion: argoproj.io/v1alpha1\nkind: Workflow\nmetadata:\n  namespace: ci\nspec:\n  workflowTemplateRef:\n    name: shared\n"
)

type (
	queryActionContext struct {
		context.Context
		calls int
		fn    func()
	}
	relationInput struct {
		snapshot source.Snapshot
		facts    index.Facts
	}
)

func (c *queryActionContext) Err() error {
	if c.calls++; c.calls == 3 && c.fn != nil {
		c.fn()
	}
	return c.Context.Err()
}
func indexCases() {
	for _, fn := range []func(){indexTicketCases, indexReuseCases, indexDependencyCases, indexIdentityCases, indexSymbolOrderCases, indexPrefixCases, indexQueryContextCases, indexSymbolAllocationCase, indexScopeMoveCases, indexCopyCases, indexInputCases, indexLimitCases, indexRetentionCase, relationCases, referenceOnlyCases, indexConcurrencyCases} {
		fn()
	}
}
func consumerIndex(name string, limits index.Limits) *index.Index {
	return rec(index.New(limits))(name + "-new")
}
func generousIndex(name string) *index.Index {
	return consumerIndex(name, index.Limits{Files: 32, Symbols: 64, References: 128, Bytes: 1 << 20})
}
func defFacts(key index.Key, semantic string, off int) index.Facts {
	return index.Facts{SemanticDigest: sha256.Sum256([]byte(semantic)), Symbols: []index.Symbol{{ID: "root", Key: key, Name: string(key), Kind: "resource", Span: source.Span{Start: off, End: off + 20}, Selection: source.Span{Start: off + 3, End: off + 8}}}}
}
func refFacts(key index.Key, off int) index.Facts {
	f := defFacts("caller", "caller-signature", off)
	f.References = []index.Reference{{Target: key, Span: source.Span{Start: off + 10, End: off + 14}}}
	return f
}
func commitIndexFile(i *index.Index, uri source.URI, scope index.Scope, rev source.Revision, facts index.Facts) (index.Change, error) {
	if t, err := i.Begin(uri, scope, rev); err != nil {
		return index.Change{}, err
	} else {
		return i.Commit(t, facts)
	}
}
func exactAffected(c index.Change, uris ...source.URI) bool {
	return (len(uris) == 0 && len(c.Affected) == 0) || reflect.DeepEqual(c.Affected, uris)
}
func makeSyms(count int, idFmt, keyFmt, name, kind string, step int) index.Facts {
	syms := make([]index.Symbol, count)
	for n := range count {
		id, k, nm := fmt.Sprintf(idFmt, n), keyFmt, name
		if strings.Contains(keyFmt, "%") {
			k = fmt.Sprintf(keyFmt, n)
		}
		if nm == "" {
			nm = id
		}
		sp := source.Span{Start: n * step, End: n*step + min(step, 1)}
		syms[n] = index.Symbol{ID: index.SymbolID(id), Key: index.Key(k), Name: nm, Kind: kind, Span: sp, Selection: sp}
	}
	return index.Facts{Symbols: syms}
}
func querySymbols(count int) index.Facts {
	return makeSyms(count, "%d", "wanted/item", "candidate", "resource", 1)
}
func indexTicketCases() {
	i, uri := generousIndex("tickets"), source.URI("file:///tickets.yaml")
	old, newer := rec(i.Begin(uri, "scope", 1))("ticket-first-begin"), rec(i.Begin(uri, "scope", 2))("ticket-newer-begin")
	chk(kv{"stale-ticket-cannot-commit", isErr(i.Commit(old, defFacts("obsolete", "old", 0)))(index.ErrStaleTicket)}, kv{"newest-ticket-commits", snd(i.Commit(newer, defFacts("current", "new", 0))) == nil})
	file, found, state := i.GetFile(uri)
	chk(kv{"newest-file-fresh", found && file.Fresh && file.Revision == 2 && state.Pending == 0}, kv{"ticket-cannot-replay", isErr(i.Commit(newer, defFacts("replayed", "replay", 0)))(index.ErrStaleTicket)}, kv{"lower-revision-rejected", snd(i.Begin(uri, "scope", 1)) != nil})
	beforeDel := rec(i.Begin(uri, "scope", 3))("ticket-before-delete")
	check("remove-pending-file", snd(i.Remove(uri)) == nil)
	recreated := rec(i.Begin(uri, "scope", 3))("same-revision-recreation")
	chk(kv{"recreated-file-commits", snd(i.Commit(recreated, defFacts("recreated", "replacement", 0))) == nil}, kv{"deleted-ticket-cannot-resurrect", isErr(i.Commit(beforeDel, defFacts("resurrected", "obsolete", 0)))(index.ErrStaleTicket)})
	d1, other := fst(i.Definitions("scope", "recreated")), generousIndex("other-instance")
	first := rec(i.Begin("file:///shared.yaml", "scope", 1))("cross-instance-source-ticket")
	rec(other.Begin("file:///shared.yaml", "scope", 1))("cross-instance-destination-ticket")
	_, _, before := i.GetFile(uri)
	ch, err := i.Remove("file:///not-known.yaml")
	_, _, after := i.GetFile(uri)
	chk(kv{"recreation-survives-old-result", len(d1) == 1 && d1[0].URI == uri}, kv{"deleted-definition-not-restored", len(fst(i.Definitions("scope", "resurrected"))) == 0}, kv{"cross-instance-ticket-rejected", isErr(other.Commit(first, defFacts("wrong-instance", "same-counter", 0)))(index.ErrStaleTicket)}, kv{"remove-unknown-is-noop", err == nil && exactAffected(ch) && before.Generation == after.Generation})
}
func indexReuseCases() {
	i, uri, caller, facts := generousIndex("reuse"), source.URI("file:///reuse.yaml"), source.URI("file:///reuse-caller.yaml"), defFacts("target", "unchanged", 4)
	rec(commitIndexFile(i, uri, "scope", 1, facts))("reuse-original-commit")
	rec(commitIndexFile(i, caller, "scope", 1, refFacts("target", 0)))("reuse-dependent-commit")
	stale, ticket := rec(i.Begin(uri, "scope", 2))("reuse-first-ticket"), rec(i.Begin(uri, "scope", 3))("reuse-new-ticket")
	defs, pend := i.Definitions("scope", "target")
	file, found, _ := i.GetFile(uri)
	chk(kv{"reuse-stale-ticket-rejected", isErr(i.Reuse(stale))(index.ErrStaleTicket)}, kv{"reuse-pending-locations-hidden", len(defs) == 0 && pend.Pending == 1 && found && !file.Fresh && len(file.Facts.Symbols) == 0})
	ch, err := i.Reuse(ticket)
	defs, ready := i.Definitions("scope", "target")
	file, found, _ = i.GetFile(uri)
	chk(kv{"reuse-restores-new-revision", err == nil && found && file.Fresh && file.Revision == 3 && reflect.DeepEqual(file.Facts, facts) && len(defs) == 1 && defs[0].Revision == 3}, kv{"reuse-advances-generation-without-caller-reparse", !ch.SemanticChanged && exactAffected(ch, uri) && ready.Pending == 0 && ready.Generation > pend.Generation}, kv{"reuse-preserves-reverse-dependencies", reflect.DeepEqual(fst(i.Dependents("scope", "target")), []source.URI{caller})}, kv{"reuse-ticket-cannot-replay", isErr(i.Reuse(ticket))(index.ErrStaleTicket)})
	moved := rec(i.Begin(uri, "other-scope", 4))("reuse-scope-change-begins")
	chk(kv{"reuse-rejects-different-scope", isErr(i.Reuse(moved))(index.ErrNoPrevious)}, kv{"reuse-fallback-commit-keeps-ticket", snd(i.Commit(moved, defFacts("other-target", "changed-scope", 10))) == nil}, kv{"reuse-fallback-releases-old-scope", len(fst(i.Definitions("scope", "target"))) == 0})
	del := rec(i.Begin(uri, "other-scope", 5))("reuse-ticket-before-remove")
	check("reuse-remove-file", snd(i.Remove(uri)) == nil)
	recreated := rec(i.Begin(uri, "other-scope", 5))("reuse-recreated-ticket")
	chk(kv{"reuse-deleted-ticket-rejected", isErr(i.Reuse(del))(index.ErrStaleTicket)}, kv{"reuse-cannot-resurrect-removed-facts", isErr(i.Reuse(recreated))(index.ErrNoPrevious)}, kv{"reuse-new-empty-summary-commit", snd(i.Commit(recreated, index.Facts{})) == nil})
	emp, other := rec(i.Begin(uri, "other-scope", 6))("reuse-empty-summary-ticket"), generousIndex("reuse-other-instance")
	rec(other.Begin(uri, "other-scope", 6))("reuse-other-instance-ticket")
	li, ok := consumerIndex("reuse-large", index.Limits{Files: 1, Symbols: 20000, References: 1, Bytes: 4 << 20}), true
	rec(commitIndexFile(li, "file:///large.yaml", "scope", 1, makeSyms(20000, "symbol-%05d", "symbol-%05d", "", "resource", 0)))("reuse-large-commit")
	alloc := measureAlloc(func() {
		for rev := source.Revision(2); rev <= 5 && ok; rev++ {
			t, e1 := li.Begin("file:///large.yaml", "scope", rev)
			ok = e1 == nil && snd(li.Reuse(t)) == nil
		}
	})
	chk(kv{"reuse-empty-summary-is-a-commit", snd(i.Reuse(emp)) == nil}, kv{"reuse-cross-instance-rejected", isErr(other.Reuse(emp))(index.ErrStaleTicket)}, kv{"reuse-does-not-copy-large-summary", ok && alloc < 1<<20})
}
func indexDependencyCases() {
	i, caller, other, def := generousIndex("dependencies"), source.URI("file:///a-caller.yaml"), source.URI("file:///b-caller.yaml"), source.URI("file:///definition.yaml")
	rec(commitIndexFile(i, caller, "root", 1, refFacts("missing", 0)))("unresolved-use-committed")
	uses := fst(i.References("root", "missing"))
	ch1, e1 := commitIndexFile(i, def, "root", 1, defFacts("missing", "signature-a", 0))
	ch2, e2 := commitIndexFile(i, def, "root", 2, defFacts("missing", "signature-a", 30))
	d2 := fst(i.Definitions("root", "missing"))
	ch3, e3 := commitIndexFile(i, def, "root", 3, defFacts("missing", "signature-b", 30))
	rec(commitIndexFile(i, other, "root", 1, refFacts("next", 0)))("next-key-caller-created")
	ch4, e4 := commitIndexFile(i, def, "root", 4, defFacts("next", "signature-b", 30))
	depOnly := defFacts("dependency-user", "opaque-dependency", 0)
	depOnly.Dependencies = []index.Key{"configuration"}
	rec(commitIndexFile(i, "file:///dependency-user.yaml", "root", 1, depOnly))("opaque-dependency-committed")
	chk(kv{"unresolved-reference-retained", len(uses) == 1 && uses[0].URI == caller && uses[0].Reference.Target == "missing"}, kv{"missing-target-has-dependent", reflect.DeepEqual(fst(i.Dependents("root", "missing")), []source.URI{caller})}, kv{"new-target-wakes-missing-caller", e1 == nil && ch1.SemanticChanged && exactAffected(ch1, caller, def)}, kv{"location-only-not-semantic", e2 == nil && !ch2.SemanticChanged && exactAffected(ch2, def)}, kv{"location-only-updates-navigation", len(d2) == 1 && d2[0].Revision == 2 && d2[0].Symbol.Selection == (source.Span{Start: 33, End: 38})}, kv{"signature-change-wakes-caller", e3 == nil && ch3.SemanticChanged && exactAffected(ch3, caller, def)}, kv{"shape-change-cannot-hide-behind-digest", e4 == nil && ch4.SemanticChanged && exactAffected(ch4, caller, other, def)}, kv{"old-key-removed", len(fst(i.Definitions("root", "missing"))) == 0}, kv{"dependency-without-location", reflect.DeepEqual(fst(i.Dependents("root", "configuration")), []source.URI{"file:///dependency-user.yaml"}) && len(fst(i.References("root", "configuration"))) == 0})
	pend := rec(i.Begin(other, "root", 2))("pending-reference-begin")
	uPend, stPend := i.References("root", "next")
	file, found, _ := i.GetFile(other)
	chk(kv{"pending-location-not-published", len(uPend) == 0 && stPend.Pending == 1 && found && !file.Fresh && len(file.Facts.References) == 0}, kv{"pending-reference-still-invalidatable", reflect.DeepEqual(fst(i.Dependents("root", "next")), []source.URI{other})}, kv{"pending-reference-replaced", snd(i.Commit(pend, refFacts("other", 40))) == nil}, kv{"old-reverse-dependency-removed", len(fst(i.Dependents("root", "next"))) == 0})
}
func indexIdentityCases() {
	i := generousIndex("identities")
	rec(commitIndexFile(i, "file:///first.yaml", "scope-a", 1, defFacts("shared", "first", 0)))("first-scoped-definition")
	rec(commitIndexFile(i, "file:///second.yaml", "scope-b", 1, defFacts("shared", "second", 0)))("second-scoped-definition")
	dFirst, stA := i.Definitions("scope-a", "shared")
	rec(i.Begin("file:///pending-b.yaml", "scope-b", 1))("scope-b-pending-created")
	curA, curB := snd(i.Definitions("scope-a", "shared")), snd(i.Definitions("scope-b", "shared"))
	rec(commitIndexFile(i, "file:///duplicate.yaml", "scope-a", 1, defFacts("shared", "duplicate", 0)))("duplicate-definition-accepted")
	dDup := fst(i.Definitions("scope-a", "shared"))
	ch, err := i.Remove("file:///first.yaml")
	dAfter := fst(i.Definitions("scope-a", "shared"))
	rec(commitIndexFile(i, "file:///opaque-a.yaml", "left\x00right", 1, defFacts("tail", "opaque-a", 0)))("opaque-composite-a")
	rec(commitIndexFile(i, "file:///opaque-b.yaml", "left", 1, defFacts("right\x00tail", "opaque-b", 0)))("opaque-composite-b")
	dOp := fst(i.Definitions("left\x00right", "tail"))
	sr1, es1 := i.Symbols("scope-a", "shared", 1)
	rec(commitIndexFile(i, "file:///another.yaml", "scope-a", 1, defFacts("shared-extra", "more", 0)))("symbol-search-extra-input")
	sr2, es2 := i.Symbols("scope-a", "shared", 1)
	chk(kv{"scope-isolates-same-key", len(dFirst) == 1 && dFirst[0].URI == "file:///first.yaml"}, kv{"scope-state-isolated", curA.Generation == stA.Generation && curA.Pending == 0 && curB.Pending == 1}, kv{"duplicate-targets-not-collapsed", len(dDup) == 2 && dDup[0].URI != dDup[1].URI}, kv{"delete-removes-only-one-definition", err == nil && ch.SemanticChanged && len(dAfter) == 1 && dAfter[0].URI == "file:///duplicate.yaml"}, kv{"opaque-key-does-not-collide", len(dOp) == 1 && dOp[0].URI == "file:///opaque-a.yaml"}, kv{"workspace-symbol-filter", es1 == nil && len(sr1.Items) == 1 && sr1.Items[0].URI == "file:///duplicate.yaml" && !sr1.Truncated}, kv{"workspace-symbol-explicit-truncation", es2 == nil && len(sr2.Items) == 1 && sr2.Truncated && sr2.Items[0].URI == "file:///another.yaml"}, kv{"workspace-symbol-zero-limit-rejected", snd(i.Symbols("scope-a", "", 0)) != nil})
}
func indexSymbolOrderCases() {
	i, valid := generousIndex("symbol-order"), true
	sym := func(id string, s, e int) index.Symbol {
		return index.Symbol{ID: index.SymbolID(id), Key: "shared-key", Name: "match-" + id, Kind: "resource", Span: source.Span{Start: s, End: e}, Selection: source.Span{Start: s, End: e}}
	}
	put := func(u source.URI, sc index.Scope, ss ...index.Symbol) {
		valid = valid && snd(commitIndexFile(i, u, sc, 1, index.Facts{Symbols: ss})) == nil
	}
	put("file:///b.yaml", "search", sym("z", 5, 8), sym("b", 1, 4), sym("a", 1, 4), sym("early", 0, 8), sym("short", 1, 3))
	put("file:///c.yaml", "search", sym("only", 0, 3))
	put("file:///a.yaml", "search", sym("late", 8, 9), sym("early", 1, 3))
	put("file:///0-pending.yaml", "search", sym("hidden", 0, 3))
	put("file:///0-foreign.yaml", "elsewhere", sym("hidden", 0, 3))
	check("symbol-order-fixture", valid && snd(i.Begin("file:///0-pending.yaml", "search", 2)) == nil)
	want := []string{"file:///a.yaml#early", "file:///a.yaml#late", "file:///b.yaml#early", "file:///b.yaml#short", "file:///b.yaml#a", "file:///b.yaml#b", "file:///b.yaml#z", "file:///c.yaml#only"}
	eq := func(a index.Definition, b string) bool { return string(a.URI)+"#"+string(a.Symbol.ID) == b }
	for _, lim := range []int{1, 2, 3, 5, 8, 9} {
		ok, sub := true, want[:min(lim, len(want))]
		for range 16 {
			res, err := i.Symbols("search", "match-", lim)
			ok = ok && err == nil && res.Truncated == (len(want) > lim) && res.State.Pending == 1 && slices.EqualFunc(res.Items, sub, eq)
		}
		b, err := i.SymbolsWithPrefixContext(context.Background(), "search", "", "match-", lim, 100)
		chk(kv{fmt.Sprintf("workspace-symbol-stable-top-%d", lim), ok}, kv{fmt.Sprintf("query-context-stable-top-%d", lim), err == nil && b.Complete && b.Truncated == (len(want) > lim) && b.State.Pending == 1 && slices.EqualFunc(b.Items, sub, eq)})
	}
	res, err := i.Symbols("search", "MATCH-", 5)
	check("workspace-symbol-no-match-not-truncated", err == nil && len(res.Items) == 0 && !res.Truncated)
}
func indexPrefixCases() {
	i, facts := consumerIndex("prefix", index.Limits{Files: 4, Symbols: 2048, References: 4, Bytes: 1 << 20}), defFacts("wanted/item", "target", 0)
	facts.Symbols[0].Name = "candidate"
	rec(commitIndexFile(i, "file:///a.yaml", "scope", 1, makeSyms(1001, "%d", "foreign/%d", "candidate", "declaration", 2)))("prefix-foreign-population")
	rec(commitIndexFile(i, "file:///z.yaml", "scope", 1, facts))("prefix-target-population")
	all, eAll := i.Symbols("scope", "candidate", 1)
	sel, eSel := i.SymbolsWithPrefix("scope", "wanted/", "candidate", 1)
	bnd, eBnd := i.SymbolsWithPrefixContext(context.Background(), "scope", "wanted/", "candidate", 1, 1004)
	miss, eMiss := i.SymbolsWithPrefix("scope", "wanted/", "absent", 1)
	e1 := snd(commitIndexFile(i, "file:///zz.yaml", "scope", 1, facts))
	sel2, e2 := i.SymbolsWithPrefix("scope", "wanted/", "", 1)
	e3 := snd(i.Begin("file:///z.yaml", "scope", 2))
	sel3, e4 := i.SymbolsWithPrefix("scope", "wanted/", "", 1)
	chk(kv{"prefix-unfiltered-bound", eAll == nil && all.Truncated && len(all.Items) == 1 && all.Items[0].URI == "file:///a.yaml"}, kv{"prefix-before-limit", eSel == nil && !sel.Truncated && len(sel.Items) == 1 && sel.Items[0].URI == "file:///z.yaml"}, kv{"query-context-prefix-before-limit", eBnd == nil && bnd.Complete && !bnd.Truncated && bnd.Work == 1004 && len(bnd.Items) == 1 && bnd.Items[0].URI == "file:///z.yaml"}, kv{"prefix-and-name", eMiss == nil && !miss.Truncated && len(miss.Items) == 0}, kv{"prefix-truncation-preserved", e1 == nil && e2 == nil && sel2.Truncated && len(sel2.Items) == 1 && sel2.Items[0].URI == "file:///z.yaml"}, kv{"prefix-pending-hidden", e3 == nil && e4 == nil && !sel3.Truncated && len(sel3.Items) == 1 && sel3.Items[0].URI == "file:///zz.yaml" && sel3.State.Pending == 1})
}
func indexQueryContextCases() {
	bg, i := context.Background(), consumerIndex("query-budget", index.Limits{Files: 64, Symbols: 1024, References: 4, Bytes: 1 << 20})
	rec(commitIndexFile(i, "file:///query.yaml", "scope", 1, querySymbols(260)))("query-budget-populated")
	for n := range 20 {
		rec(i.Begin(source.URI(fmt.Sprintf("file:///empty-%d.yaml", n)), "empty", 1))(fmt.Sprintf("query-empty-begin-%d", n))
	}
	chkQErr := func(name string, ctx context.Context, sc index.Scope, pfx index.Key, q string, l, b, w int, want error) {
		g, e := i.SymbolsWithPrefixContext(ctx, sc, pfx, q, l, b)
		check(name, errors.Is(e, want) && !g.Complete && g.Items == nil && g.Work == w)
	}
	chkQErr("query-no-match-budget", bg, "scope", "unmatched/", "absent", 2, 7, 7, index.ErrQueryBudget)
	chkQErr("query-budget-discards-partial-items", bg, "scope", "wanted/", "candidate", 2, 7, 7, index.ErrQueryBudget)
	chkQErr("query-pending-files-cost-work", bg, "empty", "", "", 1, 5, 5, index.ErrQueryBudget)
	chkQErr("query-already-canceled", canceledCtx(), "scope", "", "", 1, 1000, 0, context.Canceled)
	g1, e1 := i.SymbolsWithPrefixContext(bg, "scope", "wanted/", "candidate", 2, 261)
	g2, e2 := i.SymbolsWithPrefixContext(bg, "scope", "wanted/", "absent", 2, 261)
	g6, e6 := i.SymbolsWithPrefixContext(bg, "empty", "", "", 1, 20)
	g7, e7 := i.SymbolsWithPrefixContext(bg, "unknown", "", "", 1, 1)
	leg, eLeg := i.Symbols("unknown", "", 1)
	chk(kv{"query-result-cap-independent-of-work", e1 == nil && g1.Complete && g1.Truncated && g1.Work == 261 && len(g1.Items) == 2 && g1.Items[0].Symbol.Span.Start == 0 && g1.Items[1].Symbol.Span.Start == 1}, kv{"query-complete-no-match-costs-work", e2 == nil && g2.Complete && !g2.Truncated && g2.Work == 261 && len(g2.Items) == 0}, kv{"query-pending-scan-not-discovery-proof", e6 == nil && g6.Complete && len(g6.Items) == 0 && g6.State.Pending == 20 && g6.Work == 20}, kv{"query-empty-scope-stable-generation", e7 == nil && g7.Complete && g7.State.Generation == 0 && g7.Work == 0 && len(g7.Items) == 0}, kv{"query-legacy-empty-scope-generation-preserved", eLeg == nil && leg.State.Generation > 0}, kv{"query-reject-nil-context", snd(i.SymbolsWithPrefixContext(nil, "scope", "", "", 1, 1)) != nil}, kv{"query-reject-result-limit", snd(i.SymbolsWithPrefixContext(bg, "scope", "", "", 0, 1)) != nil}, kv{"query-reject-work-limit", snd(i.SymbolsWithPrefixContext(bg, "scope", "", "", 1, 0)) != nil})
	for _, tc := range []struct {
		id, name string
		cnt      int
	}{{"same", "query-same-scope-change-rejected", 260}, {"final", "query-final-scope-change-rejected", 1}, {"other", "query-unrelated-scope-change-accepted", 260}, {"recreate", "query-scope-recreation-rejected", 260}, {"cancel", "query-mid-traversal-cancel-discards-items", 260}} {
		mi, mutOK := consumerIndex("query-mutation-"+tc.id, index.Limits{Files: 4, Symbols: 1024, References: 4, Bytes: 1 << 20}), true
		rec(commitIndexFile(mi, "file:///query.yaml", "scope", 1, querySymbols(tc.cnt)))("query-mutation-populated-" + tc.id)
		base, cancel := context.WithCancel(bg)
		g, err := mi.SymbolsWithPrefixContext(&queryActionContext{Context: base, fn: func() {
			if tc.id == "cancel" {
				cancel()
				return
			}
			tgt := index.Scope("scope")
			if tc.id == "other" {
				tgt = "unrelated"
			} else if tc.id == "recreate" {
				mutOK = mutOK && snd(mi.Remove("file:///query.yaml")) == nil
			}
			mutOK = mutOK && snd(commitIndexFile(mi, "file:///changed.yaml", tgt, 1, querySymbols(1))) == nil
		}}, "scope", "wanted/", "candidate", 2, 1000)
		cancel()
		ok := errors.Is(err, context.Canceled) && !g.Complete && g.Items == nil && g.Work > 0 && g.Work < 261
		if tc.id == "other" {
			ok = mutOK && err == nil && g.Complete && g.Truncated && g.Work == 261 && len(g.Items) == 2
		} else if tc.id != "cancel" {
			ok = mutOK && errors.Is(err, index.ErrQueryChanged) && !g.Complete && g.Items == nil && ((tc.id == "final" && g.Work == 2) || (tc.id != "final" && g.Work > 0))
		}
		check(tc.name, ok)
	}
	ci, bgOK := consumerIndex("query-concurrent", index.Limits{Files: 1, Symbols: 260, References: 1, Bytes: 1 << 20}), true
	if snd(commitIndexFile(ci, "file:///changing.yaml", "scope", 1, querySymbols(260))) != nil {
		check("query-concurrent-populated", false)
	} else {
		done := make(chan error, 1)
		go func() {
			for rev := 2; rev <= 100; rev++ {
				f := querySymbols(260)
				for n := range f.Symbols {
					f.Symbols[n].Name = fmt.Sprintf("revision-%d", rev)
				}
				if _, err := commitIndexFile(ci, "file:///changing.yaml", "scope", source.Revision(rev), f); err != nil {
					done <- err
					return
				}
			}
			done <- nil
		}()
		for range 100 {
			if res, err := ci.SymbolsWithPrefixContext(bg, "scope", "", "", 260, 261); errors.Is(err, index.ErrQueryChanged) {
				bgOK = bgOK && !res.Complete && res.Items == nil
			} else {
				bgOK = bgOK && err == nil && res.Complete && !slices.ContainsFunc(res.Items, func(it index.Definition) bool {
					return it.Revision != res.Items[0].Revision || it.Symbol.Name != res.Items[0].Symbol.Name
				})
			}
		}
		writerErr := <-done
		res, err := ci.SymbolsWithPrefixContext(bg, "scope", "", "", 260, 261)
		chk(kv{"query-concurrent-no-mixed-generation", bgOK && writerErr == nil}, kv{"query-concurrent-final-generation", err == nil && res.Complete && res.Work == 261 && len(res.Items) == 260 && res.Items[0].Revision == 100 && res.Items[0].Symbol.Name == "revision-100"})
	}
	qm := generousIndex("query-membership")
	for _, uri := range []source.URI{"file:///c", "file:///a", "file:///b"} {
		rec(commitIndexFile(qm, uri, "old", 1, querySymbols(1)))("query-membership-populate-" + string(uri))
	}
	q := func(sc index.Scope) (index.SymbolQueryResult, error) {
		return qm.SymbolsWithPrefixContext(bg, sc, "", "", 8, 20)
	}
	t, bad := rec(qm.Begin("file:///a", "new", 2))("query-membership-move-begin"), querySymbols(1)
	old1, oe1 := q("old")
	ns1, ne1 := q("new")
	bad.Symbols[0].Span.End = -1
	eBad := snd(qm.Commit(t, bad))
	old2, oe2 := q("old")
	ns2, ne2 := q("new")
	rec(qm.Commit(t, querySymbols(1)))("query-membership-move-commit")
	rec(qm.Remove("file:///c"))("query-membership-remove-first")
	old3, e3 := q("old")
	rec(commitIndexFile(qm, "file:///c", "old", 1, querySymbols(1)))("query-membership-recreate")
	old4, e4 := q("old")
	chk(kv{"query-membership-both-scopes-pending", oe1 == nil && ne1 == nil && old1.State.Pending == 1 && ns1.State.Pending == 1 && old1.Work == 5 && ns1.Work == 1 && len(old1.Items) == 2 && len(ns1.Items) == 0}, kv{"query-membership-invalid-commit-rejected", eBad != nil}, kv{"query-membership-invalid-commit-stays-pending", oe2 == nil && ne2 == nil && old2.State.Pending == 1 && ns2.State.Pending == 1 && len(old2.Items) == 2 && len(ns2.Items) == 0}, kv{"query-membership-links-after-detach", e3 == nil && old3.Complete && old3.Work == 2 && old3.State.Pending == 0 && len(old3.Items) == 1 && old3.Items[0].URI == "file:///b"}, kv{"query-membership-order-independent-of-insertion", e4 == nil && old4.Work == 4 && len(old4.Items) == 2 && old4.Items[0].URI == "file:///b" && old4.Items[1].URI == "file:///c"})
	ai, valid := consumerIndex("query-allocation", index.Limits{Files: 50000, Symbols: 1, References: 1, Bytes: 8 << 20}), true
	for n := range 50000 {
		if snd(commitIndexFile(ai, source.URI(fmt.Sprintf("file:///empty-%05d.yaml", n)), "scope", 1, index.Facts{})) != nil {
			check("query-allocation-populated", false)
			return
		}
	}
	alloc := measureAlloc(func() {
		for range 3 {
			g, e := ai.SymbolsWithPrefixContext(bg, "scope", "", "absent", 1, 1)
			valid = valid && errors.Is(e, index.ErrQueryBudget) && !g.Complete && g.Items == nil && g.Work == 1
		}
	})
	check("query-small-budget-no-all-uri-snapshot", valid && alloc < 512*1024)
	runtime.KeepAlive(ai)
}
func indexSymbolAllocationCase() {
	const files, perFile, limit, queries, allocLimit = 20, 1000, 10, 4, 1024 * 1024
	i, valid := consumerIndex("symbol-query-allocation", index.Limits{Files: files, Symbols: files * perFile, References: 1, Bytes: 8 << 20}), true
	for file := range files {
		valid = valid && snd(commitIndexFile(i, source.URI(fmt.Sprintf("file:///query-%02d.yaml", file)), "query", 1, makeSyms(perFile, "symbol-%04d", "shared-key", "match", "resource", 2))) == nil
	}
	chk(kv{"symbol-query-large-input", valid}, kv{"symbol-query-warmup", snd(i.Symbols("query", "match", limit)) == nil})
	alloc := measureAlloc(func() {
		for range queries {
			res, err := i.Symbols("query", "match", limit)
			valid = valid && err == nil && len(res.Items) == limit && res.Truncated
			runtime.KeepAlive(res)
		}
	})
	runtime.KeepAlive(i)
	chk(kv{"symbol-query-large-input-correct", valid}, kv{"symbol-query-temporary-allocation-bounded", alloc < allocLimit}, kv{"symbol-query-allocation-evidence-written", emitErr(map[string]any{"symbolQuery": map[string]any{"symbols": files * perFile, "limit": limit, "queries": queries, "totalAllocBytes": alloc, "allocationLimit": allocLimit}})})
}
func indexScopeMoveCases() {
	i, uri := generousIndex("scope-moves"), source.URI("file:///moving.yaml")
	rec(commitIndexFile(i, "file:///a-use.yaml", "a", 1, refFacts("old-key", 0)))("scope-move-old-caller")
	rec(commitIndexFile(i, "file:///c-use.yaml", "c", 1, refFacts("new-key", 0)))("scope-move-new-caller")
	rec(commitIndexFile(i, uri, "a", 1, defFacts("old-key", "old", 0)))("scope-move-definition")
	rec(i.Begin(uri, "a", 2))("scope-move-first-invalidation")
	check("repeated-begin-not-double-pending", snd(i.Begin(uri, "a", 2)) == nil && snd(i.Definitions("a", "old-key")).Pending == 1)
	rec(i.Begin(uri, "b", 2))("scope-move-intermediate")
	t := rec(i.Begin(uri, "c", 2))("scope-move-final-ticket")
	defs, oldSt := i.Definitions("a", "old-key")
	chk(kv{"pending-definitions-not-published", len(defs) == 0 && oldSt.Pending == 1}, kv{"scope-move-clears-intermediate", snd(i.Definitions("b", "old-key")).Pending == 0 && snd(i.Definitions("c", "new-key")).Pending == 1})
	ch, err := i.Commit(t, defFacts("new-key", "new", 0))
	old, oldSt2 := i.Definitions("a", "old-key")
	cur, finSt2 := i.Definitions("c", "new-key")
	chk(kv{"scope-move-wakes-both-sides", err == nil && ch.SemanticChanged && exactAffected(ch, "file:///a-use.yaml", "file:///c-use.yaml", uri)}, kv{"scope-move-commits-only-final-scope", len(old) == 0 && len(cur) == 1 && cur[0].URI == uri && oldSt2.Pending == 0 && finSt2.Pending == 0})
}
func indexCopyCases() {
	i, facts := generousIndex("copies"), refFacts("target", 0)
	facts.Dependencies = []index.Key{"extra"}
	rec(commitIndexFile(i, "file:///copy.yaml", "scope", 1, facts))("copy-input-commit")
	facts.Symbols[0].Name, facts.References[0].Target, facts.Dependencies[0] = "changed-input", "changed-input", "changed-input"
	file, found, _ := i.GetFile("file:///copy.yaml")
	check("caller-cannot-mutate-facts", found && len(file.Facts.Symbols) == 1 && len(file.Facts.References) == 1 && len(file.Facts.Dependencies) == 1 && file.Facts.Symbols[0].Name == "caller" && file.Facts.References[0].Target == "target" && file.Facts.Dependencies[0] == "extra")
	file.Facts.Symbols[0].Name, file.Facts.References[0].Target, file.Facts.Dependencies[0] = "changed-output", "changed-output", "changed-output"
	again, found, _ := i.GetFile("file:///copy.yaml")
	defs, uses := fst(i.Definitions("scope", "caller")), fst(i.References("scope", "target"))
	defs[0].Symbol.Name, uses[0].Reference.Target = "changed-definition", "changed-reference"
	chk(kv{"file-query-copies-facts", found && len(again.Facts.Symbols) == 1 && len(again.Facts.References) == 1 && len(again.Facts.Dependencies) == 1 && again.Facts.Symbols[0].Name == "caller" && again.Facts.References[0].Target == "target" && again.Facts.Dependencies[0] == "extra"}, kv{"definition-query-isolated", len(fst(i.Definitions("scope", "caller"))) == 1 && fst(i.Definitions("scope", "caller"))[0].Symbol.Name == "caller"}, kv{"reference-query-isolated", len(fst(i.References("scope", "target"))) == 1 && fst(i.References("scope", "target"))[0].Reference.Target == "target"})
	facts = refFacts("target", 0)
	facts.Symbols, facts.References, facts.Dependencies = append(facts.Symbols, index.Symbol{ID: "child", Key: "child", Name: "child", Span: source.Span{Start: 4, End: 8}, Selection: source.Span{Start: 4, End: 8}}), append(facts.References, index.Reference{Target: "another", Span: source.Span{Start: 5, End: 6}}), []index.Key{"alpha", "beta"}
	rec(commitIndexFile(i, "file:///order.yaml", "scope", 1, facts))("order-baseline")
	facts.Symbols[0], facts.Symbols[1], facts.References[0], facts.References[1], facts.Dependencies[0], facts.Dependencies[1] = facts.Symbols[1], facts.Symbols[0], facts.References[1], facts.References[0], facts.Dependencies[1], facts.Dependencies[0]
	ch, err := commitIndexFile(i, "file:///order.yaml", "scope", 2, facts)
	check("array-order-does-not-change-semantics", err == nil && !ch.SemanticChanged && exactAffected(ch, "file:///order.yaml"))
}
func indexInputCases() {
	i := generousIndex("invalid-input")
	check("empty-uri-rejected", snd(i.Begin("", "scope", 1)) != nil)
	for n, c := range []struct {
		name string
		fn   func(*index.Facts)
	}{{"empty-symbol-id", func(f *index.Facts) { f.Symbols[0].ID = "" }}, {"empty-symbol-key", func(f *index.Facts) { f.Symbols[0].Key = "" }}, {"duplicate-symbol-id", func(f *index.Facts) { f.Symbols = append(f.Symbols, f.Symbols[0]) }}, {"negative-span", func(f *index.Facts) { f.Symbols[0].Span.Start = -1 }}, {"reversed-span", func(f *index.Facts) { f.Symbols[0].Span.End = -1 }}, {"selection-outside-span", func(f *index.Facts) { f.Symbols[0].Selection.End = 21 }}, {"empty-reference-target", func(f *index.Facts) { f.References[0].Target = "" }}, {"negative-reference-span", func(f *index.Facts) { f.References[0].Span.Start = -1 }}, {"empty-dependency-key", func(f *index.Facts) { f.Dependencies = []index.Key{""} }}} {
		facts := refFacts("target", 0)
		c.fn(&facts)
		t, be := i.Begin("file:///invalid.yaml", "scope", source.Revision(n+1))
		ce := snd(i.Commit(t, facts))
		file, found, _ := i.GetFile("file:///invalid.yaml")
		chk(kv{"reject-" + c.name, be == nil && ce != nil && found && !file.Fresh && len(file.Facts.Symbols) == 0}, kv{"recover-" + c.name, snd(i.Commit(t, refFacts("target", 0))) == nil})
	}
}
func indexLimitCases() {
	chk(kv{"zero-index-limits-rejected", snd(index.New(index.Limits{})) != nil}, kv{"negative-index-limits-rejected", snd(index.New(index.Limits{Files: -1, Symbols: 1, References: 1, Bytes: 100})) != nil})
	fl := consumerIndex("file-limit", index.Limits{Files: 1, Symbols: 8, References: 8, Bytes: 4096})
	rec(commitIndexFile(fl, "file:///one.yaml", "scope", 1, defFacts("first", "first", 0)))("file-limit-first-file")
	check("file-limit-explicit", isErr(fl.Begin("file:///two.yaml", "scope", 1))(index.ErrLimit))
	rec(fl.Remove("file:///one.yaml"))("file-limit-removal")
	rec(commitIndexFile(fl, "file:///two.yaml", "scope", 1, defFacts("second", "second", 0)))("file-limit-capacity-recovers")
	for _, kind := range []string{"symbols", "references", "bytes"} {
		lim, facts := index.Limits{Files: 4, Symbols: 4, References: 4, Bytes: 4096}, defFacts("first", "first", 0)
		if kind == "symbols" {
			lim.Symbols, facts.Symbols = 1, append(facts.Symbols, index.Symbol{ID: "second", Key: "second"})
		} else if kind == "references" {
			lim.References, facts.Dependencies = 1, []index.Key{"one", "two"}
		} else {
			lim.Bytes, facts.Symbols[0].Name = 256, fmt.Sprintf("%0300d", 1)
		}
		i := consumerIndex("limit-"+kind, lim)
		t, be := i.Begin("file:///bound.yaml", "scope", 1)
		eLim, re := snd(i.Commit(t, facts)), snd(i.Commit(t, defFacts("small", "small", 0)))
		file, found, st := i.GetFile("file:///bound.yaml")
		chk(kv{kind + "-limit-explicit", be == nil && errors.Is(eLim, index.ErrLimit)}, kv{kind + "-limit-recoverable", re == nil && found && file.Fresh && st.Pending == 0})
	}
}
func indexRetentionCase() {
	i, valid := generousIndex("summary-retention"), true
	growth := heapDelta(func() {
		for n := range 16 {
			text := fmt.Sprintf("resource-%03d", n) + strings.Repeat("x", 1024*1024)
			f := defFacts(index.Key(fmt.Sprintf("resource-%03d", n)), "summary", 0)
			f.Symbols[0].Name = text[:12]
			valid = valid && snd(commitIndexFile(i, source.URI(fmt.Sprintf("file:///resource-%03d.yaml", n)), "scope", 1, f)) == nil
		}
	})
	res, err := i.Symbols("scope", "resource-", 32)
	chk(kv{"retained-summaries-usable", valid && err == nil && len(res.Items) == 16}, kv{"summaries-do-not-retain-source-storage", growth < 8*1024*1024}, kv{"index-evidence-written", emitErr(map[string]any{"summaryCount": 16, "sourceBytesPerSummary": 1024 * 1024, "retainedHeapGrowth": growth, "retentionLimit": 8 * 1024 * 1024})})
	runtime.KeepAlive(i)
}
func relationKey(kind, ns, name string) index.Key {
	return index.Key(kind + "\x00" + ns + "\x00" + name)
}
func relationNode(root yamlview.Node, path ...string) yamlview.Node {
	for _, field := range path {
		var next yamlview.Node
		for _, m := range root.Members() {
			if m.Key.Raw() == field {
				next = m.Value
				break
			}
		}
		root = next
	}
	return root
}
func parseFixture(uri source.URI, text string, rev source.Revision, refOnly bool) (relationInput, error) {
	s, err := source.New(uri, rev, text)
	if err != nil {
		return relationInput{}, err
	}
	v, err := yamlview.Parse(context.Background(), s)
	if err != nil || len(v.Documents()) != 1 || !v.Documents()[0].Complete() {
		return relationInput{}, fmt.Errorf("invalid fixture: %v", err)
	}
	root := v.Documents()[0].Root()
	kind, name, ns := relationNode(root, "kind").Raw(), relationNode(root, "metadata", "name"), relationNode(root, "metadata", "namespace").Raw()
	if refOnly {
		tk, use := "WorkflowTemplate", relationNode(root, "spec", "workflowTemplateRef", "name")
		if kind == "Application" {
			tk, use = "AppProject", relationNode(root, "spec", "project")
		}
		target := relationKey(tk, ns, use.Raw())
		return relationInput{s, index.Facts{SemanticDigest: sha256.Sum256([]byte(target)), References: []index.Reference{{Target: target, Span: use.Span()}}}}, nil
	}
	facts, semantic := index.Facts{Symbols: []index.Symbol{{ID: "resource", Key: relationKey(kind, ns, name.Raw()), Name: name.Raw(), Kind: kind, Span: root.Span(), Selection: name.Span()}}}, kind+"\x00"+ns+"\x00"+name.Raw()
	switch kind {
	case "Application":
		proj := relationNode(root, "spec", "project")
		facts.References, semantic = []index.Reference{{Target: relationKey("AppProject", ns, proj.Raw()), Span: proj.Span()}}, semantic+"\x00"+proj.Raw()
	case "Workflow", "WorkflowTemplate":
		t := relationNode(root, "spec", "templates").Elements()[0]
		tn := relationNode(t, "name")
		facts.Symbols = append(facts.Symbols, index.Symbol{ID: "template", Key: relationKey(kind+"/template", ns, name.Raw()+"/"+tn.Raw()), Name: tn.Raw(), Kind: "template", Span: t.Span(), Selection: tn.Span()})
		if kind == "WorkflowTemplate" {
			for _, dir := range []string{"inputs", "outputs"} {
				for _, p := range relationNode(t, dir, "parameters").Elements() {
					semantic += "\x00" + relationNode(p, "name").Raw()
				}
			}
			semantic += "\x00" + tn.Raw()
		} else {
			ref := relationNode(relationNode(t, "steps").Elements()[0].Elements()[0], "templateRef")
			rn, rtm := relationNode(ref, "name"), relationNode(ref, "template")
			facts.References = []index.Reference{{Target: relationKey("WorkflowTemplate", ns, rn.Raw()), Span: rn.Span()}, {Target: relationKey("WorkflowTemplate/template", ns, rn.Raw()+"/"+rtm.Raw()), Span: rtm.Span()}}
			semantic += "\x00" + tn.Raw() + "\x00" + rn.Raw() + "\x00" + rtm.Raw()
		}
	}
	facts.SemanticDigest = sha256.Sum256([]byte(semantic))
	return relationInput{s, facts}, nil
}
func putRelation(i *index.Index, in relationInput) (index.Change, error) {
	return commitIndexFile(i, in.snapshot.URI(), "fixture-partition", in.snapshot.Revision(), in.facts)
}
func relationSlice(s source.Snapshot, sp source.Span, want string) bool {
	t, e1 := s.Slice(sp)
	p, e2 := s.Position(sp.Start)
	o, e3 := s.Offset(p)
	return e1 == nil && t == want && e2 == nil && e3 == nil && o == sp.Start
}
func relationLifecycle(i *index.Index, name string, caller, def relationInput, key index.Key, want string) {
	_, e1 := putRelation(i, caller)
	u0 := fst(i.References("fixture-partition", key))
	check(name+"-real-yaml-unresolved-use", e1 == nil && len(fst(i.Definitions("fixture-partition", key))) == 0 && len(u0) == 1 && relationSlice(caller.snapshot, u0[0].Reference.Span, want))
	ch1, e2 := putRelation(i, def)
	d1, dup := fst(i.Definitions("fixture-partition", key)), rec(parseFixture(source.URI("file:///"+name+"-duplicate.yaml"), def.snapshot.Text(), 1, false))(name+"-duplicate-fixture-parsed")
	ch2, e3 := putRelation(i, dup)
	d2 := fst(i.Definitions("fixture-partition", key))
	ch3, e4 := i.Remove(dup.snapshot.URI())
	d3 := fst(i.Definitions("fixture-partition", key))
	chk(kv{name + "-real-yaml-target-arrives", e2 == nil && ch1.SemanticChanged && exactAffected(ch1, caller.snapshot.URI(), def.snapshot.URI()) && len(d1) == 1 && relationSlice(def.snapshot, d1[0].Symbol.Selection, want)}, kv{name + "-real-yaml-ambiguity-retained", e3 == nil && len(d2) == 2 && exactAffected(ch2, caller.snapshot.URI(), dup.snapshot.URI())}, kv{name + "-real-yaml-ambiguity-removed", e4 == nil && len(d3) == 1 && d3[0].URI == def.snapshot.URI() && exactAffected(ch3, caller.snapshot.URI(), dup.snapshot.URI())})
}
func relationCases() {
	for _, f := range []struct {
		name, caller, def, want string
		key                     index.Key
	}{{"cd", applicationRelationYAML, projectRelationYAML, "platform", relationKey("AppProject", "argocd", "platform")}, {"wf", workflowRelationYAML, templateRelationYAML, "run", relationKey("WorkflowTemplate/template", "ci", "shared/run")}} {
		caller, e1 := parseFixture(source.URI("file:///"+f.name+"-caller.yaml"), f.caller, 1, false)
		def, e2 := parseFixture(source.URI("file:///"+f.name+"-definition.yaml"), f.def, 1, false)
		check(f.name+"-real-yaml-parsed", e1 == nil && e2 == nil)
		i := generousIndex(f.name + "-relation")
		relationLifecycle(i, f.name, caller, def, f.key, f.want)
		if f.name == "wf" {
			text := strings.Replace(def.snapshot.Text(), "name: image", "name: image2", 1)
			for n, item := range [][2]string{{"input", text}, {"output", strings.Replace(text, "name: result", "name: report", 1)}} {
				ch, err := putRelation(i, rec(parseFixture(def.snapshot.URI(), item[1], source.Revision(n+2), false))("wf-"+item[0]+"-fixture-parsed"))
				check("wf-"+item[0]+"-signature-wakes-caller", err == nil && ch.SemanticChanged && exactAffected(ch, caller.snapshot.URI(), def.snapshot.URI()))
				text = item[1]
			}
			before, shifted := fst(i.Definitions("fixture-partition", f.key)), rec(parseFixture(def.snapshot.URI(), "# comment one\n# comment two\n"+text, 4, false))("wf-comment-fixture-parsed")
			ch, err := putRelation(i, shifted)
			after := fst(i.Definitions("fixture-partition", f.key))
			chk(kv{"wf-comment-keeps-caller-semantic-cache", err == nil && !ch.SemanticChanged && exactAffected(ch, def.snapshot.URI())}, kv{"wf-comment-refreshes-real-source-location", len(before) == 1 && len(after) == 1 && after[0].Revision == 4 && after[0].Symbol.Selection.Start > before[0].Symbol.Selection.Start && relationSlice(shifted.snapshot, after[0].Symbol.Selection, "run")})
		}
		ch, err := i.Remove(def.snapshot.URI())
		check(f.name+"-target-delete-restores-unresolved", err == nil && len(fst(i.Definitions("fixture-partition", f.key))) == 0 && exactAffected(ch, caller.snapshot.URI(), def.snapshot.URI()) && reflect.DeepEqual(fst(i.Dependents("fixture-partition", f.key)), []source.URI{caller.snapshot.URI()}))
	}
}
func referenceOnlyCases() {
	for _, f := range []struct {
		name, text, def, want string
		key                   index.Key
	}{{"cd-reference-only", applicationReferenceOnly, projectRelationYAML, "platform", relationKey("AppProject", "argocd", "platform")}, {"wf-reference-only", workflowReferenceOnly, templateRelationYAML, "shared", relationKey("WorkflowTemplate", "ci", "shared")}} {
		caller, e1 := parseFixture(source.URI("file:///"+f.name+"-caller.yaml"), f.text, 1, true)
		def, e2 := parseFixture(source.URI("file:///"+f.name+"-definition.yaml"), f.def, 1, false)
		check(f.name+"-fixture-parsed", e1 == nil && e2 == nil && len(caller.facts.Symbols) == 0 && len(caller.facts.References) == 1)
		i := generousIndex(f.name)
		relationLifecycle(i, f.name, caller, def, f.key, f.want)
		file, found, _ := i.GetFile(caller.snapshot.URI())
		syms, err := i.Symbols("fixture-partition", "", 1)
		shifted := rec(parseFixture(caller.snapshot.URI(), "# editor comment\n"+f.text, 2, true))(f.name + "-comment-fixture-parsed")
		ch1, eShift := putRelation(i, shifted)
		uses := fst(i.References("fixture-partition", f.key))
		ch2, eRmDef := i.Remove(def.snapshot.URI())
		chk(kv{f.name + "-no-synthetic-owner-in-symbol-search", found && file.Fresh && len(file.Facts.Symbols) == 0 && err == nil && len(syms.Items) == 1 && syms.Items[0].URI == def.snapshot.URI() && syms.Items[0].Symbol.Name == f.want && syms.Truncated == (len(def.facts.Symbols) > 1)}, kv{f.name + "-position-refresh-remains-local", eShift == nil && !ch1.SemanticChanged && exactAffected(ch1, caller.snapshot.URI()) && len(uses) == 1 && uses[0].Revision == 2 && relationSlice(shifted.snapshot, uses[0].Reference.Span, f.want)}, kv{f.name + "-target-delete-keeps-unresolved-use", eRmDef == nil && len(fst(i.Definitions("fixture-partition", f.key))) == 0 && exactAffected(ch2, caller.snapshot.URI(), def.snapshot.URI()) && reflect.DeepEqual(fst(i.Dependents("fixture-partition", f.key)), []source.URI{caller.snapshot.URI()})}, kv{f.name + "-caller-delete-removes-use", snd(i.Remove(caller.snapshot.URI())) == nil && len(fst(i.References("fixture-partition", f.key))) == 0 && len(fst(i.Dependents("fixture-partition", f.key))) == 0})
	}
}
func indexConcurrencyCases() {
	facts := func(rev source.Revision) index.Facts {
		lbl := strconv.FormatUint(uint64(rev), 10)
		f := defFacts("concurrent", lbl, int(rev))
		f.Symbols[0].Name, f.References, f.Dependencies = lbl, []index.Reference{{Target: index.Key("target-" + lbl), Span: source.Span{Start: int(rev) + 10, End: int(rev) + 14}}}, []index.Key{index.Key("dependency-" + lbl)}
		return f
	}
	i, uris := generousIndex("concurrent-index"), []source.URI{"file:///concurrent-a.yaml", "file:///concurrent-b.yaml"}
	consistent := func(uri source.URI) bool {
		file, found, _ := i.GetFile(uri)
		return found && ((!file.Fresh && len(file.Facts.Symbols) == 0 && len(file.Facts.References) == 0 && len(file.Facts.Dependencies) == 0) || (file.Fresh && reflect.DeepEqual(file.Facts, facts(file.Revision))))
	}
	t1, e1 := i.Begin(uris[0], "concurrent", 1)
	t2, e2 := i.Begin(uris[1], "concurrent", 1)
	check("different-uris-do-not-invalidate-tickets", e1 == nil && e2 == nil && snd(i.Commit(t1, facts(1))) == nil && snd(i.Commit(t2, facts(1))) == nil)
	start, done, ready, outcomes := make(chan struct{}), make(chan struct{}), make(chan struct{}, 4), make(chan bool, 6)
	for n := range 4 {
		uri := uris[n%2]
		go func() {
			ok := consistent(uri)
			ready <- struct{}{}
			for <-start; ; runtime.Gosched() {
				select {
				case <-done:
					outcomes <- ok && consistent(uri)
					return
				default:
					ok = consistent(uri) && ok
				}
			}
		}()
	}
	for range 4 {
		<-ready
	}
	close(start)
	parallel(2, func(w int) {
		ok := true
		for rev := source.Revision(2); rev <= 61; rev++ {
			ok = snd(commitIndexFile(i, uris[w], "concurrent", rev, facts(rev))) == nil && ok
			runtime.Gosched()
		}
		outcomes <- ok
	})
	close(done)
	ok := true
	for range 6 {
		ok = <-outcomes && ok
	}
	check("concurrent-fresh-facts-are-one-atomic-batch", ok)
	for n, uri := range uris {
		file, found, st := i.GetFile(uri)
		check(fmt.Sprintf("concurrent-final-file-%d", n), found && file.Fresh && file.Revision == 61 && st.Pending == 0 && consistent(uri))
	}
}
