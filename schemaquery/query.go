// Package schemaquery provides bounded editor queries over compiled jsonschema/v6 graphs.
package schemaquery

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"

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
	walk struct {
		ctx              context.Context
		remaining, depth int
		err              error
		compatCache      map[compatKey]bool
	}
)

var (
	ErrBudget        = errors.New("schemaquery: query budget exhausted")
	ErrUnsupported   = errors.New("schemaquery: unsupported path-dependent schema")
	typeNames        = [...]string{"array", "boolean", "integer", "null", "number", "object", "string"}
	typeBits         = [...]uint8{1 << 0, 1 << 1, 1 << 2, 1 << 3, 1<<4 | 1<<2, 1 << 5, 1 << 6}
	jsTypeBit        [7]int
	typeMaskStrings  [128]string
	allTypes         uint8 = (1 << 7) - 1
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

func (w *walk) inspect(s *jsonschema.Schema, depth int, rejectNot bool) bool {
	if s == nil {
		return false
	}
	if !w.visit(depth) {
		return false
	}
	if (rejectNot && s.Not != nil) || s.DynamicRef != nil || s.RecursiveRef != nil || s.If != nil || s.Then != nil || s.Else != nil || len(s.PatternProperties) > 0 || len(s.Dependencies) > 0 || len(s.DependentSchemas) > 0 || s.PropertyNames != nil || s.UnevaluatedProperties != nil || s.UnevaluatedItems != nil {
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

func Lookup(ctx context.Context, root *jsonschema.Schema, path []string, value any, limits Limits) (Result, error) {
	w := newWalk(ctx, limits)
	var ns []*jsonschema.Schema
	amb := false
	w.nodes(root, path, value, 0, &ns, &amb)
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
	w.nodes(root, path, value, 0, &nodes, &amb)
	if err := w.finish(); err != nil {
		return nil, err
	}

	// Fast path when all enum/const candidates are simple ASCII strings (common in K8s CRDs).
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
			w.compatCache = make(map[compatKey]bool, 8)
		}
		out := make([]any, 0, len(strs))
		for _, name := range strs {
			if w.checkPath(root, path, value, name, true, 0) {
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
		w.compatCache = make(map[compatKey]bool, 8)
	}
	out := make([]any, 0, len(ordered))
	for _, entry := range ordered {
		if w.checkPath(root, path, value, entry.val, true, 0) {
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
	ok := w.checkPath(root, path, value, nil, false, 0)
	if err := w.finish(); err != nil {
		return false, err
	}
	return ok, nil
}

func Type(ctx context.Context, root *jsonschema.Schema, path []string, value any, limits Limits) (string, error) {
	w := newWalk(ctx, limits)
	mask, ok := w.types(root, path, value, 0)
	if err := w.finish(); err != nil {
		return "", err
	}
	if !ok {
		return "unspecified", nil
	}
	return typeMaskStrings[mask], nil
}

func SelectShapes(ctx context.Context, branches []*jsonschema.Schema, value any, active []string, limits Limits) ([]*jsonschema.Schema, error) {
	w := newWalk(ctx, limits)
	out := make([]*jsonschema.Schema, 0, len(branches))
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

func child(s *jsonschema.Schema, name string, value any) *jsonschema.Schema {
	if _, ok := value.([]any); !ok {
		if c := s.Properties[name]; c != nil {
			return c
		}
		c, _ := s.AdditionalProperties.(*jsonschema.Schema)
		return c
	}
	i, err := strconv.Atoi(name)
	if err != nil || i < 0 {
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
			return &jsonschema.Schema{Bool: &add}
		}
	}
	return nil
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
	if fastRejectFiniteString(s, value) {
		w.visit(0)
		return false
	}
	return w.validates(s, value)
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
	if s.Const != nil || s.Enum != nil || w.finite(s.Ref, depth+1) {
		return w.err == nil
	}
	for _, c := range s.AllOf {
		if w.finite(c, depth+1) {
			return w.err == nil
		}
		if w.err != nil {
			return false
		}
	}
	for _, c := range s.AnyOf {
		if w.finite(c, depth+1) {
			return w.err == nil
		}
		if w.err != nil {
			return false
		}
	}
	for _, c := range s.OneOf {
		if w.finite(c, depth+1) {
			return w.err == nil
		}
		if w.err != nil {
			return false
		}
	}
	return false
}

func (w *walk) nodes(s *jsonschema.Schema, path []string, value any, depth int, out *[]*jsonschema.Schema, amb *bool) {
	if !w.inspect(s, depth, true) {
		return
	}
	if len(path) == 0 {
		*out = append(*out, s)
	} else if c := child(s, path[0], value); c != nil {
		w.nodes(c, path[1:], member(value, path[0]), depth+1, out, amb)
		if w.err != nil {
			return
		}
	}
	if s.Ref != nil {
		w.nodes(s.Ref, path, value, depth+1, out, amb)
		if w.err != nil {
			return
		}
	}
	for _, c := range s.AllOf {
		w.nodes(c, path, value, depth+1, out, amb)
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
		var stackBuf [8]*jsonschema.Schema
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
		for _, c := range poss {
			w.nodes(c, path, value, depth+1, out, amb)
			if w.err != nil {
				return
			}
		}
	}
}

func (w *walk) checkPath(s *jsonschema.Schema, path []string, value, cand any, hasCand bool, depth int) bool {
	if !w.inspect(s, depth, true) {
		return false
	}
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
			if !w.checkPath(c, path[1:], member(value, path[0]), cand, hasCand, depth+1) {
				return false
			}
		} else if closedAddl(s) {
			return false
		}
	}
	if s.Ref != nil && !w.checkPath(s.Ref, path, value, cand, hasCand, depth+1) {
		return false
	}
	for _, c := range s.AllOf {
		if !w.checkPath(c, path, value, cand, hasCand, depth+1) {
			return false
		}
	}
	if len(s.AnyOf) > 0 {
		matched := false
		for _, c := range s.AnyOf {
			ok := false
			if hasCand {
				ok = w.checkPath(c, path, value, cand, hasCand, depth+1)
			} else {
				ok = w.compatible(c, path, value, depth+1) && w.checkPath(c, path, value, cand, hasCand, depth+1)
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
		matches := 0
		for _, c := range s.OneOf {
			ok := false
			if hasCand {
				ok = w.checkPath(c, path, value, cand, hasCand, depth+1)
			} else {
				ok = w.compatible(c, path, value, depth+1) && w.checkPath(c, path, value, cand, hasCand, depth+1)
			}
			if w.err != nil {
				return false
			}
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

func (w *walk) types(s *jsonschema.Schema, path []string, value any, depth int) (uint8, bool) {
	if !w.inspect(s, depth, true) {
		return 0, false
	}
	if s.Bool != nil && !*s.Bool {
		return 0, true
	}
	res := allTypes
	if len(path) == 0 {
		if s.Types != nil {
			res &= typesToMask(s.Types)
		}
	} else if c := child(s, path[0], value); c != nil {
		if other, ok := w.types(c, path[1:], member(value, path[0]), depth+1); ok {
			res &= other
		}
		if w.err != nil {
			return 0, false
		}
	} else if closedAddl(s) {
		return 0, true
	}
	if s.Ref != nil {
		if other, ok := w.types(s.Ref, path, value, depth+1); ok {
			res &= other
		}
		if w.err != nil {
			return 0, false
		}
	}
	for _, c := range s.AllOf {
		if other, ok := w.types(c, path, value, depth+1); ok {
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
		var union uint8
		for _, c := range branches {
			if w.compatible(c, path, value, depth+1) {
				if other, ok := w.types(c, path, value, depth+1); ok {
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
	switch v := value.(type) {
	case map[string]any:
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
			if c := child(s, name, value); c != nil {
				switch cv.(type) {
				case map[string]any, []any:
					if !w.shape(c, cv, ca, depth+1) {
						return false
					}
				}
			} else if closedAddl(s) {
				return false
			}
		}
	case []any:
		for i, cv := range v {
			if !w.visit(depth) {
				return false
			}
			name := strconv.Itoa(i)
			var ca []string
			if len(active) > 0 && name == active[0] {
				if len(active) == 1 {
					continue
				}
				ca = active[1:]
			}
			if c := child(s, name, value); c != nil {
				switch cv.(type) {
				case map[string]any, []any:
					if !w.shape(c, cv, ca, depth+1) {
						return false
					}
				}
			} else if closedAddl(s) {
				return false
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
