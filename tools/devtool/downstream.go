package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

type (
	downstreamSpec           struct{ Repository, Commit, Command, BinaryName, BinaryEnv, ReportEnv, ExpectedProduct string }
	downstreamConsumerResult struct {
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
)

func runSingleDownstream(root string, names []string, contents map[string][]byte, hashes map[string]string, name string, spec downstreamSpec, cacheDir, destDir, tamperMode string) downstreamConsumerResult {
	started, res := time.Now(), downstreamConsumerResult{Consumer: name, Commit: spec.Commit, Steps: []stepRecord{}}
	if err := catch(func() {
		must(os.MkdirAll(destDir, 0o755))
		origin, checkout := pick(cacheDir != "" && fileExists(filepath.Join(cacheDir, name, ".git")), filepath.Join(cacheDir, name), spec.Repository), filepath.Join(destDir, "checkout")
		runChecked(&res.Steps, root, nil, 180*time.Second, "git", "clone", "--no-hardlinks", "--no-checkout", origin, checkout)
		runChecked(&res.Steps, checkout, nil, 60*time.Second, "git", "checkout", "--detach", spec.Commit)
		vi, verr := os.Stat(filepath.Join(checkout, "vendor"))
		hasVendor := verr == nil && vi.IsDir()
		stageDir, modFlag := pick(hasVendor, filepath.Join(checkout, "vendor", filepath.FromSlash(modulePath)), filepath.Join(destDir, "candidate-toolkit")), pick(hasVendor, "-mod=vendor", "-mod=readonly")
		must(os.RemoveAll(stageDir))
		for _, rel := range names {
			writeFile(filepath.Join(stageDir, filepath.FromSlash(rel)), contents[rel])
		}
		switch tamperMode {
		case "missing-file":
			_ = os.Remove(filepath.Join(stageDir, "source", "snapshot.go"))
		case "broken-source":
			writeFile(filepath.Join(stageDir, "source", "snapshot.go"), []byte("package source\nfunc brokenCandidateControl( {\n"))
		}
		actual := map[string]string{}
		_ = filepath.WalkDir(stageDir, func(path string, d os.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				actual[filepath.ToSlash(mustVal(filepath.Rel(stageDir, path)))] = mustVal(sha256File(path))
			}
			return err
		})
		require(maps.Equal(actual, hashes), "candidate inventory/hash mismatch: got %d want %d", len(actual), len(hashes))
		goBin, absStage := goExe(), resolveAbs(stageDir)
		if !hasVendor {
			for _, f := range []string{"go.mod", "go.sum"} {
				if dst := filepath.Join(stageDir, f); !fileExists(dst) {
					copyFile(filepath.Join(root, f), dst)
				}
			}
			dlEnv := goRunEnv(nil)
			runChecked(&res.Steps, checkout, dlEnv, 60*time.Second, goBin, "mod", "edit", "-replace", modulePath+"="+absStage)
			runChecked(&res.Steps, checkout, dlEnv, 180*time.Second, goBin, "mod", "download")
		}
		cgoFlags, _, _ := cgoFlagsWithDigest(checkout, stageDir)
		overrides := goBaseOverrides(map[string]string{"GOPROXY": "off", "CGO_CFLAGS": cgoFlags})
		goEnv := mergeEnv(overrides)
		dec, pkgCount := json.NewDecoder(strings.NewReader(runChecked(&res.Steps, checkout, goEnv, 120*time.Second, goBin, "list", modFlag, "-deps", "-json", spec.Command, "./tests/e2e/...").Stdout)), 0
		for {
			var pkg struct {
				ImportPath, Dir                   string
				GoFiles, CgoFiles, CFiles, HFiles []string
			}
			if derr := dec.Decode(&pkg); derr == io.EOF {
				break
			} else {
				must(derr)
			}
			if !strings.HasPrefix(pkg.ImportPath, modulePath+"/") {
				continue
			}
			pkgCount++
			absPkg := resolveAbs(pkg.Dir)
			relDir, rerr := filepath.Rel(absStage, absPkg)
			require(rerr == nil && !strings.HasPrefix(relDir, ".."), "compiler resolved %s outside candidate", pkg.ImportPath)
			for _, files := range [][]string{pkg.GoFiles, pkg.CgoFiles, pkg.CFiles, pkg.HFiles} {
				for _, f := range files {
					fp := filepath.Join(absPkg, f)
					relFile, _ := filepath.Rel(absStage, fp)
					h, herr := sha256File(fp)
					require(herr == nil && hashes[filepath.ToSlash(relFile)] == h, "compiler input %s mismatch", filepath.ToSlash(relFile))
				}
			}
		}
		require(pkgCount > 0, "candidate toolkit not in consumer dependency graph")
		res.VendorPackages = pkgCount
		binPath, e2eReportPath := filepath.Join(destDir, exeName(spec.BinaryName)), filepath.Join(destDir, "e2e-report.json")
		runChecked(&res.Steps, checkout, goEnv, 240*time.Second, goBin, "build", modFlag, "-trimpath", "-buildvcs=false", "-o", binPath, spec.Command)
		res.BinarySHA256 = mustVal(sha256File(binPath))
		overrides[spec.BinaryEnv], overrides[spec.ReportEnv] = binPath, e2eReportPath
		runChecked(&res.Steps, checkout, mergeEnv(overrides), 480*time.Second, goBin, "test", modFlag, "-short", "-count=1", "-timeout", "8m", "./tests/e2e/...")
		var e2eRep struct {
			Product, BinarySHA256               string
			TestCount, PassedCount, FailedCount int
			Passed                              bool
		}
		must(readJSON(e2eReportPath, &e2eRep))
		res.E2ETestCount, res.E2EPassed = e2eRep.TestCount, e2eRep.Passed
		require(e2eRep.Passed && e2eRep.Product == spec.ExpectedProduct && e2eRep.BinarySHA256 == res.BinarySHA256 && e2eRep.TestCount >= 14 && e2eRep.FailedCount == 0 && e2eRep.PassedCount == e2eRep.TestCount, "consumer E2E report verification failed: %+v", e2eRep)
		res.Passed = true
	}); err != nil {
		res.Error = err.Error()
	}
	res.ElapsedSeconds = time.Since(started).Seconds()
	return res
}
func cmdDownstream(args []string) {
	var pinsFlag, cacheFlag *string
	var controlsFlag *bool
	root, outDir, _ := parseCommonFlags("downstream", "artifacts/downstream", args, func(fs *flag.FlagSet) {
		pinsFlag, cacheFlag, controlsFlag = fs.String("pins", "tests/downstream-pins.json", ""), fs.String("checkout-cache", "", ""), fs.Bool("verify-controls", false, "")
	})
	cacheDir := *cacheFlag
	if cacheDir != "" && !filepath.IsAbs(cacheDir) {
		cacheDir, _ = filepath.Abs(cacheDir)
	}
	var pins struct {
		SchemaVersion int
		Consumers     map[string]downstreamSpec
	}
	require(readJSON(pick(filepath.IsAbs(*pinsFlag), *pinsFlag, filepath.Join(root, *pinsFlag)), &pins) == nil && len(pins.Consumers) == 2, "invalid downstream pins")
	names, contents := collectRuntimeFiles(root)
	hashes := make(map[string]string, len(names))
	for _, n := range names {
		hashes[n] = sha256Bytes(contents[n])
	}
	started, consumerNames, results, allPassed, firstErr := time.Now(), slices.Sorted(maps.Keys(pins.Consumers)), map[string]downstreamConsumerResult{}, true, ""
	for _, cname := range consumerNames {
		workDest := filepath.Join(outDir, cname)
		_ = os.RemoveAll(workDest)
		r := runSingleDownstream(root, names, contents, hashes, cname, pins.Consumers[cname], cacheDir, workDest, "")
		results[cname] = r
		if !r.Passed {
			allPassed, firstErr = false, pick(firstErr != "", firstErr, r.Error)
		}
		fmt.Printf("downstream %s: passed=%v tests=%d pkgs=%d (%.1fs)\n", cname, r.Passed, r.E2ETestCount, r.VendorPackages, r.ElapsedSeconds)
	}
	controls := map[string]bool{}
	if *controlsFlag && len(consumerNames) > 0 {
		tmpCtrl := mustVal(os.MkdirTemp("", "toolkit-downstream-ctrl-"))
		defer os.RemoveAll(tmpCtrl)
		for _, mode := range []string{"missing-file", "broken-source"} {
			controls[mode+"-rejected"] = !runSingleDownstream(root, names, contents, hashes, consumerNames[0], pins.Consumers[consumerNames[0]], cacheDir, filepath.Join(tmpCtrl, mode), mode).Passed
		}
		if !allTrue(controls) {
			allPassed, firstErr = false, pick(firstErr != "", firstErr, fmt.Sprintf("tamper controls failed: %v", controls))
		}
	}
	report := baseReport(root, "downstream-candidate")
	report["schemaVersion"], report["consumers"], report["controls"], report["elapsedSeconds"] = 2, results, controls, time.Since(started).Seconds()
	finishReport(outDir, report, map[string]any{"passed": allPassed, "consumers": consumerNames, "controls": controls, "error": firstErr}, allPassed, firstErr, "downstream")
}
