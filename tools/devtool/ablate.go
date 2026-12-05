package main

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
)

type ablationVariant struct{ Name, File, Old, New, Assertion string }

var registeredAblations = []ablationVariant{
	{"source", "source/snapshot.go", "next <= s.revision", "false", "revision"},
	{"edit", "edit/plan.go", "text != r.ExpectedText", "text != text", "expected"},
	{"yaml", "yamlview/view.go", "len(s.Text()) > 5*1024*1024", "false", "bytes-limit"},
	{"yaml-depth", "yamlview/internal/parser/parser.go", "depth > 256", "false", "depth-limit"},
	{"resources", "yamlview/internal/parser/parser.go", "defer value.tree.Close()", "// tree release deliberately removed", "resident-growth"},
	{"budget", "yamlview/internal/parser/grammar/scanner.c.inc", "unsigned size = 0;\n    // Zig-zag", "unsigned size = 0;\n    if (scanner->ind_typ_stk.size > 250) { toolkit_yaml_budget_exceeded = true; return 0; }\n    // Zig-zag", "mapping-256-complete"},
	{"retention", "yamlview/internal/parser/parser.go", "tree := call.parser.Parse(call.data, nil)", "tree := call.parser.ParseWithOptions(func(i int, _ sitter.Point) []byte { if i >= len(call.data) { return nil }; return call.data[i:] }, nil, &sitter.ParseOptions{ProgressCallback: func(s sitter.ParseState) bool { return call.ctx.Err() != nil || yaml.Exceeded() }})", "success-context-released"},
	{"index-prefix", "index/query.go", "!strings.HasPrefix(string(s.Key), string(prefix))", "false", "prefix-before-limit"},
	{"index-query-budget", "index/query_context.go", "if used == budget {", "if false {", "query-no-match-budget"},
	{"index-query-files", "index/query_context.go", "used++ // A pending or symbol-free file still costs one visit.", "// File visits deliberately uncharged.", "query-pending-files-cost-work"},
	{"index-query-scope", "index/query_context.go", "valid := i.symbolScopeUnchanged(scope, result.State.Generation)", "valid := true", "query-final-scope-change-rejected"},
	{"schemaquery-validation", "schemaquery/query.go", "valid := s.Validate(value) == nil", "valid := true", "schemaquery-leaf-validation"},
	{"yamlvalue-plain-key-work", "yamlvalue/project.go", "plainKeys := !strings.ContainsAny(raw, \"!&\")", "plainKeys := false", "mapping-key-allocation-budget"},
	{"yamlvalue-plain-key-resolution", "yamlvalue/fields.go", "case \"y\", \"n\", \"yes\", \"no\", \"on\", \"off\", \"true\", \"false\", \"null\":", "case \"\":", "mapping-key-reject-on"},
	{"yamlvalue-origin", "yamlvalue/project.go", "copy.Kind = \"derived\"", "copy.Kind = \"exact\"", "derived-use-location"},
	{"yamlvalue-comment-input", "yamlvalue/project.go", "raw, err := documentText(snapshot, span)", "span = doc.Span()\n\traw, err := documentText(snapshot, span)", "trailing-comments-project-allocation"},
	{"yamlvalue-comment-characters", "yamlview/view.go", "text[i] < ' ' || text[i] > '~'", "false", "comment-unicode-break-0085"},
	{"yamlvalue-comment-tabs", "yamlview/view.go", "strings.IndexByte(d.raw, '\\t') >= 0", "false", "comment-invalid-tab-gap-blank"},
	{"index-ticket", "index/index.go", "e == nil || e.serial != ticket.serial", "e == nil", "stale-ticket-cannot-commit"},
	{"index-reuse", "index/index.go", "if e.data == nil || e.data.scope != e.scope {\n\t\treturn Change{}, ErrNoPrevious", "if e.data == nil {\n\t\treturn Change{}, ErrNoPrevious", "reuse-rejects-different-scope"},
	{"index-missing", "index/index.go", "i.affected(&stored{scope: e.scope, facts: facts}, affected)", "// New-definition dependency propagation deliberately removed.", "new-target-wakes-missing-caller"},
	{"index-position", "index/facts.go", "s.Span, s.Selection = source.Span{}, source.Span{}", "// Position normalization deliberately removed.", "location-only-not-semantic"},
	{"index-fresh", "index/query.go", "if e.serial != 0 {", "if false {", "pending-definitions-not-published"},
	{"index-retention", "index/facts.go", "s.Name, s.Kind = strings.Clone(s.Name), strings.Clone(s.Kind)", "s.Name, s.Kind = s.Name, strings.Clone(s.Kind)", "summaries-do-not-retain-source-storage"},
	{"workspace-overlay", "workspace/documents.go", "return ReadTicket{}, ErrOverlay", "return ReadTicket{}, nil", "overlay-prevents-disk-read"},
	{"workspace-ticket", "workspace/documents.go", " || entry.read != ticket.read", "", "superseded-read-rejected"},
	{"workspace-discard", "workspace/documents.go", "if ticket.owner != d || !exists || entry.open != nil || ticket.read == 0 || entry.read != ticket.read {\n\t\treturn false", "if ticket.owner != d || !exists || entry.open != nil || ticket.read == 0 {\n\t\treturn false", "cancelled-old-read-keeps-new-ticket"},
	{"workspace-coalescing", "workspace/queue.go", "if element, exists := q.pending[job.URI]; exists {", "if element, exists := q.pending[job.URI]; exists && false {", "queue-coalesces-uri"},
	{"workspace-fairness", "workspace/queue.go", "var turns = [...]Priority{Current, Current, Current, Current, Current, Current, Current, Current, Related, Related, Related, Related, Background}", "var turns = [...]Priority{Current, Related}", "background-progress-under-continuous-edits"},
	{"workspace-workqueue-fairness", "workspace/workqueue.go", "return q.ready[p].Len() != 0 || q.overflow[p].Len() != 0", "return q.ready[p].Len() != 0", "workqueue-small-ready-fairness-1"},
	{"workspace-workqueue-followup", "workspace/workqueue.go", "if e.waiting {\n\t\tq.place(e, false, false)", "if false {\n\t\tq.place(e, false, false)", "workqueue-running-update-survives-completion"},
	{"workspace-membership-complete", "workspace/membership.go", "!pass.state.active && pass.state.complete &&", "!pass.state.active &&", "membership-failed-pass-cannot-delete"},
	{"workspace-priority", "workspace/scanner.go", "if s.active != nil && !s.active.work.priority && s.urgent() {", "if false {", "current-directory-served-before-bulk"},
	{"workspace-complete", "workspace/scanner.go", "batch.Complete = batch.Done && !s.incomplete && !s.closed", "batch.Complete = batch.Done && !s.closed", "directory-limit-not-false-complete"},
	{"workspace-filter", "workspace/scanner.go", "if len(s.extensions) != 0 && !s.extensions[strings.ToLower(filepath.Ext(entry.Name()))] {", "if false {", "scanner-candidates-exact-once"},
}

func runBatched[T any](workers int, par, ser []T, fn func(T)) {
	sem := make(chan struct{}, workers)
	var wg sync.WaitGroup
	for _, item := range par {
		wg.Add(1)
		go func() { defer wg.Done(); sem <- struct{}{}; defer func() { <-sem }(); fn(item) }()
	}
	wg.Wait()
	for _, item := range ser {
		fn(item)
	}
}
func cmdAblate(args []string) {
	root, outDir, req := parseCommonFlags("ablate", "artifacts/ablations", args, nil)
	selected := registeredAblations
	if len(req) > 0 {
		known, seen := map[string]ablationVariant{}, map[string]bool{}
		for _, v := range registeredAblations {
			known[v.Name] = v
		}
		selected = nil
		for _, name := range req {
			v, ok := known[name]
			require(ok && !seen[name], "unknown/duplicate ablation %q", name)
			seen[name], selected = true, append(selected, v)
		}
	}
	started, serialSuites := time.Now(), map[string]bool{"resources": true, "retention": true, "resume": true}
	parSet, serSet, parIdx, serIdx := map[string]bool{}, map[string]bool{}, []int{}, []int{}
	for i, v := range selected {
		if suite := strings.SplitN(v.Name, "-", 2)[0]; serialSuites[suite] {
			serSet[suite], serIdx = true, append(serIdx, i)
		} else {
			parSet[suite], parIdx = true, append(parIdx, i)
		}
	}
	runTmp := mustVal(os.MkdirTemp("", "toolkit-ablation-work-"))
	defer os.RemoveAll(runTmp)
	workers, baselines := max(1, min(4, runtime.NumCPU())), map[string]consumerRunResult{}
	var baseMu sync.Mutex
	var baseErr error
	runBatched(workers, slices.Sorted(maps.Keys(parSet)), slices.Sorted(maps.Keys(serSet)), func(suite string) {
		res, err := runReplaceConsumerStage(root, root, suite+"-ablation-baseline", filepath.Join(runTmp, "baseline-"+suite), false)
		baseMu.Lock()
		baselines[suite] = res
		if (err != nil || !res.Passed) && baseErr == nil {
			baseErr = fmt.Errorf("baseline failed for %s: %v", suite, err)
		}
		baseMu.Unlock()
	})
	must(baseErr)
	cases := make([]map[string]any, len(selected))
	runBatched(workers, parIdx, serIdx, func(i int) {
		v, vStart := selected[i], time.Now()
		row := map[string]any{"variant": v.Name, "file": v.File, "expectedFailedAssertion": v.Assertion, "buildSucceeded": false, "consumerExitCode": 0, "passed": false}
		err := catch(func() {
			require(baselines[strings.SplitN(v.Name, "-", 2)[0]].Assertions[v.Assertion], "baseline never passed %q", v.Assertion)
			tmpDir := mustVal(os.MkdirTemp("", "toolkit-ablation-"))
			defer os.RemoveAll(tmpDir)
			target := filepath.Join(tmpDir, "toolkit")
			copyTree(root, target, map[string]bool{".git": true, "artifacts": true, "__pycache__": true})
			mutPath := filepath.Join(target, filepath.FromSlash(v.File))
			before := string(mustVal(os.ReadFile(mutPath)))
			require(strings.Contains(before, v.Old), "mutation snippet missing in %s", v.File)
			must(os.WriteFile(mutPath, []byte(strings.Replace(before, v.Old, v.New, 1)), 0o644))
			obs, _ := runReplaceConsumerStage(root, target, v.Name+"-ablation", filepath.Join(runTmp, "variant-"+v.Name), false)
			val, hasVal := obs.Assertions[v.Assertion]
			if hasVal {
				row["assertionValue"] = val
			}
			passed := obs.BuildSucceeded && obs.Error == "" && obs.ConsumerExit == 1 && !obs.Passed && hasVal && !val
			row["buildSucceeded"], row["consumerExitCode"], row["passed"] = obs.BuildSucceeded, obs.ConsumerExit, passed
			require(passed, "%s", pick(obs.Error != "", obs.Error, fmt.Sprintf("mutation %s survived (build=%v exit=%d)", v.Name, obs.BuildSucceeded, obs.ConsumerExit)))
		})
		row["elapsedSeconds"] = time.Since(vStart).Seconds()
		if err != nil {
			row["error"] = err.Error()
		} else {
			fmt.Printf("%s %s killed (%.2fs)\n", v.Name, v.Assertion, row["elapsedSeconds"])
		}
		cases[i] = row
	})
	killedCount, firstErr := 0, ""
	for _, c := range cases {
		if c["passed"].(bool) {
			killedCount++
		} else if firstErr == "" {
			firstErr, _ = c["error"].(string)
		}
	}
	allPassed, report := killedCount == len(selected), baseReport(root, "ablations")
	report["variantCount"], report["killedCount"], report["cases"], report["elapsedSeconds"] = len(cases), killedCount, cases, time.Since(started).Seconds()
	finishReport(outDir, report, map[string]any{"passed": allPassed, "variants": len(cases), "killed": killedCount, "error": firstErr}, allPassed, firstErr, fmt.Sprintf("ablation (%d/%d killed)", killedCount, len(cases)))
}
