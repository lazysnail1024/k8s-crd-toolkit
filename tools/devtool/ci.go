package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func cmdVerifyCI(args []string) error {
	fs := flag.NewFlagSet("verify-ci", flag.ContinueOnError)
	rootFlag := fs.String("root", "", "repository root")
	inputsFlag := fs.String("inputs", "", "directory containing downloaded CI report artifacts")
	shaFlag := fs.String("sha", "", "expected commit SHA")
	resultsFlag := fs.String("results", "", "JSON object of GitHub Actions needs results")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *inputsFlag == "" || *shaFlag == "" || *resultsFlag == "" {
		return fmt.Errorf("--inputs, --sha, and --results are required")
	}
	root, err := findRepoRoot(*rootFlag)
	if err != nil {
		return err
	}
	inputsDir := *inputsFlag
	if !filepath.IsAbs(inputsDir) {
		inputsDir = filepath.Join(root, inputsDir)
	}

	var needs map[string]struct {
		Result string `json:"result"`
	}
	if err := json.Unmarshal([]byte(*resultsFlag), &needs); err != nil {
		return fmt.Errorf("parse --results JSON: %w", err)
	}
	requiredJobs := []string{
		"consumer",
		"index_regression",
		"delivery_regression",
		"properties",
		"fuzz",
		"downstream",
	}
	for _, job := range requiredJobs {
		st, ok := needs[job]
		if !ok || st.Result != "success" {
			return fmt.Errorf("required CI job %q did not succeed (got %+v)", job, st)
		}
	}

	var reportFiles []string
	err = filepath.WalkDir(inputsDir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if d.Name() == "report.json" {
			reportFiles = append(reportFiles, path)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if len(reportFiles) == 0 {
		return fmt.Errorf("no report.json files found under %s", inputsDir)
	}

	nativePlatforms := map[string]bool{}
	seedPlatforms := map[string]bool{}
	seenLanes := map[string]bool{}

	for _, rf := range reportFiles {
		raw, err := os.ReadFile(rf)
		if err != nil {
			return err
		}
		var doc map[string]any
		if err := json.Unmarshal(raw, &doc); err != nil {
			return fmt.Errorf("invalid JSON in %s: %w", rf, err)
		}
		passed, _ := doc["passed"].(bool)
		if !passed {
			return fmt.Errorf("report %s did not pass", rf)
		}
		if sc, ok := doc["sourceCommit"].(string); ok && sc != "" && sc != *shaFlag {
			return fmt.Errorf("report %s sourceCommit=%q want=%q", rf, sc, *shaFlag)
		}

		role, _ := doc["buildRole"].(string)
		stage, _ := doc["stage"].(string)
		rel, _ := filepath.Rel(inputsDir, rf)
		relSlash := filepath.ToSlash(rel)

		switch {
		case role == "ordinary":
			plat, _ := doc["expectedPlatform"].(string)
			if plat != "" {
				nativePlatforms[plat] = true
			}
		case role == "fuzz-seed-replay":
			plat, _ := doc["platform"].(string)
			if plat != "" {
				seedPlatforms[plat] = true
			}
		case role == "fuzz":
			seenLanes["fuzz"] = true
		case role == "downstream-candidate":
			consumers, _ := doc["consumers"].(map[string]any)
			if len(consumers) != 2 {
				return fmt.Errorf("downstream report %s missing 2 consumers", rf)
			}
			seenLanes["downstream"] = true
		case role == "ablations" || strings.Contains(relSlash, "/ablations/") || strings.HasPrefix(relSlash, "ablations/"):
			if vc, ok := doc["variantCount"].(float64); ok && int(vc) == len(registeredAblations) {
				seenLanes["ablations"] = true
			}
		case role == "delivery" || strings.Contains(relSlash, "/delivery/") || strings.HasPrefix(relSlash, "delivery/"):
			seenLanes["delivery"] = true
		case stage == "index":
			seenLanes["index-race"] = true
		case stage == "workspace":
			seenLanes["workspace-race"] = true
		case stage == "probes":
			seenLanes["probes"] = true
		case stage == "properties":
			seenLanes["properties"] = true
		}
	}

	requiredPlatforms := []string{
		"linux/amd64", "linux/arm64", "darwin/amd64", "darwin/arm64", "windows/amd64",
	}
	for _, plat := range requiredPlatforms {
		if !nativePlatforms[plat] {
			return fmt.Errorf("missing passing native consumer report for %s", plat)
		}
		if !seedPlatforms[plat] {
			return fmt.Errorf("missing passing fuzz-seeds report for %s", plat)
		}
	}
	requiredLanes := []string{
		"index-race", "workspace-race", "probes", "ablations",
		"delivery", "properties", "fuzz", "downstream",
	}
	for _, lane := range requiredLanes {
		if !seenLanes[lane] {
			return fmt.Errorf("missing passing Linux lane report for %s", lane)
		}
	}

	out, _ := json.Marshal(map[string]any{
		"passed":          true,
		"sha":             *shaFlag,
		"nativePlatforms": len(nativePlatforms),
		"seedPlatforms":   len(seedPlatforms),
		"linuxLanes":      len(seenLanes),
		"totalReports":    len(reportFiles),
	})
	fmt.Println(string(out))
	return nil
}
