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

const (
	compactKindMask    uint32 = 7
	compactDamagedFlag uint32 = 1 << 3
	compactCountShift         = 4
)

type (
	// compactNode is 16 bytes and pointer-free so its backing slices live in
	// Go's noscan spans and incur zero GC pointer-scanning overhead.
	compactNode struct {
		start      uint32
		end        uint32
		childStart uint32
		meta       uint32
	}
	compactMember struct {
		key   compactNode
		value compactNode
	}
	// viewArena holds the flat pointer-free CST backing storage for a View.
	viewArena struct {
		text    string
		members []compactMember
		nodes   []compactNode
	}
	// Node is a compact 24-byte value handle into its View's flat noscan arena.
	Node struct {
		arena *viewArena
		data  compactNode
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

func makeCompactNode(kind NodeKind, start, end int, childStart, childCount uint32, damaged bool) compactNode {
	meta := uint32(kind) | (childCount << compactCountShift)
	if damaged {
		meta |= compactDamagedFlag
	}
	return compactNode{
		start:      uint32(start),
		end:        uint32(end),
		childStart: childStart,
		meta:       meta,
	}
}
func (c compactNode) kind() NodeKind  { return NodeKind(c.meta & compactKindMask) }
func (c compactNode) damaged() bool   { return (c.meta & compactDamagedFlag) != 0 }
func (c compactNode) childCount() int { return int(c.meta >> compactCountShift) }

func (v View) Documents() []Document { return append([]Document(nil), v.documents...) }
func (v View) Issues() []ParseIssue  { return append([]ParseIssue(nil), v.issues...) }
func (d Document) Root() Node        { return d.root }
func (d Document) Span() source.Span { return d.span }
func (d Document) Complete() bool    { return d.complete }
func (n Node) Kind() NodeKind        { return n.data.kind() }
func (n Node) Span() source.Span {
	return source.Span{Start: int(n.data.start), End: int(n.data.end)}
}
func (n Node) MemberCount() int {
	if n.arena == nil || n.data.kind() != Mapping {
		return 0
	}
	return n.data.childCount()
}
func (n Node) MemberAt(i int) Member {
	cnt := n.MemberCount()
	if i < 0 || i >= cnt {
		panic("yamlview: member index out of range")
	}
	m := n.arena.members[int(n.data.childStart)+i]
	return Member{
		Key:   Node{arena: n.arena, data: m.key},
		Value: Node{arena: n.arena, data: m.value},
	}
}
func (n Node) ElementCount() int {
	if n.arena == nil || n.data.kind() != Sequence {
		return 0
	}
	return n.data.childCount()
}
func (n Node) ElementAt(i int) Node {
	cnt := n.ElementCount()
	if i < 0 || i >= cnt {
		panic("yamlview: element index out of range")
	}
	return Node{arena: n.arena, data: n.arena.nodes[int(n.data.childStart)+i]}
}
func (n Node) Members() []Member {
	cnt := n.data.childCount()
	if n.arena == nil || n.data.kind() != Mapping || cnt == 0 {
		return nil
	}
	src := n.arena.members[n.data.childStart : int(n.data.childStart)+cnt]
	out := make([]Member, cnt)
	for i := range src {
		out[i] = Member{
			Key:   Node{arena: n.arena, data: src[i].key},
			Value: Node{arena: n.arena, data: src[i].value},
		}
	}
	return out
}
func (n Node) Elements() []Node {
	cnt := n.data.childCount()
	if n.arena == nil || n.data.kind() != Sequence || cnt == 0 {
		return nil
	}
	src := n.arena.nodes[n.data.childStart : int(n.data.childStart)+cnt]
	out := make([]Node, cnt)
	for i := range src {
		out[i] = Node{arena: n.arena, data: src[i]}
	}
	return out
}
func (n Node) Raw() string {
	if n.arena == nil || n.data.start == n.data.end {
		return ""
	}
	return n.arena.text[n.data.start:n.data.end]
}
func (n Node) Damaged() bool { return n.data.damaged() }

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
	text := s.Text()
	if v, ok, err := fastParse(ctx, text); ok {
		return v, err
	}
	return parseFallbackWith(ctx, text, parser.Default())
}
func parseFallback(ctx context.Context, text string) (View, error) {
	return parseFallbackWith(ctx, text, parser.Default())
}
func parseFallbackWith(ctx context.Context, text string, backend parser.Backend) (View, error) {
	starts := []int{0}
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
	starts, v, arena := append(starts, len(text)), View{}, &viewArena{text: text}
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
		tree, err := backend.Parse(ctx, text[offset:starts[i+1]])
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
			v.documents = append(v.documents, document(&tree, arena, false))
			continue
		}
		for j := range tree.Children {
			if c := &tree.Children[j]; c.Kind == "document" || c.Damaged {
				v.documents = append(v.documents, document(c, arena, c.Kind == "document" && !c.Damaged))
			}
		}
	}
	if len(v.documents) > 2000 {
		return View{}, fmt.Errorf("yamlview: stream exceeds 2000 documents")
	}
	return v, ctx.Err()
}
func (d Document) allowsCommentTrim() bool {
	return d.complete && !(strings.IndexByte(d.raw, '\t') >= 0)
}
func isPrintableASCIIComment(text string, start, end int) bool {
	for i := start; i < end; i++ {
		if text[i] < ' ' || text[i] > '~' {
			return false
		}
	}
	return true
}
func document(p *parser.Node, arena *viewArena, complete bool) Document {
	text := arena.text
	d := Document{Node{arena: arena, data: convert(p, arena)}, source.Span{Start: p.Start, End: p.End}, text[p.Start:p.End], p.End, complete}
	if !d.allowsCommentTrim() {
		return d
	}
	var trim func(*parser.Node) bool
	trim = func(n *parser.Node) bool {
		if n.Kind == "comment" {
			if n.End > d.contentEnd || strings.Trim(text[n.End:d.contentEnd], " \t\r\n") != "" {
				return false
			}
			if !isPrintableASCIIComment(text, n.Start, n.End) {
				return false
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
func convert(p *parser.Node, arena *viewArena) compactNode {
	switch p.Kind {
	case "ERROR":
		return makeCompactNode(Error, p.Start, p.End, 0, 0, p.Damaged)
	case "block_mapping", "flow_mapping":
		members := make([]compactMember, 0, len(p.Children))
		for j := range p.Children {
			if c := &p.Children[j]; c.Kind == "block_mapping_pair" || c.Kind == "flow_pair" {
				var m compactMember
				for i, f := range c.Fields {
					if f == "key" {
						m.key = convert(&c.Children[i], arena)
					} else if f == "value" {
						m.value = convert(&c.Children[i], arena)
					}
				}
				members = append(members, m)
			}
		}
		var childStart uint32
		if len(members) > 0 {
			childStart = uint32(len(arena.members))
			arena.members = append(arena.members, members...)
		}
		return makeCompactNode(Mapping, p.Start, p.End, childStart, uint32(len(members)), p.Damaged)
	case "block_sequence", "flow_sequence":
		elements := make([]compactNode, 0, len(p.Children))
		for j := range p.Children {
			if c := &p.Children[j]; c.Kind != "comment" {
				elements = append(elements, convert(c, arena))
			}
		}
		var childStart uint32
		if len(elements) > 0 {
			childStart = uint32(len(arena.nodes))
			arena.nodes = append(arena.nodes, elements...)
		}
		return makeCompactNode(Sequence, p.Start, p.End, childStart, uint32(len(elements)), p.Damaged)
	case "alias":
		return makeCompactNode(Alias, p.Start, p.End, 0, 0, p.Damaged)
	case "block_scalar", "plain_scalar", "double_quote_scalar", "single_quote_scalar":
		return makeCompactNode(Scalar, p.Start, p.End, 0, 0, p.Damaged)
	case "document", "block_node", "flow_node", "block_sequence_item":
		for j := range p.Children {
			if c := &p.Children[j]; c.Kind != "comment" && c.Kind != "anchor" && c.Kind != "tag" && !strings.HasSuffix(c.Kind, "directive") {
				ch := convert(c, arena)
				if p.Damaged {
					ch.meta |= compactDamagedFlag
				}
				return ch
			}
		}
		return makeCompactNode(Empty, p.End, p.End, 0, 0, p.Damaged)
	default:
		kind := Scalar
		if p.Missing || p.Damaged {
			kind = Error
		}
		return makeCompactNode(kind, p.Start, p.End, 0, 0, p.Damaged)
	}
}
