// Package parser owns every Tree-sitter object. Only copied Go values escape.
package parser

import (
	"context"
	"fmt"
	"runtime"
	"sync"

	yaml "github.com/lazysnail1024/k8s-crd-toolkit/yamlview/internal/parser/grammar"
	sitter "github.com/tree-sitter/go-tree-sitter"
)

type (
	Node struct {
		Kind             string
		Start, End       int
		Damaged, Missing bool
		Children         []Node
		Fields           []string
	}
	parseCall struct {
		ctx    context.Context
		text   string
		data   []byte
		parser *sitter.Parser
	}
	parseJob struct {
		call   *parseCall
		result chan parseResult
	}
	parseResult struct {
		tree *sitter.Tree
		err  error
	}
)

var (
	parseJobs    = make(chan parseJob)
	startParsers sync.Once
	yamlLanguage *sitter.Language
	kindNames    []string
)

func Parse(ctx context.Context, text string) (Node, error) {
	if err := ctx.Err(); err != nil {
		return Node{}, err
	}
	startParsers.Do(func() {
		yamlLanguage = sitter.NewLanguage(yaml.Language())
		kindNames = make([]string, yamlLanguage.NodeKindCount())
		for id := range kindNames {
			kindNames[id] = yamlLanguage.NodeKindForId(uint16(id))
		}
		for range 2 {
			go func() {
				runtime.LockOSThread()
				for job := range parseJobs {
					tree, err := job.call.slice()
					job.result <- parseResult{tree, err}
				}
			}()
		}
	})
	job := parseJob{&parseCall{ctx: ctx, text: text}, make(chan parseResult, 1)}
	select {
	case parseJobs <- job:
	case <-ctx.Done():
		return Node{}, ctx.Err()
	}
	for {
		value := <-job.result
		if value.err != nil {
			return Node{}, value.err
		}
		if value.tree != nil {
			defer value.tree.Close()
			return copyNode(ctx, value.tree.RootNode(), 0, true)
		}
		parseJobs <- job
	}
}
func (call *parseCall) closeParser() {
	if call.parser != nil {
		call.parser.Close()
		call.parser = nil
	}
	call.data, call.text = nil, ""
}
func (call *parseCall) slice() (*sitter.Tree, error) {
	if err := call.ctx.Err(); err != nil {
		call.closeParser()
		return nil, err
	}
	yaml.Begin()
	if call.parser == nil {
		call.parser = sitter.NewParser()
		if err := call.parser.SetLanguage(yamlLanguage); err != nil {
			call.closeParser()
			return nil, err
		}
		call.data, call.text = []byte(call.text), ""
		call.parser.SetTimeoutMicros(10000)
	}
	tree := call.parser.Parse(call.data, nil)
	err := call.ctx.Err()
	if err == nil && yaml.Exceeded() {
		err = fmt.Errorf("yamlview: scanner state budget exceeded")
	}
	if err != nil {
		if tree != nil {
			tree.Close()
		}
		call.closeParser()
		return nil, err
	}
	if tree != nil {
		call.closeParser()
	}
	return tree, nil
}
func nodeKind(n *sitter.Node) string {
	if id := n.KindId(); int(id) < len(kindNames) {
		return kindNames[id]
	}
	return n.Kind()
}
func copyNode(ctx context.Context, n *sitter.Node, depth int, checkDamage bool) (Node, error) {
	if e := ctx.Err(); e != nil {
		return Node{}, e
	}
	k := nodeKind(n)
	if k == "block_mapping" || k == "flow_mapping" || k == "block_sequence" || k == "flow_sequence" {
		depth++
	}
	if depth > 256 {
		return Node{}, fmt.Errorf("yamlview: depth exceeds 256")
	}
	damaged, missing := k == "ERROR", false
	if checkDamage {
		hasErr := n.HasError()
		missing, damaged = hasErr && n.IsMissing(), hasErr || damaged
	}
	r := Node{Kind: k, Start: int(n.StartByte()), End: int(n.EndByte()), Damaged: damaged, Missing: missing}
	if !damaged && (k == "plain_scalar" || k == "double_quote_scalar" || k == "single_quote_scalar" || k == "alias") {
		return r, nil
	}
	named, wantFields := n.NamedChildCount(), k == "block_mapping_pair" || k == "flow_pair"
	if named > 0 {
		r.Children = make([]Node, 0, named)
		if wantFields {
			r.Fields = make([]string, 0, named)
		}
	}
	for i := uint(0); i < named; i++ {
		c, e := copyNode(ctx, n.NamedChild(i), depth, damaged)
		if e != nil {
			return Node{}, e
		}
		r.Children = append(r.Children, c)
		if wantFields {
			r.Fields = append(r.Fields, n.FieldNameForNamedChild(uint32(i)))
		}
	}
	if r.Damaged {
		for i := uint(0); i < n.ChildCount(); i++ {
			if child := n.Child(i); child.IsMissing() && !child.IsNamed() {
				r.Children = append(r.Children, Node{Kind: nodeKind(child), Start: int(child.StartByte()), End: int(child.EndByte()), Damaged: true, Missing: true})
				if wantFields {
					r.Fields = append(r.Fields, "")
				}
			}
		}
	}
	return r, nil
}
