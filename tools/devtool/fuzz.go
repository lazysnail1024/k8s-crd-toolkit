package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

func cmdFuzzSeeds(args []string) error {
	fs := flag.NewFlagSet("fuzz-seeds", flag.ContinueOnError)
	rootFlag := fs.String("root", "", "repository root")
	platformFlag := fs.String("platform", runtime.GOOS+"/"+runtime.GOARCH, "expected native platform")
	outFlag := fs.String("output", "artifacts/fuzz-seeds", "output directory")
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
	started := time.Now()
	goBin := goExe()
	env := mergeEnv(map[string]string{"GOWORK": "off", "CGO_ENABLED": "1", "GOTOOLCHAIN": "local"})

	steps := []stepRecord{}
	completed := map[string]bool{}
	var runErr error

	envStep := runCmd(root, env, 30*time.Second, goBin, "env", "-json", "GOHOSTOS", "GOHOSTARCH", "GOOS", "GOARCH", "GOVERSION")
	steps = append(steps, envStep)
	var goEnv map[string]string
	if envStep.ExitCode != 0 || json.Unmarshal([]byte(envStep.Stdout), &goEnv) != nil {
		runErr = fmt.Errorf("go env failed: %s", envStep.Stderr)
	} else {
		hostPlat := goEnv["GOHOSTOS"] + "/" + goEnv["GOHOSTARCH"]
		targetPlat := goEnv["GOOS"] + "/" + goEnv["GOARCH"]
		if hostPlat != *platformFlag || targetPlat != *platformFlag {
			runErr = fmt.Errorf("seed replay is not native: host=%s target=%s want=%s", hostPlat, targetPlat, *platformFlag)
		}
	}

	if runErr == nil {
		testStep := runCmd(root, env, 240*time.Second, goBin, "test", "-json", "-count=1", "-run=^Fuzz", "./source", "./edit", "./yamlview")
		steps = append(steps, testStep)
		if testStep.ExitCode != 0 {
			runErr = fmt.Errorf("fuzz-seeds go test failed (exit=%d): %s", testStep.ExitCode, testStep.Stderr)
		}
		for _, line := range strings.Split(testStep.Stdout, "\n") {
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			var ev struct {
				Action string `json:"Action"`
				Test   string `json:"Test"`
			}
			if json.Unmarshal([]byte(line), &ev) == nil && ev.Action == "pass" && ev.Test != "" {
				completed[ev.Test] = true
			}
		}
	}

	wanted := map[string]int{
		"FuzzCoordinates":   4,
		"FuzzAtomicEdit":    2,
		"FuzzParseRecovery": 3,
	}
	allSeedsPassed := runErr == nil
	for target, count := range wanted {
		if !completed[target] {
			allSeedsPassed = false
			if runErr == nil {
				runErr = fmt.Errorf("missing passing fuzz target %s", target)
			}
		}
		for i := 0; i < count; i++ {
			seedName := fmt.Sprintf("%s/seed#%d", target, i)
			if !completed[seedName] {
				allSeedsPassed = false
				if runErr == nil {
					runErr = fmt.Errorf("missing passing seed %s", seedName)
				}
			}
		}
	}

	completedList := make([]string, 0, len(completed))
	for k := range completed {
		completedList = append(completedList, k)
	}
	report := map[string]any{
		"schemaVersion":     1,
		"executionIdentity": ciIdentity(),
		"sourceCommit":      currentSourceCommit(root),
		"buildRole":         "fuzz-seed-replay",
		"platform":          *platformFlag,
		"goEnvironment":     goEnv,
		"completed":         completedList,
		"steps":             steps,
		"elapsedSeconds":    time.Since(started).Seconds(),
		"passed":            allSeedsPassed,
	}
	if runErr != nil {
		report["error"] = runErr.Error()
	}
	_ = writeJSONFile(filepath.Join(outDir, "report.json"), report)
	summary, _ := json.Marshal(map[string]any{"passed": allSeedsPassed, "platform": *platformFlag, "error": report["error"]})
	fmt.Println(string(summary))
	if !allSeedsPassed {
		return fmt.Errorf("fuzz-seeds failed: %v", runErr)
	}
	return nil
}

var (
	reFuzzExecs   = regexp.MustCompile(`(?m)^fuzz: elapsed: [^\n]*?execs: (\d+)[^\n]*$`)
	reFuzzWorkers = regexp.MustCompile(`(?m)^fuzz: elapsed: .*now fuzzing with 2 workers$`)
)

func parseFuzzExecutions(stdout string) (int, error) {
	if !reFuzzWorkers.MatchString(stdout) {
		return 0, fmt.Errorf("no actual two-worker mutation phase observed")
	}
	matches := reFuzzExecs.FindAllStringSubmatch(stdout, -1)
	if len(matches) == 0 {
		return 0, fmt.Errorf("no fuzz execution lines found")
	}
	prev := -1
	for _, m := range matches {
		n, err := strconv.Atoi(m[1])
		if err != nil {
			return 0, err
		}
		if n < prev {
			return 0, fmt.Errorf("non-monotonic fuzz execution count %d < %d", n, prev)
		}
		prev = n
	}
	if prev <= 0 {
		return 0, fmt.Errorf("zero fuzz executions observed")
	}
	return prev, nil
}

func cmdFuzz(args []string) error {
	fs := flag.NewFlagSet("fuzz", flag.ContinueOnError)
	rootFlag := fs.String("root", "", "repository root")
	secondsFlag := fs.Int("seconds", 60, "fuzz budget in seconds per target")
	outFlag := fs.String("output", "artifacts/fuzz", "output directory")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *secondsFlag < 1 {
		return fmt.Errorf("--seconds must be >= 1")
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

	type fuzzTarget struct {
		pkg    string
		target string
	}
	targets := []fuzzTarget{
		{"source", "FuzzCoordinates"},
		{"edit", "FuzzAtomicEdit"},
		{"yamlview", "FuzzParseRecovery"},
	}

	goBin := goExe()
	env := mergeEnv(map[string]string{
		"GOWORK":      "off",
		"CGO_ENABLED": "1",
		"GOTOOLCHAIN": "local",
		"GOMAXPROCS":  "2",
	})

	type campaignResult struct {
		Package          string            `json:"package"`
		Target           string            `json:"target"`
		BudgetSeconds    int               `json:"budgetSeconds"`
		Command          []string          `json:"command"`
		ExitCode         int               `json:"exitCode"`
		Executions       int               `json:"executions"`
		MutationObserved bool              `json:"mutationObserved"`
		ElapsedSeconds   float64           `json:"elapsedSeconds"`
		StdoutSHA256     string            `json:"stdoutSHA256"`
		StderrSHA256     string            `json:"stderrSHA256"`
		Passed           bool              `json:"passed"`
		Error            string            `json:"error,omitempty"`
		ExecutionIdent   map[string]string `json:"executionIdentity"`
	}

	results := make([]campaignResult, len(targets))
	sem := make(chan struct{}, 2)
	var wg sync.WaitGroup
	for idx, tgt := range targets {
		idx, tgt := idx, tgt
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()

			cmdArgs := []string{
				goBin, "test", "./" + tgt.pkg,
				"-run=^$",
				"-fuzz=^" + tgt.target + "$",
				fmt.Sprintf("-fuzztime=%ds", *secondsFlag),
				"-parallel=2",
				"-fuzzminimizetime=30s",
			}
			st := runCmd(root, env, time.Duration(*secondsFlag+180)*time.Second, cmdArgs...)
			_ = os.WriteFile(filepath.Join(outDir, tgt.pkg+".stdout"), []byte(st.Stdout), 0o644)
			_ = os.WriteFile(filepath.Join(outDir, tgt.pkg+".stderr"), []byte(st.Stderr), 0o644)

			execs, perr := parseFuzzExecutions(st.Stdout)
			passed := st.ExitCode == 0 && perr == nil && execs > 0
			errStr := ""
			if st.ExitCode != 0 {
				errStr = fmt.Sprintf("exit=%d stderr=%s", st.ExitCode, strings.TrimSpace(st.Stderr))
			} else if perr != nil {
				errStr = perr.Error()
			}
			results[idx] = campaignResult{
				Package:          tgt.pkg,
				Target:           tgt.target,
				BudgetSeconds:    *secondsFlag,
				Command:          cmdArgs,
				ExitCode:         st.ExitCode,
				Executions:       execs,
				MutationObserved: execs > 0,
				ElapsedSeconds:   st.ElapsedSeconds,
				StdoutSHA256:     sha256Bytes([]byte(st.Stdout)),
				StderrSHA256:     sha256Bytes([]byte(st.Stderr)),
				Passed:           passed,
				Error:            errStr,
				ExecutionIdent:   ciIdentity(),
			}
		}()
	}
	wg.Wait()

	allPassed := true
	for _, r := range results {
		if !r.Passed {
			allPassed = false
		}
	}
	goVerStep := runCmd(root, env, 15*time.Second, goBin, "version")
	report := map[string]any{
		"schemaVersion":     1,
		"executionIdentity": ciIdentity(),
		"buildRole":         "fuzz",
		"sourceCommit":      currentSourceCommit(root),
		"go":                strings.TrimSpace(goVerStep.Stdout),
		"budgetSeconds":     *secondsFlag,
		"campaigns":         results,
		"passed":            allPassed,
	}
	_ = writeJSONFile(filepath.Join(outDir, "report.json"), report)
	summary, _ := json.Marshal(map[string]any{"passed": allPassed, "campaigns": len(results), "budgetSeconds": *secondsFlag})
	fmt.Println(string(summary))
	if !allPassed {
		return fmt.Errorf("one or more fuzz campaigns failed (see %s)", filepath.Join(outDir, "report.json"))
	}
	return nil
}
