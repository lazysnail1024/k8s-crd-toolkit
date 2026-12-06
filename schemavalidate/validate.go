// Package schemavalidate provides zero-allocation fast boolean JSON Schema
// validation and cross-branch subtree memoization over compiled jsonschema/v6
// graphs, falling back to (*jsonschema.Schema).Validate for structured errors
// or unsupported keywords.
package schemavalidate

import (
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"reflect"
	"strconv"
	"unicode/utf8"

	jsonschema "github.com/santhosh-tekuri/jsonschema/v6"
)

type memoKey struct {
	schema *jsonschema.Schema
	ptr    uintptr
	tagged int
}

// Memo caches subtree boolean validation results across schema branches within
// a single immutable-document validation pass (for example, evaluating a
// document against many multi-version anyOf branches that share $defs).
// A Memo is not safe for concurrent use and must be Reset or discarded if the
// underlying document value is mutated.
type Memo struct {
	cache map[memoKey]bool
}

// NewMemo allocates a reusable subtree validation memo.
func NewMemo() *Memo {
	return &Memo{cache: make(map[memoKey]bool, 64)}
}

// Reset clears all cached entries while retaining backing map storage.
func (m *Memo) Reset() {
	if m != nil && m.cache != nil {
		clear(m.cache)
	}
}

func (m *Memo) set(k memoKey, v bool) {
	if m.cache == nil {
		m.cache = make(map[memoKey]bool, 64)
	}
	m.cache[k] = v
}

var (
	bitNull    int
	bitBool    int
	bitNumber  int
	bitInteger int
	bitString  int
	bitArray   int
	bitObject  int
)

func init() {
	typeBit := func(name string) int {
		var t jsonschema.Types
		t.Add(name)
		return int(t)
	}
	bitNull = typeBit("null")
	bitBool = typeBit("boolean")
	bitNumber = typeBit("number")
	bitInteger = typeBit("integer")
	bitString = typeBit("string")
	bitArray = typeBit("array")
	bitObject = typeBit("object")
}

// Valid reports whether value satisfies schema. Common Draft 2020-12 and
// Draft-07 keywords run on a zero-allocation fast path; unsupported keywords
// or deep cycles fall back to schema.Validate(value).
func Valid(schema *jsonschema.Schema, value any) bool {
	return ValidMemo(schema, value, nil)
}

// ValidMemo is like Valid, sharing subtree validation outcomes across repeated
// (schema, map/slice) visits in memo.
func ValidMemo(schema *jsonschema.Schema, value any, memo *Memo) bool {
	if schema == nil {
		return true
	}
	valid, ok := eval(schema, value, memo, 0)
	if ok {
		return valid
	}
	return schema.Validate(value) == nil
}

// Validate checks value against schema. When value is valid on the fast path
// it returns nil with zero error allocations; otherwise it invokes
// schema.Validate(value) to produce the exact structured *ValidationError.
func Validate(schema *jsonschema.Schema, value any) error {
	return ValidateMemo(schema, value, nil)
}

// ValidateMemo is like Validate, reusing memo for subtree outcomes before
// falling back to schema.Validate(value) on failure or unsupported keywords.
func ValidateMemo(schema *jsonschema.Schema, value any, memo *Memo) error {
	if schema == nil {
		return nil
	}
	if valid, ok := eval(schema, value, memo, 0); ok && valid {
		return nil
	}
	return schema.Validate(value)
}

const maxEvalDepth = 200

func classifyBit(v any) int {
	switch v := v.(type) {
	case nil:
		return bitNull
	case bool:
		return bitBool
	case string:
		return bitString
	case map[string]any:
		return bitObject
	case []any:
		return bitArray
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return 0
		}
		return bitNumber
	case float32:
		if math.IsNaN(float64(v)) || math.IsInf(float64(v), 0) {
			return 0
		}
		return bitNumber
	case json.Number, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64:
		return bitNumber
	default:
		return 0
	}
}

func asInt64(v any) (int64, bool) {
	switch v := v.(type) {
	case int:
		return int64(v), true
	case int64:
		return v, true
	case int32:
		return int64(v), true
	case int16:
		return int64(v), true
	case int8:
		return int64(v), true
	case uint:
		if uint64(v) <= math.MaxInt64 {
			return int64(v), true
		}
		return 0, false
	case uint64:
		if v <= math.MaxInt64 {
			return int64(v), true
		}
		return 0, false
	case uint32:
		return int64(v), true
	case uint16:
		return int64(v), true
	case uint8:
		return int64(v), true
	case float64:
		if !math.IsNaN(v) && !math.IsInf(v, 0) && math.Trunc(v) == v && v >= -9007199254740992 && v <= 9007199254740992 {
			return int64(v), true
		}
		return 0, false
	case float32:
		f := float64(v)
		if !math.IsNaN(f) && !math.IsInf(f, 0) && math.Trunc(f) == f && f >= -16777216 && f <= 16777216 {
			return int64(f), true
		}
		return 0, false
	case json.Number:
		s := string(v)
		if len(s) == 0 || len(s) > 19 {
			return 0, false
		}
		n, err := strconv.ParseInt(s, 10, 64)
		return n, err == nil
	default:
		return 0, false
	}
}

func isJSONInteger(v any) bool {
	if _, ok := asInt64(v); ok {
		return true
	}
	switch v := v.(type) {
	case uint, uint64:
		return true
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return false
		}
		return math.Trunc(v) == v
	case float32:
		f := float64(v)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return false
		}
		return math.Trunc(f) == f
	case json.Number:
		rat, ok := new(big.Rat).SetString(string(v))
		return ok && rat.IsInt()
	default:
		rat, ok := new(big.Rat).SetString(fmt.Sprint(v))
		return ok && rat.IsInt()
	}
}

func toRat(v any) (*big.Rat, bool) {
	if n, ok := asInt64(v); ok {
		return new(big.Rat).SetInt64(n), true
	}
	switch v := v.(type) {
	case json.Number:
		return new(big.Rat).SetString(string(v))
	default:
		return new(big.Rat).SetString(fmt.Sprint(v))
	}
}

func jsonEqual(a, b any) (bool, bool) {
	switch va := a.(type) {
	case string:
		vb, ok := b.(string)
		return ok && va == vb, true
	case bool:
		vb, ok := b.(bool)
		return ok && va == vb, true
	case nil:
		return b == nil, true
	case map[string]any:
		vb, ok := b.(map[string]any)
		if !ok || len(va) != len(vb) {
			return false, true
		}
		for k, av := range va {
			bv, exists := vb[k]
			if !exists {
				return false, true
			}
			eq, ok2 := jsonEqual(av, bv)
			if !ok2 {
				return false, false
			}
			if !eq {
				return false, true
			}
		}
		return true, true
	case []any:
		vb, ok := b.([]any)
		if !ok || len(va) != len(vb) {
			return false, true
		}
		for i := range va {
			eq, ok2 := jsonEqual(va[i], vb[i])
			if !ok2 {
				return false, false
			}
			if !eq {
				return false, true
			}
		}
		return true, true
	case json.Number, float32, float64, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64:
		if classifyBit(va) != bitNumber {
			return false, false
		}
		if classifyBit(b) != bitNumber {
			return false, true
		}
		if ia, okA := asInt64(va); okA {
			if ib, okB := asInt64(b); okB {
				return ia == ib, true
			}
		}
		ra, okA := toRat(va)
		rb, okB := toRat(b)
		if !okA || !okB {
			return false, false
		}
		return ra.Cmp(rb) == 0, true
	default:
		return false, false
	}
}

func eval(s *jsonschema.Schema, v any, memo *Memo, depth int) (bool, bool) {
	if s == nil {
		return true, true
	}
	if s.Bool != nil {
		return *s.Bool, true
	}
	if depth > maxEvalDepth {
		return false, false
	}
	if s.Format != nil || s.RecursiveRef != nil || s.DynamicRef != nil || s.UnevaluatedProperties != nil || s.UnevaluatedItems != nil || s.ContentEncoding != nil || s.ContentMediaType != nil || s.ContentSchema != nil || len(s.Extensions) > 0 {
		return false, false
	}

	var mk memoKey
	var canMemo bool
	if memo != nil {
		switch val := v.(type) {
		case map[string]any:
			if ptr := reflect.ValueOf(v).Pointer(); ptr != 0 {
				mk = memoKey{schema: s, ptr: ptr, tagged: len(val) << 1}
				canMemo = true
			}
		case []any:
			if len(val) > 0 {
				if ptr := reflect.ValueOf(v).Pointer(); ptr != 0 {
					mk = memoKey{schema: s, ptr: ptr, tagged: (len(val) << 1) | 1}
					canMemo = true
				}
			}
		}
		if canMemo && memo.cache != nil {
			if res, hit := memo.cache[mk]; hit {
				return res, true
			}
		}
	}

	valid, ok := evalUncached(s, v, memo, depth)
	if canMemo && ok {
		memo.set(mk, valid)
	}
	return valid, ok
}

func evalUncached(s *jsonschema.Schema, v any, memo *Memo, depth int) (bool, bool) {
	tBit := classifyBit(v)
	if tBit == 0 {
		return false, true
	}

	if s.Types != nil && !s.Types.IsEmpty() {
		raw := int(*s.Types)
		if raw&tBit == 0 {
			if !(tBit == bitNumber && raw&bitInteger != 0 && isJSONInteger(v)) {
				return false, true
			}
		}
	}

	if s.Const != nil {
		eq, ok := jsonEqual(v, *s.Const)
		if !ok {
			return false, false
		}
		if !eq {
			return false, true
		}
	}

	if s.Enum != nil {
		matched := false
		if vs, isStr := v.(string); isStr {
			for _, item := range s.Enum.Values {
				if es, ok := item.(string); ok && es == vs {
					matched = true
					break
				}
			}
		} else {
			for _, item := range s.Enum.Values {
				eq, ok := jsonEqual(v, item)
				if !ok {
					return false, false
				}
				if eq {
					matched = true
					break
				}
			}
		}
		if !matched {
			return false, true
		}
	}

	if s.Ref != nil {
		rv, ok := eval(s.Ref, v, memo, depth+1)
		if !ok {
			return false, false
		}
		if s.DraftVersion > 0 && s.DraftVersion < 2019 {
			return rv, true
		}
		if !rv {
			return false, true
		}
	}

	switch val := v.(type) {
	case map[string]any:
		rv, ok := evalObject(s, val, memo, depth)
		if !ok || !rv {
			return rv, ok
		}
	case []any:
		rv, ok := evalArray(s, val, memo, depth)
		if !ok || !rv {
			return rv, ok
		}
	case string:
		if !evalString(s, val) {
			return false, true
		}
	case json.Number, float32, float64, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64:
		rv, ok := evalNumber(s, val)
		if !ok || !rv {
			return rv, ok
		}
	}

	if s.Not != nil {
		rv, ok := eval(s.Not, v, memo, depth+1)
		if !ok {
			return false, false
		}
		if rv {
			return false, true
		}
	}

	for _, sub := range s.AllOf {
		rv, ok := eval(sub, v, memo, depth+1)
		if !ok || !rv {
			return rv, ok
		}
	}

	if len(s.AnyOf) > 0 {
		matched := false
		sawUnknown := false
		for _, sub := range s.AnyOf {
			rv, ok := eval(sub, v, memo, depth+1)
			if !ok {
				sawUnknown = true
				continue
			}
			if rv {
				matched = true
				break
			}
		}
		if !matched {
			if sawUnknown {
				return false, false
			}
			return false, true
		}
	}

	if len(s.OneOf) > 0 {
		matches := 0
		for _, sub := range s.OneOf {
			rv, ok := eval(sub, v, memo, depth+1)
			if !ok {
				return false, false
			}
			if rv {
				matches++
				if matches > 1 {
					return false, true
				}
			}
		}
		if matches != 1 {
			return false, true
		}
	}

	if s.If != nil {
		rv, ok := eval(s.If, v, memo, depth+1)
		if !ok {
			return false, false
		}
		if rv {
			if s.Then != nil {
				return eval(s.Then, v, memo, depth+1)
			}
		} else if s.Else != nil {
			return eval(s.Else, v, memo, depth+1)
		}
	}

	return true, true
}

func evalObject(s *jsonschema.Schema, obj map[string]any, memo *Memo, depth int) (bool, bool) {
	if s.MinProperties != nil && len(obj) < *s.MinProperties {
		return false, true
	}
	if s.MaxProperties != nil && len(obj) > *s.MaxProperties {
		return false, true
	}
	for _, req := range s.Required {
		if _, ok := obj[req]; !ok {
			return false, true
		}
	}
	for pname, dep := range s.Dependencies {
		if _, ok := obj[pname]; !ok {
			continue
		}
		switch d := dep.(type) {
		case []string:
			for _, req := range d {
				if _, has := obj[req]; !has {
					return false, true
				}
			}
		case *jsonschema.Schema:
			rv, ok := eval(d, obj, memo, depth+1)
			if !ok || !rv {
				return rv, ok
			}
		}
	}

	hasProps := len(s.Properties) > 0
	hasPat := len(s.PatternProperties) > 0
	hasAddl := s.AdditionalProperties != nil
	if hasProps || hasPat || hasAddl {
		for pname, pval := range obj {
			evaluated := false
			if hasProps {
				if ps, ok := s.Properties[pname]; ok {
					evaluated = true
					rv, ok2 := eval(ps, pval, memo, depth+1)
					if !ok2 || !rv {
						return rv, ok2
					}
				}
			}
			if hasPat {
				for re, ps := range s.PatternProperties {
					if re.MatchString(pname) {
						evaluated = true
						rv, ok2 := eval(ps, pval, memo, depth+1)
						if !ok2 || !rv {
							return rv, ok2
						}
					}
				}
			}
			if !evaluated && hasAddl {
				switch add := s.AdditionalProperties.(type) {
				case bool:
					if !add {
						return false, true
					}
				case *jsonschema.Schema:
					rv, ok2 := eval(add, pval, memo, depth+1)
					if !ok2 || !rv {
						return rv, ok2
					}
				}
			}
		}
	}

	if s.DraftVersion == 4 {
		return true, true
	}
	if s.PropertyNames != nil {
		for pname := range obj {
			rv, ok := eval(s.PropertyNames, pname, memo, depth+1)
			if !ok || !rv {
				return rv, ok
			}
		}
	}
	if s.DraftVersion == 6 {
		return true, true
	}
	for pname, ds := range s.DependentSchemas {
		if _, ok := obj[pname]; ok {
			rv, ok2 := eval(ds, obj, memo, depth+1)
			if !ok2 || !rv {
				return rv, ok2
			}
		}
	}
	for pname, reqs := range s.DependentRequired {
		if _, ok := obj[pname]; ok {
			for _, req := range reqs {
				if _, has := obj[req]; !has {
					return false, true
				}
			}
		}
	}
	return true, true
}

func evalArray(s *jsonschema.Schema, arr []any, memo *Memo, depth int) (bool, bool) {
	if s.MinItems != nil && len(arr) < *s.MinItems {
		return false, true
	}
	if s.MaxItems != nil && len(arr) > *s.MaxItems {
		return false, true
	}
	if s.UniqueItems && len(arr) > 1 {
		if len(arr) > 32 {
			return false, false
		}
		for i := 1; i < len(arr); i++ {
			for j := 0; j < i; j++ {
				eq, ok := jsonEqual(arr[i], arr[j])
				if !ok {
					return false, false
				}
				if eq {
					return false, true
				}
			}
		}
	}

	if s.DraftVersion > 0 && s.DraftVersion < 2020 {
		evaluated := 0
		switch items := s.Items.(type) {
		case *jsonschema.Schema:
			for _, item := range arr {
				rv, ok := eval(items, item, memo, depth+1)
				if !ok || !rv {
					return rv, ok
				}
			}
			evaluated = len(arr)
		case []*jsonschema.Schema:
			n := min(len(arr), len(items))
			for i := range n {
				rv, ok := eval(items[i], arr[i], memo, depth+1)
				if !ok || !rv {
					return rv, ok
				}
			}
			evaluated = n
		}
		if s.AdditionalItems != nil && evaluated < len(arr) {
			switch add := s.AdditionalItems.(type) {
			case bool:
				if !add {
					return false, true
				}
			case *jsonschema.Schema:
				for _, item := range arr[evaluated:] {
					rv, ok := eval(add, item, memo, depth+1)
					if !ok || !rv {
						return rv, ok
					}
				}
			}
		}
	} else {
		evaluated := min(len(s.PrefixItems), len(arr))
		for i := range evaluated {
			rv, ok := eval(s.PrefixItems[i], arr[i], memo, depth+1)
			if !ok || !rv {
				return rv, ok
			}
		}
		if s.Items2020 != nil {
			for _, item := range arr[evaluated:] {
				rv, ok := eval(s.Items2020, item, memo, depth+1)
				if !ok || !rv {
					return rv, ok
				}
			}
		}
	}

	if s.Contains != nil {
		matched := 0
		for _, item := range arr {
			rv, ok := eval(s.Contains, item, memo, depth+1)
			if !ok {
				return false, false
			}
			if rv {
				matched++
			}
		}
		if s.MinContains != nil {
			if matched < *s.MinContains {
				return false, true
			}
		} else if matched == 0 {
			return false, true
		}
		if s.MaxContains != nil && matched > *s.MaxContains {
			return false, true
		}
	}
	return true, true
}

func evalString(s *jsonschema.Schema, str string) bool {
	if s.MinLength != nil || s.MaxLength != nil {
		n := utf8.RuneCountInString(str)
		if s.MinLength != nil && n < *s.MinLength {
			return false
		}
		if s.MaxLength != nil && n > *s.MaxLength {
			return false
		}
	}
	if s.Pattern != nil && !s.Pattern.MatchString(str) {
		return false
	}
	return true
}

func evalNumber(s *jsonschema.Schema, v any) (bool, bool) {
	if s.Minimum == nil && s.Maximum == nil && s.ExclusiveMinimum == nil && s.ExclusiveMaximum == nil && s.MultipleOf == nil {
		return true, true
	}
	if n, ok := asInt64(v); ok {
		fast := true
		if s.Minimum != nil {
			if s.Minimum.IsInt() && s.Minimum.Num().IsInt64() {
				if n < s.Minimum.Num().Int64() {
					return false, true
				}
			} else {
				fast = false
			}
		}
		if fast && s.Maximum != nil {
			if s.Maximum.IsInt() && s.Maximum.Num().IsInt64() {
				if n > s.Maximum.Num().Int64() {
					return false, true
				}
			} else {
				fast = false
			}
		}
		if fast && s.ExclusiveMinimum != nil {
			if s.ExclusiveMinimum.IsInt() && s.ExclusiveMinimum.Num().IsInt64() {
				if n <= s.ExclusiveMinimum.Num().Int64() {
					return false, true
				}
			} else {
				fast = false
			}
		}
		if fast && s.ExclusiveMaximum != nil {
			if s.ExclusiveMaximum.IsInt() && s.ExclusiveMaximum.Num().IsInt64() {
				if n >= s.ExclusiveMaximum.Num().Int64() {
					return false, true
				}
			} else {
				fast = false
			}
		}
		if fast && s.MultipleOf != nil {
			if s.MultipleOf.IsInt() && s.MultipleOf.Num().IsInt64() {
				d := s.MultipleOf.Num().Int64()
				if d == 0 {
					return false, false
				}
				if n%d != 0 {
					return false, true
				}
			} else {
				fast = false
			}
		}
		if fast {
			return true, true
		}
	}

	num, ok := toRat(v)
	if !ok {
		return false, false
	}
	if s.Minimum != nil && num.Cmp(s.Minimum) < 0 {
		return false, true
	}
	if s.Maximum != nil && num.Cmp(s.Maximum) > 0 {
		return false, true
	}
	if s.ExclusiveMinimum != nil && num.Cmp(s.ExclusiveMinimum) <= 0 {
		return false, true
	}
	if s.ExclusiveMaximum != nil && num.Cmp(s.ExclusiveMaximum) >= 0 {
		return false, true
	}
	if s.MultipleOf != nil {
		if s.MultipleOf.Sign() == 0 {
			return false, false
		}
		if q := new(big.Rat).Quo(num, s.MultipleOf); !q.IsInt() {
			return false, true
		}
	}
	return true, true
}
