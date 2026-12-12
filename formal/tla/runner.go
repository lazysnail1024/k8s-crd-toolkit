// Package tla provides a Go harness for running SANY, TLC model checking,
// Go-to-TLA+ trace conformance validation, and TLC counterexample replay
// against the unmodified k8s-crd-toolkit packages.
package tla

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Toolchain locates the external Java runtime and cached TLA+ JARs outside the repo.
type Toolchain struct {
	JavaBin        string
	TLAToolsJar    string
	CommunityJar   string
	CommonLibDir   string
	Stratum1LibDir string
}

// TLCResult summarizes one TLC model-checker execution.
type TLCResult struct {
	SpecPath          string
	CfgPath           string
	Passed            bool
	ExitCode          int
	StatesGenerated   int64
	DistinctStates    int64
	ViolatedInvariant string
	ViolatedProperty  string
	Deadlock          bool
	Warnings          []string
	TracePath         string
	TraceRaw          []byte
	Output            string
	Duration          time.Duration
}

var (
	reStatesLine = regexp.MustCompile(`(\d+) states generated, (\d+) distinct states found`)
	reInvViol    = regexp.MustCompile(`Error: Invariant ([^\s]+) is violated\.`)
	rePropViol   = regexp.MustCompile(`Error: Temporal properties were violated\.`)
	reActionViol = regexp.MustCompile(`Error: Action property ([^\s]+) is violated\.`)
)

// DiscoverToolchain locates mise-managed Java and the out-of-repo TLA+ JAR cache.
func DiscoverToolchain(tlaRoot string) (Toolchain, error) {
	javaBin, err := findJava()
	if err != nil {
		return Toolchain{}, err
	}
	cacheDir := os.Getenv("TOOLKIT_TLA_CACHE")
	if cacheDir == "" {
		home, herr := os.UserHomeDir()
		if herr != nil {
			return Toolchain{}, fmt.Errorf("resolve home dir: %w", herr)
		}
		cacheDir = filepath.Join(home, ".cache", "k8s-crd-toolkit-tla")
	}
	toolsJar := os.Getenv("TLA_TOOLS_JAR")
	if toolsJar == "" {
		toolsJar = filepath.Join(cacheDir, "tla2tools.jar")
	}
	if _, err := os.Stat(toolsJar); err != nil {
		return Toolchain{}, fmt.Errorf("tla2tools.jar not found at %s: %w", toolsJar, err)
	}
	commJar := os.Getenv("TLA_COMMUNITY_JAR")
	if commJar == "" {
		cand := filepath.Join(cacheDir, "CommunityModules-deps.jar")
		if _, err := os.Stat(cand); err == nil {
			commJar = cand
		}
	}
	commonDir, err := filepath.Abs(filepath.Join(tlaRoot, "common"))
	if err != nil {
		return Toolchain{}, fmt.Errorf("resolve common lib dir: %w", err)
	}
	stratum1Dir, err := filepath.Abs(filepath.Join(tlaRoot, "stratum1_concurrency"))
	if err != nil {
		return Toolchain{}, fmt.Errorf("resolve stratum1 lib dir: %w", err)
	}
	return Toolchain{
		JavaBin:        javaBin,
		TLAToolsJar:    toolsJar,
		CommunityJar:   commJar,
		CommonLibDir:   commonDir,
		Stratum1LibDir: stratum1Dir,
	}, nil
}

func findJava() (string, error) {
	if env := os.Getenv("JAVA_BIN"); env != "" {
		if _, err := os.Stat(env); err == nil {
			return env, nil
		}
	}
	home, _ := os.UserHomeDir()
	candidates := []string{}
	if home != "" {
		candidates = append(candidates,
			filepath.Join(home, ".local", "share", "mise", "installs", "java", "latest", "bin", "java"),
			filepath.Join(home, ".local", "share", "mise", "shims", "java"),
		)
		if matches, err := filepath.Glob(filepath.Join(home, ".local", "share", "mise", "installs", "java", "*", "bin", "java")); err == nil {
			candidates = append(candidates, matches...)
		}
	}
	if p, err := exec.LookPath("java"); err == nil {
		candidates = append(candidates, p)
	}
	if out, err := exec.Command("mise", "which", "java").Output(); err == nil {
		if p := strings.TrimSpace(string(out)); p != "" {
			candidates = append(candidates, p)
		}
	}
	for _, c := range candidates {
		if info, err := os.Stat(c); err == nil && !info.IsDir() {
			return c, nil
		}
	}
	return "", errors.New("java runtime not found (expected mise-installed java or PATH)")
}

func (tc Toolchain) classpath() string {
	if tc.CommunityJar != "" {
		return tc.TLAToolsJar + string(os.PathListSeparator) + tc.CommunityJar
	}
	return tc.TLAToolsJar
}

func (tc Toolchain) tlaLibraryPath() string {
	if tc.Stratum1LibDir != "" {
		return tc.CommonLibDir + string(os.PathListSeparator) + tc.Stratum1LibDir
	}
	return tc.CommonLibDir
}

// RunSANY parses and level-checks a TLA+ module via tla2sany.SANY.
func (tc Toolchain) RunSANY(ctx context.Context, specPath string) (string, error) {
	absSpec, err := filepath.Abs(specPath)
	if err != nil {
		return "", err
	}
	args := []string{
		"-DTLA-Library=" + tc.tlaLibraryPath(),
		"-cp", tc.classpath(),
		"tla2sany.SANY",
		absSpec,
	}
	cmd := exec.CommandContext(ctx, tc.JavaBin, args...)
	cmd.Dir = filepath.Dir(absSpec)
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	err = cmd.Run()
	return out.String(), err
}

// TLCOptions controls a TLC run.
// Reactive and continuous models must set CheckDeadlock: true.
// Finite-step terminating models without a terminal self-loop may set
// CheckDeadlock: false only with a non-empty DeadlockSkipReason.
type TLCOptions struct {
	CheckDeadlock      bool
	DeadlockSkipReason string
	Workers            string
	MaxHeap            string
	ExtraArgs          []string
	Env                []string
}

// RunTLC runs TLC on specPath with cfgPath and captures state metrics and any JSON counterexample trace.
func (tc Toolchain) RunTLC(ctx context.Context, specPath, cfgPath string, opts TLCOptions) (TLCResult, error) {
	started := time.Now()
	absSpec, err := filepath.Abs(specPath)
	if err != nil {
		return TLCResult{}, err
	}
	absCfg, err := filepath.Abs(cfgPath)
	if err != nil {
		return TLCResult{}, err
	}
	tmpDir, err := os.MkdirTemp("", "toolkit-tlc-*")
	if err != nil {
		return TLCResult{}, err
	}
	defer os.RemoveAll(tmpDir)

	metaDir := filepath.Join(tmpDir, "states")
	traceFile := filepath.Join(tmpDir, "trace.json")
	heap := opts.MaxHeap
	if heap == "" {
		heap = "1536m"
	}
	workers := opts.Workers
	if workers == "" {
		workers = "auto"
	}
	args := []string{
		"-XX:+UseParallelGC",
		"-Xmx" + heap,
		"-DTLA-Library=" + tc.tlaLibraryPath(),
		"-cp", tc.classpath(),
		"tlc2.TLC",
		"-cleanup",
		"-noGenerateSpecTE",
		"-workers", workers,
		"-metadir", metaDir,
		"-dumpTrace", "json", traceFile,
		"-config", absCfg,
	}
	if !opts.CheckDeadlock {
		if strings.TrimSpace(opts.DeadlockSkipReason) == "" {
			return TLCResult{}, errors.New("RunTLC: CheckDeadlock=false requires an explicit non-empty DeadlockSkipReason")
		}
		args = append(args, "-deadlock")
	}
	args = append(args, opts.ExtraArgs...)
	args = append(args, absSpec)

	cmd := exec.CommandContext(ctx, tc.JavaBin, args...)
	cmd.Dir = filepath.Dir(absSpec)
	if len(opts.Env) > 0 {
		cmd.Env = append(os.Environ(), opts.Env...)
	}
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	runErr := cmd.Run()

	warnings := extractTLCWarnings(out.String())
	res := TLCResult{
		SpecPath:  absSpec,
		CfgPath:   absCfg,
		Passed:    runErr == nil && len(warnings) == 0,
		Warnings:  warnings,
		Output:    out.String(),
		Duration:  time.Since(started),
		TracePath: traceFile,
	}
	if runErr != nil {
		var ee *exec.ExitError
		if errors.As(runErr, &ee) {
			res.ExitCode = ee.ExitCode()
		} else {
			res.ExitCode = -1
		}
	}
	if m := reStatesLine.FindAllStringSubmatch(res.Output, -1); len(m) > 0 {
		last := m[len(m)-1]
		res.StatesGenerated, _ = strconv.ParseInt(last[1], 10, 64)
		res.DistinctStates, _ = strconv.ParseInt(last[2], 10, 64)
	}
	if m := reInvViol.FindStringSubmatch(res.Output); len(m) == 2 {
		res.ViolatedInvariant = m[1]
	}
	if m := reActionViol.FindStringSubmatch(res.Output); len(m) == 2 {
		res.ViolatedProperty = m[1]
	} else if rePropViol.MatchString(res.Output) {
		res.ViolatedProperty = "TemporalProperty"
	}
	if strings.Contains(res.Output, "Error: Deadlock reached.") {
		res.Deadlock = true
	}
	if b, rerr := os.ReadFile(traceFile); rerr == nil && len(b) > 0 {
		res.TraceRaw = b
	}
	return res, nil
}

func extractTLCWarnings(output string) []string {
	var warnings []string
	for _, line := range strings.Split(output, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.Contains(trimmed, "Warning:") || strings.Contains(trimmed, "*** Warnings:") {
			warnings = append(warnings, trimmed)
		}
	}
	return warnings
}

// ParseTraceStates extracts the JSON trace state array written by TLC -dumpTrace json.
func ParseTraceStates(raw []byte) ([]map[string]any, error) {
	if len(raw) == 0 {
		return nil, errors.New("empty trace")
	}
	var doc struct {
		Counterexample struct {
			State []struct {
				Num int            `json:"num"`
				Val map[string]any `json:"val"`
			} `json:"state"`
		} `json:"counterexample"`
		States []map[string]any `json:"states"`
	}
	if err := json.Unmarshal(raw, &doc); err == nil {
		if len(doc.States) > 0 {
			return doc.States, nil
		}
		if len(doc.Counterexample.State) > 0 {
			out := make([]map[string]any, 0, len(doc.Counterexample.State))
			for _, st := range doc.Counterexample.State {
				out = append(out, st.Val)
			}
			return out, nil
		}
	}
	var generic any
	if err := json.Unmarshal(raw, &generic); err != nil {
		return nil, err
	}
	return []map[string]any{{"raw": generic}}, nil
}
