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
	"time"
)

var nativeStages = []string{
	"source", "edit", "yaml", "yamlvalue", "schemaquery",
	"audit", "budget", "retention", "resume", "resources", "index", "workspace",
}

var deliveryStages = []string{
	"source", "edit", "yaml", "yamlvalue", "schemaquery",
	"audit", "resources", "index", "workspace",
}

type nativeContract struct {
	SchemaVersion        int                                             `json:"schemaVersion"`
	Stages               map[string][]string                             `json:"stages"`
	PlatformAlternatives map[string]map[string]nativePlatformAlternative `json:"platformAlternatives"`
}

type nativePlatformAlternative struct {
	Remove []string `json:"remove"`
	Add    []string `json:"add"`
	Reason string   `json:"reason"`
}

func exactStageInventory(observed map[string]map[string]bool, contract nativeContract, platform string) bool {
	if len(observed) != len(contract.Stages) {
		return false
	}
	for stage, expectedNames := range contract.Stages {
		actual, ok := observed[stage]
		if !ok || !allTrue(actual) {
			return false
		}
		baseSet := map[string]bool{}
		for _, n := range expectedNames {
			baseSet[n] = true
		}
		if sameKeySet(actual, baseSet) {
			continue
		}
		alt, hasAlt := contract.PlatformAlternatives[platform][stage]
		if !hasAlt {
			return false
		}
		altSet := map[string]bool{}
		for k := range baseSet {
			altSet[k] = true
		}
		for _, rem := range alt.Remove {
			delete(altSet, rem)
		}
		for _, add := range alt.Add {
			altSet[add] = true
		}
		if !sameKeySet(actual, altSet) {
			return false
		}
	}
	return true
}

func sameKeySet(actual map[string]bool, expected map[string]bool) bool {
	if len(actual) != len(expected) {
		return false
	}
	for k := range expected {
		if _, ok := actual[k]; !ok {
			return false
		}
	}
	return true
}

func cmdNativeConsumer(args []string) error {
	fs := flag.NewFlagSet("native-consumer", flag.ContinueOnError)
	rootFlag := fs.String("root", "", "repository root")
	platformFlag := fs.String("expected-platform", runtime.GOOS+"/"+runtime.GOARCH, "expected native platform goos/goarch")
	ccVersionFlag := fs.String("cc-version", "", "optional required substring of CC --version")
	commitFlag := fs.String("source-commit", "", "optional commit SHA that runtime snapshot must match")
	outFlag := fs.String("output", "artifacts/native", "output directory")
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
	contractSHA, _ := sha256File(filepath.Join(root, "CONTRACT.md"))
	versionBytes, _ := os.ReadFile(filepath.Join(root, "VERSION"))
	srcCommit := *commitFlag
	if srcCommit == "" {
		srcCommit = currentSourceCommit(root)
	}
	report := map[string]any{
		"schemaVersion":     1,
		"executionIdentity": ciIdentity(),
		"buildRole":         "ordinary",
		"buildMode":         "public-consumer",
		"productVersion":    strings.TrimSpace(string(versionBytes)),
		"sourceCommit":      srcCommit,
		"contractDigest":    contractSHA,
		"expectedPlatform":  *platformFlag,
		"steps":             []stepRecord{},
		"assertions":        map[string]bool{},
		"stageResults":      map[string]map[string]bool{},
		"passed":            false,
	}
	steps := []stepRecord{}
	assertions := map[string]bool{}
	stageResults := map[string]map[string]bool{}

	goBin := goExe()
	ccBin := ccExe()
	envMap := map[string]string{
		"GOWORK":      "off",
		"CGO_ENABLED": "1",
		"GOTOOLCHAIN": "local",
		"CC":          ccBin,
	}
	baseEnv := mergeEnv(envMap)

	runStep := func(cwd string, env []string, timeout time.Duration, argv ...string) (stepRecord, error) {
		st := runCmd(cwd, env, timeout, argv...)
		steps = append(steps, st)
		if st.ExitCode != 0 {
			return st, fmt.Errorf("command %v failed (exit %d): %s", argv, st.ExitCode, strings.TrimSpace(st.Stderr))
		}
		return st, nil
	}

	var runErr error
	func() {
		envStep, err := runStep(root, baseEnv, 60*time.Second, goBin, "env", "-json", "GOHOSTOS", "GOHOSTARCH", "GOOS", "GOARCH", "GOVERSION", "GOROOT", "GOMODCACHE", "CC", "GOPROXY")
		if err != nil {
			runErr = err
			return
		}
		var goEnv map[string]string
		if err := json.Unmarshal([]byte(envStep.Stdout), &goEnv); err != nil {
			runErr = fmt.Errorf("parse go env: %w", err)
			return
		}
		report["goEnvironment"] = goEnv
		hostPlat := goEnv["GOHOSTOS"] + "/" + goEnv["GOHOSTARCH"]
		targetPlat := goEnv["GOOS"] + "/" + goEnv["GOARCH"]
		assertions["nativeHost"] = hostPlat == *platformFlag && targetPlat == *platformFlag
		if !assertions["nativeHost"] {
			runErr = fmt.Errorf("native platform mismatch: host=%s target=%s want=%s", hostPlat, targetPlat, *platformFlag)
			return
		}
		wantGo, err := requiredGoVersion(root)
		if err != nil {
			runErr = err
			return
		}
		assertions["goVersion"] = goEnv["GOVERSION"] == "go"+wantGo
		if !assertions["goVersion"] {
			runErr = fmt.Errorf("Go toolchain %s does not match go.mod go%s", goEnv["GOVERSION"], wantGo)
			return
		}
		ccStep, err := runStep(root, baseEnv, 30*time.Second, ccBin, "--version")
		if err != nil {
			runErr = err
			return
		}
		report["compilerVersion"] = ccStep.Stdout
		if *ccVersionFlag != "" {
			assertions["cCompilerVersion"] = strings.Contains(ccStep.Stdout, *ccVersionFlag)
			if !assertions["cCompilerVersion"] {
				runErr = fmt.Errorf("C compiler version %q does not contain %q", strings.TrimSpace(ccStep.Stdout), *ccVersionFlag)
				return
			}
		}

		proxyDir := filepath.Join(outDir, "module-proxy")
		manifest, err := createSnapshot(root, proxyDir)
		if err != nil {
			runErr = err
			return
		}
		report["snapshot"] = manifest
		depSHA, _ := sha256File(filepath.Join(root, "go.sum"))
		report["dependencyDigest"] = depSHA

		if *commitFlag != "" {
			prov, err := verifySnapshotMatchesCommit(root, *commitFlag, manifest)
			report["gitProvenance"] = prov
			assertions["snapshotMatchesCommit"] = err == nil
			if err != nil {
				runErr = err
				return
			}
		}

		tmpDir, err := os.MkdirTemp("", "toolkit-native-")
		if err != nil {
			runErr = err
			return
		}
		defer os.RemoveAll(tmpDir)

		cDir := filepath.Join(tmpDir, "consumer")
		if err := copyTree(filepath.Join(root, "tests", "consumer"), cDir, map[string]bool{"__pycache__": true}); err != nil {
			runErr = err
			return
		}
		cGoMod := fmt.Sprintf("module toolkit-native-consumer\n\ngo %s\n\nrequire %s %s\n", wantGo, manifest.Module, manifest.Version)
		if err := os.WriteFile(filepath.Join(cDir, "go.mod"), []byte(cGoMod), 0o644); err != nil {
			runErr = err
			return
		}
		if err := copyFile(filepath.Join(root, "go.sum"), filepath.Join(cDir, "go.sum")); err != nil {
			runErr = err
			return
		}

		upstreamProxy := goEnv["GOPROXY"]
		if upstreamProxy == "" {
			upstreamProxy = "https://proxy.golang.org"
		}
		cEnv := mergeEnv(map[string]string{
			"GOWORK":      "off",
			"CGO_ENABLED": "1",
			"GOTOOLCHAIN": "local",
			"CC":          ccBin,
			"GOPROXY":     fileProxyURL(proxyDir) + "," + upstreamProxy,
			"GONOSUMDB":   manifest.Module,
		})

		if _, err := runStep(cDir, cEnv, 180*time.Second, goBin, "mod", "tidy"); err != nil {
			runErr = err
			return
		}
		if _, err := runStep(cDir, cEnv, 120*time.Second, goBin, "mod", "verify"); err != nil {
			runErr = err
			return
		}
		listStep, err := runStep(cDir, cEnv, 60*time.Second, goBin, "list", "-m", "all")
		if err != nil {
			runErr = err
			return
		}
		modBytes, _ := os.ReadFile(filepath.Join(cDir, "go.mod"))
		assertions["noReplace"] = !strings.Contains(listStep.Stdout, "=>") && !strings.Contains(string(modBytes), "replace")
		if !assertions["noReplace"] {
			runErr = fmt.Errorf("consumer module unexpectedly uses replace")
			return
		}

		binName := "consumer"
		if runtime.GOOS == "windows" {
			binName += ".exe"
		}
		binPath := filepath.Join(outDir, binName)
		if _, err := runStep(cDir, cEnv, 180*time.Second, goBin, "build", "-trimpath", "-mod=readonly", "-buildvcs=false", "-o", binPath, "."); err != nil {
			runErr = err
			return
		}
		binSHA, err := sha256File(binPath)
		if err != nil {
			runErr = err
			return
		}
		report["binarySHA256"] = binSHA
		if _, err := runStep(cDir, cEnv, 30*time.Second, goBin, "version", "-m", binPath); err != nil {
			runErr = err
			return
		}

		// Collect required license notices alongside native verification evidence.
		licDir := filepath.Join(outDir, "licenses")
		_ = os.MkdirAll(licDir, 0o755)
		_ = copyFile(filepath.Join(root, "LICENSE"), filepath.Join(licDir, "toolkit-MIT"))
		_ = copyFile(filepath.Join(goEnv["GOROOT"], "LICENSE"), filepath.Join(licDir, "Go-BSD"))
		_ = copyFile(filepath.Join(root, "yamlview", "internal", "parser", "grammar", "LICENSE"), filepath.Join(licDir, "yaml-grammar-MIT"))
		for _, dep := range []string{
			"github.com/tree-sitter/go-tree-sitter",
			"github.com/mattn/go-pointer",
			"github.com/santhosh-tekuri/jsonschema/v6",
			"gopkg.in/yaml.v3",
			"sigs.k8s.io/yaml",
			"go.yaml.in/yaml/v2",
			"golang.org/x/text",
		} {
			ms, err := runStep(cDir, cEnv, 30*time.Second, goBin, "list", "-m", "-json", dep)
			if err != nil {
				runErr = err
				return
			}
			var meta struct {
				Dir string `json:"Dir"`
			}
			if err := json.Unmarshal([]byte(ms.Stdout), &meta); err != nil || meta.Dir == "" {
				runErr = fmt.Errorf("resolve dependency dir for %s: %w", dep, err)
				return
			}
			flat := strings.ReplaceAll(dep, "/", "-")
			if err := copyFile(filepath.Join(meta.Dir, "LICENSE"), filepath.Join(licDir, flat+"-LICENSE")); err != nil {
				runErr = err
				return
			}
			uniLic := filepath.Join(meta.Dir, "src", "unicode", "LICENSE")
			if _, err := os.Stat(uniLic); err == nil {
				_ = copyFile(uniLic, filepath.Join(licDir, "tree-sitter-Unicode"))
			}
		}

		for _, stage := range nativeStages {
			st := runCmd(cDir, cEnv, 180*time.Second, binPath, stage)
			steps = append(steps, st)
			vals, perr := parseAssertions(st.Stdout)
			if perr != nil {
				assertions[stage] = false
				continue
			}
			stageResults[stage] = vals
			assertions[stage] = st.ExitCode == 0 && allTrue(vals)
		}
	}()

	contractBytes, cerr := os.ReadFile(filepath.Join(root, "tests", "native-contract.json"))
	if cerr != nil {
		assertions["exactAssertionInventory"] = false
		if runErr == nil {
			runErr = cerr
		}
	} else {
		var contract nativeContract
		if err := json.Unmarshal(contractBytes, &contract); err != nil {
			assertions["exactAssertionInventory"] = false
			if runErr == nil {
				runErr = err
			}
		} else {
			assertions["exactAssertionInventory"] = exactStageInventory(stageResults, contract, *platformFlag)
		}
	}
	nonEmpty := len(stageResults) == len(nativeStages)
	for _, s := range nativeStages {
		if len(stageResults[s]) == 0 {
			nonEmpty = false
		}
	}
	assertions["requiredNonemptySuites"] = nonEmpty

	allStepsOK := len(steps) > 0
	for _, s := range steps {
		if s.ExitCode != 0 {
			allStepsOK = false
			break
		}
	}
	passed := runErr == nil && allTrue(assertions) && allStepsOK
	report["steps"] = steps
	report["assertions"] = assertions
	report["stageResults"] = stageResults
	report["elapsedSeconds"] = time.Since(started).Seconds()
	report["passed"] = passed
	if runErr != nil {
		report["error"] = runErr.Error()
	}
	_ = writeJSONFile(filepath.Join(outDir, "report.json"), report)
	summary, _ := json.Marshal(map[string]any{"passed": passed, "assertions": assertions, "error": report["error"]})
	fmt.Println(string(summary))
	if !passed {
		return fmt.Errorf("native-consumer failed: %v", report["error"])
	}
	return nil
}

type consumerRunResult struct {
	Target          string          `json:"target"`
	Stage           string          `json:"stage"`
	NativeInputSHA  string          `json:"nativeInputSHA256"`
	BinarySHA256    string          `json:"binarySHA256"`
	BuildSucceeded  bool            `json:"buildSucceeded"`
	ConsumerExit    int             `json:"consumerExitCode"`
	Assertions      map[string]bool `json:"assertions"`
	Steps           []stepRecord    `json:"steps"`
	ElapsedSeconds  float64         `json:"elapsedSeconds"`
	Passed          bool            `json:"passed"`
	Error           string          `json:"error,omitempty"`
	SourceCommit    string          `json:"sourceCommit"`
	ExecutionIdent  map[string]string `json:"executionIdentity"`
	SchemaVersion   int             `json:"schemaVersion"`
}

func runReplaceConsumerStage(repoRoot, targetRoot, stage, outDir string, race bool) (consumerRunResult, error) {
	started := time.Now()
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return consumerRunResult{}, err
	}
	res := consumerRunResult{
		SchemaVersion:  1,
		ExecutionIdent: ciIdentity(),
		SourceCommit:   currentSourceCommit(repoRoot),
		Target:         targetRoot,
		Stage:          stage,
		Assertions:     map[string]bool{},
		Steps:          []stepRecord{},
	}
	// Save incomplete failure report first so stale reports can never pass.
	_ = writeJSONFile(filepath.Join(outDir, "report.json"), res)

	goBin := goExe()
	ccBin := ccExe()
	nativeDigest, err := nativeInputDigest(targetRoot)
	if err != nil {
		res.Error = err.Error()
		res.ElapsedSeconds = time.Since(started).Seconds()
		_ = writeJSONFile(filepath.Join(outDir, "report.json"), res)
		return res, err
	}
	res.NativeInputSHA = nativeDigest

	cflagsStep := runCmd(targetRoot, mergeEnv(map[string]string{"GOWORK": "off", "CGO_ENABLED": "1", "GOTOOLCHAIN": "local"}), 30*time.Second, goBin, "env", "CGO_CFLAGS")
	res.Steps = append(res.Steps, cflagsStep)
	if cflagsStep.ExitCode != 0 {
		res.Error = "go env CGO_CFLAGS failed: " + cflagsStep.Stderr
		res.ElapsedSeconds = time.Since(started).Seconds()
		_ = writeJSONFile(filepath.Join(outDir, "report.json"), res)
		return res, fmt.Errorf("%s", res.Error)
	}
	cgoFlags := strings.TrimSpace(strings.TrimSpace(cflagsStep.Stdout) + " -DTOOLKIT_NATIVE_INPUTS_SHA256=" + nativeDigest)
	overrides := map[string]string{
		"GOWORK":      "off",
		"CGO_ENABLED": "1",
		"GOTOOLCHAIN": "local",
		"CC":          ccBin,
		"CGO_CFLAGS":  cgoFlags,
	}
	if race {
		overrides["GOFLAGS"] = "-race"
	}
	env := mergeEnv(overrides)

	tmpDir, err := os.MkdirTemp("", "toolkit-stage-")
	if err != nil {
		res.Error = err.Error()
		res.ElapsedSeconds = time.Since(started).Seconds()
		_ = writeJSONFile(filepath.Join(outDir, "report.json"), res)
		return res, err
	}
	defer os.RemoveAll(tmpDir)

	cDir := filepath.Join(tmpDir, "consumer")
	if err := copyTree(filepath.Join(repoRoot, "tests", "consumer"), cDir, map[string]bool{"__pycache__": true}); err != nil {
		res.Error = err.Error()
		res.ElapsedSeconds = time.Since(started).Seconds()
		_ = writeJSONFile(filepath.Join(outDir, "report.json"), res)
		return res, err
	}
	goModPath := filepath.Join(cDir, "go.mod")
	origMod, err := os.ReadFile(goModPath)
	if err != nil {
		res.Error = err.Error()
		res.ElapsedSeconds = time.Since(started).Seconds()
		_ = writeJSONFile(filepath.Join(outDir, "report.json"), res)
		return res, err
	}
	if err := os.WriteFile(goModPath, append(origMod, []byte("\nreplace "+modulePath+" => "+targetRoot+"\n")...), 0o644); err != nil {
		res.Error = err.Error()
		res.ElapsedSeconds = time.Since(started).Seconds()
		_ = writeJSONFile(filepath.Join(outDir, "report.json"), res)
		return res, err
	}

	tidyStep := runCmd(cDir, env, 120*time.Second, goBin, "mod", "tidy")
	res.Steps = append(res.Steps, tidyStep)
	if tidyStep.ExitCode != 0 {
		res.Error = "go mod tidy failed: " + tidyStep.Stderr
		res.ElapsedSeconds = time.Since(started).Seconds()
		_ = writeJSONFile(filepath.Join(outDir, "report.json"), res)
		return res, fmt.Errorf("%s", res.Error)
	}

	binName := "consumer"
	if runtime.GOOS == "windows" {
		binName += ".exe"
	}
	built := filepath.Join(cDir, binName)
	buildStep := runCmd(cDir, env, 180*time.Second, goBin, "build", "-trimpath", "-buildvcs=false", "-o", built, ".")
	res.Steps = append(res.Steps, buildStep)
	if buildStep.ExitCode != 0 {
		res.Error = "go build failed: " + buildStep.Stderr
		res.ElapsedSeconds = time.Since(started).Seconds()
		_ = writeJSONFile(filepath.Join(outDir, "report.json"), res)
		return res, fmt.Errorf("%s", res.Error)
	}
	res.BuildSucceeded = true
	res.BinarySHA256, _ = sha256File(built)

	execStage := strings.SplitN(stage, "-", 2)[0]
	execStep := runCmd(cDir, env, 180*time.Second, built, execStage)
	res.Steps = append(res.Steps, execStep)
	res.ConsumerExit = execStep.ExitCode

	parsed, perr := parseAssertions(execStep.Stdout)
	if perr != nil {
		res.Error = "parse assertions: " + perr.Error()
		res.ElapsedSeconds = time.Since(started).Seconds()
		_ = writeJSONFile(filepath.Join(outDir, "report.json"), res)
		return res, perr
	}
	res.Assertions = parsed
	res.Passed = execStep.ExitCode == 0 && allTrue(parsed)
	res.ElapsedSeconds = time.Since(started).Seconds()
	_ = writeJSONFile(filepath.Join(outDir, "report.json"), res)
	if !res.Passed {
		return res, fmt.Errorf("consumer stage %s failed (exit=%d)", stage, execStep.ExitCode)
	}
	return res, nil
}

func cmdConsumerStage(args []string) error {
	fs := flag.NewFlagSet("consumer-stage", flag.ContinueOnError)
	rootFlag := fs.String("root", "", "repository root")
	stageFlag := fs.String("stage", "", "stage: index|workspace|properties|probes|source|edit|yaml|yamlvalue|schemaquery|audit|budget|retention|resume|resources")
	raceFlag := fs.Bool("race", false, "enable -race detector")
	outFlag := fs.String("output", "", "output directory")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *stageFlag == "" {
		return fmt.Errorf("--stage is required")
	}
	root, err := findRepoRoot(*rootFlag)
	if err != nil {
		return err
	}
	outDir := *outFlag
	if outDir == "" {
		name := *stageFlag
		if *raceFlag {
			name += "-race"
		}
		outDir = filepath.Join(root, "artifacts", name)
	} else if !filepath.IsAbs(outDir) {
		outDir = filepath.Join(root, outDir)
	}

	if *stageFlag == "probes" {
		return runProbes(root, outDir)
	}

	res, runErr := runReplaceConsumerStage(root, root, *stageFlag, outDir, *raceFlag)
	if *stageFlag == "properties" && runErr == nil {
		raw, err := os.ReadFile(filepath.Join(root, "tests", "property-contract.json"))
		if err != nil {
			return err
		}
		var expected []string
		if err := json.Unmarshal(raw, &expected); err != nil {
			return err
		}
		expSet := map[string]bool{}
		for _, k := range expected {
			expSet[k] = true
		}
		if !sameKeySet(res.Assertions, expSet) {
			res.Passed = false
			res.Error = fmt.Sprintf("properties inventory mismatch: got %d want %d", len(res.Assertions), len(expSet))
			_ = writeJSONFile(filepath.Join(outDir, "report.json"), res)
			return fmt.Errorf("%s", res.Error)
		}
	}
	summary, _ := json.Marshal(map[string]any{"stage": *stageFlag, "passed": res.Passed, "assertions": len(res.Assertions), "error": res.Error})
	fmt.Println(string(summary))
	return runErr
}

func runProbes(root, outDir string) error {
	started := time.Now()
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return err
	}
	goBin := goExe()
	env := mergeEnv(map[string]string{"GOWORK": "off", "CGO_ENABLED": "1", "GOTOOLCHAIN": "local"})
	tmpDir, err := os.MkdirTemp("", "toolkit-probes-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmpDir)

	var steps []stepRecord
	assertions := map[string]bool{}
	probeOutputs := map[string]any{}

	type probeSpec struct {
		name string
		pkg  string
		args []string
	}
	specs := []probeSpec{
		{"index-query", "./tests/probes/index-query", []string{"20000", "10", "20"}},
		{"index-scope", "./tests/probes/index-scope", []string{"10000"}},
	}
	var runErr error
	for _, sp := range specs {
		bin := filepath.Join(tmpDir, sp.name)
		if runtime.GOOS == "windows" {
			bin += ".exe"
		}
		bs := runCmd(root, env, 120*time.Second, goBin, "build", "-trimpath", "-buildvcs=false", "-o", bin, sp.pkg)
		steps = append(steps, bs)
		if bs.ExitCode != 0 {
			assertions[sp.name] = false
			runErr = fmt.Errorf("build probe %s failed: %s", sp.name, bs.Stderr)
			continue
		}
		rs := runCmd(root, env, 120*time.Second, append([]string{bin}, sp.args...)...)
		steps = append(steps, rs)
		var out map[string]any
		if rs.ExitCode != 0 || json.Unmarshal([]byte(rs.Stdout), &out) != nil {
			assertions[sp.name] = false
			runErr = fmt.Errorf("run probe %s failed (exit=%d): %s", sp.name, rs.ExitCode, rs.Stderr)
			continue
		}
		probeOutputs[sp.name] = out
		if sp.name == "index-query" {
			ok, _ := out["correct"].(bool)
			assertions[sp.name] = ok
			if !ok {
				runErr = fmt.Errorf("index-query probe reported correct=false")
			}
		} else {
			files, _ := out["files"].(float64)
			assertions[sp.name] = int(files) == 10000
			if !assertions[sp.name] {
				runErr = fmt.Errorf("index-scope probe reported unexpected files=%v", out["files"])
			}
		}
	}

	passed := runErr == nil && allTrue(assertions)
	report := map[string]any{
		"schemaVersion":     1,
		"executionIdentity": ciIdentity(),
		"sourceCommit":      currentSourceCommit(root),
		"stage":             "probes",
		"assertions":        assertions,
		"probes":            probeOutputs,
		"steps":             steps,
		"elapsedSeconds":    time.Since(started).Seconds(),
		"passed":            passed,
	}
	if runErr != nil {
		report["error"] = runErr.Error()
	}
	_ = writeJSONFile(filepath.Join(outDir, "report.json"), report)
	summary, _ := json.Marshal(map[string]any{"stage": "probes", "passed": passed, "assertions": assertions})
	fmt.Println(string(summary))
	return runErr
}

func cmdDelivery(args []string) error {
	fs := flag.NewFlagSet("delivery", flag.ContinueOnError)
	rootFlag := fs.String("root", "", "repository root")
	outFlag := fs.String("output", "artifacts/delivery", "output directory")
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
	ccBin := ccExe()
	wantGo, err := requiredGoVersion(root)
	if err != nil {
		return err
	}

	steps := []stepRecord{}
	assertions := map[string]bool{}
	stageResults := map[string]map[string]bool{}
	var runErr error

	baseEnv := mergeEnv(map[string]string{"GOWORK": "off", "CGO_ENABLED": "1", "GOTOOLCHAIN": "local", "CC": ccBin})
	modCacheStep := runCmd(root, baseEnv, 30*time.Second, goBin, "env", "GOMODCACHE")
	steps = append(steps, modCacheStep)
	gomodcache := strings.TrimSpace(modCacheStep.Stdout)

	func() {
		if modCacheStep.ExitCode != 0 || gomodcache == "" {
			runErr = fmt.Errorf("resolve GOMODCACHE failed: %s", modCacheStep.Stderr)
			return
		}
		tmpDir, err := os.MkdirTemp("", "toolkit-delivery-")
		if err != nil {
			runErr = err
			return
		}
		defer os.RemoveAll(tmpDir)

		// 1. Seed download cache in a disposable copy of root go.mod/go.sum.
		seedDir := filepath.Join(tmpDir, "dependency-seed")
		_ = os.MkdirAll(seedDir, 0o755)
		_ = copyFile(filepath.Join(root, "go.mod"), filepath.Join(seedDir, "go.mod"))
		_ = copyFile(filepath.Join(root, "go.sum"), filepath.Join(seedDir, "go.sum"))
		seedStep := runCmd(seedDir, baseEnv, 180*time.Second, goBin, "mod", "download", "all")
		steps = append(steps, seedStep)
		if seedStep.ExitCode != 0 {
			runErr = fmt.Errorf("dependency seed download failed: %s", seedStep.Stderr)
			return
		}
		seedGoSum, err := os.ReadFile(filepath.Join(seedDir, "go.sum"))
		if err != nil {
			runErr = err
			return
		}

		// 2. Create immutable local snapshot.
		snapProxy := filepath.Join(outDir, "module-proxy")
		manifest, err := createSnapshot(root, snapProxy)
		if err != nil {
			runErr = err
			return
		}
		snapZip := filepath.Join(snapProxy, filepath.FromSlash(manifest.Module), "@v", manifest.Version+".zip")
		zipHash, err := sha256File(snapZip)
		if err != nil {
			runErr = err
			return
		}
		assertions["snapshot-zip-hash"] = zipHash == manifest.ZipSHA256

		// 3. Build completely offline proxy with ONLY go.sum modules + snapshot.
		offlineProxy := filepath.Join(tmpDir, "offline-proxy")
		dlCache := filepath.Join(gomodcache, "cache", "download")
		type modVer struct{ mod, ver string }
		seen := map[modVer]bool{{manifest.Module, manifest.Version}: true}
		for _, line := range strings.Split(string(seedGoSum), "\n") {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				ver := strings.TrimSuffix(fields[1], "/go.mod")
				seen[modVer{fields[0], ver}] = true
			}
		}
		mods := make([]modVer, 0, len(seen))
		for mv := range seen {
			mods = append(mods, mv)
		}
		sort.Slice(mods, func(i, j int) bool {
			if mods[i].mod != mods[j].mod {
				return mods[i].mod < mods[j].mod
			}
			return mods[i].ver < mods[j].ver
		})
		for _, mv := range mods {
			var srcDir string
			if mv.mod == manifest.Module {
				srcDir = filepath.Join(snapProxy, filepath.FromSlash(mv.mod), "@v")
			} else {
				srcDir = filepath.Join(dlCache, filepath.FromSlash(escapeModPath(mv.mod)), "@v")
			}
			dstDir := filepath.Join(offlineProxy, filepath.FromSlash(escapeModPath(mv.mod)), "@v")
			_ = os.MkdirAll(dstDir, 0o755)
			for _, ext := range []string{".mod", ".info", ".zip"} {
				srcFile := filepath.Join(srcDir, mv.ver+ext)
				if _, err := os.Stat(srcFile); err == nil {
					_ = copyFile(srcFile, filepath.Join(dstDir, mv.ver+ext))
				}
			}
			_ = os.WriteFile(filepath.Join(dstDir, "list"), []byte(mv.ver+"\n"), 0o644)
		}

		cDir := filepath.Join(tmpDir, "consumer")
		if err := copyTree(filepath.Join(root, "tests", "consumer"), cDir, map[string]bool{"__pycache__": true}); err != nil {
			runErr = err
			return
		}
		cGoMod := fmt.Sprintf("module toolkit-consumer\n\ngo %s\n\nrequire %s %s\n", wantGo, manifest.Module, manifest.Version)
		_ = os.WriteFile(filepath.Join(cDir, "go.mod"), []byte(cGoMod), 0o644)
		_ = copyFile(filepath.Join(root, "go.sum"), filepath.Join(cDir, "go.sum"))

		emptyCache := filepath.Join(tmpDir, "empty-mod-cache")
		offlineEnv := mergeEnv(map[string]string{
			"GOMODCACHE":  emptyCache,
			"GOPROXY":     fileProxyURL(offlineProxy),
			"GOSUMDB":     "off",
			"GOWORK":      "off",
			"CGO_ENABLED": "1",
			"GOTOOLCHAIN": "local",
			"CC":          ccBin,
		})

		tidy := runCmd(cDir, offlineEnv, 120*time.Second, goBin, "mod", "tidy")
		steps = append(steps, tidy)
		if tidy.ExitCode != 0 {
			runErr = fmt.Errorf("offline go mod tidy failed: %s", tidy.Stderr)
			return
		}
		list := runCmd(cDir, offlineEnv, 60*time.Second, goBin, "list", "-m", "all")
		steps = append(steps, list)
		modText, _ := os.ReadFile(filepath.Join(cDir, "go.mod"))
		assertions["no-replace"] = !strings.Contains(string(modText), "replace") && !strings.Contains(list.Stdout, "=>")
		assertions["exact-version"] = strings.Contains(list.Stdout, manifest.Module+" "+manifest.Version)

		binName := "consumer"
		if runtime.GOOS == "windows" {
			binName += ".exe"
		}
		binPath := filepath.Join(outDir, binName)
		build := runCmd(cDir, offlineEnv, 180*time.Second, goBin, "build", "-mod=readonly", "-trimpath", "-buildvcs=false", "-o", binPath, ".")
		steps = append(steps, build)
		if build.ExitCode != 0 {
			runErr = fmt.Errorf("offline build failed: %s", build.Stderr)
			return
		}
		ver := runCmd(cDir, offlineEnv, 60*time.Second, goBin, "mod", "verify")
		steps = append(steps, ver)
		if ver.ExitCode != 0 {
			runErr = fmt.Errorf("offline go mod verify failed: %s", ver.Stderr)
			return
		}
		for _, stage := range deliveryStages {
			st := runCmd(cDir, offlineEnv, 180*time.Second, binPath, stage)
			steps = append(steps, st)
			vals, perr := parseAssertions(st.Stdout)
			if perr != nil {
				assertions[stage] = false
				continue
			}
			stageResults[stage] = vals
			assertions[stage] = st.ExitCode == 0 && allTrue(vals)
		}

		// 4. Negative tamper control: corrupted zip in offline proxy must be rejected.
		tamperProxy := filepath.Join(tmpDir, "tamper-proxy")
		if err := copyTree(offlineProxy, tamperProxy, nil); err != nil {
			runErr = err
			return
		}
		tamperZip := filepath.Join(tamperProxy, filepath.FromSlash(escapeModPath(manifest.Module)), "@v", manifest.Version+".zip")
		_ = os.WriteFile(tamperZip, []byte("corrupted-not-a-zip"), 0o644)
		tamperDir := filepath.Join(tmpDir, "tamper-consumer")
		_ = copyTree(cDir, tamperDir, nil)
		tamperEnv := mergeEnv(map[string]string{
			"GOMODCACHE":  filepath.Join(tmpDir, "tamper-cache"),
			"GOPROXY":     fileProxyURL(tamperProxy),
			"GOSUMDB":     "off",
			"GOWORK":      "off",
			"CGO_ENABLED": "1",
			"GOTOOLCHAIN": "local",
			"CC":          ccBin,
		})
		tamperBuild := runCmd(tamperDir, tamperEnv, 60*time.Second, goBin, "build", "-mod=readonly", "-o", filepath.Join(tmpDir, "tamper-bin"), ".")
		assertions["tampered-zip-rejected"] = tamperBuild.ExitCode != 0

		// 5. Ensure root go.mod / go.sum remain completely unmodified.
		diffStep := runCmd(root, nil, 30*time.Second, "git", "diff", "--exit-code", "--", "go.mod", "go.sum")
		steps = append(steps, diffStep)
		assertions["root-mod-clean"] = diffStep.ExitCode == 0
	}()

	nonEmpty := len(stageResults) == len(deliveryStages)
	for _, s := range deliveryStages {
		if len(stageResults[s]) == 0 {
			nonEmpty = false
		}
	}
	assertions["requiredNonemptySuites"] = nonEmpty
	allStepsOK := len(steps) > 0
	for _, s := range steps {
		if s.ExitCode != 0 {
			allStepsOK = false
			break
		}
	}
	passed := runErr == nil && allTrue(assertions) && allStepsOK
	report := map[string]any{
		"schemaVersion":     1,
		"executionIdentity": ciIdentity(),
		"buildRole":         "delivery",
		"sourceCommit":      currentSourceCommit(root),
		"assertions":        assertions,
		"stageResults":      stageResults,
		"steps":             steps,
		"elapsedSeconds":    time.Since(started).Seconds(),
		"passed":            passed,
	}
	if runErr != nil {
		report["error"] = runErr.Error()
	}
	_ = writeJSONFile(filepath.Join(outDir, "report.json"), report)
	summary, _ := json.Marshal(map[string]any{"passed": passed, "assertions": assertions, "error": report["error"]})
	fmt.Println(string(summary))
	if !passed {
		return fmt.Errorf("delivery failed: %v", report["error"])
	}
	return nil
}

// escapeModPath encodes uppercase letters as !lowercase per Go module proxy protocol.
func escapeModPath(p string) string {
	var b strings.Builder
	for _, r := range p {
		if r >= 'A' && r <= 'Z' {
			b.WriteByte('!')
			b.WriteRune(r + ('a' - 'A'))
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}
