package schemacompile

import (
	"encoding/json"
	"math/big"
	"regexp"
	"strings"

	jsonschema "github.com/santhosh-tekuri/jsonschema/v6"
)

// CompileValue compiles a caller-decoded JSON Schema value (bool or
// map[string]any, as returned by encoding/json or jsonschema.UnmarshalJSON)
// directly into a *jsonschema.Schema, preserving exact jsonschema/v6 JSON
// Pointer Locations on every node. Unsupported dialects, external references,
// or complex keywords fall back transparently to an offline Draft 2020-12
// jsonschema.NewCompiler.
func CompileValue(url string, doc any) (*jsonschema.Schema, error) {
	return (*Cache)(nil).CompileValue(url, doc)
}

// CompileValue compiles a caller-decoded JSON Schema value using c to share
// compiled enums and regular expressions across schemas.
func (c *Cache) CompileValue(url string, doc any) (*jsonschema.Schema, error) {
	if s, ok := c.tryFastCompileValue(url, doc); ok {
		return s, nil
	}
	return fallbackCompileValue(url, doc)
}

type valueCompiler struct {
	schemaAlloc
	url          string
	cache        *Cache
	defsRaw      map[string]any
	defsCompiled map[string]*jsonschema.Schema
	localEnums   map[string]*jsonschema.Enum
	localRegexps map[string]*regexp.Regexp
	rootSchema   *jsonschema.Schema
}

func (c *Cache) tryFastCompileValue(url string, doc any) (*jsonschema.Schema, bool) {
	if !hasURIScheme(url) {
		return nil, false
	}
	switch v := doc.(type) {
	case bool:
		if v {
			return &jsonschema.Schema{DraftVersion: draft2020Version, Location: url + "#", Bool: &boolTrue}, true
		}
		return &jsonschema.Schema{DraftVersion: draft2020Version, Location: url + "#", Bool: &boolFalse}, true
	case map[string]any:
		vc := &valueCompiler{
			url:   url,
			cache: c,
		}
		vc.initPath(url)
		if rawSchema, exists := v["$schema"]; exists {
			s, ok := rawSchema.(string)
			if !ok || !isDraft2020URL(s) {
				return nil, false
			}
		}
		if rawDefs, exists := v["$defs"]; exists {
			dm, ok := rawDefs.(map[string]any)
			if !ok {
				return nil, false
			}
			vc.defsRaw = dm
			vc.defsCompiled = make(map[string]*jsonschema.Schema, len(dm))
		}
		vc.rootSchema = vc.allocSchema()
		if !vc.compileObject(vc.rootSchema, v, true, 0) {
			return nil, false
		}
		// Compile any unreferenced $defs for Draft 2020-12 metaschema parity.
		for name := range vc.defsRaw {
			if _, done := vc.defsCompiled[name]; !done {
				if _, ok := vc.compileDef(name, 0); !ok {
					return nil, false
				}
			}
		}
		vc.flushLocations()
		return vc.rootSchema, true
	default:
		return nil, false
	}
}

func (vc *valueCompiler) compileEnumSlice(vals []any) (*jsonschema.Enum, bool) {
	raw, err := json.Marshal(vals)
	if err != nil {
		return nil, false
	}
	key := string(raw)
	if vc.localEnums != nil {
		if e, ok := vc.localEnums[key]; ok {
			return e, true
		}
	}
	if vc.cache != nil {
		vc.cache.mu.RLock()
		e, ok := vc.cache.enums[key]
		vc.cache.mu.RUnlock()
		if ok {
			if vc.localEnums == nil {
				vc.localEnums = make(map[string]*jsonschema.Enum, 16)
			}
			vc.localEnums[key] = e
			return e, true
		}
	}
	s, err := fallbackCompileValue("urn:schemacompile:enum", map[string]any{"enum": vals})
	if err != nil || s.Enum == nil {
		return nil, false
	}
	if vc.localEnums == nil {
		vc.localEnums = make(map[string]*jsonschema.Enum, 16)
	}
	vc.localEnums[key] = s.Enum
	if vc.cache != nil {
		vc.cache.mu.Lock()
		vc.cache.enums[key] = s.Enum
		vc.cache.mu.Unlock()
	}
	return s.Enum, true
}

func (vc *valueCompiler) compileRegexp(pat string) (*regexp.Regexp, bool) {
	if vc.localRegexps != nil {
		if re, ok := vc.localRegexps[pat]; ok {
			return re, true
		}
	}
	if vc.cache != nil {
		vc.cache.mu.RLock()
		re, ok := vc.cache.regexps[pat]
		vc.cache.mu.RUnlock()
		if ok {
			if vc.localRegexps == nil {
				vc.localRegexps = make(map[string]*regexp.Regexp, 16)
			}
			vc.localRegexps[pat] = re
			return re, true
		}
	}
	re, err := regexp.Compile(pat)
	if err != nil {
		return nil, false
	}
	if vc.localRegexps == nil {
		vc.localRegexps = make(map[string]*regexp.Regexp, 16)
	}
	vc.localRegexps[pat] = re
	if vc.cache != nil {
		vc.cache.mu.Lock()
		vc.cache.regexps[pat] = re
		vc.cache.mu.Unlock()
	}
	return re, true
}

func (vc *valueCompiler) compileDef(name string, depth int) (*jsonschema.Schema, bool) {
	if compiled, exists := vc.defsCompiled[name]; exists {
		return compiled, true
	}
	raw, exists := vc.defsRaw[name]
	if !exists {
		return nil, false
	}
	// Temporarily switch pathBuf to baseURL#/$defs/<name>.
	saved := make([]byte, len(vc.pathBuf))
	copy(saved, vc.pathBuf)
	vc.pathBuf = vc.pathBuf[:0]
	vc.pathBuf = append(vc.pathBuf, vc.url...)
	vc.pathBuf = append(vc.pathBuf, "#/$defs/"...)
	vc.pathBuf = appendEscapedPointerToken(vc.pathBuf, name)
	defer func() {
		vc.pathBuf = append(vc.pathBuf[:0], saved...)
	}()

	slot := vc.allocSchema()
	vc.defsCompiled[name] = slot
	switch v := raw.(type) {
	case bool:
		if v {
			slot.Bool = &boolTrue
		} else {
			slot.Bool = &boolFalse
		}
		return slot, true
	case map[string]any:
		if !vc.compileObject(slot, v, false, depth+1) {
			return nil, false
		}
		return slot, true
	default:
		return nil, false
	}
}

func (vc *valueCompiler) compileSubschema(val any, depth int) (*jsonschema.Schema, bool) {
	if depth > 200 {
		return nil, false
	}
	switch v := val.(type) {
	case bool:
		sch := vc.allocSchema()
		if v {
			sch.Bool = &boolTrue
		} else {
			sch.Bool = &boolFalse
		}
		return sch, true
	case map[string]any:
		sch := vc.allocSchema()
		if !vc.compileObject(sch, v, false, depth+1) {
			return nil, false
		}
		return sch, true
	default:
		return nil, false
	}
}

func (vc *valueCompiler) compileSchemaArray(raw any, pointerPrefix string, depth int) ([]*jsonschema.Schema, bool) {
	arr, ok := raw.([]any)
	if !ok || len(arr) == 0 {
		return nil, false
	}
	baseMark := len(vc.pathBuf)
	vc.pathBuf = append(vc.pathBuf, pointerPrefix...)
	idxMark := len(vc.pathBuf)
	var buf [16]*jsonschema.Schema
	items := buf[:0]
	for i, elem := range arr {
		vc.pathBuf = append(vc.pathBuf[:idxMark], smallItoa(i)...)
		sub, ok := vc.compileSubschema(elem, depth)
		if !ok {
			vc.pathBuf = vc.pathBuf[:baseMark]
			return nil, false
		}
		items = append(items, sub)
	}
	vc.pathBuf = vc.pathBuf[:baseMark]
	return vc.copySchemaSlice(items), true
}

func (vc *valueCompiler) decodeStringArray(raw any) ([]string, bool) {
	arr, ok := raw.([]any)
	if !ok {
		return nil, false
	}
	if len(arr) == 0 {
		return []string{}, true
	}
	var buf [16]string
	items := buf[:0]
	var seen map[string]struct{}
	for _, elem := range arr {
		str, ok := elem.(string)
		if !ok {
			return nil, false
		}
		if seen == nil {
			for _, prev := range items {
				if prev == str {
					return nil, false
				}
			}
			if len(items) == 16 {
				seen = make(map[string]struct{}, len(arr))
				for _, prev := range items {
					seen[prev] = struct{}{}
				}
				seen[str] = struct{}{}
			}
		} else {
			if _, dup := seen[str]; dup {
				return nil, false
			}
			seen[str] = struct{}{}
		}
		items = append(items, str)
	}
	return vc.copyStringSlice(items), true
}

func (vc *valueCompiler) parseNonNegIntVal(raw any) (*int, bool) {
	switch x := raw.(type) {
	case int:
		if x < 0 {
			return nil, false
		}
		return vc.allocInt(x), true
	case int64:
		if x < 0 || x > int64(^uint(0)>>1) {
			return nil, false
		}
		return vc.allocInt(int(x)), true
	case float64:
		r := new(big.Rat).SetFloat64(x)
		if r == nil || !r.IsInt() || r.Sign() < 0 || !r.Num().IsInt64() {
			return nil, false
		}
		v := r.Num().Int64()
		if v > int64(^uint(0)>>1) {
			return nil, false
		}
		return vc.allocInt(int(v)), true
	case json.Number:
		s := string(x)
		if n, ok := parseFastNonNegInt(s); ok {
			return vc.allocInt(n), true
		}
		r, ok := new(big.Rat).SetString(s)
		if !ok || !r.IsInt() || r.Sign() < 0 || !r.Num().IsInt64() {
			return nil, false
		}
		v := r.Num().Int64()
		if v > int64(^uint(0)>>1) {
			return nil, false
		}
		return vc.allocInt(int(v)), true
	default:
		return nil, false
	}
}

func (vc *valueCompiler) compileObject(sch *jsonschema.Schema, obj map[string]any, isRoot bool, depth int) bool {
	if depth > 200 {
		return false
	}
	var (
		thenSub     *jsonschema.Schema
		elseSub     *jsonschema.Schema
		minContains *int
		maxContains *int
	)
	baseMark := len(vc.pathBuf)

	for key, val := range obj {
		switch key {
		case "$schema":
			if !isRoot {
				return false
			}
		case "$id":
			if !isRoot {
				return false
			}
			id, ok := val.(string)
			if !ok || !isValidFastID(id) {
				return false
			}
			sch.ID = id
		case "$defs":
			if !isRoot {
				return false
			}
		case "$dynamicRef", "$dynamicAnchor", "$recursiveRef", "$recursiveAnchor", "$anchor", "$vocabulary",
			"unevaluatedProperties", "unevaluatedItems", "definitions", "dependencies", "additionalItems",
			"contentEncoding", "contentMediaType", "contentSchema":
			return false

		case "$ref":
			refStr, ok := val.(string)
			if !ok {
				return false
			}
			if refStr == "#" {
				sch.Ref = vc.rootSchema
				continue
			}
			name, ok := decodeDefRef(refStr)
			if !ok {
				return false
			}
			target, ok := vc.compileDef(name, depth)
			if !ok {
				return false
			}
			sch.Ref = target

		case "type":
			switch tv := val.(type) {
			case string:
				tp, valid := singleTypePtrs[tv]
				if !valid {
					return false
				}
				sch.Types = tp
			case []any:
				if len(tv) == 0 {
					return false
				}
				t := new(jsonschema.Types)
				for _, elem := range tv {
					tname, ok := elem.(string)
					if !ok {
						return false
					}
					if _, valid := singleTypePtrs[tname]; !valid {
						return false
					}
					before := *t
					t.Add(tname)
					if *t == before {
						return false
					}
				}
				sch.Types = t
			default:
				return false
			}

		case "const":
			sch.Const = boxAny(val)

		case "enum":
			arr, ok := val.([]any)
			if !ok {
				return false
			}
			e, ok := vc.compileEnumSlice(arr)
			if !ok {
				return false
			}
			sch.Enum = e

		case "allOf":
			arr, ok := vc.compileSchemaArray(val, "/allOf/", depth)
			if !ok {
				return false
			}
			sch.AllOf = arr
		case "anyOf":
			arr, ok := vc.compileSchemaArray(val, "/anyOf/", depth)
			if !ok {
				return false
			}
			sch.AnyOf = arr
		case "oneOf":
			arr, ok := vc.compileSchemaArray(val, "/oneOf/", depth)
			if !ok {
				return false
			}
			sch.OneOf = arr
		case "not":
			vc.pathBuf = append(vc.pathBuf, "/not"...)
			sub, ok := vc.compileSubschema(val, depth)
			vc.pathBuf = vc.pathBuf[:baseMark]
			if !ok {
				return false
			}
			sch.Not = sub
		case "if":
			vc.pathBuf = append(vc.pathBuf, "/if"...)
			sub, ok := vc.compileSubschema(val, depth)
			vc.pathBuf = vc.pathBuf[:baseMark]
			if !ok {
				return false
			}
			sch.If = sub
		case "then":
			vc.pathBuf = append(vc.pathBuf, "/then"...)
			sub, ok := vc.compileSubschema(val, depth)
			vc.pathBuf = vc.pathBuf[:baseMark]
			if !ok {
				return false
			}
			thenSub = sub
		case "else":
			vc.pathBuf = append(vc.pathBuf, "/else"...)
			sub, ok := vc.compileSubschema(val, depth)
			vc.pathBuf = vc.pathBuf[:baseMark]
			if !ok {
				return false
			}
			elseSub = sub

		case "properties":
			pm, ok := val.(map[string]any)
			if !ok {
				return false
			}
			props := make(map[string]*jsonschema.Schema, len(pm))
			vc.pathBuf = append(vc.pathBuf, "/properties/"...)
			pMark := len(vc.pathBuf)
			for pname, pval := range pm {
				vc.pathBuf = appendEscapedPointerToken(vc.pathBuf[:pMark], pname)
				sub, ok := vc.compileSubschema(pval, depth)
				if !ok {
					vc.pathBuf = vc.pathBuf[:baseMark]
					return false
				}
				props[pname] = sub
			}
			vc.pathBuf = vc.pathBuf[:baseMark]
			sch.Properties = props

		case "patternProperties":
			pm, ok := val.(map[string]any)
			if !ok {
				return false
			}
			pats := make(map[jsonschema.Regexp]*jsonschema.Schema, len(pm))
			vc.pathBuf = append(vc.pathBuf, "/patternProperties/"...)
			pMark := len(vc.pathBuf)
			for pat, pval := range pm {
				re, ok := vc.compileRegexp(pat)
				if !ok {
					vc.pathBuf = vc.pathBuf[:baseMark]
					return false
				}
				vc.pathBuf = appendEscapedPointerToken(vc.pathBuf[:pMark], pat)
				sub, ok := vc.compileSubschema(pval, depth)
				if !ok {
					vc.pathBuf = vc.pathBuf[:baseMark]
					return false
				}
				pats[re] = sub
			}
			vc.pathBuf = vc.pathBuf[:baseMark]
			sch.PatternProperties = pats

		case "additionalProperties":
			switch av := val.(type) {
			case bool:
				sch.AdditionalProperties = av
			case map[string]any:
				vc.pathBuf = append(vc.pathBuf, "/additionalProperties"...)
				sub, ok := vc.compileSubschema(av, depth)
				vc.pathBuf = vc.pathBuf[:baseMark]
				if !ok {
					return false
				}
				sch.AdditionalProperties = sub
			default:
				return false
			}

		case "required":
			arr, ok := vc.decodeStringArray(val)
			if !ok {
				return false
			}
			sch.Required = arr
		case "minProperties":
			n, ok := vc.parseNonNegIntVal(val)
			if !ok {
				return false
			}
			sch.MinProperties = n
		case "maxProperties":
			n, ok := vc.parseNonNegIntVal(val)
			if !ok {
				return false
			}
			sch.MaxProperties = n
		case "propertyNames":
			vc.pathBuf = append(vc.pathBuf, "/propertyNames"...)
			sub, ok := vc.compileSubschema(val, depth)
			vc.pathBuf = vc.pathBuf[:baseMark]
			if !ok {
				return false
			}
			sch.PropertyNames = sub
		case "dependentRequired":
			dm, ok := val.(map[string]any)
			if !ok {
				return false
			}
			dep := make(map[string][]string, len(dm))
			for pname, rv := range dm {
				reqs, ok := vc.decodeStringArray(rv)
				if !ok {
					return false
				}
				dep[pname] = reqs
			}
			sch.DependentRequired = dep
		case "dependentSchemas":
			dm, ok := val.(map[string]any)
			if !ok {
				return false
			}
			dep := make(map[string]*jsonschema.Schema, len(dm))
			vc.pathBuf = append(vc.pathBuf, "/dependentSchemas/"...)
			dMark := len(vc.pathBuf)
			for pname, sv := range dm {
				vc.pathBuf = appendEscapedPointerToken(vc.pathBuf[:dMark], pname)
				sub, ok := vc.compileSubschema(sv, depth)
				if !ok {
					vc.pathBuf = vc.pathBuf[:baseMark]
					return false
				}
				dep[pname] = sub
			}
			vc.pathBuf = vc.pathBuf[:baseMark]
			sch.DependentSchemas = dep

		case "items":
			vc.pathBuf = append(vc.pathBuf, "/items"...)
			sub, ok := vc.compileSubschema(val, depth)
			vc.pathBuf = vc.pathBuf[:baseMark]
			if !ok {
				return false
			}
			sch.Items2020 = sub
		case "prefixItems":
			arr, ok := vc.compileSchemaArray(val, "/prefixItems/", depth)
			if !ok {
				return false
			}
			sch.PrefixItems = arr
		case "minItems":
			n, ok := vc.parseNonNegIntVal(val)
			if !ok {
				return false
			}
			sch.MinItems = n
		case "maxItems":
			n, ok := vc.parseNonNegIntVal(val)
			if !ok {
				return false
			}
			sch.MaxItems = n
		case "uniqueItems":
			b, ok := val.(bool)
			if !ok {
				return false
			}
			sch.UniqueItems = b
		case "contains":
			vc.pathBuf = append(vc.pathBuf, "/contains"...)
			sub, ok := vc.compileSubschema(val, depth)
			vc.pathBuf = vc.pathBuf[:baseMark]
			if !ok {
				return false
			}
			sch.Contains = sub
		case "minContains":
			n, ok := vc.parseNonNegIntVal(val)
			if !ok {
				return false
			}
			minContains = n
		case "maxContains":
			n, ok := vc.parseNonNegIntVal(val)
			if !ok {
				return false
			}
			maxContains = n

		case "minLength":
			n, ok := vc.parseNonNegIntVal(val)
			if !ok {
				return false
			}
			sch.MinLength = n
		case "maxLength":
			n, ok := vc.parseNonNegIntVal(val)
			if !ok {
				return false
			}
			sch.MaxLength = n
		case "pattern":
			pat, ok := val.(string)
			if !ok {
				return false
			}
			re, ok := vc.compileRegexp(pat)
			if !ok {
				return false
			}
			sch.Pattern = re

		case "minimum":
			r, ok := parseJSONNumberRat(val)
			if !ok {
				return false
			}
			sch.Minimum = r
		case "maximum":
			r, ok := parseJSONNumberRat(val)
			if !ok {
				return false
			}
			sch.Maximum = r
		case "exclusiveMinimum":
			r, ok := parseJSONNumberRat(val)
			if !ok {
				return false
			}
			sch.ExclusiveMinimum = r
		case "exclusiveMaximum":
			r, ok := parseJSONNumberRat(val)
			if !ok {
				return false
			}
			sch.ExclusiveMaximum = r
		case "multipleOf":
			r, ok := parseJSONNumberRat(val)
			if !ok || r.Sign() <= 0 {
				return false
			}
			sch.MultipleOf = r

		case "title":
			str, ok := val.(string)
			if !ok {
				return false
			}
			sch.Title = str
		case "description":
			str, ok := val.(string)
			if !ok {
				return false
			}
			sch.Description = str
		case "default":
			sch.Default = boxAny(val)
		case "$comment":
			str, ok := val.(string)
			if !ok {
				return false
			}
			sch.Comment = str
		case "readOnly":
			b, ok := val.(bool)
			if !ok {
				return false
			}
			sch.ReadOnly = b
		case "writeOnly":
			b, ok := val.(bool)
			if !ok {
				return false
			}
			sch.WriteOnly = b
		case "deprecated":
			b, ok := val.(bool)
			if !ok {
				return false
			}
			sch.Deprecated = b
		case "examples":
			arr, ok := val.([]any)
			if !ok {
				return false
			}
			sch.Examples = arr
		case "format":
			if _, ok := val.(string); !ok {
				return false
			}
		default:
			if strings.HasPrefix(key, "$") && key != "$schema" && key != "$id" && key != "$defs" && key != "$ref" && key != "$comment" {
				return false
			}
		}
	}

	if sch.Contains != nil {
		sch.MinContains = minContains
		sch.MaxContains = maxContains
	}
	if sch.If != nil {
		if thenSub != nil && (sch.If.Bool == nil || *sch.If.Bool) {
			sch.Then = thenSub
		}
		if elseSub != nil && (sch.If.Bool == nil || !*sch.If.Bool) {
			sch.Else = elseSub
		}
	}
	return true
}
