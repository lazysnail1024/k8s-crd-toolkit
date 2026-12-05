package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"
)

const modulePath = "github.com/lazysnail1024/k8s-crd-toolkit"

type stepRecord struct {
	Command        []string `json:"command"`
	Stdout         string   `json:"stdout"`
	Stderr         string   `json:"stderr"`
	ExitCode       int      `json:"exitCode"`
	ElapsedSeconds float64  `json:"elapsedSeconds"`
}

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: devtool <snapshot|fuzz-seeds|native-consumer|consumer-stage|delivery|ablate|fuzz|downstream|verify-ci> [flags]")
		os.Exit(2)
	}
	sub := os.Args[1]
	args := os.Args[2:]
	var err error
	switch sub {
	case "snapshot":
		err = cmdSnapshot(args)
	case "fuzz-seeds":
		err = cmdFuzzSeeds(args)
	case "native-consumer":
		err = cmdNativeConsumer(args)
	case "consumer-stage":
		err = cmdConsumerStage(args)
	case "delivery":
		err = cmdDelivery(args)
	case "ablate":
		err = cmdAblate(args)
	case "fuzz":
		err = cmdFuzz(args)
	case "downstream":
		err = cmdDownstream(args)
	case "verify-ci":
		err = cmdVerifyCI(args)
	default:
		err = fmt.Errorf("unknown subcommand %q", sub)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "devtool %s: %v\n", sub, err)
		os.Exit(1)
	}
}

func findRepoRoot(explicit string) (string, error) {
	if explicit != "" {
		abs, err := filepath.Abs(explicit)
		if err != nil {
			return "", err
		}
		if _, err := os.Stat(filepath.Join(abs, "CONTRACT.md")); err != nil {
			return "", fmt.Errorf("not a k8s-crd-toolkit root: %s", abs)
		}
		return abs, nil
	}
	wd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	cur := wd
	for {
		if _, err := os.Stat(filepath.Join(cur, "CONTRACT.md")); err == nil {
			if _, err := os.Stat(filepath.Join(cur, "source", "snapshot.go")); err == nil {
				return cur, nil
			}
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", fmt.Errorf("could not locate k8s-crd-toolkit repository root from %s", wd)
		}
		cur = parent
	}
}

func ciIdentity() map[string]string {
	out := map[string]string{}
	for _, k := range []string{"GITHUB_SHA", "GITHUB_RUN_ID", "GITHUB_RUN_ATTEMPT"} {
		v := os.Getenv(k)
		if v == "" {
			v = "local"
		}
		out[k] = v
	}
	return out
}

func currentSourceCommit(root string) string {
	if sha := strings.TrimSpace(os.Getenv("GITHUB_SHA")); sha != "" {
		return sha
	}
	cmd := exec.Command("git", "rev-parse", "HEAD")
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func requiredGoVersion(root string) (string, error) {
	raw, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && fields[0] == "go" {
			return fields[1], nil
		}
	}
	return "", fmt.Errorf("go version directive not found in go.mod")
}

func goExe() string {
	if v := os.Getenv("GO"); v != "" {
		return v
	}
	if gr := os.Getenv("GOROOT"); gr != "" {
		name := "go"
		if runtime.GOOS == "windows" {
			name = "go.exe"
		}
		candidate := filepath.Join(gr, "bin", name)
		if _, err := os.Stat(candidate); err == nil {
			return candidate
		}
	}
	return "go"
}

func ccExe() string {
	if v := os.Getenv("CC"); v != "" {
		return v
	}
	if runtime.GOOS == "windows" {
		return "gcc"
	}
	return "cc"
}

func fileProxyURL(absDir string) string {
	slashed := filepath.ToSlash(absDir)
	if !strings.HasPrefix(slashed, "/") {
		slashed = "/" + slashed
	}
	return "file://" + slashed
}

func mergeEnv(overrides map[string]string) []string {
	base := os.Environ()
	out := make([]string, 0, len(base)+len(overrides))
	for _, kv := range base {
		k, _, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		skip := false
		for ov := range overrides {
			if strings.EqualFold(k, ov) {
				skip = true
				break
			}
		}
		if !skip {
			out = append(out, kv)
		}
	}
	keys := make([]string, 0, len(overrides))
	for k := range overrides {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		out = append(out, k+"="+overrides[k])
	}
	return out
}

func runCmd(cwd string, env []string, timeout time.Duration, argv ...string) stepRecord {
	start := time.Now()
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = cwd
	if env != nil {
		cmd.Env = env
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Start()
	if err != nil {
		return stepRecord{
			Command:        argv,
			Stderr:         err.Error(),
			ExitCode:       127,
			ElapsedSeconds: time.Since(start).Seconds(),
		}
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	var waitErr error
	exitCode := 0
	select {
	case waitErr = <-done:
		if waitErr != nil {
			var ee *exec.ExitError
			if errors.As(waitErr, &ee) {
				exitCode = ee.ExitCode()
			} else {
				exitCode = 127
				stderr.WriteString("\n" + waitErr.Error())
			}
		}
	case <-time.After(timeout):
		_ = cmd.Process.Kill()
		<-done
		exitCode = 124
		stderr.WriteString(fmt.Sprintf("\ncommand timed out after %s", timeout))
	}
	return stepRecord{
		Command:        argv,
		Stdout:         stdout.String(),
		Stderr:         stderr.String(),
		ExitCode:       exitCode,
		ElapsedSeconds: time.Since(start).Seconds(),
	}
}

func sha256Bytes(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func sha256File(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return sha256Bytes(b), nil
}

func writeJSONFile(path string, v any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return err
	}
	tmp := fmt.Sprintf("%s.%d.tmp", path, time.Now().UnixNano())
	if err := os.WriteFile(tmp, buf.Bytes(), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func copyFile(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

func copyTree(src, dst string, skipDirs map[string]bool) error {
	return filepath.WalkDir(src, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return os.MkdirAll(dst, 0o755)
		}
		if d.IsDir() {
			if skipDirs[d.Name()] {
				return filepath.SkipDir
			}
			return os.MkdirAll(filepath.Join(dst, rel), 0o755)
		}
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		return copyFile(path, filepath.Join(dst, rel))
	})
}

// parseAssertions strictly parses a non-empty JSON object of unique string->bool assertions.
func parseAssertions(raw string) (map[string]bool, error) {
	dec := json.NewDecoder(strings.NewReader(raw))
	tok, err := dec.Token()
	if err != nil {
		return nil, fmt.Errorf("expected JSON object: %w", err)
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return nil, fmt.Errorf("consumer output must be a JSON object")
	}
	out := map[string]bool{}
	for dec.More() {
		ktok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		key, ok := ktok.(string)
		if !ok || key == "" {
			return nil, fmt.Errorf("assertion name must be a non-empty string")
		}
		if _, dup := out[key]; dup {
			return nil, fmt.Errorf("duplicate assertion %q", key)
		}
		vtok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		val, ok := vtok.(bool)
		if !ok {
			return nil, fmt.Errorf("assertion %q value must be boolean, got %T", key, vtok)
		}
		out[key] = val
	}
	if _, err := dec.Token(); err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("consumer emitted empty assertion object")
	}
	return out, nil
}

func allTrue(m map[string]bool) bool {
	if len(m) == 0 {
		return false
	}
	for _, v := range m {
		if !v {
			return false
		}
	}
	return true
}

func nativeInputDigest(toolkitRoot string) (string, error) {
	files := map[string]string{}
	yamlRoot := filepath.Join(toolkitRoot, "yamlview")
	err := filepath.WalkDir(yamlRoot, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		ext := filepath.Ext(d.Name())
		if ext != ".inc" && ext != ".h" && ext != ".c" {
			return nil
		}
		rel, err := filepath.Rel(toolkitRoot, path)
		if err != nil {
			return err
		}
		h, err := sha256File(path)
		if err != nil {
			return err
		}
		files[filepath.ToSlash(rel)] = h
		return nil
	})
	if err != nil {
		return "", err
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(files); err != nil {
		return "", err
	}
	return sha256Bytes(bytes.TrimRight(buf.Bytes(), "\n")), nil
}
