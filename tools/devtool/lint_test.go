package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLintRepo(t *testing.T) {
	root, _, _ := parseCommonFlags("lint-repo", "", nil, nil)
	if _, err := os.Stat(filepath.Join(root, ".git")); err != nil {
		t.Skip("skipping lint-repo outside git checkout")
	}
	if err := catch(func() { cmdLintRepo([]string{"--root", root}) }); err != nil {
		t.Fatal(err)
	}
}
