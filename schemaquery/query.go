// Package schemaquery provides bounded editor queries over compiled jsonschema/v6 graphs.
package schemaquery

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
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
	walk struct {
		ctx              context.Context
		remaining, depth int
	}
	walkErr struct{ err error }
)

var (
	ErrBudget      = errors.New("schemaquery: query budget exhausted")
	ErrUnsupported = errors.New("schemaquery: unsupported path-dependent schema")
	typeNames      = [...]string{"array", "boolean", "integer", "null", "number", "object", "string"}
	typeBits       = map[string]uint8{"array": 1 << 0, "boolean": 1 << 1, "integer": 1 << 2, "null": 1 << 3, "number": 1<<4 | 1<<2, "object": 1 << 5, "string": 1 << 6}
)

const allTypes uint8 = (1 << 7) - 1

func runWalk[T any](ctx context.Context, lim Limits, fn func(*walk) T) (out T, err error) {
	if lim.Work == 0 {
		lim.Work = 100000
	}
	if lim.Depth == 0 {
		lim.Depth = 256
	}
	w := &walk{ctx, lim.Work, lim.Depth}
	defer func() {
		if r := recover(); r != nil {
			if we, ok := r.(walkErr); ok {
				err = we.err
			} else {
				panic(r)
			}
		} else {
			err = w.ctx.Err()
		}
		if err != nil {
			var zero T
			out = zero
		}
	}()
	return fn(w), nil
}
func (w *walk) visit(depth int) {
	if err := w.ctx.Err(); err != nil {
		panic(walkErr{err})
	}
	if w.remaining <= 0 || depth > w.depth {
		panic(walkErr{ErrBudget})
	}
	w.remaining--
}
func (w *walk) inspect(s *jsonschema.Schema, depth int, rejectNot bool) bool {
	if s == nil {
		return false
	}
	if w.visit(depth); (rejectNot && s.Not != nil) || s.DynamicRef != nil || s.RecursiveRef != nil || s.If != nil || s.Then != nil || s.Else != nil || len(s.PatternProperties) > 0 || len(s.Dependencies) > 0 || len(s.DependentSchemas) > 0 || s.PropertyNames != nil || s.UnevaluatedProperties != nil || s.UnevaluatedItems != nil {
		panic(walkErr{ErrUnsupported})
	}
	return true
}
func (w *walk) validates(s *jsonschema.Schema, value any) bool {
	w.visit(0)
	valid := s.Validate(value) == nil
	if err := w.ctx.Err(); err != nil {
		panic(walkErr{err})
	}
	return valid
}
func (w *walk) combinators(s *jsonschema.Schema, exactOneOf bool, conj, alt func(*jsonschema.Schema) bool) bool {
	if alt == nil {
		alt = conj
	}
	if (s.Ref != nil && !conj(s.Ref)) || slices.ContainsFunc(s.AllOf, func(c *jsonschema.Schema) bool { return !conj(c) }) {
		return false
	}
	for i, group := range [][]*jsonschema.Schema{s.AnyOf, s.OneOf} {
		if len(group) == 0 {
			continue
		}
		matches := 0
		for _, c := range group {
			if alt(c) {
				if matches++; !exactOneOf || i == 0 {
					break
				}
			}
		}
		if matches == 0 || (exactOneOf && i == 1 && matches != 1) {
			return false
		}
	}
	return true
}
func Lookup(ctx context.Context, root *jsonschema.Schema, path []string, value any, limits Limits) (Result, error) {
	return runWalk(ctx, limits, func(w *walk) Result { ns, amb := w.nodes(root, path, value, 0); return Result{ns, amb, true} })
}
func Values(ctx context.Context, root *jsonschema.Schema, path []string, value any, limits Limits) ([]any, error) {
	return runWalk(ctx, limits, func(w *walk) []any {
		nodes, _ := w.nodes(root, path, value, 0)
		cands, out := map[string]any{}, []any{}
		add := func(cand any) {
			w.visit(0)
			if raw, err := json.Marshal(cand); err != nil {
				panic(walkErr{err})
			} else {
				cands[string(raw)] = cand
			}
		}
		for _, s := range nodes {
			if s.Enum != nil {
				for _, v := range s.Enum.Values {
					add(v)
				}
			}
			if s.Const != nil {
				add(*s.Const)
			}
		}
		for _, name := range slices.Sorted(maps.Keys(cands)) {
			if w.checkPath(root, path, value, cands[name], true, 0) {
				out = append(out, cands[name])
			}
		}
		return out
	})
}
func AllowsKey(ctx context.Context, root *jsonschema.Schema, path []string, value any, limits Limits) (bool, error) {
	return runWalk(ctx, limits, func(w *walk) bool { return w.checkPath(root, path, value, nil, false, 0) })
}
func Type(ctx context.Context, root *jsonschema.Schema, path []string, value any, limits Limits) (string, error) {
	return runWalk(ctx, limits, func(w *walk) string {
		mask, ok := w.types(root, path, value, 0)
		if !ok || mask == allTypes {
			return "unspecified"
		}
		if mask == 0 {
			return "never"
		}
		var names []string
		for i, name := range typeNames {
			if bit := uint8(1) << i; mask&bit != 0 && (bit != 1<<2 || mask&(1<<4) == 0) {
				names = append(names, name)
			}
		}
		return strings.Join(names, " | ")
	})
}
func SelectShapes(ctx context.Context, branches []*jsonschema.Schema, value any, active []string, limits Limits) ([]*jsonschema.Schema, error) {
	return runWalk(ctx, limits, func(w *walk) []*jsonschema.Schema {
		out := []*jsonschema.Schema{}
		for _, b := range branches {
			if w.shape(b, value, active, 0) {
				out = append(out, b)
			}
		}
		return out
	})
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
	if w.visit(depth); s.Bool != nil && !*s.Bool {
		return false
	}
	if obj, ok := value.(map[string]any); ok {
		for name, v := range obj {
			if w.visit(depth); (len(path) == 0 || name != path[0]) && s.Properties[name] != nil && w.finite(s.Properties[name], 0) && !w.validates(s.Properties[name], v) {
				return false
			}
		}
	}
	return w.combinators(s, false, func(c *jsonschema.Schema) bool { return w.compatible(c, path, value, depth+1) }, nil)
}
func (w *walk) finite(s *jsonschema.Schema, depth int) bool {
	if s == nil {
		return false
	}
	if w.visit(depth); s.Const != nil || s.Enum != nil || w.finite(s.Ref, depth+1) {
		return true
	}
	sub := func(c *jsonschema.Schema) bool { return w.finite(c, depth+1) }
	return slices.ContainsFunc(s.AllOf, sub) || slices.ContainsFunc(s.AnyOf, sub) || slices.ContainsFunc(s.OneOf, sub)
}
func (w *walk) walkGroups(s *jsonschema.Schema, path []string, value any, depth int, onConj func(*jsonschema.Schema), onAlt func([]*jsonschema.Schema)) {
	if s.Ref != nil {
		onConj(s.Ref)
	}
	for _, c := range s.AllOf {
		onConj(c)
	}
	for _, branches := range [][]*jsonschema.Schema{s.AnyOf, s.OneOf} {
		if len(branches) == 0 {
			continue
		}
		var poss []*jsonschema.Schema
		for _, c := range branches {
			if w.compatible(c, path, value, depth+1) {
				poss = append(poss, c)
			}
		}
		onAlt(poss)
	}
}
func (w *walk) nodes(s *jsonschema.Schema, path []string, value any, depth int) ([]*jsonschema.Schema, bool) {
	if !w.inspect(s, depth, true) {
		return nil, false
	}
	out, amb := []*jsonschema.Schema{}, false
	add := func(sub *jsonschema.Schema, p []string, v any) {
		ns, a := w.nodes(sub, p, v, depth+1)
		out, amb = append(out, ns...), amb || a
	}
	if len(path) == 0 {
		out = append(out, s)
	} else if c := child(s, path[0], value); c != nil {
		add(c, path[1:], member(value, path[0]))
	}
	w.walkGroups(s, path, value, depth, func(c *jsonschema.Schema) { add(c, path, value) }, func(poss []*jsonschema.Schema) {
		amb = amb || len(poss) > 1
		for _, c := range poss {
			add(c, path, value)
		}
	})
	return out, amb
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
	conj := func(c *jsonschema.Schema) bool { return w.checkPath(c, path, value, cand, hasCand, depth+1) }
	if hasCand {
		return w.combinators(s, true, conj, nil)
	}
	return w.combinators(s, false, conj, func(c *jsonschema.Schema) bool { return w.compatible(c, path, value, depth+1) && conj(c) })
}
func (w *walk) types(s *jsonschema.Schema, path []string, value any, depth int) (uint8, bool) {
	if !w.inspect(s, depth, true) {
		return 0, false
	}
	if s.Bool != nil && !*s.Bool {
		return 0, true
	}
	res := allTypes
	intersect := func(sub *jsonschema.Schema, p []string, v any) {
		if other, ok := w.types(sub, p, v, depth+1); ok {
			res &= other
		}
	}
	if len(path) == 0 {
		if s.Types != nil {
			var allowed uint8
			for _, name := range s.Types.ToStrings() {
				allowed |= typeBits[name]
			}
			res &= allowed
		}
	} else if c := child(s, path[0], value); c != nil {
		intersect(c, path[1:], member(value, path[0]))
	} else if closedAddl(s) {
		return 0, true
	}
	w.walkGroups(s, path, value, depth, func(c *jsonschema.Schema) { intersect(c, path, value) }, func(poss []*jsonschema.Schema) {
		var union uint8
		for _, c := range poss {
			if other, ok := w.types(c, path, value, depth+1); ok {
				union |= other
			}
		}
		res &= union
	})
	return res, true
}
func (w *walk) shape(s *jsonschema.Schema, value any, active []string, depth int) bool {
	if !w.inspect(s, depth, false) {
		return false
	}
	visit := func(name string, cv any) bool {
		w.visit(depth)
		var ca []string
		if len(active) > 0 && name == active[0] {
			if len(active) == 1 {
				return true
			}
			ca = active[1:]
		}
		if c := child(s, name, value); c != nil {
			switch cv.(type) {
			case map[string]any, []any:
				return w.shape(c, cv, ca, depth+1)
			}
			return true
		}
		return !closedAddl(s)
	}
	switch v := value.(type) {
	case map[string]any:
		for name, c := range v {
			if !visit(name, c) {
				return false
			}
		}
	case []any:
		for i, c := range v {
			if !visit(strconv.Itoa(i), c) {
				return false
			}
		}
	}
	return w.combinators(s, false, func(c *jsonschema.Schema) bool { return w.shape(c, value, active, depth+1) }, nil)
}
