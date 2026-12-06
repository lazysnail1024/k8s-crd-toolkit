package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

var (
	reMDLink       = regexp.MustCompile(`\[[^\]]+\]\(([^)\s]+)(?:\s+"[^"]*")?\)`)
	reModReplace   = regexp.MustCompile(`(?m)^\s*replace\b`)
	forbiddenProds = []string{"argoproj.io", "WorkflowTemplate", "ClusterWorkflowTemplate", "CronWorkflow", "AppProject", "ApplicationSet"}
	forbiddenWrite = map[string]bool{
		"WriteFile": true, "Create": true, "CreateTemp": true,
		"Mkdir": true, "MkdirAll": true, "Remove": true,
		"RemoveAll": true, "Rename": true, "OpenFile": true, "Symlink": true,
	}
	forbiddenTrackedBase = map[string]bool{
		"AGENTS.md": true, "CLAUDE.md": true, "GEMINI.md": true,
		"DESIGN.md": true, "FAILURE_MODES.md": true, ".cursorrules": true, ".windsurfrules": true,
	}
)

func hasCJK(s string) bool {
	for _, r := range s {
		if (r >= 0x3000 && r <= 0x303F) || (r >= 0x4E00 && r <= 0x9FFF) || (r >= 0xFF00 && r <= 0xFFEF) {
			return true
		}
	}
	return false
}

func isASCII(b []byte) bool {
	for _, c := range b {
		if c >= 0x80 {
			return false
		}
	}
	return true
}

func gitFileList(root string, args ...string) []string {
	cmd := exec.Command("git", append([]string{"-C", root, "ls-files"}, args...)...)
	out, err := cmd.Output()
	must(err)
	var files []string
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if line != "" {
			files = append(files, filepath.ToSlash(line))
		}
	}
	return files
}

func checkMarkdownLinks(root, rel string, data []byte, errs *[]string) {
	baseDir := filepath.Dir(filepath.Join(root, filepath.FromSlash(rel)))
	cleanRoot := filepath.Clean(root)
	inFence := false
	for idx, line := range strings.Split(string(data), "\n") {
		trim := strings.TrimSpace(line)
		if strings.HasPrefix(trim, "```") {
			inFence = !inFence
			continue
		}
		if inFence {
			continue
		}
		for _, m := range reMDLink.FindAllStringSubmatch(line, -1) {
			target := strings.TrimSpace(m[1])
			if target == "" || strings.HasPrefix(target, "#") || strings.Contains(target, "://") || strings.HasPrefix(target, "mailto:") {
				continue
			}
			pathPart, _, _ := strings.Cut(target, "#")
			if pathPart == "" {
				continue
			}
			resolved := filepath.Clean(filepath.Join(baseDir, filepath.FromSlash(pathPart)))
			relToRoot, err := filepath.Rel(cleanRoot, resolved)
			if err != nil || relToRoot == ".." || strings.HasPrefix(relToRoot, ".."+string(filepath.Separator)) {
				*errs = append(*errs, fmt.Sprintf("%s:%d: link escapes repository root: %s", rel, idx+1, target))
				continue
			}
			if _, err := os.Stat(resolved); err != nil {
				*errs = append(*errs, fmt.Sprintf("%s:%d: broken relative link: %s", rel, idx+1, target))
			}
		}
	}
}

func cmdLintRepo(args []string) {
	root, _, _ := parseCommonFlags("lint-repo", "", args, nil)
	var errs []string

	tracked := gitFileList(root)
	active := gitFileList(root, "--cached", "--others", "--exclude-standard")

	// 1. Committed hygiene: forbid local agent/design/artifact/vendor/python files in tracked tree.
	for _, rel := range tracked {
		base := filepath.Base(rel)
		if forbiddenTrackedBase[base] || strings.HasSuffix(base, "_SCENARIOS.md") || strings.HasSuffix(base, ".py") {
			errs = append(errs, fmt.Sprintf("forbidden tracked file: %s", rel))
		}
		for _, pfx := range []string{"artifacts/", "vendor/", "dist/", "build/"} {
			if strings.HasPrefix(rel, pfx) {
				errs = append(errs, fmt.Sprintf("forbidden tracked directory %s: %s", pfx, rel))
			}
		}
	}

	// 2. Module independence: forbid local replace directives.
	for _, modFile := range []string{"go.mod", "tools/devtool/go.mod"} {
		b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(modFile)))
		if err == nil && reModReplace.Match(b) {
			errs = append(errs, fmt.Sprintf("%s must not contain replace directives", modFile))
		}
	}

	// 3. Language/ASCII and Markdown link checks across active files.
	for _, rel := range active {
		full := filepath.Join(root, filepath.FromSlash(rel))
		info, err := os.Lstat(full)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		b, err := os.ReadFile(full)
		if err != nil {
			continue
		}
		if strings.HasSuffix(rel, ".go") && !isASCII(b) {
			errs = append(errs, fmt.Sprintf("%s contains non-ASCII bytes (escape Unicode literals)", rel))
		}
		if rel != "CONTRACT.md" && !strings.HasPrefix(filepath.Base(rel), "LICENSE") && hasCJK(string(b)) {
			errs = append(errs, fmt.Sprintf("%s contains CJK characters in committed content", rel))
		}
		if strings.HasSuffix(rel, ".md") && rel != "CONTRACT.md" && rel != "yamlview/internal/parser/grammar/README.md" {
			checkMarkdownLinks(root, rel, b, &errs)
		}
	}

	// 4. Domain isolation & side-effect boundary across the 9 public library packages.
	fset := token.NewFileSet()
	for _, pkgDir := range runtimeDirs {
		walkRoot := filepath.Join(root, pkgDir)
		must(filepath.WalkDir(walkRoot, func(p string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if filepath.ToSlash(mustVal(filepath.Rel(root, p))) == "yamlview/internal/parser/grammar" {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(d.Name(), ".go") || strings.HasSuffix(d.Name(), "_test.go") {
				return nil
			}
			rel := filepath.ToSlash(mustVal(filepath.Rel(root, p)))
			raw, err := os.ReadFile(p)
			must(err)
			text := string(raw)
			for _, prod := range forbiddenProds {
				if strings.Contains(text, prod) {
					errs = append(errs, fmt.Sprintf("%s: public toolkit must not reference product token %q", rel, prod))
				}
			}
			file, err := parser.ParseFile(fset, p, raw, 0)
			if err != nil {
				errs = append(errs, fmt.Sprintf("%s: parse error: %v", rel, err))
				return nil
			}
			allowFSRead := pkgDir == "workspace" && strings.HasPrefix(filepath.Base(rel), "scanner")
			for _, imp := range file.Imports {
				ip := strings.Trim(imp.Path.Value, `"`)
				if ip == "os/exec" || ip == "plugin" || ip == "net" || strings.HasPrefix(ip, "net/") || strings.Contains(ip, "argocd-lsp") || strings.Contains(ip, "argo-workflows-lsp") {
					errs = append(errs, fmt.Sprintf("%s: forbidden import %q in public toolkit", rel, ip))
				}
				if !allowFSRead && (ip == "os" || ip == "io/fs" || ip == "path/filepath") {
					errs = append(errs, fmt.Sprintf("%s: filesystem import %q allowed only in workspace/scanner*.go", rel, ip))
				}
			}
			ast.Inspect(file, func(n ast.Node) bool {
				sel, ok := n.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				if id, ok := sel.X.(*ast.Ident); ok && id.Name == "os" && forbiddenWrite[sel.Sel.Name] {
					errs = append(errs, fmt.Sprintf("%s: forbidden filesystem write API os.%s in public toolkit", rel, sel.Sel.Name))
				}
				return true
			})
			return nil
		}))
	}

	if len(errs) > 0 {
		slices.Sort(errs)
		failMsg := strings.Join(errs, "\n  ")
		panic(failErr{fmt.Errorf("lint-repo failed (%d issues):\n  %s", len(errs), failMsg)})
	}
	fmt.Printf("lint-repo ok (%d active files checked)\n", len(active))
}
