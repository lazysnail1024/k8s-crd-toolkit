// Package yamlview provides an immutable, lossless structural YAML view.
package yamlview

import (
	"context"
	"fmt"
	"strings"

	"github.com/lazysnail1024/k8s-crd-toolkit/source"
	"github.com/lazysnail1024/k8s-crd-toolkit/yamlview/internal/parser"
)

type NodeKind uint8

const (
	Empty NodeKind = iota
	Mapping
	Sequence
	Scalar
	Alias
	Error
)

type (
	Node struct {
		kind     NodeKind
		span     source.Span
		raw      string
		damaged  bool
		members  []Member
		elements []Node
	}
	Member     struct{ Key, Value Node }
	ParseIssue struct {
		Span    source.Span
		Message string
	}
	Document struct {
		root       Node
		span       source.Span
		raw        string
		contentEnd int
		complete   bool
	}
	View struct {
		documents []Document
		issues    []ParseIssue
	}
)

func (v View) Documents() []Document { return append([]Document(nil), v.documents...) }
func (v View) Issues() []ParseIssue  { return append([]ParseIssue(nil), v.issues...) }
func (d Document) Root() Node        { return d.root }
func (d Document) Span() source.Span { return d.span }
func (d Document) Complete() bool    { return d.complete }
func (n Node) Kind() NodeKind        { return n.kind }
func (n Node) Span() source.Span     { return n.span }
func (n Node) Members() []Member     { return append([]Member(nil), n.members...) }
func (n Node) Elements() []Node      { return append([]Node(nil), n.elements...) }
func (n Node) Raw() string           { return n.raw }
func (n Node) Damaged() bool         { return n.damaged }

func (d Document) ContentSpan(s source.Snapshot) (source.Span, error) {
	if raw, err := s.Slice(d.span); err != nil {
		return source.Span{}, err
	} else if raw != d.raw {
		return source.Span{}, fmt.Errorf("yamlview: document does not belong to snapshot")
	}
	return source.Span{Start: d.span.Start, End: d.contentEnd}, nil
}
func Parse(ctx context.Context, s source.Snapshot) (View, error) {
	if err := ctx.Err(); err != nil {
		return View{}, err
	}
	if len(s.Text()) > 5*1024*1024 {
		return View{}, fmt.Errorf("yamlview: input exceeds 5 MiB")
	}
	text, starts := s.Text(), []int{0}
	for i := 0; i < len(text); {
		end := strings.IndexByte(text[i:], '\n')
		if end < 0 {
			end = len(text) - i
		}
		if line := text[i : i+end]; i > 0 && strings.HasPrefix(line, "---") && (len(line) == 3 || line[3] == ' ' || line[3] == '\t' || line[3] == '\r') {
			starts = append(starts, i)
		}
		i += end + 1
	}
	if len(starts) > 2001 {
		return View{}, fmt.Errorf("yamlview: stream exceeds 2000 documents")
	}
	starts, v := append(starts, len(text)), View{}
	var relocate func(*parser.Node, int)
	relocate = func(n *parser.Node, off int) {
		n.Start, n.End = n.Start+off, n.End+off
		for j := range n.Children {
			relocate(&n.Children[j], off)
		}
	}
	var collect func(*parser.Node)
	collect = func(n *parser.Node) {
		if n.Kind == "ERROR" || n.Missing {
			v.issues = append(v.issues, ParseIssue{source.Span{Start: n.Start, End: n.End}, "invalid YAML syntax"})
		}
		if n.Damaged {
			for j := range n.Children {
				collect(&n.Children[j])
			}
		}
	}
	for i := range len(starts) - 1 {
		offset := starts[i]
		tree, err := parser.Parse(ctx, text[offset:starts[i+1]])
		if err != nil {
			return View{}, err
		}
		if offset != 0 {
			relocate(&tree, offset)
		}
		if tree.Damaged {
			collect(&tree)
		}
		if tree.Kind == "ERROR" {
			v.documents = append(v.documents, document(&tree, text, false))
			continue
		}
		for j := range tree.Children {
			if c := &tree.Children[j]; c.Kind == "document" || c.Damaged {
				v.documents = append(v.documents, document(c, text, c.Kind == "document" && !c.Damaged))
			}
		}
	}
	if len(v.documents) > 2000 {
		return View{}, fmt.Errorf("yamlview: stream exceeds 2000 documents")
	}
	return v, ctx.Err()
}
func document(p *parser.Node, text string, complete bool) Document {
	d := Document{convert(p, text), source.Span{Start: p.Start, End: p.End}, text[p.Start:p.End], p.End, complete}
	if !complete || strings.IndexByte(d.raw, '\t') >= 0 {
		return d
	}
	var trim func(*parser.Node) bool
	trim = func(n *parser.Node) bool {
		if n.Kind == "comment" {
			if n.End > d.contentEnd || strings.Trim(text[n.End:d.contentEnd], " \t\r\n") != "" {
				return false
			}
			for i := n.Start; i < n.End; i++ {
				if text[i] < ' ' || text[i] > '~' {
					return false
				}
			}
			d.contentEnd = n.Start
			return true
		}
		for i := len(n.Children) - 1; i >= 0; i-- {
			if !trim(&n.Children[i]) {
				return false
			}
		}
		return len(n.Children) != 0
	}
	trim(p)
	return d
}
func convert(p *parser.Node, text string) Node {
	n := Node{span: source.Span{Start: p.Start, End: p.End}, raw: text[p.Start:p.End], damaged: p.Damaged}
	switch p.Kind {
	case "ERROR":
		n.kind = Error
	case "block_mapping", "flow_mapping":
		n.kind, n.members = Mapping, make([]Member, 0, len(p.Children))
		for j := range p.Children {
			if c := &p.Children[j]; c.Kind == "block_mapping_pair" || c.Kind == "flow_pair" {
				var m Member
				for i, f := range c.Fields {
					if f == "key" {
						m.Key = convert(&c.Children[i], text)
					} else if f == "value" {
						m.Value = convert(&c.Children[i], text)
					}
				}
				n.members = append(n.members, m)
			}
		}
	case "block_sequence", "flow_sequence":
		n.kind, n.elements = Sequence, make([]Node, 0, len(p.Children))
		for j := range p.Children {
			if c := &p.Children[j]; c.Kind != "comment" {
				n.elements = append(n.elements, convert(c, text))
			}
		}
	case "alias":
		n.kind = Alias
	case "block_scalar", "plain_scalar", "double_quote_scalar", "single_quote_scalar":
		n.kind = Scalar
	case "document", "block_node", "flow_node", "block_sequence_item":
		for j := range p.Children {
			if c := &p.Children[j]; c.Kind != "comment" && c.Kind != "anchor" && c.Kind != "tag" && !strings.HasSuffix(c.Kind, "directive") {
				ch := convert(c, text)
				ch.damaged = ch.damaged || p.Damaged
				return ch
			}
		}
		return Node{kind: Empty, span: source.Span{Start: p.End, End: p.End}, damaged: p.Damaged}
	default:
		n.kind = Scalar
		if p.Missing || p.Damaged {
			n.kind = Error
		}
	}
	return n
}
