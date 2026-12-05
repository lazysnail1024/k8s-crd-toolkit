package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"
)

type downstreamPins struct {
	SchemaVersion int                       `json:"schemaVersion"`
	Consumers     map[string]downstreamSpec `json:"consumers"`
}

type downstreamSpec struct {
	Repository      string `json:"repository"`
	Commit          string `json:"commit"`
	Command         string `json:"command"`
	BinaryName      string `json:"binaryName"`
	BinaryEnv       string `json:"binaryEnv"`
	ReportEnv       string `json:"reportEnv"`
	ExpectedProduct string `json:"expectedProduct"`
}

type consumerE2EReport struct {
	Product      string `json:"product"`
	BinarySHA256 string `json:"binarySHA256"`
	TestCount    int    `json:"testCount"`
	PassedCount  int    `json:"passedCount"`
	FailedCount  int    `json:"failedCount"`
	Passed       bool   `json:"passed"`
}

type downstreamConsumerResult struct {
	Consumer       string       `json:"consumer"`
	Commit         string       `json:"commit"`
	BinarySHA256   string       `json:"binarySHA256"`
	VendorPackages int          `json:"vendorPackages"`
	E2ETestCount   int          `json:"e2eTestCount"`
	E2EPassed      bool         `json:"e2ePassed"`
	Steps          []stepRecord `json:"steps"`
	ElapsedSeconds float64      `json:"elapsedSeconds"`
	Passed         bool         `json:"passed"`
	Error          string       `json:"error,omitempty"`
}

func runSingleDownstream(root string, names []string, contents map[string][]byte, hashes map[string]string, name string, spec downstreamSpec, cacheDir, destDir string, tamperMode string) downstreamConsumerResult {
	started := time.Now()
	res := downstreamConsumerResult{
		Consumer: name,
		Commit:   spec.Commit,
		Steps:    []stepRecord{},
	}
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		res.Error = err.Error()
		res.ElapsedSeconds = time.Since(started).Seconds()
		return res
	}

	origin := spec.Repository
	if cacheDir != "" {
		localClone := filepath.Join(cacheDir, name)
		if _, err := os.Stat(filepath.Join(localClone, ".git")); err == nil {
			origin = localClone
		}
	}

	checkout := filepath.Join(destDir, "checkout")
	runS := func(cwd string, env []string, timeout time.Duration, argv ...string) (stepRecord, error) {
		st := runCmd(cwd, env, timeout, argv...)
		res.Steps = append(res.Steps, st)
		if st.ExitCode != 0 {
			return st, fmt.Errorf("%s: command %v failed (exit=%d): %s", name, argv, st.ExitCode, strings.TrimSpace(st.Stderr))
		}
		return st, nil
	}

	if _, err := runS(root, nil, 180*time.Second, "git", "clone", "--no-hardlinks", "--no-checkout", origin, checkout); err != nil {
		res.Error = err.Error()
		res.ElapsedSeconds = time.Since(started).Seconds()
		return res
	}
	if _, err := runS(checkout, nil, 60*time.Second, "git", "checkout", "--detach", spec.Commit); err != nil {
		res.Error = err.Error()
		res.ElapsedSeconds = time.Since(started).Seconds()
		return res
	}

	vendorDir := filepath.Join(checkout, "vendor", filepath.FromSlash(modulePath))
	if err := os.RemoveAll(vendorDir); err != nil {
		res.Error = err.Error()
		res.ElapsedSeconds = time.Since(started).Seconds()
		return res
	}
	if err := os.MkdirAll(vendorDir, 0o755); err != nil {
		res.Error = err.Error()
		res.ElapsedSeconds = time.Since(started).Seconds()
		return res
	}
	for _, rel := range names {
		dst := filepath.Join(vendorDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			res.Error = err.Error()
			res.ElapsedSeconds = time.Since(started).Seconds()
			return res
		}
		if err := os.WriteFile(dst, contents[rel], 0o644); err != nil {
			res.Error = err.Error()
			res.ElapsedSeconds = time.Since(started).Seconds()
			return res
		}
	}

	if tamperMode == "missing-file" {
		_ = os.Remove(filepath.Join(vendorDir, "source", "snapshot.go"))
	} else if tamperMode == "broken-source" {
		_ = os.WriteFile(filepath.Join(vendorDir, "source", "snapshot.go"), []byte("package source\nfunc brokenCandidateControl( {\n"), 0o644)
	}

	// Verify vendor runtime inventory matches candidate bytes exactly.
	actualVendor := map[string]string{}
	_ = filepath.WalkDir(vendorDir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(vendorDir, path)
		if err != nil {
			return err
		}
		h, err := sha256File(path)
		if err != nil {
			return err
		}
		actualVendor[filepath.ToSlash(rel)] = h
		return nil
	})
	if len(actualVendor) != len(hashes) {
		res.Error = fmt.Sprintf("candidate vendor inventory mismatch: got %d files want %d", len(actualVendor), len(hashes))
		res.ElapsedSeconds = time.Since(started).Seconds()
		return res
	}
	for k, want := range hashes {
		if actualVendor[k] != want {
			res.Error = fmt.Sprintf("candidate vendor hash mismatch for %s", k)
			res.ElapsedSeconds = time.Since(started).Seconds()
			return res
		}
	}

	goBin := goExe()
	ccBin := ccExe()
	nativeDigest, err := nativeInputDigest(vendorDir)
	if err != nil {
		res.Error = err.Error()
		res.ElapsedSeconds = time.Since(started).Seconds()
		return res
	}
	cflagsStep := runCmd(checkout, mergeEnv(map[string]string{"GOWORK": "off", "CGO_ENABLED": "1", "GOTOOLCHAIN": "local"}), 30*time.Second, goBin, "env", "CGO_CFLAGS")
	cgoFlags := strings.TrimSpace(strings.TrimSpace(cflagsStep.Stdout) + " -DTOOLKIT_NATIVE_INPUTS_SHA256=" + nativeDigest)

	goEnv := mergeEnv(map[string]string{
		"GOWORK":      "off",
		"CGO_ENABLED": "1",
		"GOTOOLCHAIN": "local",
		"GOPROXY":     "off",
		"CC":          ccBin,
		"CGO_CFLAGS":  cgoFlags,
	})

	// Verify actual compiler inputs resolve strictly inside vendorDir and match candidate SHA-256s.
	listStep, err := runS(checkout, goEnv, 120*time.Second, goBin, "list", "-mod=vendor", "-deps", "-json", spec.Command, "./tests/e2e/...")
	if err != nil {
		res.Error = err.Error()
		res.ElapsedSeconds = time.Since(started).Seconds()
		return res
	}
	absVendor, _ := filepath.Abs(vendorDir)
	dec := json.NewDecoder(strings.NewReader(listStep.Stdout))
	pkgCount := 0
	for {
		var pkg struct {
			ImportPath string   `json:"ImportPath"`
			Dir        string   `json:"Dir"`
			GoFiles    []string `json:"GoFiles"`
			CgoFiles   []string `json:"CgoFiles"`
			CFiles     []string `json:"CFiles"`
			HFiles     []string `json:"HFiles"`
		}
		if err := dec.Decode(&pkg); err == io.EOF {
			break
		} else if err != nil {
			res.Error = fmt.Sprintf("decode go list output: %v", err)
			res.ElapsedSeconds = time.Since(started).Seconds()
			return res
		}
		if !strings.HasPrefix(pkg.ImportPath, modulePath+"/") {
			continue
		}
		pkgCount++
		absPkg, _ := filepath.Abs(pkg.Dir)
		relDir, rerr := filepath.Rel(absVendor, absPkg)
		if rerr != nil || strings.HasPrefix(relDir, "..") {
			res.Error = fmt.Sprintf("compiler resolved %s outside candidate vendor (%s)", pkg.ImportPath, absPkg)
			res.ElapsedSeconds = time.Since(started).Seconds()
			return res
		}
		allFiles := append(append(append([]string{}, pkg.GoFiles...), pkg.CgoFiles...), append(pkg.CFiles, pkg.HFiles...)...)
		for _, f := range allFiles {
			fp := filepath.Join(absPkg, f)
			relFile, _ := filepath.Rel(absVendor, fp)
			h, herr := sha256File(fp)
			if herr != nil || hashes[filepath.ToSlash(relFile)] != h {
				res.Error = fmt.Sprintf("compiler input %s does not match candidate", filepath.ToSlash(relFile))
				res.ElapsedSeconds = time.Since(started).Seconds()
				return res
			}
		}
	}
	if pkgCount == 0 {
		res.Error = "candidate toolkit not present in consumer dependency graph"
		res.ElapsedSeconds = time.Since(started).Seconds()
		return res
	}
	res.VendorPackages = pkgCount

	binName := spec.BinaryName
	if runtime.GOOS == "windows" {
		binName += ".exe"
	}
	binPath := filepath.Join(destDir, binName)
	if _, err := runS(checkout, goEnv, 240*time.Second, goBin, "build", "-mod=vendor", "-trimpath", "-buildvcs=false", "-o", binPath, spec.Command); err != nil {
		res.Error = err.Error()
		res.ElapsedSeconds = time.Since(started).Seconds()
		return res
	}
	binSHA, err := sha256File(binPath)
	if err != nil {
		res.Error = err.Error()
		res.ElapsedSeconds = time.Since(started).Seconds()
		return res
	}
	res.BinarySHA256 = binSHA

	e2eReportPath := filepath.Join(destDir, "e2e-report.json")
	e2eEnv := mergeEnv(map[string]string{
		"GOWORK":       "off",
		"CGO_ENABLED":  "1",
		"GOTOOLCHAIN":  "local",
		"GOPROXY":      "off",
		"CC":           ccBin,
		"CGO_CFLAGS":   cgoFlags,
		spec.BinaryEnv: binPath,
		spec.ReportEnv: e2eReportPath,
	})
	if _, err := runS(checkout, e2eEnv, 480*time.Second, goBin, "test", "-mod=vendor", "-short", "-count=1", "-timeout", "8m", "./tests/e2e/..."); err != nil {
		res.Error = err.Error()
		res.ElapsedSeconds = time.Since(started).Seconds()
		return res
	}
	rawRep, err := os.ReadFile(e2eReportPath)
	if err != nil {
		res.Error = fmt.Sprintf("missing fresh consumer E2E report: %v", err)
		res.ElapsedSeconds = time.Since(started).Seconds()
		return res
	}
	var e2eRep consumerE2EReport
	if err := json.Unmarshal(rawRep, &e2eRep); err != nil {
		res.Error = fmt.Sprintf("invalid consumer E2E report: %v", err)
		res.ElapsedSeconds = time.Since(started).Seconds()
		return res
	}
	res.E2ETestCount = e2eRep.TestCount
	res.E2EPassed = e2eRep.Passed
	if !e2eRep.Passed || e2eRep.Product != spec.ExpectedProduct || e2eRep.BinarySHA256 != binSHA || e2eRep.TestCount < 14 || e2eRep.FailedCount != 0 || e2eRep.PassedCount != e2eRep.TestCount {
		res.Error = fmt.Sprintf("consumer E2E report verification failed: %+v (want product=%s binSHA=%s)", e2eRep, spec.ExpectedProduct, binSHA)
		res.ElapsedSeconds = time.Since(started).Seconds()
		return res
	}
	res.Passed = true
	res.ElapsedSeconds = time.Since(started).Seconds()
	return res
}

func cmdDownstream(args []string) error {
	fs := flag.NewFlagSet("downstream", flag.ContinueOnError)
	rootFlag := fs.String("root", "", "repository root")
	pinsFlag := fs.String("pins", "tests/downstream-pins.json", "downstream pins JSON")
	cacheFlag := fs.String("checkout-cache", "", "optional local directory containing pre-cloned consumer repos")
	controlsFlag := fs.Bool("verify-controls", false, "also run negative tamper rejection controls")
	outFlag := fs.String("output", "artifacts/downstream", "output directory")
	if err := fs.Parse(args); err != nil {
		return err
	}
	root, err := findRepoRoot(*rootFlag)
	if err != nil {
		return err
	}
	pinsPath := *pinsFlag
	if !filepath.IsAbs(pinsPath) {
		pinsPath = filepath.Join(root, pinsPath)
	}
	outDir := *outFlag
	if !filepath.IsAbs(outDir) {
		outDir = filepath.Join(root, outDir)
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return err
	}
	cacheDir := *cacheFlag
	if cacheDir != "" && !filepath.IsAbs(cacheDir) {
		cacheDir, _ = filepath.Abs(cacheDir)
	}

	rawPins, err := os.ReadFile(pinsPath)
	if err != nil {
		return err
	}
	var pins downstreamPins
	if err := json.Unmarshal(rawPins, &pins); err != nil {
		return err
	}
	if len(pins.Consumers) != 2 {
		return fmt.Errorf("expected 2 downstream consumers, got %d", len(pins.Consumers))
	}

	names, contents, err := collectRuntimeFiles(root)
	if err != nil {
		return err
	}
	hashes := map[string]string{}
	for _, n := range names {
		hashes[n] = sha256Bytes(contents[n])
	}

	started := time.Now()
	consumerNames := make([]string, 0, len(pins.Consumers))
	for k := range pins.Consumers {
		consumerNames = append(consumerNames, k)
	}
	sort.Strings(consumerNames)

	results := map[string]downstreamConsumerResult{}
	allPassed := true
	var firstErr string
	for _, cname := range consumerNames {
		spec := pins.Consumers[cname]
		workDest := filepath.Join(outDir, cname)
		_ = os.RemoveAll(workDest)
		r := runSingleDownstream(root, names, contents, hashes, cname, spec, cacheDir, workDest, "")
		results[cname] = r
		if !r.Passed {
			allPassed = false
			if firstErr == "" {
				firstErr = r.Error
			}
		}
		fmt.Printf("downstream %s: passed=%v tests=%d pkgs=%d (%.1fs)\n", cname, r.Passed, r.E2ETestCount, r.VendorPackages, r.ElapsedSeconds)
	}

	controls := map[string]bool{}
	if *controlsFlag && len(consumerNames) > 0 {
		first := consumerNames[0]
		spec := pins.Consumers[first]
		tmpCtrl, err := os.MkdirTemp("", "toolkit-downstream-ctrl-")
		if err != nil {
			allPassed = false
			firstErr = err.Error()
		} else {
			defer os.RemoveAll(tmpCtrl)
			rMiss := runSingleDownstream(root, names, contents, hashes, first, spec, cacheDir, filepath.Join(tmpCtrl, "missing-file"), "missing-file")
			controls["missing-file-rejected"] = !rMiss.Passed
			rBroken := runSingleDownstream(root, names, contents, hashes, first, spec, cacheDir, filepath.Join(tmpCtrl, "broken-source"), "broken-source")
			controls["broken-source-rejected"] = !rBroken.Passed
			if !allTrue(controls) {
				allPassed = false
				if firstErr == "" {
					firstErr = fmt.Sprintf("downstream tamper controls failed: %v", controls)
				}
			}
		}
	}

	report := map[string]any{
		"schemaVersion":     2,
		"executionIdentity": ciIdentity(),
		"buildRole":         "downstream-candidate",
		"sourceCommit":      currentSourceCommit(root),
		"consumers":         results,
		"controls":          controls,
		"elapsedSeconds":    time.Since(started).Seconds(),
		"passed":            allPassed,
	}
	if firstErr != "" {
		report["error"] = firstErr
	}
	_ = writeJSONFile(filepath.Join(outDir, "report.json"), report)
	summary, _ := json.Marshal(map[string]any{"passed": allPassed, "consumers": consumerNames, "controls": controls, "error": firstErr})
	fmt.Println(string(summary))
	if !allPassed {
		return fmt.Errorf("downstream failed: %s", firstErr)
	}
	return nil
}
