package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
)

type ablationVariant struct {
	Name      string
	File      string
	Old       string
	New       string
	Assertion string
}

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

var serialAblationSuites = map[string]bool{
	"resources": true,
	"retention": true,
	"resume":    true,
}

func cmdAblate(args []string) error {
	fs := flag.NewFlagSet("ablate", flag.ContinueOnError)
	rootFlag := fs.String("root", "", "repository root")
	outFlag := fs.String("output", "artifacts/ablations", "output directory")
	if err := fs.Parse(args); err != nil {
		return err
	}
	root, err := findRepoRoot(*rootFlag)
	if err != nil {
		return err
	}
	outDir := *outFlag
	if !filepath.IsAbs(outDir) {
		outDir = filepath.Join(root, outDir)
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return err
	}

	requested := fs.Args()
	selected := registeredAblations
	if len(requested) > 0 {
		known := map[string]ablationVariant{}
		for _, v := range registeredAblations {
			known[v.Name] = v
		}
		seen := map[string]bool{}
		selected = nil
		for _, name := range requested {
			v, ok := known[name]
			if !ok {
				return fmt.Errorf("unknown ablation variant %q", name)
			}
			if seen[name] {
				return fmt.Errorf("duplicate ablation variant %q", name)
			}
			seen[name] = true
			selected = append(selected, v)
		}
	}

	started := time.Now()
	suiteSet := map[string]bool{}
	var parallelSuites, serialSuites []string
	for _, v := range selected {
		suite := strings.SplitN(v.Name, "-", 2)[0]
		if suiteSet[suite] {
			continue
		}
		suiteSet[suite] = true
		if serialAblationSuites[suite] {
			serialSuites = append(serialSuites, suite)
		} else {
			parallelSuites = append(parallelSuites, suite)
		}
	}
	sort.Strings(parallelSuites)
	sort.Strings(serialSuites)

	workers := runtime.NumCPU()
	if workers > 4 {
		workers = 4
	}
	if workers < 1 {
		workers = 1
	}

	runTmp, err := os.MkdirTemp("", "toolkit-ablation-work-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(runTmp)

	baselines := map[string]consumerRunResult{}
	var baseMu sync.Mutex
	var baseErr error
	runBaseline := func(suite string) {
		res, err := runReplaceConsumerStage(root, root, suite+"-ablation-baseline", filepath.Join(runTmp, "baseline-"+suite), false)
		baseMu.Lock()
		defer baseMu.Unlock()
		baselines[suite] = res
		if err != nil || !res.Passed {
			if baseErr == nil {
				baseErr = fmt.Errorf("baseline failed for suite %s: %v", suite, err)
			}
		}
	}

	sem := make(chan struct{}, workers)
	var wg sync.WaitGroup
	for _, suite := range parallelSuites {
		suite := suite
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			runBaseline(suite)
		}()
	}
	wg.Wait()
	for _, suite := range serialSuites {
		if baseErr != nil {
			break
		}
		runBaseline(suite)
	}
	if baseErr != nil {
		return baseErr
	}

	type ablationCase struct {
		Variant                 string  `json:"variant"`
		File                    string  `json:"file"`
		ExpectedFailedAssertion string  `json:"expectedFailedAssertion"`
		BuildSucceeded          bool    `json:"buildSucceeded"`
		ConsumerExitCode        int     `json:"consumerExitCode"`
		AssertionValue          *bool   `json:"assertionValue,omitempty"`
		ElapsedSeconds          float64 `json:"elapsedSeconds"`
		Passed                  bool    `json:"passed"`
		Error                   string  `json:"error,omitempty"`
	}

	runVariant := func(v ablationVariant) ablationCase {
		vStart := time.Now()
		suite := strings.SplitN(v.Name, "-", 2)[0]
		row := ablationCase{
			Variant:                 v.Name,
			File:                    v.File,
			ExpectedFailedAssertion: v.Assertion,
		}
		if !baselines[suite].Assertions[v.Assertion] {
			row.Error = fmt.Sprintf("baseline never passed named assertion %q", v.Assertion)
			row.ElapsedSeconds = time.Since(vStart).Seconds()
			return row
		}
		tmpDir, err := os.MkdirTemp("", "toolkit-ablation-")
		if err != nil {
			row.Error = err.Error()
			row.ElapsedSeconds = time.Since(vStart).Seconds()
			return row
		}
		defer os.RemoveAll(tmpDir)

		target := filepath.Join(tmpDir, "toolkit")
		if err := copyTree(root, target, map[string]bool{".git": true, "artifacts": true, "__pycache__": true}); err != nil {
			row.Error = err.Error()
			row.ElapsedSeconds = time.Since(vStart).Seconds()
			return row
		}
		mutPath := filepath.Join(target, filepath.FromSlash(v.File))
		beforeBytes, err := os.ReadFile(mutPath)
		if err != nil {
			row.Error = err.Error()
			row.ElapsedSeconds = time.Since(vStart).Seconds()
			return row
		}
		before := string(beforeBytes)
		if !strings.Contains(before, v.Old) {
			row.Error = fmt.Sprintf("mutation snippet no longer matches %s", v.File)
			row.ElapsedSeconds = time.Since(vStart).Seconds()
			return row
		}
		after := strings.Replace(before, v.Old, v.New, 1)
		if err := os.WriteFile(mutPath, []byte(after), 0o644); err != nil {
			row.Error = err.Error()
			row.ElapsedSeconds = time.Since(vStart).Seconds()
			return row
		}
		obs, _ := runReplaceConsumerStage(root, target, v.Name+"-ablation", filepath.Join(runTmp, "variant-"+v.Name), false)
		row.BuildSucceeded = obs.BuildSucceeded
		row.ConsumerExitCode = obs.ConsumerExit
		if val, ok := obs.Assertions[v.Assertion]; ok {
			vv := val
			row.AssertionValue = &vv
		}
		row.ElapsedSeconds = time.Since(vStart).Seconds()
		// A valid ablation kill requires clean build, consumer exit 1, no runner error,
		// and the exact named behavior assertion turning false.
		val, hasVal := obs.Assertions[v.Assertion]
		row.Passed = obs.BuildSucceeded && obs.Error == "" && obs.ConsumerExit == 1 && !obs.Passed && hasVal && !val
		if !row.Passed {
			if obs.Error != "" {
				row.Error = obs.Error
			} else {
				row.Error = fmt.Sprintf("mutation %s survived or failed unexpectedly (build=%v exit=%d assertionPresent=%v assertionVal=%v)",
					v.Name, obs.BuildSucceeded, obs.ConsumerExit, hasVal, val)
			}
		}
		return row
	}

	cases := make([]ablationCase, len(selected))
	var parallelIdx, serialIdx []int
	for i, v := range selected {
		suite := strings.SplitN(v.Name, "-", 2)[0]
		if serialAblationSuites[suite] {
			serialIdx = append(serialIdx, i)
		} else {
			parallelIdx = append(parallelIdx, i)
		}
	}

	for _, i := range parallelIdx {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			c := runVariant(selected[i])
			cases[i] = c
			if c.Passed {
				fmt.Printf("%s %s killed (%.2fs)\n", c.Variant, c.ExpectedFailedAssertion, c.ElapsedSeconds)
			}
		}()
	}
	wg.Wait()
	for _, i := range serialIdx {
		c := runVariant(selected[i])
		cases[i] = c
		if c.Passed {
			fmt.Printf("%s %s killed (%.2fs)\n", c.Variant, c.ExpectedFailedAssertion, c.ElapsedSeconds)
		}
	}

	killedCount := 0
	var firstErr string
	for _, c := range cases {
		if c.Passed {
			killedCount++
		} else if firstErr == "" {
			firstErr = c.Error
		}
	}
	allPassed := len(cases) == len(selected) && killedCount == len(selected)
	report := map[string]any{
		"schemaVersion":     1,
		"executionIdentity": ciIdentity(),
		"buildRole":         "ablations",
		"sourceCommit":      currentSourceCommit(root),
		"variantCount":      len(cases),
		"killedCount":       killedCount,
		"cases":             cases,
		"elapsedSeconds":    time.Since(started).Seconds(),
		"passed":            allPassed,
	}
	if firstErr != "" {
		report["error"] = firstErr
	}
	_ = writeJSONFile(filepath.Join(outDir, "report.json"), report)
	summary, _ := json.Marshal(map[string]any{"passed": allPassed, "variants": len(cases), "killed": killedCount, "error": firstErr})
	fmt.Println(string(summary))
	if !allPassed {
		return fmt.Errorf("ablation failed (%d/%d killed): %s", killedCount, len(cases), firstErr)
	}
	return nil
}
