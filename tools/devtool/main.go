package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"hash/crc32"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const modulePath = "github.com/lazysnail1024/k8s-crd-toolkit"

var (
	runtimeDirs      = []string{"source", "edit", "yamlview", "yamlvalue", "schemaquery", "schemacompile", "schemavalidate", "index", "workspace"}
	runtimeRootFiles = []string{"go.mod", "go.sum", "LICENSE", "CONTRACT.md"}
	nativeStages     = []string{"source", "edit", "yaml", "yamlvalue", "schemaquery", "audit", "budget", "retention", "resume", "resources", "index", "workspace"}
	deliveryStages   = []string{"source", "edit", "yaml", "yamlvalue", "schemaquery", "audit", "resources", "index", "workspace"}
	licenseDeps      = []string{"github.com/tree-sitter/go-tree-sitter", "github.com/mattn/go-pointer", "github.com/santhosh-tekuri/jsonschema/v6", "gopkg.in/yaml.v3", "sigs.k8s.io/yaml", "go.yaml.in/yaml/v2", "golang.org/x/text"}
	reFuzzExecs      = regexp.MustCompile(`(?m)^fuzz: elapsed: [^\n]*?execs: (\d+)[^\n]*$`)
	reFuzzWorkers    = regexp.MustCompile(`(?m)^fuzz: elapsed: .*now fuzzing with 2 workers$`)
)

type (
	stepRecord struct {
		Command        []string `json:"command"`
		Stdout         string   `json:"stdout"`
		Stderr         string   `json:"stderr"`
		ExitCode       int      `json:"exitCode"`
		ElapsedSeconds float64  `json:"elapsedSeconds"`
	}
	snapshotManifest struct {
		Module         string            `json:"module"`
		Version        string            `json:"version"`
		Origin         string            `json:"origin"`
		Published      bool              `json:"published"`
		SourceSHA256   string            `json:"sourceSHA256"`
		ContractSHA256 string            `json:"contractSHA256"`
		ZipSHA256      string            `json:"zipSHA256"`
		Files          map[string]string `json:"files"`
	}
	nativeContract struct {
		SchemaVersion        int `json:"schemaVersion"`
		Stages               map[string][]string
		PlatformAlternatives map[string]map[string]struct{ Remove, Add []string }
	}
	consumerRunResult struct {
		Target         string            `json:"target"`
		Stage          string            `json:"stage"`
		NativeInputSHA string            `json:"nativeInputSHA256"`
		BinarySHA256   string            `json:"binarySHA256"`
		BuildSucceeded bool              `json:"buildSucceeded"`
		ConsumerExit   int               `json:"consumerExitCode"`
		Assertions     map[string]bool   `json:"assertions"`
		Steps          []stepRecord      `json:"steps"`
		ElapsedSeconds float64           `json:"elapsedSeconds"`
		Passed         bool              `json:"passed"`
		Error          string            `json:"error,omitempty"`
		SourceCommit   string            `json:"sourceCommit"`
		ExecutionIdent map[string]string `json:"executionIdentity"`
		SchemaVersion  int               `json:"schemaVersion"`
	}
	failErr struct{ err error }
)

func must(err error) {
	if err != nil {
		panic(failErr{err})
	}
}
func require(ok bool, f string, a ...any) {
	if !ok {
		panic(failErr{fmt.Errorf(f, a...)})
	}
}
func mustVal[T any](v T, err error) T { must(err); return v }
func pick[T any](c bool, a, b T) T {
	if c {
		return a
	}
	return b
}
func catch(fn func()) (err error) {
	defer func() {
		if r := recover(); r != nil {
			if fe, ok := r.(failErr); ok {
				err = fe.err
			} else {
				panic(r)
			}
		}
	}()
	fn()
	return nil
}
func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: devtool <snapshot|fuzz-seeds|native-consumer|consumer-stage|delivery|ablate|fuzz|downstream|formal-tla|verify-ci|lint-repo> [flags]")
		os.Exit(2)
	}
	sub := os.Args[1]
	fn := map[string]func([]string){"snapshot": cmdSnapshot, "fuzz-seeds": cmdFuzzSeeds, "native-consumer": cmdNativeConsumer, "consumer-stage": cmdConsumerStage, "delivery": cmdDelivery, "ablate": cmdAblate, "fuzz": cmdFuzz, "downstream": cmdDownstream, "formal-tla": cmdFormalTLA, "verify-ci": cmdVerifyCI, "lint-repo": cmdLintRepo}[sub]
	if err := catch(func() { require(fn != nil, "unknown subcommand %q", sub); fn(os.Args[2:]) }); err != nil {
		fmt.Fprintf(os.Stderr, "devtool %s: %v\n", sub, err)
		os.Exit(1)
	}
}
func parseCommonFlags(name, defOut string, args []string, extra func(*flag.FlagSet)) (root, outDir string, rest []string) {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	rootFlag, outFlag := fs.String("root", "", ""), fs.String("output", defOut, "")
	if extra != nil {
		extra(fs)
	}
	must(fs.Parse(args))
	if *rootFlag != "" {
		root = mustVal(filepath.Abs(*rootFlag))
		require(fileExists(filepath.Join(root, "CONTRACT.md")), "not a k8s-crd-toolkit root: %s", *rootFlag)
	} else {
		for root = mustVal(os.Getwd()); !fileExists(filepath.Join(root, "CONTRACT.md")) || !fileExists(filepath.Join(root, "source", "snapshot.go")); root = filepath.Dir(root) {
			require(filepath.Dir(root) != root, "could not locate k8s-crd-toolkit root")
		}
	}
	if rest = fs.Args(); *outFlag != "" {
		outDir = pick(filepath.IsAbs(*outFlag), *outFlag, filepath.Join(root, *outFlag))
		must(os.MkdirAll(outDir, 0o755))
	}
	return
}
func fileExists(p string) bool   { _, err := os.Stat(p); return err == nil }
func exeName(base string) string { return pick(runtime.GOOS == "windows", base+".exe", base) }
func ccExe() string {
	return pick(os.Getenv("CC") != "", os.Getenv("CC"), pick(runtime.GOOS == "windows", "gcc", "cc"))
}
func sha256Bytes(b []byte) string         { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }
func sha256File(p string) (string, error) { b, err := os.ReadFile(p); return sha256Bytes(b), err }
func fileURL(d string) string {
	s := filepath.ToSlash(d)
	return pick(strings.HasPrefix(s, "/"), "file://"+s, "file:///"+s)
}
func allTrue(m map[string]bool) bool {
	return len(m) > 0 && !slices.Contains(slices.Collect(maps.Values(m)), false)
}
func sameKeySet(a, b map[string]bool) bool {
	return maps.EqualFunc(a, b, func(bool, bool) bool { return true })
}
func strSet(xs []string) map[string]bool {
	m := make(map[string]bool, len(xs))
	for _, x := range xs {
		m[x] = true
	}
	return m
}
func resolveAbs(p string) string {
	a, _ := filepath.Abs(p)
	if r, err := filepath.EvalSymlinks(a); err == nil {
		return r
	}
	return a
}
func goExe() string {
	if v := os.Getenv("GO"); v != "" {
		return v
	}
	if gr := os.Getenv("GOROOT"); gr != "" && fileExists(filepath.Join(gr, "bin", exeName("go"))) {
		return filepath.Join(gr, "bin", exeName("go"))
	}
	return "go"
}
func goModVersion(root string) string {
	for _, line := range strings.Split(string(mustVal(os.ReadFile(filepath.Join(root, "go.mod")))), "\n") {
		if f := strings.Fields(line); len(f) == 2 && f[0] == "go" {
			return f[1]
		}
	}
	panic(failErr{errors.New("go version not found in go.mod")})
}
func goEnvJSON(steps *[]stepRecord, cwd string, env []string, keys ...string) map[string]string {
	var out map[string]string
	must(json.Unmarshal([]byte(runChecked(steps, cwd, env, 60*time.Second, append([]string{goExe(), "env", "-json"}, keys...)...).Stdout), &out))
	return out
}
func ciIdentity() map[string]string {
	m := map[string]string{}
	for _, k := range []string{"GITHUB_SHA", "GITHUB_RUN_ID", "GITHUB_RUN_ATTEMPT"} {
		m[k] = pick(os.Getenv(k) != "", os.Getenv(k), "local")
	}
	return m
}
func currentSourceCommit(root string) string {
	if sha := strings.TrimSpace(os.Getenv("GITHUB_SHA")); sha != "" {
		return sha
	}
	cmd := exec.Command("git", "rev-parse", "HEAD")
	cmd.Dir = root
	out, _ := cmd.Output()
	return strings.TrimSpace(string(out))
}
func baseReport(root, role string) map[string]any {
	r := map[string]any{"schemaVersion": 1, "executionIdentity": ciIdentity(), "sourceCommit": currentSourceCommit(root)}
	if role != "" {
		r["buildRole"] = role
	}
	return r
}
func mergeEnv(overrides map[string]string) []string {
	byUpper := map[string]string{}
	for _, kv := range os.Environ() {
		if k, _, ok := strings.Cut(kv, "="); ok {
			byUpper[strings.ToUpper(k)] = kv
		}
	}
	for k, v := range overrides {
		byUpper[strings.ToUpper(k)] = k + "=" + v
	}
	return slices.Sorted(maps.Values(byUpper))
}
func goBaseOverrides(extra map[string]string) map[string]string {
	m := map[string]string{"GOWORK": "off", "CGO_ENABLED": "1", "GOTOOLCHAIN": "local", "CC": ccExe()}
	maps.Copy(m, extra)
	return m
}
func goRunEnv(extra map[string]string) []string { return mergeEnv(goBaseOverrides(extra)) }
func runCmd(cwd string, env []string, timeout time.Duration, argv ...string) stepRecord {
	start := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = cwd, env, &stdout, &stderr
	err, code := cmd.Run(), 0
	var ee *exec.ExitError
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		code = 124
		fmt.Fprintf(&stderr, "\ncommand timed out after %s", timeout)
	} else if errors.As(err, &ee) {
		code = ee.ExitCode()
	} else if err != nil {
		code = 127
		stderr.WriteString("\n" + err.Error())
	}
	return stepRecord{argv, stdout.String(), stderr.String(), code, time.Since(start).Seconds()}
}
func runChecked(steps *[]stepRecord, cwd string, env []string, timeout time.Duration, argv ...string) stepRecord {
	st := runCmd(cwd, env, timeout, argv...)
	*steps = append(*steps, st)
	require(st.ExitCode == 0, "command %v failed (exit %d): %s", argv, st.ExitCode, strings.TrimSpace(st.Stderr))
	return st
}
func readJSON(p string, dst any) error {
	if b, err := os.ReadFile(p); err != nil {
		return err
	} else {
		return json.Unmarshal(b, dst)
	}
}
func encodeJSON(v any, indent bool) []byte {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if indent {
		enc.SetIndent("", "  ")
	}
	must(enc.Encode(v))
	return buf.Bytes()
}
func writeFile(path string, b []byte) {
	must(os.MkdirAll(filepath.Dir(path), 0o755))
	must(os.WriteFile(path, b, 0o644))
}
func writeJSONFile(path string, v any) {
	tmp := fmt.Sprintf("%s.%d.tmp", path, time.Now().UnixNano())
	writeFile(tmp, encodeJSON(v, true))
	must(os.Rename(tmp, path))
}
func finishReport(outDir string, report, summary map[string]any, passed bool, errMsg, label string) {
	report["passed"] = passed
	if errMsg != "" {
		report["error"] = errMsg
	}
	_ = catch(func() { writeJSONFile(filepath.Join(outDir, "report.json"), report) })
	os.Stdout.Write(encodeJSON(summary, false))
	require(passed, "%s failed: %s", label, errMsg)
}
func copyFile(src, dst string) { writeFile(dst, mustVal(os.ReadFile(src))) }
func copyTree(src, dst string, skipDirs map[string]bool) {
	must(filepath.WalkDir(src, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel := mustVal(filepath.Rel(src, path))
		if d.IsDir() {
			if rel != "." && skipDirs[d.Name()] {
				return filepath.SkipDir
			}
			return os.MkdirAll(filepath.Join(dst, rel), 0o755)
		}
		if d.Type()&os.ModeSymlink == 0 {
			copyFile(path, filepath.Join(dst, rel))
		}
		return nil
	}))
}
func parseAssertions(raw string) map[string]bool {
	dec := json.NewDecoder(strings.NewReader(raw))
	d, ok := mustVal(dec.Token()).(json.Delim)
	require(ok && d == '{', "consumer output must be JSON object")
	out := map[string]bool{}
	for dec.More() {
		key, ok := mustVal(dec.Token()).(string)
		_, dup := out[key]
		val, vok := mustVal(dec.Token()).(bool)
		require(ok && key != "" && !dup && vok, "invalid/duplicate assertion %q", key)
		out[key] = val
	}
	mustVal(dec.Token())
	require(len(out) > 0, "empty assertion object")
	return out
}
func cgoFlagsWithDigest(cwd, targetRoot string) (string, string, stepRecord) {
	files := map[string]string{}
	must(filepath.WalkDir(filepath.Join(targetRoot, "yamlview"), func(path string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && slices.Contains([]string{".inc", ".h", ".c"}, filepath.Ext(d.Name())) {
			files[filepath.ToSlash(mustVal(filepath.Rel(targetRoot, path)))] = mustVal(sha256File(path))
		}
		return err
	}))
	digest := sha256Bytes(bytes.TrimRight(encodeJSON(files, false), "\n"))
	st := runCmd(cwd, goRunEnv(nil), 30*time.Second, goExe(), "env", "CGO_CFLAGS")
	require(st.ExitCode == 0, "go env CGO_CFLAGS failed: %s", st.Stderr)
	return strings.TrimSpace(strings.TrimSpace(st.Stdout) + " -DTOOLKIT_NATIVE_INPUTS_SHA256=" + digest), digest, st
}
func collectRuntimeFiles(root string) ([]string, map[string][]byte) {
	relMap, relNames := map[string][]byte{}, []string{}
	add := func(p string) {
		info := mustVal(os.Lstat(p))
		require(info.Mode()&os.ModeSymlink == 0 && info.Mode().IsRegular(), "missing/linked runtime input: %s", p)
		rel := filepath.ToSlash(mustVal(filepath.Rel(root, p)))
		relMap[rel], relNames = mustVal(os.ReadFile(p)), append(relNames, rel)
	}
	for _, f := range runtimeRootFiles {
		add(filepath.Join(root, f))
	}
	for _, dir := range runtimeDirs {
		must(filepath.WalkDir(filepath.Join(root, dir), func(p string, d os.DirEntry, err error) error {
			if err == nil && !d.IsDir() && !strings.HasSuffix(d.Name(), "_test.go") {
				add(p)
			}
			return err
		}))
	}
	slices.Sort(relNames)
	return relNames, relMap
}
func createSnapshot(root, destination string) snapshotManifest {
	absDest := mustVal(filepath.Abs(destination))
	names, contents := collectRuntimeFiles(root)
	hashes := make(map[string]string, len(names))
	for _, n := range names {
		hashes[n] = sha256Bytes(contents[n])
	}
	digest := sha256Bytes(bytes.TrimRight(encodeJSON(hashes, false), "\n"))
	version := "v0.0.0-local.g" + digest[:16]
	const verMadeBy, verNeeded, dosDate, unixReg644 = uint16((3 << 8) | 20), uint16(20), uint16(0x0021), uint32(0o100644 << 16)
	var body, cdir bytes.Buffer
	le := func(w *bytes.Buffer, vals ...any) {
		for _, v := range vals {
			_ = binary.Write(w, binary.LittleEndian, v)
		}
	}
	for _, rel := range names {
		data, name := contents[rel], []byte(modulePath+"@"+version+"/"+rel)
		crc, size, off, nl := crc32.ChecksumIEEE(data), uint32(len(data)), uint32(body.Len()), uint16(len(name))
		le(&body, uint32(0x04034b50), verNeeded, uint16(0), uint16(0), uint16(0), dosDate, crc, size, size, nl, uint16(0), name, data)
		le(&cdir, uint32(0x02014b50), verMadeBy, verNeeded, uint16(0), uint16(0), uint16(0), dosDate, crc, size, size, nl, uint16(0), uint16(0), uint16(0), uint16(0), unixReg644, off, name)
	}
	le(&body, cdir.Bytes(), uint32(0x06054b50), uint16(0), uint16(0), uint16(len(names)), uint16(len(names)), uint32(cdir.Len()), uint32(body.Len()), uint16(0))
	zipBytes, base := body.Bytes(), filepath.Join(absDest, filepath.FromSlash(modulePath), "@v")
	for suffix, data := range map[string][]byte{".zip": zipBytes, ".mod": contents["go.mod"], ".info": []byte(fmt.Sprintf("{\"Version\": \"%s\"}\n", version))} {
		p := filepath.Join(base, version+suffix)
		if existing, rerr := os.ReadFile(p); rerr == nil {
			require(bytes.Equal(existing, data), "immutable version mismatch: %s", p)
		}
		writeFile(p, data)
	}
	var versions []string
	for _, e := range mustVal(os.ReadDir(base)) {
		if v, ok := strings.CutSuffix(e.Name(), ".info"); ok {
			versions = append(versions, v)
		}
	}
	slices.Sort(versions)
	writeFile(filepath.Join(base, "list"), []byte(strings.Join(versions, "\n")+"\n"))
	m := snapshotManifest{modulePath, version, "local-content-snapshot", false, digest, hashes["CONTRACT.md"], sha256Bytes(zipBytes), hashes}
	writeJSONFile(filepath.Join(absDest, "manifest.json"), m)
	return m
}
func verifySnapshotMatchesCommit(root, commit string, m snapshotManifest) map[string]any {
	require(fileExists(filepath.Join(root, ".git")), "source commit verification requires Git metadata")
	gitOut := func(args ...string) string {
		st := runCmd(root, nil, 30*time.Second, append([]string{"git"}, args...)...)
		require(st.ExitCode == 0, "git %s failed: %s", args[0], st.Stderr)
		return st.Stdout
	}
	resolved, committed, allSet := strings.TrimSpace(gitOut("rev-parse", "--verify", commit+"^{commit}")), map[string]string{}, map[string]bool{}
	for _, entry := range strings.Split(gitOut(append(append([]string{"ls-tree", "-r", "-z", "--full-tree", resolved, "--"}, runtimeRootFiles...), runtimeDirs...)...), "\x00") {
		if meta, name, ok := strings.Cut(entry, "\t"); ok && !strings.HasSuffix(name, "_test.go") {
			p := strings.Fields(meta)
			require(len(p) == 3 && p[1] == "blob" && committed[name] == "", "invalid committed entry: %s", name)
			committed[name], allSet[name] = p[2], true
		}
	}
	names, hashArgs := slices.Sorted(maps.Keys(m.Files)), []string{"hash-object", "--no-filters", "--"}
	require(len(names) > 0, "empty runtime snapshot")
	for _, n := range names {
		allSet[n], hashArgs = true, append(hashArgs, filepath.Join(root, filepath.FromSlash(n)))
	}
	objs := strings.Split(strings.TrimRight(gitOut(hashArgs...), "\r\n"), "\n")
	require(len(objs) == len(names), "incomplete checkout blob hashes")
	checked, filesProv, allMatch := map[string]string{}, map[string]any{}, true
	for i, n := range names {
		checked[n] = strings.TrimSpace(objs[i])
	}
	for n := range allSet {
		exp, act, dig := committed[n], checked[n], m.Files[n]
		diskHash, _ := sha256File(filepath.Join(root, filepath.FromSlash(n)))
		ok := exp != "" && act != "" && dig != "" && exp == act && diskHash == dig
		allMatch, filesProv[n] = allMatch && ok, map[string]any{"commitObject": exp, "checkoutObject": act, "matchesCommit": ok}
	}
	require(allMatch, "module snapshot differs from committed source at %s", resolved)
	return map[string]any{"available": true, "commit": resolved, "fileCount": len(allSet), "matched": allMatch, "files": filesProv}
}
func cmdSnapshot(args []string) {
	var commitFlag *string
	root, outDir, _ := parseCommonFlags("snapshot", "artifacts/module-proxy", args, func(fs *flag.FlagSet) { commitFlag = fs.String("source-commit", "", "") })
	m := createSnapshot(root, outDir)
	if *commitFlag != "" {
		verifySnapshotMatchesCommit(root, *commitFlag, m)
	}
	os.Stdout.Write(encodeJSON(m, false))
}
func cmdVerifyCI(args []string) {
	var inputsFlag, shaFlag, resultsFlag *string
	root, _, _ := parseCommonFlags("verify-ci", "", args, func(fs *flag.FlagSet) {
		inputsFlag, shaFlag, resultsFlag = fs.String("inputs", "", ""), fs.String("sha", "", ""), fs.String("results", "", "")
	})
	require(*inputsFlag != "" && *shaFlag != "" && *resultsFlag != "", "--inputs, --sha, and --results are required")
	var needs map[string]struct{ Result string }
	must(json.Unmarshal([]byte(*resultsFlag), &needs))
	for _, job := range []string{"consumer", "index_regression", "delivery_regression", "properties", "fuzz", "downstream", "formal_tla"} {
		require(needs[job].Result == "success", "required CI job %q did not succeed", job)
	}
	inputsDir := pick(filepath.IsAbs(*inputsFlag), *inputsFlag, filepath.Join(root, *inputsFlag))
	nativePlat, seedPlat, seenLanes, total := map[string]bool{}, map[string]bool{}, map[string]bool{}, 0
	must(filepath.WalkDir(inputsDir, func(rf string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || d.Name() != "report.json" {
			return err
		}
		var doc map[string]any
		must(readJSON(rf, &doc))
		total++
		str := func(k string) string { s, _ := doc[k].(string); return s }
		passed, _ := doc["passed"].(bool)
		require(passed && (str("sourceCommit") == "" || str("sourceCommit") == *shaFlag), "report %s failed or commit mismatch", rf)
		role, stage, rel := str("buildRole"), str("stage"), "/"+filepath.ToSlash(mustVal(filepath.Rel(inputsDir, rf)))
		if role == "ordinary" && str("expectedPlatform") != "" {
			nativePlat[str("expectedPlatform")] = true
		} else if role == "fuzz-seed-replay" && str("platform") != "" {
			seedPlat[str("platform")] = true
		} else if role == "fuzz" || role == "delivery" || strings.Contains(rel, "/delivery/") {
			seenLanes[pick(role == "fuzz", "fuzz", "delivery")] = true
		} else if role == "downstream-candidate" {
			cs, _ := doc["consumers"].(map[string]any)
			require(len(cs) == 2, "downstream report %s missing 2 consumers", rf)
			seenLanes["downstream"] = true
		} else if role == "ablations" || strings.Contains(rel, "/ablations/") {
			vc, _ := doc["variantCount"].(float64)
			seenLanes["ablations"] = seenLanes["ablations"] || int(vc) == len(registeredAblations)
		} else if role == "formal-tla" {
			sany, _ := doc["sanyPassed"].(float64)
			tlc, _ := doc["tlcPassed"].(float64)
			traces, _ := doc["tracePassed"].(float64)
			negTraces, _ := doc["traceNegativePassed"].(float64)
			findings, _ := doc["findingPassed"].(float64)
			require(int(sany) >= 13 && int(tlc) >= 13 && int(traces) >= 3 && int(negTraces) >= 10 && int(findings) >= 18, "formal-tla report %s incomplete", rf)
			seenLanes["formal-tla"] = true
		} else if stage == "index" || stage == "workspace" {
			seenLanes[stage+"-race"] = true
		} else if stage == "probes" || stage == "properties" {
			seenLanes[stage] = true
		}
		return nil
	}))
	require(total > 0, "no report.json files found")
	for _, plat := range []string{"linux/amd64", "linux/arm64", "darwin/amd64", "darwin/arm64", "windows/amd64"} {
		require(nativePlat[plat] && seedPlat[plat], "missing passing reports for %s", plat)
	}
	for _, lane := range []string{"index-race", "workspace-race", "probes", "ablations", "delivery", "properties", "fuzz", "downstream", "formal-tla"} {
		require(seenLanes[lane], "missing passing Linux lane %s", lane)
	}
	os.Stdout.Write(encodeJSON(map[string]any{"passed": true, "sha": *shaFlag, "nativePlatforms": len(nativePlat), "seedPlatforms": len(seedPlat), "linuxLanes": len(seenLanes), "totalReports": total}, false))
}
func buildAndRunPinned(root, cDir, modName string, m snapshotManifest, cEnv []string, binPath string, stages []string, steps *[]stepRecord, assertions map[string]bool, stageResults map[string]map[string]bool) (string, bool) {
	copyTree(filepath.Join(root, "tests", "consumer"), cDir, map[string]bool{"__pycache__": true})
	writeFile(filepath.Join(cDir, "go.mod"), []byte(fmt.Sprintf("module %s\n\ngo %s\n\nrequire %s %s\n", modName, goModVersion(root), m.Module, m.Version)))
	copyFile(filepath.Join(root, "go.sum"), filepath.Join(cDir, "go.sum"))
	goBin := goExe()
	runChecked(steps, cDir, cEnv, 180*time.Second, goBin, "mod", "tidy")
	runChecked(steps, cDir, cEnv, 120*time.Second, goBin, "mod", "verify")
	listOut := runChecked(steps, cDir, cEnv, 60*time.Second, goBin, "list", "-m", "all").Stdout
	modBytes, _ := os.ReadFile(filepath.Join(cDir, "go.mod"))
	runChecked(steps, cDir, cEnv, 180*time.Second, goBin, "build", "-trimpath", "-mod=readonly", "-buildvcs=false", "-o", binPath, ".")
	for _, stage := range stages {
		st := runCmd(cDir, cEnv, 180*time.Second, binPath, stage)
		*steps = append(*steps, st)
		var vals map[string]bool
		if catch(func() { vals = parseAssertions(st.Stdout) }) == nil {
			stageResults[stage], assertions[stage] = vals, st.ExitCode == 0 && allTrue(vals)
		} else {
			assertions[stage] = false
		}
	}
	return listOut, !strings.Contains(listOut, "=>") && !strings.Contains(string(modBytes), "replace")
}
func evaluateStages(stages []string, steps []stepRecord, assertions map[string]bool, stageResults map[string]map[string]bool, runErr error) (bool, string) {
	nonEmpty, allOK := len(stageResults) == len(stages), len(steps) > 0
	for _, s := range stages {
		nonEmpty = nonEmpty && len(stageResults[s]) > 0
	}
	assertions["requiredNonemptySuites"] = nonEmpty
	for _, s := range steps {
		allOK = allOK && s.ExitCode == 0
	}
	return runErr == nil && allTrue(assertions) && allOK, pick(runErr != nil, fmt.Sprint(runErr), "")
}
func cmdNativeConsumer(args []string) {
	var platformFlag, ccVersionFlag, commitFlag *string
	root, outDir, _ := parseCommonFlags("native-consumer", "artifacts/native", args, func(fs *flag.FlagSet) {
		platformFlag, ccVersionFlag, commitFlag = fs.String("expected-platform", runtime.GOOS+"/"+runtime.GOARCH, ""), fs.String("cc-version", "", ""), fs.String("source-commit", "", "")
	})
	started, report := time.Now(), baseReport(root, "ordinary")
	if *commitFlag != "" {
		report["sourceCommit"] = *commitFlag
	}
	report["buildMode"], report["productVersion"], report["contractDigest"], report["expectedPlatform"] = "public-consumer", strings.TrimSpace(string(mustVal(os.ReadFile(filepath.Join(root, "VERSION"))))), mustVal(sha256File(filepath.Join(root, "CONTRACT.md"))), *platformFlag
	steps, assertions, stageResults, goBin, baseEnv := []stepRecord{}, map[string]bool{}, map[string]map[string]bool{}, goExe(), goRunEnv(nil)
	runErr := catch(func() {
		goEnv := goEnvJSON(&steps, root, baseEnv, "GOHOSTOS", "GOHOSTARCH", "GOOS", "GOARCH", "GOVERSION", "GOROOT", "GOMODCACHE", "CC", "GOPROXY")
		report["goEnvironment"] = goEnv
		assertions["nativeHost"], assertions["goVersion"] = goEnv["GOHOSTOS"]+"/"+goEnv["GOHOSTARCH"] == *platformFlag && goEnv["GOOS"]+"/"+goEnv["GOARCH"] == *platformFlag, goEnv["GOVERSION"] == "go"+goModVersion(root)
		require(assertions["nativeHost"] && assertions["goVersion"], "platform/Go mismatch")
		ccStep := runChecked(&steps, root, baseEnv, 30*time.Second, ccExe(), "--version")
		report["compilerVersion"] = ccStep.Stdout
		if *ccVersionFlag != "" {
			assertions["cCompilerVersion"] = strings.Contains(ccStep.Stdout, *ccVersionFlag)
			require(assertions["cCompilerVersion"], "C compiler version lacks %q", *ccVersionFlag)
		}
		proxyDir := filepath.Join(outDir, "module-proxy")
		manifest := createSnapshot(root, proxyDir)
		report["snapshot"], report["dependencyDigest"] = manifest, mustVal(sha256File(filepath.Join(root, "go.sum")))
		if *commitFlag != "" {
			perr := catch(func() { report["gitProvenance"] = verifySnapshotMatchesCommit(root, *commitFlag, manifest) })
			assertions["snapshotMatchesCommit"] = perr == nil
			must(perr)
		}
		tmpDir := mustVal(os.MkdirTemp("", "toolkit-native-"))
		defer os.RemoveAll(tmpDir)
		cDir, binPath := filepath.Join(tmpDir, "consumer"), filepath.Join(outDir, exeName("consumer"))
		cEnv := goRunEnv(map[string]string{"GOPROXY": fileURL(proxyDir) + "," + pick(goEnv["GOPROXY"] != "", goEnv["GOPROXY"], "https://proxy.golang.org"), "GONOSUMDB": manifest.Module})
		_, assertions["noReplace"] = buildAndRunPinned(root, cDir, "toolkit-native-consumer", manifest, cEnv, binPath, nativeStages, &steps, assertions, stageResults)
		require(assertions["noReplace"], "consumer unexpectedly uses replace")
		report["binarySHA256"] = mustVal(sha256File(binPath))
		runChecked(&steps, cDir, cEnv, 30*time.Second, goBin, "version", "-m", binPath)
		licDir := filepath.Join(outDir, "licenses")
		for dst, src := range map[string]string{"toolkit-MIT": filepath.Join(root, "LICENSE"), "Go-BSD": filepath.Join(goEnv["GOROOT"], "LICENSE"), "yaml-grammar-MIT": filepath.Join(root, "yamlview", "internal", "parser", "grammar", "LICENSE")} {
			_ = catch(func() { copyFile(src, filepath.Join(licDir, dst)) })
		}
		for _, dep := range licenseDeps {
			var meta struct{ Dir string }
			require(json.Unmarshal([]byte(runChecked(&steps, cDir, cEnv, 30*time.Second, goBin, "list", "-m", "-json", dep).Stdout), &meta) == nil && meta.Dir != "", "resolve dir for %s", dep)
			copyFile(filepath.Join(meta.Dir, "LICENSE"), filepath.Join(licDir, strings.ReplaceAll(dep, "/", "-")+"-LICENSE"))
			if uni := filepath.Join(meta.Dir, "src", "unicode", "LICENSE"); fileExists(uni) {
				_ = catch(func() { copyFile(uni, filepath.Join(licDir, "tree-sitter-Unicode")) })
			}
		}
	})
	var contract nativeContract
	if err := readJSON(filepath.Join(root, "tests", "native-contract.json"), &contract); err != nil {
		assertions["exactAssertionInventory"], runErr = false, pick(runErr != nil, runErr, err)
	} else {
		invOK := len(stageResults) == len(contract.Stages)
		for stage, expected := range contract.Stages {
			actual, ok := stageResults[stage]
			base := strSet(expected)
			if alt, hasAlt := contract.PlatformAlternatives[*platformFlag][stage]; ok && allTrue(actual) && !sameKeySet(actual, base) && hasAlt {
				for _, r := range alt.Remove {
					delete(base, r)
				}
				maps.Copy(base, strSet(alt.Add))
			}
			invOK = invOK && ok && allTrue(actual) && sameKeySet(actual, base)
		}
		assertions["exactAssertionInventory"] = invOK
	}
	passed, errStr := evaluateStages(nativeStages, steps, assertions, stageResults, runErr)
	report["steps"], report["assertions"], report["stageResults"], report["elapsedSeconds"] = steps, assertions, stageResults, time.Since(started).Seconds()
	finishReport(outDir, report, map[string]any{"passed": passed, "assertions": assertions, "error": errStr}, passed, errStr, "native-consumer")
}
func runReplaceConsumerStage(repoRoot, targetRoot, stage, outDir string, race bool) (consumerRunResult, error) {
	started := time.Now()
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return consumerRunResult{}, err
	}
	res := consumerRunResult{SchemaVersion: 1, ExecutionIdent: ciIdentity(), SourceCommit: currentSourceCommit(repoRoot), Target: targetRoot, Stage: stage, Assertions: map[string]bool{}, Steps: []stepRecord{}}
	repPath := filepath.Join(outDir, "report.json")
	_ = catch(func() { writeJSONFile(repPath, res) })
	err := catch(func() {
		cgoFlags, digest, cfStep := cgoFlagsWithDigest(targetRoot, targetRoot)
		res.Steps, res.NativeInputSHA = append(res.Steps, cfStep), digest
		extra := map[string]string{"CGO_CFLAGS": cgoFlags}
		if race {
			extra["GOFLAGS"] = "-race"
		}
		env, goBin, tmpDir := goRunEnv(extra), goExe(), mustVal(os.MkdirTemp("", "toolkit-stage-"))
		defer os.RemoveAll(tmpDir)
		cDir := filepath.Join(tmpDir, "consumer")
		copyTree(filepath.Join(repoRoot, "tests", "consumer"), cDir, map[string]bool{"__pycache__": true})
		goMod := filepath.Join(cDir, "go.mod")
		writeFile(goMod, append(mustVal(os.ReadFile(goMod)), []byte("\nreplace "+modulePath+" => "+targetRoot+"\n")...))
		runChecked(&res.Steps, cDir, env, 120*time.Second, goBin, "mod", "tidy")
		built := filepath.Join(cDir, exeName("consumer"))
		runChecked(&res.Steps, cDir, env, 180*time.Second, goBin, "build", "-trimpath", "-buildvcs=false", "-o", built, ".")
		res.BuildSucceeded, res.BinarySHA256 = true, mustVal(sha256File(built))
		execStep := runCmd(cDir, env, 180*time.Second, built, strings.SplitN(stage, "-", 2)[0])
		res.Steps, res.ConsumerExit = append(res.Steps, execStep), execStep.ExitCode
		res.Assertions = parseAssertions(execStep.Stdout)
		res.Passed = execStep.ExitCode == 0 && allTrue(res.Assertions)
	})
	if err != nil {
		res.Error = err.Error()
	}
	res.ElapsedSeconds = time.Since(started).Seconds()
	_ = catch(func() { writeJSONFile(repPath, res) })
	if err == nil && !res.Passed {
		err = fmt.Errorf("consumer stage %s failed (exit=%d)", stage, res.ConsumerExit)
	}
	return res, err
}
func cmdConsumerStage(args []string) {
	var stageFlag *string
	var raceFlag *bool
	root, outDir, _ := parseCommonFlags("consumer-stage", "", args, func(fs *flag.FlagSet) {
		stageFlag, raceFlag = fs.String("stage", "", ""), fs.Bool("race", false, "")
	})
	require(*stageFlag != "", "--stage is required")
	if outDir == "" {
		outDir = filepath.Join(root, "artifacts", *stageFlag+pick(*raceFlag, "-race", ""))
		must(os.MkdirAll(outDir, 0o755))
	}
	if *stageFlag == "probes" {
		started, tmpDir := time.Now(), mustVal(os.MkdirTemp("", "toolkit-probes-"))
		defer os.RemoveAll(tmpDir)
		goBin, env, steps, assertions, outputs, errStr := goExe(), goRunEnv(nil), []stepRecord{}, map[string]bool{}, map[string]any{}, ""
		for _, sp := range [][]string{{"index-query", "./tests/probes/index-query", "20000", "10", "20"}, {"index-scope", "./tests/probes/index-scope", "10000"}} {
			bin, out := filepath.Join(tmpDir, exeName(sp[0])), map[string]any{}
			if err := catch(func() {
				runChecked(&steps, root, env, 120*time.Second, goBin, "build", "-trimpath", "-buildvcs=false", "-o", bin, sp[1])
				must(json.Unmarshal([]byte(runChecked(&steps, root, env, 120*time.Second, append([]string{bin}, sp[2:]...)...).Stdout), &out))
			}); err != nil {
				assertions[sp[0]], errStr = false, err.Error()
			} else {
				outputs[sp[0]] = out
				ok, _ := out["correct"].(bool)
				files, _ := out["files"].(float64)
				if assertions[sp[0]] = pick(sp[0] == "index-query", ok, int(files) == 10000); !assertions[sp[0]] {
					errStr = "probe " + sp[0] + " failed"
				}
			}
		}
		passed, report := errStr == "" && allTrue(assertions), baseReport(root, "")
		report["stage"], report["assertions"], report["probes"], report["steps"], report["elapsedSeconds"] = "probes", assertions, outputs, steps, time.Since(started).Seconds()
		finishReport(outDir, report, map[string]any{"stage": "probes", "passed": passed, "assertions": assertions}, passed, errStr, "probes")
		return
	}
	res, runErr := runReplaceConsumerStage(root, root, *stageFlag, outDir, *raceFlag)
	if *stageFlag == "properties" && runErr == nil {
		var expected []string
		must(readJSON(filepath.Join(root, "tests", "property-contract.json"), &expected))
		if !sameKeySet(res.Assertions, strSet(expected)) {
			res.Passed, res.Error = false, fmt.Sprintf("properties inventory mismatch: got %d want %d", len(res.Assertions), len(expected))
			writeJSONFile(filepath.Join(outDir, "report.json"), res)
			panic(failErr{errors.New(res.Error)})
		}
	}
	os.Stdout.Write(encodeJSON(map[string]any{"stage": *stageFlag, "passed": res.Passed, "assertions": len(res.Assertions), "error": res.Error}, false))
	must(runErr)
}
func cmdDelivery(args []string) {
	root, outDir, _ := parseCommonFlags("delivery", "artifacts/delivery", args, nil)
	started, goBin, baseEnv := time.Now(), goExe(), goRunEnv(nil)
	steps, assertions, stageResults := []stepRecord{}, map[string]bool{}, map[string]map[string]bool{}
	escape := func(p string) string {
		var b strings.Builder
		for _, r := range p {
			if r >= 'A' && r <= 'Z' {
				b.WriteString("!" + string(r+'a'-'A'))
			} else {
				b.WriteRune(r)
			}
		}
		return b.String()
	}
	runErr := catch(func() {
		gomodcache := strings.TrimSpace(runChecked(&steps, root, baseEnv, 30*time.Second, goBin, "env", "GOMODCACHE").Stdout)
		require(gomodcache != "", "empty GOMODCACHE")
		tmpDir := mustVal(os.MkdirTemp("", "toolkit-delivery-"))
		defer os.RemoveAll(tmpDir)
		seedDir := filepath.Join(tmpDir, "dependency-seed")
		for _, f := range []string{"go.mod", "go.sum"} {
			copyFile(filepath.Join(root, f), filepath.Join(seedDir, f))
		}
		runChecked(&steps, seedDir, baseEnv, 180*time.Second, goBin, "mod", "download", "all")
		snapProxy, offlineProxy, dlCache := filepath.Join(outDir, "module-proxy"), filepath.Join(tmpDir, "offline-proxy"), filepath.Join(gomodcache, "cache", "download")
		manifest := createSnapshot(root, snapProxy)
		assertions["snapshot-zip-hash"] = mustVal(sha256File(filepath.Join(snapProxy, filepath.FromSlash(manifest.Module), "@v", manifest.Version+".zip"))) == manifest.ZipSHA256
		byMod := map[string]map[string]bool{manifest.Module: {manifest.Version: true}}
		for _, line := range strings.Split(string(mustVal(os.ReadFile(filepath.Join(seedDir, "go.sum")))), "\n") {
			if f := strings.Fields(line); len(f) >= 2 {
				if byMod[f[0]] == nil {
					byMod[f[0]] = map[string]bool{}
				}
				byMod[f[0]][strings.TrimSuffix(f[1], "/go.mod")] = true
			}
		}
		for mod, vers := range byMod {
			esc := filepath.FromSlash(escape(mod))
			srcDir, dstDir, sorted := filepath.Join(pick(mod == manifest.Module, snapProxy, dlCache), pick(mod == manifest.Module, filepath.FromSlash(mod), esc), "@v"), filepath.Join(offlineProxy, esc, "@v"), slices.Sorted(maps.Keys(vers))
			for _, ver := range sorted {
				for _, ext := range []string{".mod", ".info", ".zip"} {
					if sf := filepath.Join(srcDir, ver+ext); fileExists(sf) {
						_ = catch(func() { copyFile(sf, filepath.Join(dstDir, ver+ext)) })
					}
				}
			}
			writeFile(filepath.Join(dstDir, "list"), []byte(strings.Join(sorted, "\n")+"\n"))
		}
		cDir, binPath := filepath.Join(tmpDir, "consumer"), filepath.Join(outDir, exeName("consumer"))
		listOut, noReplace := buildAndRunPinned(root, cDir, "toolkit-consumer", manifest, goRunEnv(map[string]string{"GOMODCACHE": filepath.Join(tmpDir, "empty-mod-cache"), "GOPROXY": fileURL(offlineProxy), "GOSUMDB": "off"}), binPath, deliveryStages, &steps, assertions, stageResults)
		assertions["no-replace"], assertions["exact-version"] = noReplace, strings.Contains(listOut, manifest.Module+" "+manifest.Version)
		tamperProxy, tamperDir := filepath.Join(tmpDir, "tamper-proxy"), filepath.Join(tmpDir, "tamper-consumer")
		copyTree(offlineProxy, tamperProxy, nil)
		writeFile(filepath.Join(tamperProxy, filepath.FromSlash(escape(manifest.Module)), "@v", manifest.Version+".zip"), []byte("corrupted-not-a-zip"))
		copyTree(cDir, tamperDir, nil)
		assertions["tampered-zip-rejected"] = runCmd(tamperDir, goRunEnv(map[string]string{"GOMODCACHE": filepath.Join(tmpDir, "tamper-cache"), "GOPROXY": fileURL(tamperProxy), "GOSUMDB": "off"}), 60*time.Second, goBin, "build", "-mod=readonly", "-o", filepath.Join(tmpDir, "tamper-bin"), ".").ExitCode != 0
		diffStep := runCmd(root, nil, 30*time.Second, "git", "diff", "--exit-code", "--", "go.mod", "go.sum")
		steps, assertions["root-mod-clean"] = append(steps, diffStep), diffStep.ExitCode == 0
	})
	passed, errStr := evaluateStages(deliveryStages, steps, assertions, stageResults, runErr)
	report := baseReport(root, "delivery")
	report["assertions"], report["stageResults"], report["steps"], report["elapsedSeconds"] = assertions, stageResults, steps, time.Since(started).Seconds()
	finishReport(outDir, report, map[string]any{"passed": passed, "assertions": assertions, "error": errStr}, passed, errStr, "delivery")
}
func cmdFuzzSeeds(args []string) {
	var platformFlag *string
	root, outDir, _ := parseCommonFlags("fuzz-seeds", "artifacts/fuzz-seeds", args, func(fs *flag.FlagSet) {
		platformFlag = fs.String("platform", runtime.GOOS+"/"+runtime.GOARCH, "")
	})
	started, goBin, env, steps, completed := time.Now(), goExe(), goRunEnv(nil), []stepRecord{}, map[string]bool{}
	var goEnv map[string]string
	runErr := catch(func() {
		goEnv = goEnvJSON(&steps, root, env, "GOHOSTOS", "GOHOSTARCH", "GOOS", "GOARCH", "GOVERSION")
		require(goEnv["GOHOSTOS"]+"/"+goEnv["GOHOSTARCH"] == *platformFlag && goEnv["GOOS"]+"/"+goEnv["GOARCH"] == *platformFlag, "seed replay not native")
		for _, line := range strings.Split(runChecked(&steps, root, env, 240*time.Second, goBin, "test", "-json", "-count=1", "-run=^Fuzz", "./source", "./edit", "./yamlview").Stdout, "\n") {
			var ev struct{ Action, Test string }
			if json.Unmarshal([]byte(strings.TrimSpace(line)), &ev) == nil && ev.Action == "pass" && ev.Test != "" {
				completed[ev.Test] = true
			}
		}
		for target, count := range map[string]int{"FuzzCoordinates": 4, "FuzzAtomicEdit": 2, "FuzzParseRecovery": 3} {
			require(completed[target], "missing passing fuzz target %s", target)
			for i := range count {
				require(completed[fmt.Sprintf("%s/seed#%d", target, i)], "missing seed %s/seed#%d", target, i)
			}
		}
	})
	errStr := pick(runErr != nil, fmt.Sprint(runErr), "")
	report := baseReport(root, "fuzz-seed-replay")
	report["platform"], report["goEnvironment"], report["completed"], report["steps"], report["elapsedSeconds"] = *platformFlag, goEnv, slices.Sorted(maps.Keys(completed)), steps, time.Since(started).Seconds()
	finishReport(outDir, report, map[string]any{"passed": runErr == nil, "platform": *platformFlag, "error": errStr}, runErr == nil, errStr, "fuzz-seeds")
}
func cmdFuzz(args []string) {
	var secondsFlag *int
	root, outDir, _ := parseCommonFlags("fuzz", "artifacts/fuzz", args, func(fs *flag.FlagSet) { secondsFlag = fs.Int("seconds", 60, "") })
	require(*secondsFlag >= 1, "--seconds must be >= 1")
	targets, goBin, env := [][2]string{{"source", "FuzzCoordinates"}, {"edit", "FuzzAtomicEdit"}, {"yamlview", "FuzzParseRecovery"}}, goExe(), goRunEnv(map[string]string{"GOMAXPROCS": "2"})
	results, sem := make([]map[string]any, len(targets)), make(chan struct{}, 2)
	var wg sync.WaitGroup
	for idx, tgt := range targets {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			cmdArgs := []string{goBin, "test", "./" + tgt[0], "-run=^$", "-fuzz=^" + tgt[1] + "$", fmt.Sprintf("-fuzztime=%ds", *secondsFlag), "-parallel=2", "-fuzzminimizetime=30s"}
			st := runCmd(root, env, time.Duration(*secondsFlag+180)*time.Second, cmdArgs...)
			_ = os.WriteFile(filepath.Join(outDir, tgt[0]+".stdout"), []byte(st.Stdout), 0o644)
			_ = os.WriteFile(filepath.Join(outDir, tgt[0]+".stderr"), []byte(st.Stderr), 0o644)
			execs, errMsg := 0, ""
			if st.ExitCode != 0 {
				errMsg = fmt.Sprintf("exit=%d stderr=%s", st.ExitCode, strings.TrimSpace(st.Stderr))
			} else if !reFuzzWorkers.MatchString(st.Stdout) {
				errMsg = "no actual two-worker mutation phase observed"
			} else {
				for _, m := range reFuzzExecs.FindAllStringSubmatch(st.Stdout, -1) {
					if n, err := strconv.Atoi(m[1]); err != nil || n < execs {
						errMsg = "invalid/non-monotonic fuzz count " + m[1]
						break
					} else {
						execs = n
					}
				}
				if errMsg == "" && execs <= 0 {
					errMsg = "zero fuzz executions observed"
				}
			}
			row := map[string]any{"package": tgt[0], "target": tgt[1], "budgetSeconds": *secondsFlag, "command": cmdArgs, "exitCode": st.ExitCode, "executions": execs, "mutationObserved": execs > 0, "elapsedSeconds": st.ElapsedSeconds, "stdoutSHA256": sha256Bytes([]byte(st.Stdout)), "stderrSHA256": sha256Bytes([]byte(st.Stderr)), "passed": errMsg == "" && execs > 0, "executionIdentity": ciIdentity()}
			if errMsg != "" {
				row["error"] = errMsg
			}
			results[idx] = row
		}()
	}
	wg.Wait()
	allPassed := !slices.ContainsFunc(results, func(r map[string]any) bool { return !r["passed"].(bool) })
	report := baseReport(root, "fuzz")
	report["go"], report["budgetSeconds"], report["campaigns"] = strings.TrimSpace(runCmd(root, env, 15*time.Second, goBin, "version").Stdout), *secondsFlag, results
	finishReport(outDir, report, map[string]any{"passed": allPassed, "campaigns": len(results), "budgetSeconds": *secondsFlag}, allPassed, pick(allPassed, "", "one or more fuzz campaigns failed"), "fuzz")
}
func cmdFormalTLA(args []string) {
	root, outDir, _ := parseCommonFlags("formal-tla", "artifacts/formal-tla", args, nil)
	started, goBin, env := time.Now(), goExe(), goRunEnv(map[string]string{"TOOLKIT_REQUIRE_TLA": "1"})
	steps, completed, skipped := []stepRecord{}, map[string]bool{}, []string{}
	sanyPassed, tlcPassed, tracePassed, traceNegativePassed, findingPassed := 0, 0, 0, 0, 0
	runErr := catch(func() {
		st := runChecked(&steps, root, env, 22*time.Minute, goBin, "test", "-json", "-race", "-count=1", "-timeout=20m", "./formal/tla")
		for _, line := range strings.Split(st.Stdout, "\n") {
			var ev struct{ Action, Test string }
			if json.Unmarshal([]byte(strings.TrimSpace(line)), &ev) != nil || ev.Test == "" {
				continue
			}
			if ev.Action == "skip" {
				skipped = append(skipped, ev.Test)
			} else if ev.Action == "pass" {
				completed[ev.Test] = true
			}
		}
		require(len(skipped) == 0, "formal-tla tests must not be skipped: %v", skipped)
		for _, req := range []string{"TestSANYAllModules", "TestTLCModelSuite", "TestTraceConformanceIndex", "TestTraceConformanceDocuments", "TestTraceConformanceWorkQueue"} {
			require(completed[req], "missing required passing test %s", req)
		}
		for name := range completed {
			switch {
			case strings.HasPrefix(name, "TestSANYAllModules/"):
				sanyPassed++
			case strings.HasPrefix(name, "TestTLCModelSuite/"):
				tlcPassed++
			case name == "TestTraceConformanceIndex" || name == "TestTraceConformanceDocuments" || name == "TestTraceConformanceWorkQueue":
				tracePassed++
			case strings.HasPrefix(name, "TestTraceConformance") && strings.Contains(name, "/negative_control/"):
				traceNegativePassed++
			case strings.HasPrefix(name, "TestFinding_T") && !strings.Contains(name, "/"):
				findingPassed++
			}
		}
		require(sanyPassed >= 13, "expected >= 13 SANY modules passed, got %d", sanyPassed)
		require(tlcPassed >= 13, "expected >= 13 TLC models passed, got %d", tlcPassed)
		require(tracePassed == 3, "expected 3 trace conformance suites passed, got %d", tracePassed)
		require(traceNegativePassed >= 10, "expected >= 10 trace negative controls passed, got %d", traceNegativePassed)
		require(findingPassed >= 18, "expected >= 18 finding regression tests passed, got %d", findingPassed)
	})
	errStr := pick(runErr != nil, fmt.Sprint(runErr), "")
	report := baseReport(root, "formal-tla")
	report["sanyPassed"], report["tlcPassed"], report["tracePassed"], report["traceNegativePassed"], report["findingPassed"] = sanyPassed, tlcPassed, tracePassed, traceNegativePassed, findingPassed
	report["completed"], report["skipped"], report["steps"], report["elapsedSeconds"] = slices.Sorted(maps.Keys(completed)), skipped, steps, time.Since(started).Seconds()
	finishReport(outDir, report, map[string]any{"passed": runErr == nil, "sanyPassed": sanyPassed, "tlcPassed": tlcPassed, "tracePassed": tracePassed, "traceNegativePassed": traceNegativePassed, "findingPassed": findingPassed, "error": errStr}, runErr == nil, errStr, "formal-tla")
}
