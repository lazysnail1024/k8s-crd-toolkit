// Package yamlvalue projects a lossless YAML view into bounded effective values and source provenance.
package yamlvalue

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/lazysnail1024/k8s-crd-toolkit/source"
	"github.com/lazysnail1024/k8s-crd-toolkit/yamlview"
	yamlv3 "gopkg.in/yaml.v3"
	"sigs.k8s.io/yaml"
)

const maxProjectionNodes = 100000

type (
	Options struct {
		MaxNodes, MaxVisits int
		RejectExplicitTags  bool
		Fields              []string
	}
	Result struct {
		Value               any
		Origin              *Origin
		Nodes, LogicalNodes int
		Shared              map[source.Span]bool
		Fields              map[string]string
	}
	Error  struct{ Code, Message string }
	Origin struct {
		Node, Key yamlview.Node
		Kind      string
		Children  map[string]*Origin
	}
	bailErr struct{ err error }
)

func (e *Error) Error() string   { return e.Message }
func projErr(msg string) error   { return &Error{"YAML_PROJECTION_INCOMPLETE", msg} }
func budgetErr(msg string) error { return &Error{"INPUT_BUDGET_EXCEEDED", msg} }
func isMergeKey(n *yamlv3.Node) bool {
	return n.Kind == yamlv3.ScalarNode && n.Value == "<<" && n.Tag == "!!merge"
}
func bail(err error) {
	if err != nil {
		panic(bailErr{err})
	}
}
func bailIf(cond bool, err error) {
	if cond {
		panic(bailErr{err})
	}
}
func (origin *Origin) At(parts []string) Origin {
	if origin == nil {
		return Origin{}
	}
	cur, kind, site := origin, origin.Kind, origin.Node
	for _, part := range parts {
		child, ok := cur.Children[part]
		if !ok {
			break
		}
		if cur = child; kind == "derived" {
			continue
		}
		if cur.Kind == "derived" {
			kind, site = "derived", cur.Node
		} else if cur.Kind == "ambiguous" {
			kind = "ambiguous"
		} else if kind == "exact" {
			site = cur.Node
		}
	}
	res := *cur
	if res.Kind = kind; kind == "derived" {
		res.Node = site
	}
	return res
}
func Shared(anchors map[source.Span]bool, span source.Span) bool {
	for p := range anchors {
		if span.Start >= p.Start && span.End <= p.End {
			return true
		}
	}
	return false
}
func logicalNodes(value any) int {
	count := 1
	switch v := value.(type) {
	case map[string]any:
		for _, c := range v {
			count += 1 + logicalNodes(c)
		}
	case []any:
		for _, c := range v {
			count += logicalNodes(c)
		}
	}
	return count
}
func oversizedScalar(n yamlview.Node) bool {
	if len(n.Raw()) <= 1024*1024 {
		return false
	}
	if n.Kind() == yamlview.Scalar {
		return true
	}
	for i := range n.MemberCount() {
		m := n.MemberAt(i)
		if oversizedScalar(m.Key) || oversizedScalar(m.Value) {
			return true
		}
	}
	for i := range n.ElementCount() {
		if oversizedScalar(n.ElementAt(i)) {
			return true
		}
	}
	return false
}
func documentText(snapshot source.Snapshot, span source.Span) (string, error) {
	if _, err := snapshot.Slice(span); err != nil {
		return "", err
	}
	if ls := strings.LastIndexByte(snapshot.Text()[:span.Start], '\n') + 1; strings.Trim(snapshot.Text()[ls:span.Start], " \t\r") == "" {
		span.Start = ls
	}
	return snapshot.Slice(span)
}
func decodeJSONNumber(data []byte) (any, error) {
	var value any
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if err := dec.Decode(&value); err != nil {
		return nil, projErr(err.Error())
	}
	return value, nil
}
func Project(ctx context.Context, snapshot source.Snapshot, doc yamlview.Document, options Options) (out Result, err error) {
	if options.MaxNodes < 0 || options.MaxVisits < 0 {
		return Result{}, fmt.Errorf("yamlvalue: limits must not be negative")
	}
	if !doc.Complete() {
		return Result{}, projErr("incomplete YAML document")
	}
	span, err := doc.ContentSpan(snapshot)
	if err != nil {
		return Result{}, err
	}
	raw, err := documentText(snapshot, span)
	if err != nil {
		return Result{}, err
	}
	if err = ctx.Err(); err != nil {
		return Result{}, err
	}
	syntax, allowance := doc.Root(), options.MaxNodes
	plainKeys := !strings.ContainsAny(raw, "!&")
	if plainKeys && !oversizedScalar(syntax) {
		rawStart := span.Start
		if ls := strings.LastIndexByte(snapshot.Text()[:span.Start], '\n') + 1; strings.Trim(snapshot.Text()[ls:span.Start], " \t\r") == "" {
			rawStart = ls
		}
		if val, ok, ferr := fastProjectFromView(ctx, raw, rawStart, syntax, options.MaxVisits); ok {
			if ferr != nil {
				return Result{}, ferr
			}
			out = Result{Value: val}
			if len(options.Fields) > 0 {
				out.Fields = map[string]string{}
				root, _ := out.Value.(map[string]any)
				for _, key := range options.Fields {
					if v, ok := root[key].(string); ok {
						out.Fields[key] = v
					}
				}
			}
			return out, nil
		}
	}
	var tree yamlv3.Node
	defer func() {
		if ctx.Err() != nil || len(options.Fields) == 0 {
			return
		}
		if err == nil {
			out.Fields = map[string]string{}
			root, _ := out.Value.(map[string]any)
			for _, key := range options.Fields {
				if v, ok := root[key].(string); ok {
					out.Fields[key] = v
				}
			}
			return
		}
		var root *yamlv3.Node
		if len(tree.Content) == 1 {
			root = tree.Content[0]
		} else {
			root = recoverFields(ctx, raw, syntax)
		}
		if root != nil {
			out.Fields = selectedFields(ctx, root, options.Fields)
		}
	}()
	defer func() {
		if r := recover(); r != nil {
			if be, ok := r.(bailErr); ok {
				out, err = Result{}, be.err
			} else {
				panic(r)
			}
		}
	}()
	if uerr := yamlv3.Unmarshal([]byte(raw), &tree); uerr != nil {
		if _, tail, ok := strings.Cut(uerr.Error(), "unknown anchor '"); ok {
			if name, _, ok := strings.Cut(tail, "'"); ok {
				bail(projErr("unknown alias " + name))
			}
		}
		bail(projErr("YAML cannot be projected without ambiguity: " + uerr.Error()))
	}
	bail(ctx.Err())
	bailIf(len(tree.Content) != 1, projErr("Expected one YAML document"))
	bailIf(oversizedScalar(syntax), budgetErr("scalar exceeds 1 MiB limit"))
	hasBang := strings.IndexByte(raw, '!') >= 0
	var rawLineStarts []int
	if hasBang {
		rawLineStarts = yamlLineStarts(raw)
	}
	allowFastScalar := plainKeys || (!hasBang && strings.IndexByte(raw, '&') >= 0)
	var scalarValues map[*yamlv3.Node]any
	scalar := func(n *yamlv3.Node) any {
		if v, ok := scalarValues[n]; ok {
			return v
		}
		if hasBang && hasNonSpecificBangTag(raw, rawLineStarts, n) {
			bailIf(n == nil || n.Kind != yamlv3.ScalarNode, projErr("Only standard YAML scalars can establish values"))
			bailIf(len(n.Value) > 1024*1024, budgetErr("scalar exceeds 1 MiB limit"))
			if scalarValues == nil {
				scalarValues = make(map[*yamlv3.Node]any, 16)
			}
			scalarValues[n] = n.Value
			return n.Value
		}
		v, serr := strictScalarFast(n, allowFastScalar)
		bail(serr)
		if scalarValues == nil {
			scalarValues = make(map[*yamlv3.Node]any, 16)
		}
		scalarValues[n] = v
		return v
	}
	keyScalar := func(n *yamlv3.Node) any {
		if hasBang && hasNonSpecificBangTag(raw, rawLineStarts, n) {
			v, serr := strictScalarFast(n, false)
			bail(serr)
			return v
		}
		return scalar(n)
	}
	graph, syntaxNodes := false, 0
	var inspect func(*yamlv3.Node)
	inspect = func(n *yamlv3.Node) {
		syntaxNodes++
		if syntaxNodes&255 == 0 {
			bail(ctx.Err())
		}
		bailIf(options.RejectExplicitTags && (n.Style&yamlv3.TaggedStyle != 0 || (hasBang && hasNonSpecificBangTag(raw, rawLineStarts, n))), projErr("explicit YAML tag is not evaluated"))
		graph = graph || n.Kind == yamlv3.AliasNode || n.Tag == "!!merge"
		bailIf(n.Tag != "" && !strings.HasPrefix(n.LongTag(), "tag:yaml.org,2002:"), projErr("Custom YAML tags cannot be projected safely"))
		bailIf(n.Kind == yamlv3.ScalarNode && len(n.Value) > 1024*1024, budgetErr("scalar exceeds 1 MiB limit"))
		var keys map[string]bool
		if n.Kind == yamlv3.MappingNode && len(n.Content) > 2 {
			keys = make(map[string]bool, len(n.Content)/2)
		}
		for i, c := range n.Content {
			if n.Kind == yamlv3.MappingNode && i%2 == 0 && c.Tag != "!!merge" && c.Kind != yamlv3.AliasNode {
				bailIf(c.Kind != yamlv3.ScalarNode, projErr("Only string mapping keys are supported"))
				name, ok := "", false
				if plainKeys {
					name, ok = plainIdentifierKey(c)
				}
				if !ok {
					name, ok = keyScalar(c).(string)
					bailIf(!ok, projErr("Only string mapping keys are supported"))
				}
				if keys != nil {
					bailIf(keys[name], projErr("duplicate mapping key "+name))
					keys[name] = true
				}
			}
			inspect(c)
		}
	}
	inspect(tree.Content[0])
	bail(ctx.Err())
	if !graph {
		bailIf(options.MaxVisits > 0 && syntaxNodes > options.MaxVisits, budgetErr(fmt.Sprintf("alias expansion exceeds %d nodes", options.MaxVisits)))
		data, yerr := yaml.YAMLToJSONStrict([]byte(raw))
		if yerr != nil {
			bail(projErr("YAML cannot be projected without ambiguity: " + yerr.Error()))
		}
		value, derr := decodeJSONNumber(data)
		bail(derr)
		return Result{Value: value}, ctx.Err()
	}
	nodes, shared := make(map[*yamlv3.Node]yamlview.Node, syntaxNodes), map[*yamlv3.Node]bool{}
	var bind func(*yamlv3.Node, yamlview.Node)
	bind = func(n *yamlv3.Node, s yamlview.Node) {
		nodes[n] = s
		switch n.Kind {
		case yamlv3.AliasNode:
			shared[n.Alias] = true
		case yamlv3.MappingNode:
			for i, cnt := 0, s.MemberCount(); i+1 < len(n.Content) && i/2 < cnt; i += 2 {
				m := s.MemberAt(i / 2)
				bind(n.Content[i], m.Key)
				bind(n.Content[i+1], m.Value)
			}
		case yamlv3.SequenceNode:
			for i, cnt := 0, s.ElementCount(); i < len(n.Content) && i < cnt; i++ {
				bind(n.Content[i], s.ElementAt(i))
			}
		}
	}
	bind(tree.Content[0], syntax)
	sharedSpans := make(map[source.Span]bool, len(shared))
	for node := range shared {
		sharedSpans[nodes[node].Span()] = true
	}
	remaining, visits, active := allowance, 0, map[*yamlv3.Node]bool{}
	var originArena []Origin
	allocOrigin := func(o Origin) *Origin {
		if len(originArena) == cap(originArena) {
			grow := max(cap(originArena)*2, 64)
			originArena = make([]Origin, 0, grow)
		}
		idx := len(originArena)
		originArena = append(originArena, o)
		return &originArena[idx]
	}
	step := func(nodeCost bool) {
		visits++
		bailIf(options.MaxVisits > 0 && visits > options.MaxVisits, budgetErr(fmt.Sprintf("alias expansion exceeds %d nodes", options.MaxVisits)))
		if nodeCost {
			remaining--
			bailIf(remaining < 0, budgetErr("expanded YAML exceeds 100,000 nodes"))
		}
	}
	type mergeSrc struct {
		m map[string]any
		o *Origin
		s yamlview.Node
	}
	var walk func(*yamlv3.Node, int) (any, *Origin)
	walk = func(n *yamlv3.Node, depth int) (any, *Origin) {
		if visits&255 == 0 {
			bail(ctx.Err())
		}
		bailIf(n == nil, projErr("Unresolved YAML alias"))
		bailIf(depth > 256, budgetErr("expanded YAML depth exceeds 256"))
		bailIf(active[n], projErr("Recursive YAML aliases cannot be projected"))
		active[n] = true
		step(n.Kind != yamlv3.AliasNode)
		if n.Kind == yamlv3.AliasNode {
			value, origin := walk(n.Alias, depth)
			delete(active, n)
			copy := *origin
			copy.Node = nodes[n]
			copy.Kind = "derived"
			return value, allocOrigin(copy)
		}
		origin := allocOrigin(Origin{Node: nodes[n], Kind: "exact"})
		if shared[n] {
			origin.Kind = "ambiguous"
		}
		switch n.Kind {
		case yamlv3.ScalarNode:
			v := scalar(n)
			delete(active, n)
			return v, origin
		case yamlv3.SequenceNode:
			bailIf(n.Tag != "!!seq", projErr("Unsupported sequence tag"))
			vals := make([]any, 0, len(n.Content))
			origin.Children = make(map[string]*Origin, len(n.Content))
			for i, c := range n.Content {
				v, o := walk(c, depth+1)
				vals, origin.Children[strconv.Itoa(i)] = append(vals, v), o
			}
			delete(active, n)
			return vals, origin
		case yamlv3.MappingNode:
			bailIf(n.Tag != "!!map" && n.Tag != "!!set", projErr("Unsupported mapping tag"))
			capHint := len(n.Content) / 2
			vals := make(map[string]any, capHint)
			origin.Children = make(map[string]*Origin, capHint)
			var merge *yamlv3.Node
			for i := 0; i+1 < len(n.Content); i += 2 {
				key, val := n.Content[i], n.Content[i+1]
				if isMergeKey(key) {
					step(true)
					bailIf(merge != nil, projErr("Duplicate merge directives are ambiguous"))
					merge = val
					continue
				}
				k, ko := walk(key, depth+1)
				if hasBang {
					target := key
					for target != nil && target.Kind == yamlv3.AliasNode {
						target = target.Alias
					}
					if hasNonSpecificBangTag(raw, rawLineStarts, target) {
						k = keyScalar(target)
					}
				}
				name, ok := k.(string)
				bailIf(!ok, projErr("Only string mapping keys are supported"))
				_, exists := vals[name]
				bailIf(exists, projErr("duplicate mapping key "+name))
				v, o := walk(val, depth+1)
				o.Key = nodes[key]
				if ko.Kind != "exact" {
					o.Kind, o.Node = ko.Kind, ko.Node
				}
				vals[name], origin.Children[name] = v, o
			}
			if merge != nil {
				v, o := walk(merge, depth+1)
				var srcs []mergeSrc
				if m, ok := v.(map[string]any); ok {
					srcs = []mergeSrc{{m, o, nodes[merge]}}
				} else if seq, ok := v.([]any); ok {
					srcs = make([]mergeSrc, 0, len(seq))
					for i, item := range seq {
						m, ok := item.(map[string]any)
						bailIf(!ok, projErr("Merge sequence members must be mappings"))
						site := nodes[merge]
						if merge.Kind == yamlv3.SequenceNode {
							site = nodes[merge.Content[i]]
						}
						srcs = append(srcs, mergeSrc{m, o.Children[strconv.Itoa(i)], site})
					}
				} else {
					bail(projErr("Merge value must be a mapping or mapping sequence"))
				}
				for _, src := range srcs {
					for name, val := range src.m {
						if _, exists := vals[name]; !exists {
							ch := *src.o.Children[name]
							ch.Kind, ch.Node, ch.Key = "derived", src.s, src.s
							vals[name], origin.Children[name] = val, allocOrigin(ch)
						}
					}
				}
			}
			delete(active, n)
			return vals, origin
		}
		delete(active, n)
		bail(projErr("Unsupported YAML node"))
		return nil, nil
	}
	value, origin := walk(tree.Content[0], 0)
	bail(ctx.Err())
	return Result{Value: value, Origin: origin, Nodes: allowance - remaining, LogicalNodes: logicalNodes(value), Shared: sharedSpans}, nil
}

func yamlLineStarts(raw string) []int {
	starts := []int{0}
	for i := 0; i < len(raw); {
		c := raw[i]
		if c == '\n' {
			i++
			starts = append(starts, i)
			continue
		}
		if c == '\r' {
			i++
			if i < len(raw) && raw[i] == '\n' {
				i++
			}
			starts = append(starts, i)
			continue
		}
		if c >= 0x80 {
			r, sz := utf8.DecodeRuneInString(raw[i:])
			i += sz
			if r == '\u0085' || r == '\u2028' || r == '\u2029' {
				starts = append(starts, i)
			}
			continue
		}
		i++
	}
	return starts
}

// hasNonSpecificBangTag reports whether n carries a YAML non-specific `!` tag,
// which gopkg.in/yaml.v3 parses without setting yamlv3.TaggedStyle.
func hasNonSpecificBangTag(raw string, lineStarts []int, n *yamlv3.Node) bool {
	if n == nil || n.Style&yamlv3.TaggedStyle != 0 || n.Line <= 0 || n.Column <= 0 || n.Line > len(lineStarts) {
		return false
	}
	pos := lineStarts[n.Line-1]
	for col := 1; col < n.Column && pos < len(raw); col++ {
		if raw[pos] < 0x80 {
			pos++
		} else {
			_, sz := utf8.DecodeRuneInString(raw[pos:])
			pos += sz
		}
	}
	if pos >= len(raw) {
		return false
	}
	if isStandaloneBang(raw, pos) {
		return true
	}
	if raw[pos] == '&' {
		pos++
		for pos < len(raw) {
			c := raw[pos]
			if c == ' ' || c == '\t' || c == '\r' || c == '\n' || c == ',' || c == '[' || c == ']' || c == '{' || c == '}' {
				break
			}
			pos++
		}
		for pos < len(raw) {
			c := raw[pos]
			if c == ' ' || c == '\t' || c == '\r' || c == '\n' {
				pos++
				continue
			}
			if c == '#' {
				for pos < len(raw) && raw[pos] != '\n' && raw[pos] != '\r' {
					pos++
				}
				continue
			}
			break
		}
		return isStandaloneBang(raw, pos)
	}
	return false
}

func isStandaloneBang(raw string, pos int) bool {
	if pos >= len(raw) || raw[pos] != '!' {
		return false
	}
	if pos+1 == len(raw) {
		return true
	}
	next := raw[pos+1]
	if next < 0x80 {
		return next == ' ' || next == '\t' || next == '\r' || next == '\n' ||
			next == ',' || next == '[' || next == ']' || next == '{' || next == '}'
	}
	r, _ := utf8.DecodeRuneInString(raw[pos+1:])
	return r == '\u0085' || r == '\u2028' || r == '\u2029'
}
