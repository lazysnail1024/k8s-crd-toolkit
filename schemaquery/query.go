// Package schemaquery provides bounded editor queries over compiled jsonschema/v6 graphs.
package schemaquery

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"

	"github.com/lazysnail1024/k8s-crd-toolkit/schemavalidate"
	jsonschema "github.com/santhosh-tekuri/jsonschema/v6"
)

type (
	Limits struct{ Work, Depth int }
	Result struct {
		Nodes               []*jsonschema.Schema
		Ambiguous, Complete bool
	}
	compatKey struct {
		s       *jsonschema.Schema
		pathLen int
	}
	seenSet struct {
		buf [32]compatKey
		n   int
		m   map[compatKey]bool
	}
	checkMemoEntry struct {
		key compatKey
		res bool
	}
	checkMemo struct {
		buf [32]checkMemoEntry
		n   int
		m   map[compatKey]bool
	}
	typeMemoEntry struct {
		key  compatKey
		mask uint8
		ok   bool
	}
	typeMemo struct {
		buf [32]typeMemoEntry
		n   int
		m   map[compatKey]typeCacheEntry
	}
	walk struct {
		ctx              context.Context
		remaining, depth int
		err              error
		compatCache      map[compatKey]bool
		finiteCache      map[*jsonschema.Schema]bool
		checkCache       checkMemo
		typesCache       typeMemo
		valMemo          *schemavalidate.Memo
		shapeScratch     []shapeGroup
	}
	typeCacheEntry struct {
		mask uint8
		ok   bool
	}
)

var (
	ErrBudget       = errors.New("schemaquery: query budget exhausted")
	ErrUnsupported  = errors.New("schemaquery: unsupported path-dependent schema")
	typeNames       = [...]string{"array", "boolean", "integer", "null", "number", "object", "string"}
	typeBits        = [...]uint8{1 << 0, 1 << 1, 1 << 2, 1 << 3, 1<<4 | 1<<2, 1 << 5, 1 << 6}
	jsTypeBit       [7]int
	typeMaskStrings [128]string
	smallInts       [256]string
	allTypes        uint8 = (1 << 7) - 1
	boolTrueVal           = true
	boolFalseVal          = false
	boolSchemaTrue        = &jsonschema.Schema{Bool: &boolTrueVal}
	boolSchemaFalse       = &jsonschema.Schema{Bool: &boolFalseVal}
)

func init() {
	for i, name := range typeNames {
		var t jsonschema.Types
		t.Add(name)
		jsTypeBit[i] = int(t)
	}
	for mask := range 128 {
		m := uint8(mask)
		if m == allTypes {
			typeMaskStrings[mask] = "unspecified"
			continue
		}
		if m == 0 {
			typeMaskStrings[mask] = "never"
			continue
		}
		var names []string
		for i, name := range typeNames {
			if bit := uint8(1) << i; m&bit != 0 && (bit != 1<<2 || m&(1<<4) == 0) {
				names = append(names, name)
			}
		}
		typeMaskStrings[mask] = strings.Join(names, " | ")
	}
	for i := range smallInts {
		smallInts[i] = strconv.Itoa(i)
	}
}

func smallItoa(i int) string {
	if i >= 0 && i < len(smallInts) {
		return smallInts[i]
	}
	return strconv.Itoa(i)
}

func newWalk(ctx context.Context, lim Limits) walk {
	if lim.Work == 0 {
		lim.Work = 100000
	}
	if lim.Depth == 0 {
		lim.Depth = 256
	}
	return walk{ctx: ctx, remaining: lim.Work, depth: lim.Depth}
}

func (w *walk) enableCaches() {
	if w.compatCache == nil {
		w.compatCache = make(map[compatKey]bool, 16)
	}
	if w.finiteCache == nil {
		w.finiteCache = make(map[*jsonschema.Schema]bool, 32)
	}
}

func (w *walk) finish() error {
	if w.err != nil {
		return w.err
	}
	return w.ctx.Err()
}

func (w *walk) visit(depth int) bool {
	if w.err != nil {
		return false
	}
	if err := w.ctx.Err(); err != nil {
		w.err = err
		return false
	}
	if w.remaining <= 0 || depth > w.depth {
		w.err = ErrBudget
		return false
	}
	w.remaining--
	return true
}

func isUnsupportedNode(s *jsonschema.Schema, rejectNot bool) bool {
	return (rejectNot && s.Not != nil) || s.DynamicRef != nil || s.RecursiveRef != nil || s.If != nil || s.Then != nil || s.Else != nil || len(s.PatternProperties) > 0 || len(s.Dependencies) > 0 || len(s.DependentSchemas) > 0 || s.PropertyNames != nil || s.UnevaluatedProperties != nil || s.UnevaluatedItems != nil
}

func (w *walk) inspect(s *jsonschema.Schema, depth int, rejectNot bool) bool {
	if s == nil {
		return false
	}
	if !w.visit(depth) {
		return false
	}
	if isUnsupportedNode(s, rejectNot) {
		w.err = ErrUnsupported
		return false
	}
	return true
}

func (w *walk) validates(s *jsonschema.Schema, value any) bool {
	if !w.visit(0) {
		return false
	}
	valid := s.Validate(value) == nil
	if err := w.ctx.Err(); err != nil {
		w.err = err
		return false
	}
	return valid
}

func (s *seenSet) checkAndAdd(k compatKey) bool {
	if s.m != nil {
		if s.m[k] {
			return true
		}
		s.m[k] = true
		return false
	}
	for i := range s.n {
		if s.buf[i] == k {
			return true
		}
	}
	if s.n < len(s.buf) {
		s.buf[s.n] = k
		s.n++
		return false
	}
	s.m = make(map[compatKey]bool, 64)
	for i := range s.buf {
		s.m[s.buf[i]] = true
	}
	s.m[k] = true
	return false
}

func (c *checkMemo) clear() {
	c.n = 0
	if c.m != nil {
		clear(c.m)
	}
}

func (c *checkMemo) get(k compatKey) (bool, bool) {
	if c.m != nil {
		res, ok := c.m[k]
		return res, ok
	}
	for i := range c.n {
		if c.buf[i].key == k {
			return c.buf[i].res, true
		}
	}
	return false, false
}

func (c *checkMemo) set(k compatKey, res bool) {
	if c.m != nil {
		c.m[k] = res
		return
	}
	for i := range c.n {
		if c.buf[i].key == k {
			c.buf[i].res = res
			return
		}
	}
	if c.n < len(c.buf) {
		c.buf[c.n] = checkMemoEntry{key: k, res: res}
		c.n++
		return
	}
	c.m = make(map[compatKey]bool, 64)
	for i := range c.buf {
		c.m[c.buf[i].key] = c.buf[i].res
	}
	c.m[k] = res
}

func (t *typeMemo) clear() {
	t.n = 0
	if t.m != nil {
		clear(t.m)
	}
}

func (t *typeMemo) get(k compatKey) (uint8, bool, bool) {
	if t.m != nil {
		e, ok := t.m[k]
		return e.mask, e.ok, ok
	}
	for i := range t.n {
		if t.buf[i].key == k {
			return t.buf[i].mask, t.buf[i].ok, true
		}
	}
	return 0, false, false
}

func (t *typeMemo) set(k compatKey, mask uint8, ok bool) {
	if t.m != nil {
		t.m[k] = typeCacheEntry{mask: mask, ok: ok}
		return
	}
	for i := range t.n {
		if t.buf[i].key == k {
			t.buf[i].mask = mask
			t.buf[i].ok = ok
			return
		}
	}
	if t.n < len(t.buf) {
		t.buf[t.n] = typeMemoEntry{key: k, mask: mask, ok: ok}
		t.n++
		return
	}
	t.m = make(map[compatKey]typeCacheEntry, 64)
	for i := range t.buf {
		t.m[t.buf[i].key] = typeCacheEntry{mask: t.buf[i].mask, ok: t.buf[i].ok}
	}
	t.m[k] = typeCacheEntry{mask: mask, ok: ok}
}

func Lookup(ctx context.Context, root *jsonschema.Schema, path []string, value any, limits Limits) (Result, error) {
	w := newWalk(ctx, limits)
	var ns []*jsonschema.Schema
	amb := false
	var seen seenSet
	w.nodes(root, path, value, 0, &ns, &amb, &seen, false, false)
	if err := w.finish(); err != nil {
		return Result{}, err
	}
	if ns == nil {
		ns = []*jsonschema.Schema{}
	}
	return Result{Nodes: ns, Ambiguous: amb, Complete: true}, nil
}

func isSimpleJSONString(s string) bool {
	for i := range len(s) {
		c := s[i]
		if c < 0x20 || c == '"' || c == '\\' || c == '<' || c == '>' || c == '&' || c >= 0x80 {
			return false
		}
	}
	return true
}

type candEntry struct {
	key string
	val any
}

func Values(ctx context.Context, root *jsonschema.Schema, path []string, value any, limits Limits) ([]any, error) {
	w := newWalk(ctx, limits)
	var nodes []*jsonschema.Schema
	amb := false
	var seen seenSet
	w.nodes(root, path, value, 0, &nodes, &amb, &seen, false, false)
	if err := w.finish(); err != nil {
		return nil, err
	}

	allSimpleStr := true
	totalCands := 0
	for _, s := range nodes {
		if s.Enum != nil {
			totalCands += len(s.Enum.Values)
			if allSimpleStr {
				for _, v := range s.Enum.Values {
					if str, ok := v.(string); !ok || !isSimpleJSONString(str) {
						allSimpleStr = false
						break
					}
				}
			}
		}
		if s.Const != nil {
			totalCands++
			if allSimpleStr {
				if str, ok := (*s.Const).(string); !ok || !isSimpleJSONString(str) {
					allSimpleStr = false
				}
			}
		}
	}
	if totalCands == 0 {
		if err := w.finish(); err != nil {
			return nil, err
		}
		return []any{}, nil
	}

	if allSimpleStr {
		var strBuf [16]string
		strs := strBuf[:0]
		if totalCands > len(strBuf) {
			strs = make([]string, 0, totalCands)
		}
		for _, s := range nodes {
			if s.Enum != nil {
				for _, v := range s.Enum.Values {
					if !w.visit(0) {
						return nil, w.finish()
					}
					strs = append(strs, v.(string))
				}
			}
			if s.Const != nil {
				if !w.visit(0) {
					return nil, w.finish()
				}
				strs = append(strs, (*s.Const).(string))
			}
		}
		slices.Sort(strs)
		strs = slices.Compact(strs)
		if len(strs) > 1 && len(path) > 0 {
			w.enableCaches()
		}
		out := make([]any, 0, len(strs))
		for _, name := range strs {
			w.checkCache.clear()
			if w.checkPath(root, path, value, name, true, 0, false, false) {
				out = append(out, name)
			}
			if w.err != nil {
				return nil, w.finish()
			}
		}
		if err := w.finish(); err != nil {
			return nil, err
		}
		return out, nil
	}

	cands := make(map[string]any, totalCands)
	add := func(cand any) bool {
		if !w.visit(0) {
			return false
		}
		raw, err := json.Marshal(cand)
		if err != nil {
			w.err = err
			return false
		}
		cands[string(raw)] = cand
		return true
	}
	for _, s := range nodes {
		if s.Enum != nil {
			for _, v := range s.Enum.Values {
				if !add(v) {
					return nil, w.finish()
				}
			}
		}
		if s.Const != nil {
			if !add(*s.Const) {
				return nil, w.finish()
			}
		}
	}
	ordered := make([]candEntry, 0, len(cands))
	for k, v := range cands {
		ordered = append(ordered, candEntry{k, v})
	}
	slices.SortFunc(ordered, func(a, b candEntry) int { return strings.Compare(a.key, b.key) })
	if len(ordered) > 1 && len(path) > 0 {
		w.enableCaches()
	}
	out := make([]any, 0, len(ordered))
	for _, entry := range ordered {
		w.checkCache.clear()
		if w.checkPath(root, path, value, entry.val, true, 0, false, false) {
			out = append(out, entry.val)
		}
		if w.err != nil {
			return nil, w.finish()
		}
	}
	if err := w.finish(); err != nil {
		return nil, err
	}
	return out, nil
}

func AllowsKey(ctx context.Context, root *jsonschema.Schema, path []string, value any, limits Limits) (bool, error) {
	w := newWalk(ctx, limits)
	ok := w.checkPath(root, path, value, nil, false, 0, false, false)
	if err := w.finish(); err != nil {
		return false, err
	}
	return ok, nil
}

func Type(ctx context.Context, root *jsonschema.Schema, path []string, value any, limits Limits) (string, error) {
	w := newWalk(ctx, limits)
	mask, ok := w.types(root, path, value, 0, false, false)
	if err := w.finish(); err != nil {
		return "", err
	}
	if !ok {
		return "unspecified", nil
	}
	return typeMaskStrings[mask], nil
}

type shapeGroup struct {
	node *jsonschema.Schema
	mask uint64
}

func SelectShapes(ctx context.Context, branches []*jsonschema.Schema, value any, active []string, limits Limits) ([]*jsonschema.Schema, error) {
	w := newWalk(ctx, limits)
	out := make([]*jsonschema.Schema, 0, len(branches))
	if len(branches) <= 1 {
		for _, b := range branches {
			if w.shape(b, value, active, 0) {
				out = append(out, b)
			}
			if w.err != nil {
				return nil, w.finish()
			}
		}
		if err := w.finish(); err != nil {
			return nil, err
		}
		return out, nil
	}

	// Process branches in batches of up to 64 using uint64 bitmask pointer
	// grouping so shared $defs subtrees are traversed once across all branches.
	var scratchInit [64]shapeGroup
	w.shapeScratch = scratchInit[:0]
	for base := 0; base < len(branches); base += 64 {
		end := min(base+64, len(branches))
		batch := branches[base:end]
		mark := len(w.shapeScratch)
		for i, b := range batch {
			if b != nil {
				w.appendShapeGroup(mark, b, uint64(1)<<i)
			}
		}
		if len(w.shapeScratch) == mark {
			continue
		}
		alive := w.shapeGrouped(mark, len(w.shapeScratch), value, active, 0)
		w.shapeScratch = w.shapeScratch[:mark]
		if w.err != nil {
			return nil, w.finish()
		}
		for i, b := range batch {
			if alive&(uint64(1)<<i) != 0 {
				out = append(out, b)
			}
		}
	}
	if err := w.finish(); err != nil {
		return nil, err
	}
	return out, nil
}

func childObj(s *jsonschema.Schema, name string) *jsonschema.Schema {
	if c := s.Properties[name]; c != nil {
		return c
	}
	c, _ := s.AdditionalProperties.(*jsonschema.Schema)
	return c
}

func childArr(s *jsonschema.Schema, i int) *jsonschema.Schema {
	if i < 0 {
		return nil
	}
	if i < len(s.PrefixItems) {
		return s.PrefixItems[i]
	}
	if s.Items2020 != nil {
		return s.Items2020
	}
	switch items := s.Items.(type) {
	case *jsonschema.Schema:
		return items
	case []*jsonschema.Schema:
		if i < len(items) {
			return items[i]
		}
		if add, ok := s.AdditionalItems.(*jsonschema.Schema); ok {
			return add
		}
		if add, ok := s.AdditionalItems.(bool); ok {
			if add {
				return boolSchemaTrue
			}
			return boolSchemaFalse
		}
	}
	return nil
}

func child(s *jsonschema.Schema, name string, value any) *jsonschema.Schema {
	if _, ok := value.([]any); !ok {
		return childObj(s, name)
	}
	i, err := strconv.Atoi(name)
	if err != nil || i < 0 {
		return nil
	}
	return childArr(s, i)
}

func closedAddl(s *jsonschema.Schema) bool { a, ok := s.AdditionalProperties.(bool); return ok && !a }

func member(value any, name string) any {
	switch v := value.(type) {
	case map[string]any:
		return v[name]
	case []any:
		if i, err := strconv.Atoi(name); err == nil && i >= 0 && i < len(v) {
			return v[i]
		}
	}
	return nil
}

func (w *walk) compatible(s *jsonschema.Schema, path []string, value any, depth int) bool {
	if s == nil {
		return false
	}
	if !w.visit(depth) {
		return false
	}
	if w.compatCache != nil {
		if res, ok := w.compatCache[compatKey{s, len(path)}]; ok {
			return res
		}
	}
	res := w.compatibleUncached(s, path, value, depth)
	if w.err == nil && w.compatCache != nil {
		w.compatCache[compatKey{s, len(path)}] = res
	}
	return res
}

func fastRejectFiniteString(s *jsonschema.Schema, v any) bool {
	vs, ok := v.(string)
	if !ok {
		return false
	}
	if s.Const != nil {
		if cs, ok := (*s.Const).(string); ok && vs != cs {
			return true
		}
	}
	if s.Enum != nil && len(s.Enum.Values) > 0 {
		for _, ev := range s.Enum.Values {
			cs, ok := ev.(string)
			if !ok {
				return false
			}
			if vs == cs {
				return false
			}
		}
		return true
	}
	return false
}

func (w *walk) validatesSibling(s *jsonschema.Schema, value any) bool {
	if !w.visit(0) {
		return false
	}
	if fastRejectFiniteString(s, value) {
		return false
	}
	var memo *schemavalidate.Memo
	if w.compatCache != nil {
		switch value.(type) {
		case map[string]any, []any:
			if w.valMemo == nil {
				w.valMemo = schemavalidate.NewMemo()
			}
			memo = w.valMemo
		}
	}
	valid := schemavalidate.ValidMemo(s, value, memo)
	if err := w.ctx.Err(); err != nil {
		w.err = err
		return false
	}
	return valid
}

func (w *walk) compatibleUncached(s *jsonschema.Schema, path []string, value any, depth int) bool {
	if s.Bool != nil && !*s.Bool {
		return false
	}
	if obj, ok := value.(map[string]any); ok && len(s.Properties) > 0 {
		for name, v := range obj {
			if !w.visit(depth) {
				return false
			}
			if len(path) > 0 && name == path[0] {
				continue
			}
			if prop := s.Properties[name]; prop != nil && w.finite(prop, 0) && !w.validatesSibling(prop, v) {
				return false
			}
			if w.err != nil {
				return false
			}
		}
	}
	if s.Ref != nil && !w.compatible(s.Ref, path, value, depth+1) {
		return false
	}
	for _, c := range s.AllOf {
		if !w.compatible(c, path, value, depth+1) {
			return false
		}
	}
	if len(s.AnyOf) > 0 {
		matched := false
		for _, c := range s.AnyOf {
			if w.compatible(c, path, value, depth+1) {
				matched = true
				break
			}
			if w.err != nil {
				return false
			}
		}
		if !matched {
			return false
		}
	}
	if len(s.OneOf) > 0 {
		matched := false
		for _, c := range s.OneOf {
			if w.compatible(c, path, value, depth+1) {
				matched = true
				break
			}
			if w.err != nil {
				return false
			}
		}
		if !matched {
			return false
		}
	}
	return w.err == nil
}

func (w *walk) finite(s *jsonschema.Schema, depth int) bool {
	if s == nil {
		return false
	}
	if !w.visit(depth) {
		return false
	}
	if s.Const != nil || s.Enum != nil {
		return true
	}
	if s.Ref == nil && len(s.AllOf) == 0 && len(s.AnyOf) == 0 && len(s.OneOf) == 0 {
		return false
	}
	if w.finiteCache != nil {
		if res, ok := w.finiteCache[s]; ok {
			return res
		}
	}
	res := w.finite(s.Ref, depth+1)
	if !res && w.err == nil {
		for _, c := range s.AllOf {
			if w.finite(c, depth+1) {
				res = w.err == nil
				break
			}
			if w.err != nil {
				return false
			}
		}
		if !res {
			for _, c := range s.AnyOf {
				if w.finite(c, depth+1) {
					res = w.err == nil
					break
				}
				if w.err != nil {
					return false
				}
			}
		}
		if !res {
			for _, c := range s.OneOf {
				if w.finite(c, depth+1) {
					res = w.err == nil
					break
				}
				if w.err != nil {
					return false
				}
			}
		}
	}
	if w.err == nil && w.finiteCache != nil {
		w.finiteCache[s] = res
	}
	return res
}

func isSimpleRefWrapper(s *jsonschema.Schema) bool {
	return s.Ref != nil && len(s.Properties) == 0 && s.AdditionalProperties == nil &&
		s.Items2020 == nil && s.Items == nil && len(s.PrefixItems) == 0 &&
		len(s.AllOf) == 0 && len(s.AnyOf) == 0 && len(s.OneOf) == 0
}

func (w *walk) nodes(s *jsonschema.Schema, path []string, value any, depth int, out *[]*jsonschema.Schema, amb *bool, seen *seenSet, inUnion, isDirectBranch bool) {
	if !w.inspect(s, depth, true) {
		return
	}
	if inUnion && !isDirectBranch && !isSimpleRefWrapper(s) {
		if seen.checkAndAdd(compatKey{s, len(path)}) {
			return
		}
	}
	if len(path) == 0 {
		*out = append(*out, s)
	} else if c := child(s, path[0], value); c != nil {
		w.nodes(c, path[1:], member(value, path[0]), depth+1, out, amb, seen, inUnion, false)
		if w.err != nil {
			return
		}
	}
	if s.Ref != nil {
		w.nodes(s.Ref, path, value, depth+1, out, amb, seen, inUnion, false)
		if w.err != nil {
			return
		}
	}
	for _, c := range s.AllOf {
		w.nodes(c, path, value, depth+1, out, amb, seen, inUnion, false)
		if w.err != nil {
			return
		}
	}
	for g := range 2 {
		branches := s.AnyOf
		if g == 1 {
			branches = s.OneOf
		}
		if len(branches) == 0 {
			continue
		}
		var stackBuf [32]*jsonschema.Schema
		poss := stackBuf[:0]
		for _, c := range branches {
			if w.compatible(c, path, value, depth+1) {
				poss = append(poss, c)
			}
			if w.err != nil {
				return
			}
		}
		if len(poss) > 1 {
			*amb = true
		}
		nextUnion := inUnion || len(poss) > 1
		for i, c := range poss {
			if i > 0 && slices.Contains(poss[:i], c) {
				continue
			}
			w.nodes(c, path, value, depth+1, out, amb, seen, nextUnion, true)
			if w.err != nil {
				return
			}
		}
	}
}

func (w *walk) checkPath(s *jsonschema.Schema, path []string, value, cand any, hasCand bool, depth int, inUnion, isDirectBranch bool) bool {
	if !w.inspect(s, depth, true) {
		return false
	}
	cacheable := inUnion && !isDirectBranch && !isSimpleRefWrapper(s)
	if cacheable {
		if res, ok := w.checkCache.get(compatKey{s, len(path)}); ok {
			return res
		}
	}
	res := w.checkPathUncached(s, path, value, cand, hasCand, depth, inUnion)
	if w.err == nil && cacheable {
		w.checkCache.set(compatKey{s, len(path)}, res)
	}
	return res
}

func (w *walk) checkPathUncached(s *jsonschema.Schema, path []string, value, cand any, hasCand bool, depth int, inUnion bool) bool {
	if hasCand {
		if len(path) == 0 {
			return w.validates(s, cand)
		}
		if !w.compatible(s, path, value, depth) {
			return false
		}
	} else if s.Bool != nil && !*s.Bool {
		return false
	}
	if len(path) > 0 {
		if c := child(s, path[0], value); c != nil {
			if !w.checkPath(c, path[1:], member(value, path[0]), cand, hasCand, depth+1, inUnion, false) {
				return false
			}
		} else if _, isArr := value.([]any); !isArr && closedAddl(s) {
			return false
		}
	}
	if s.Ref != nil && !w.checkPath(s.Ref, path, value, cand, hasCand, depth+1, inUnion, false) {
		return false
	}
	for _, c := range s.AllOf {
		if !w.checkPath(c, path, value, cand, hasCand, depth+1, inUnion, false) {
			return false
		}
	}
	if len(s.AnyOf) > 0 {
		nextUnion := inUnion || len(s.AnyOf) > 1
		matched := false
		for i, c := range s.AnyOf {
			if i > 0 && slices.Contains(s.AnyOf[:i], c) {
				continue
			}
			ok := false
			if hasCand {
				ok = w.checkPath(c, path, value, cand, hasCand, depth+1, nextUnion, true)
			} else {
				ok = w.compatible(c, path, value, depth+1) && w.checkPath(c, path, value, cand, hasCand, depth+1, nextUnion, true)
			}
			if w.err != nil {
				return false
			}
			if ok {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	if len(s.OneOf) > 0 {
		nextUnion := inUnion || len(s.OneOf) > 1
		matches := 0
		var resBuf [32]bool
		var resSlice []bool
		if len(s.OneOf) <= len(resBuf) {
			resSlice = resBuf[:len(s.OneOf)]
		} else {
			resSlice = make([]bool, len(s.OneOf))
		}
		for i, c := range s.OneOf {
			ok, cached := false, false
			for j := range i {
				if s.OneOf[j] == c {
					ok, cached = resSlice[j], true
					break
				}
			}
			if !cached {
				if hasCand {
					ok = w.checkPath(c, path, value, cand, hasCand, depth+1, nextUnion, true)
				} else {
					ok = w.compatible(c, path, value, depth+1) && w.checkPath(c, path, value, cand, hasCand, depth+1, nextUnion, true)
				}
				if w.err != nil {
					return false
				}
			}
			resSlice[i] = ok
			if ok {
				matches++
				if !hasCand {
					break
				}
			}
		}
		if matches == 0 || (hasCand && matches != 1) {
			return false
		}
	}
	return w.err == nil
}

func typesToMask(t *jsonschema.Types) uint8 {
	raw := int(*t)
	var allowed uint8
	for i, bit := range jsTypeBit {
		if raw&bit != 0 {
			allowed |= typeBits[i]
		}
	}
	return allowed
}

func (w *walk) types(s *jsonschema.Schema, path []string, value any, depth int, inUnion, isDirectBranch bool) (uint8, bool) {
	if !w.inspect(s, depth, true) {
		return 0, false
	}
	cacheable := inUnion && !isDirectBranch && !isSimpleRefWrapper(s)
	if cacheable {
		if mask, ok, hit := w.typesCache.get(compatKey{s, len(path)}); hit {
			return mask, ok
		}
	}
	mask, ok := w.typesUncached(s, path, value, depth, inUnion)
	if w.err == nil && cacheable {
		w.typesCache.set(compatKey{s, len(path)}, mask, ok)
	}
	return mask, ok
}

func (w *walk) typesUncached(s *jsonschema.Schema, path []string, value any, depth int, inUnion bool) (uint8, bool) {
	if s.Bool != nil && !*s.Bool {
		return 0, true
	}
	res := allTypes
	if len(path) == 0 {
		if s.Types != nil {
			res &= typesToMask(s.Types)
		}
	} else if c := child(s, path[0], value); c != nil {
		if other, ok := w.types(c, path[1:], member(value, path[0]), depth+1, inUnion, false); ok {
			res &= other
		}
		if w.err != nil {
			return 0, false
		}
	} else if _, isArr := value.([]any); !isArr && closedAddl(s) {
		return 0, true
	}
	if s.Ref != nil {
		if other, ok := w.types(s.Ref, path, value, depth+1, inUnion, false); ok {
			res &= other
		}
		if w.err != nil {
			return 0, false
		}
	}
	for _, c := range s.AllOf {
		if other, ok := w.types(c, path, value, depth+1, inUnion, false); ok {
			res &= other
		}
		if w.err != nil {
			return 0, false
		}
	}
	for g := range 2 {
		branches := s.AnyOf
		if g == 1 {
			branches = s.OneOf
		}
		if len(branches) == 0 {
			continue
		}
		nextUnion := inUnion || len(branches) > 1
		var union uint8
		for i, c := range branches {
			if i > 0 && slices.Contains(branches[:i], c) {
				continue
			}
			if w.compatible(c, path, value, depth+1) {
				if other, ok := w.types(c, path, value, depth+1, nextUnion, true); ok {
					union |= other
				}
			}
			if w.err != nil {
				return 0, false
			}
		}
		res &= union
	}
	return res, true
}

func (w *walk) shape(s *jsonschema.Schema, value any, active []string, depth int) bool {
	if !w.inspect(s, depth, false) {
		return false
	}
	if s.Bool != nil && !*s.Bool {
		return false
	}
	switch v := value.(type) {
	case map[string]any:
		if len(s.Properties) > 0 || s.AdditionalProperties != nil {
			for name, cv := range v {
				if !w.visit(depth) {
					return false
				}
				var ca []string
				if len(active) > 0 && name == active[0] {
					if len(active) == 1 {
						continue
					}
					ca = active[1:]
				}
				if c := childObj(s, name); c != nil {
					switch cv.(type) {
					case map[string]any, []any:
						if !w.shape(c, cv, ca, depth+1) {
							return false
						}
					default:
						if c.Bool != nil && !*c.Bool {
							return false
						}
					}
				} else if closedAddl(s) {
					return false
				}
			}
		}
	case []any:
		if len(s.PrefixItems) > 0 || s.Items2020 != nil || s.Items != nil {
			for i, cv := range v {
				if !w.visit(depth) {
					return false
				}
				var ca []string
				if len(active) > 0 && smallItoa(i) == active[0] {
					if len(active) == 1 {
						continue
					}
					ca = active[1:]
				}
				if c := childArr(s, i); c != nil {
					switch cv.(type) {
					case map[string]any, []any:
						if !w.shape(c, cv, ca, depth+1) {
							return false
						}
					default:
						if c.Bool != nil && !*c.Bool {
							return false
						}
					}
				}
			}
		}
	}
	if s.Ref != nil && !w.shape(s.Ref, value, active, depth+1) {
		return false
	}
	for _, c := range s.AllOf {
		if !w.shape(c, value, active, depth+1) {
			return false
		}
	}
	if len(s.AnyOf) > 0 {
		matched := false
		for _, c := range s.AnyOf {
			if w.shape(c, value, active, depth+1) {
				matched = true
				break
			}
			if w.err != nil {
				return false
			}
		}
		if !matched {
			return false
		}
	}
	if len(s.OneOf) > 0 {
		matched := false
		for _, c := range s.OneOf {
			if w.shape(c, value, active, depth+1) {
				matched = true
				break
			}
			if w.err != nil {
				return false
			}
		}
		if !matched {
			return false
		}
	}
	return w.err == nil
}

func (w *walk) appendShapeGroup(mark int, node *jsonschema.Schema, mask uint64) {
	for i := mark; i < len(w.shapeScratch); i++ {
		if w.shapeScratch[i].node == node {
			w.shapeScratch[i].mask |= mask
			return
		}
	}
	w.shapeScratch = append(w.shapeScratch, shapeGroup{node: node, mask: mask})
}

// shapeGrouped evaluates up to 64 schema branches simultaneously in a single
// pass over value, merging branches that share identical *jsonschema.Schema
// pointers so shared $defs subtrees are visited once rather than N times.
// Groups for this call live in w.shapeScratch[start:end] to avoid recursive
// heap allocations.
func (w *walk) shapeGrouped(start, end int, value any, active []string, depth int) uint64 {
	if end-start == 1 {
		g := w.shapeScratch[start]
		if g.mask == 0 || g.node == nil {
			return 0
		}
		if w.shape(g.node, value, active, depth) {
			return g.mask
		}
		return 0
	}

	var alive uint64
	for i := start; i < end; i++ {
		g := w.shapeScratch[i]
		if g.mask == 0 || g.node == nil {
			continue
		}
		if !w.inspect(g.node, depth, false) {
			return 0
		}
		if g.node.Bool != nil && !*g.node.Bool {
			continue
		}
		alive |= g.mask
	}
	if alive == 0 {
		return 0
	}

	switch v := value.(type) {
	case map[string]any:
		hasObj := false
		for i := start; i < end; i++ {
			g := w.shapeScratch[i]
			if g.mask&alive != 0 && (len(g.node.Properties) > 0 || g.node.AdditionalProperties != nil) {
				hasObj = true
				break
			}
		}
		if !hasObj {
			break
		}
		for name, cv := range v {
			if !w.visit(depth) {
				return 0
			}
			var ca []string
			if len(active) > 0 && name == active[0] {
				if len(active) == 1 {
					continue
				}
				ca = active[1:]
			}
			_, isObj := cv.(map[string]any)
			_, isArr := cv.([]any)
			recurse := isObj || isArr

			mark := len(w.shapeScratch)
			var covered uint64
			for i := start; i < end; i++ {
				g := w.shapeScratch[i]
				m := g.mask & alive
				if m == 0 {
					continue
				}
				if c := childObj(g.node, name); c != nil {
					if recurse {
						w.appendShapeGroup(mark, c, m)
						covered |= m
					} else if c.Bool != nil && !*c.Bool {
						alive &^= m
					}
				} else if closedAddl(g.node) {
					alive &^= m
				}
			}
			if alive == 0 {
				w.shapeScratch = w.shapeScratch[:mark]
				return 0
			}
			if len(w.shapeScratch) > mark {
				survived := w.shapeGrouped(mark, len(w.shapeScratch), cv, ca, depth+1)
				w.shapeScratch = w.shapeScratch[:mark]
				if w.err != nil {
					return 0
				}
				alive = (alive &^ covered) | (survived & covered)
				if alive == 0 {
					return 0
				}
			}
		}

	case []any:
		// Fast path when every live group uses uniform Items2020 (common in K8s arrays).
		hasArr := false
		uniform := true
		itemMark := len(w.shapeScratch)
		for i := start; i < end; i++ {
			g := w.shapeScratch[i]
			m := g.mask & alive
			if m == 0 {
				continue
			}
			if len(g.node.PrefixItems) != 0 || g.node.Items != nil {
				hasArr = true
				uniform = false
				break
			}
			if g.node.Items2020 != nil {
				hasArr = true
				w.appendShapeGroup(itemMark, g.node.Items2020, m)
			}
		}
		itemEnd := len(w.shapeScratch)
		if !hasArr {
			w.shapeScratch = w.shapeScratch[:itemMark]
			break
		}
		if uniform {
			for i, cv := range v {
				if !w.visit(depth) {
					w.shapeScratch = w.shapeScratch[:itemMark]
					return 0
				}
				var ca []string
				if len(active) > 0 && smallItoa(i) == active[0] {
					if len(active) == 1 {
						continue
					}
					ca = active[1:]
				}
				switch cv.(type) {
				case map[string]any, []any:
					if itemEnd == itemMark {
						continue
					}
					liveMark := len(w.shapeScratch)
					var covered uint64
					for j := itemMark; j < itemEnd; j++ {
						ig := w.shapeScratch[j]
						if m := ig.mask & alive; m != 0 {
							w.shapeScratch = append(w.shapeScratch, shapeGroup{node: ig.node, mask: m})
							covered |= m
						}
					}
					if len(w.shapeScratch) > liveMark {
						survived := w.shapeGrouped(liveMark, len(w.shapeScratch), cv, ca, depth+1)
						w.shapeScratch = w.shapeScratch[:liveMark]
						if w.err != nil {
							w.shapeScratch = w.shapeScratch[:itemMark]
							return 0
						}
						alive = (alive &^ covered) | (survived & covered)
						if alive == 0 {
							w.shapeScratch = w.shapeScratch[:itemMark]
							return 0
						}
					}
				default:
					for j := itemMark; j < itemEnd; j++ {
						ig := w.shapeScratch[j]
						if m := ig.mask & alive; m != 0 && ig.node.Bool != nil && !*ig.node.Bool {
							alive &^= m
						}
					}
					if alive == 0 {
						w.shapeScratch = w.shapeScratch[:itemMark]
						return 0
					}
				}
			}
			w.shapeScratch = w.shapeScratch[:itemMark]
		} else {
			w.shapeScratch = w.shapeScratch[:itemMark]
			for i, cv := range v {
				if !w.visit(depth) {
					return 0
				}
				var ca []string
				if len(active) > 0 && smallItoa(i) == active[0] {
					if len(active) == 1 {
						continue
					}
					ca = active[1:]
				}
				_, isObj := cv.(map[string]any)
				_, isArr := cv.([]any)
				recurse := isObj || isArr

				mark := len(w.shapeScratch)
				var covered uint64
				for j := start; j < end; j++ {
					g := w.shapeScratch[j]
					m := g.mask & alive
					if m == 0 {
						continue
					}
					if c := childArr(g.node, i); c != nil {
						if recurse {
							w.appendShapeGroup(mark, c, m)
							covered |= m
						} else if c.Bool != nil && !*c.Bool {
							alive &^= m
						}
					}
				}
				if alive == 0 {
					w.shapeScratch = w.shapeScratch[:mark]
					return 0
				}
				if len(w.shapeScratch) > mark {
					survived := w.shapeGrouped(mark, len(w.shapeScratch), cv, ca, depth+1)
					w.shapeScratch = w.shapeScratch[:mark]
					if w.err != nil {
						return 0
					}
					alive = (alive &^ covered) | (survived & covered)
					if alive == 0 {
						return 0
					}
				}
			}
		}
	}

	// Follow Ref merged by target pointer across surviving groups.
	refMark := len(w.shapeScratch)
	var refCovered uint64
	for i := start; i < end; i++ {
		g := w.shapeScratch[i]
		if m := g.mask & alive; m != 0 && g.node.Ref != nil {
			w.appendShapeGroup(refMark, g.node.Ref, m)
			refCovered |= m
		}
	}
	if len(w.shapeScratch) > refMark {
		survived := w.shapeGrouped(refMark, len(w.shapeScratch), value, active, depth+1)
		w.shapeScratch = w.shapeScratch[:refMark]
		if w.err != nil {
			return 0
		}
		alive = (alive &^ refCovered) | (survived & refCovered)
		if alive == 0 {
			return 0
		}
	}

	// Follow AllOf position-by-position, merging identical pointers across groups.
	for k := 0; ; k++ {
		allMark := len(w.shapeScratch)
		var allCovered uint64
		for i := start; i < end; i++ {
			g := w.shapeScratch[i]
			if m := g.mask & alive; m != 0 && k < len(g.node.AllOf) {
				w.appendShapeGroup(allMark, g.node.AllOf[k], m)
				allCovered |= m
			}
		}
		if len(w.shapeScratch) == allMark {
			break
		}
		survived := w.shapeGrouped(allMark, len(w.shapeScratch), value, active, depth+1)
		w.shapeScratch = w.shapeScratch[:allMark]
		if w.err != nil {
			return 0
		}
		alive = (alive &^ allCovered) | (survived & allCovered)
		if alive == 0 {
			return 0
		}
	}

	// Evaluate AnyOf / OneOf once per unique surviving group node.
	for i := start; i < end; i++ {
		g := w.shapeScratch[i]
		m := g.mask & alive
		if m == 0 {
			continue
		}
		if len(g.node.AnyOf) > 0 {
			matched := false
			for _, c := range g.node.AnyOf {
				if w.shape(c, value, active, depth+1) {
					matched = true
					break
				}
				if w.err != nil {
					return 0
				}
			}
			if !matched {
				alive &^= m
				if alive == 0 {
					return 0
				}
				continue
			}
		}
		if len(g.node.OneOf) > 0 {
			matched := false
			for _, c := range g.node.OneOf {
				if w.shape(c, value, active, depth+1) {
					matched = true
					break
				}
				if w.err != nil {
					return 0
				}
			}
			if !matched {
				alive &^= m
				if alive == 0 {
					return 0
				}
			}
		}
	}

	if w.err != nil {
		return 0
	}
	return alive
}
