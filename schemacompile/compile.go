// Package schemacompile compiles JSON Schema bytes into deduplicated
// jsonschema/v6 graphs using slab allocation, singleton leaf schemas, and
// raw-JSON subtree pointer sharing, falling back to jsonschema.NewCompiler
// for unsupported dialects or keywords.
package schemacompile

import (
	"bytes"
	"math/big"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"sync"

	jsonschema "github.com/santhosh-tekuri/jsonschema/v6"
)

const draft2020Version = 2020

var (
	boolTrue       = true
	boolFalse      = false
	singletonTrue  = &jsonschema.Schema{DraftVersion: draft2020Version, Bool: &boolTrue}
	singletonFalse = &jsonschema.Schema{DraftVersion: draft2020Version, Bool: &boolFalse}
	singletonEmpty = &jsonschema.Schema{DraftVersion: draft2020Version}
	singletonTypes map[string]*jsonschema.Schema
)

func init() {
	singletonTypes = make(map[string]*jsonschema.Schema, 7)
	for _, name := range []string{"null", "boolean", "number", "integer", "string", "array", "object"} {
		t := new(jsonschema.Types)
		t.Add(name)
		singletonTypes[name] = &jsonschema.Schema{
			DraftVersion: draft2020Version,
			Types:        t,
		}
	}
}

// Cache safely shares compiled $ref-free subtrees, cross-document $defs,
// enums, and regular expressions across multiple Compile calls.
type Cache struct {
	mu       sync.RWMutex
	subtrees map[string]*jsonschema.Schema
	enums    map[string]*jsonschema.Enum
	regexps  map[string]*regexp.Regexp
}

// NewCache creates a reusable thread-safe compilation cache.
func NewCache() *Cache {
	return &Cache{
		subtrees: make(map[string]*jsonschema.Schema, 256),
		enums:    make(map[string]*jsonschema.Enum, 64),
		regexps:  make(map[string]*regexp.Regexp, 64),
	}
}

// Compile compiles raw JSON Schema bytes into a *jsonschema.Schema.
// Common Draft 2020-12 schemas use a fast slab-allocated deduplicating
// compiler; unsupported dialects, external references, or complex keywords
// fall back transparently to jsonschema.NewCompiler.
func Compile(url string, raw []byte) (*jsonschema.Schema, error) {
	return (*Cache)(nil).Compile(url, raw)
}

// Compile compiles raw JSON Schema bytes using c to share identical subtrees,
// enums, and regular expressions across schemas.
func (c *Cache) Compile(url string, raw []byte) (*jsonschema.Schema, error) {
	if s, ok := c.tryFastCompile(url, raw); ok {
		return s, nil
	}
	return fallbackCompile(url, raw)
}

func fallbackCompile(url string, raw []byte) (*jsonschema.Schema, error) {
	val, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	comp := jsonschema.NewCompiler()
	if err := comp.AddResource(url, val); err != nil {
		return nil, err
	}
	return comp.Compile(url)
}

type byteSpan struct {
	start, end int
	kind       byte
}

type fastCompiler struct {
	url           string
	raw           []byte
	cache         *Cache
	defsRaw       map[string]byteSpan
	defsCompiled  map[string]*jsonschema.Schema
	defsInProg    map[string]bool
	localSubtrees map[string]*jsonschema.Schema
	localEnums    map[string]*jsonschema.Enum
	localRegexps  map[string]*regexp.Regexp
	slab          []jsonschema.Schema
	rootSchema    *jsonschema.Schema
	rootCyclic    bool
}

func (fc *fastCompiler) allocSchema() *jsonschema.Schema {
	if len(fc.slab) == 0 {
		fc.slab = make([]jsonschema.Schema, 256)
	}
	s := &fc.slab[0]
	fc.slab = fc.slab[1:]
	s.DraftVersion = draft2020Version
	s.Location = fc.url
	return s
}

func (fc *fastCompiler) compileEnum(rawArr []byte) (*jsonschema.Enum, bool) {
	key := string(rawArr)
	if e, ok := fc.localEnums[key]; ok {
		return e, true
	}
	if fc.cache != nil {
		fc.cache.mu.RLock()
		e, ok := fc.cache.enums[key]
		fc.cache.mu.RUnlock()
		if ok {
			fc.localEnums[key] = e
			return e, true
		}
	}
	// Compile via jsonschema.NewCompiler so unexported Enum.types is exact.
	var buf bytes.Buffer
	buf.Grow(len(rawArr) + 10)
	buf.WriteString(`{"enum":`)
	buf.Write(rawArr)
	buf.WriteByte('}')
	s, err := fallbackCompile("urn:schemacompile:enum", buf.Bytes())
	if err != nil || s.Enum == nil {
		return nil, false
	}
	fc.localEnums[key] = s.Enum
	if fc.cache != nil {
		fc.cache.mu.Lock()
		fc.cache.enums[key] = s.Enum
		fc.cache.mu.Unlock()
	}
	return s.Enum, true
}

func (fc *fastCompiler) compileRegexp(pat string) (*regexp.Regexp, bool) {
	if re, ok := fc.localRegexps[pat]; ok {
		return re, true
	}
	if fc.cache != nil {
		fc.cache.mu.RLock()
		re, ok := fc.cache.regexps[pat]
		fc.cache.mu.RUnlock()
		if ok {
			fc.localRegexps[pat] = re
			return re, true
		}
	}
	re, err := regexp.Compile(pat)
	if err != nil {
		return nil, false
	}
	fc.localRegexps[pat] = re
	if fc.cache != nil {
		fc.cache.mu.Lock()
		fc.cache.regexps[pat] = re
		fc.cache.mu.Unlock()
	}
	return re, true
}

func isDraft2020URL(s string) bool {
	s = strings.TrimSuffix(s, "#")
	return s == "https://json-schema.org/draft/2020-12/schema" || s == "http://json-schema.org/draft/2020-12/schema"
}

func (c *Cache) tryFastCompile(url string, raw []byte) (*jsonschema.Schema, bool) {
	if url == "" || len(raw) == 0 {
		return nil, false
	}
	start, end, kind, ok := scanValue(raw, 0, 0)
	if !ok || skipWS(raw, end) != len(raw) {
		return nil, false
	}
	if kind == 't' {
		return singletonTrue, true
	}
	if kind == 'f' {
		return singletonFalse, true
	}
	if kind != '{' {
		return nil, false
	}

	fc := &fastCompiler{
		url:           url,
		raw:           raw,
		cache:         c,
		localSubtrees: make(map[string]*jsonschema.Schema, 64),
		localEnums:    make(map[string]*jsonschema.Enum, 16),
		localRegexps:  make(map[string]*regexp.Regexp, 16),
	}

	// Pass 1 on root object: verify $schema dialect and index top-level $defs.
	validRoot := forEachObjectField(raw, start, end, func(ks, ke int, kEsc bool, vs, ve int, vk byte) bool {
		key, ok := decodeJSONString(raw, ks, ke, kEsc)
		if !ok {
			return false
		}
		switch key {
		case "$schema":
			if vk != '"' {
				return false
			}
			_, esc, ok := scanString(raw, vs)
			if !ok {
				return false
			}
			s, ok := decodeJSONString(raw, vs, ve, esc)
			return ok && isDraft2020URL(s)
		case "$defs":
			if vk != '{' {
				return false
			}
			fc.defsRaw = make(map[string]byteSpan, 32)
			return forEachObjectField(raw, vs, ve, func(dks, dke int, dkEsc bool, dvs, dve int, dvk byte) bool {
				name, ok := decodeJSONString(raw, dks, dke, dkEsc)
				if !ok {
					return false
				}
				fc.defsRaw[name] = byteSpan{start: dvs, end: dve, kind: dvk}
				return true
			})
		}
		return true
	})
	if !validRoot {
		return nil, false
	}
	if len(fc.defsRaw) > 0 {
		fc.defsCompiled = make(map[string]*jsonschema.Schema, len(fc.defsRaw))
		fc.defsInProg = make(map[string]bool, 8)
	}

	fc.rootSchema = fc.allocSchema()
	if !fc.compileObjectInto(fc.rootSchema, start, end, true, 0) {
		return nil, false
	}
	for name := range fc.defsRaw {
		if _, done := fc.defsCompiled[name]; !done {
			if _, ok := fc.compileDef(name, 0); !ok {
				return nil, false
			}
		}
	}
	return fc.rootSchema, true
}

func (fc *fastCompiler) resolveRef(ref string, depth int) (*jsonschema.Schema, bool) {
	if ref == "#" {
		fc.rootCyclic = true
		return fc.rootSchema, true
	}
	name, ok := strings.CutPrefix(ref, "#/$defs/")
	if !ok || name == "" || strings.IndexByte(name, '/') >= 0 || strings.IndexByte(name, '%') >= 0 {
		return nil, false
	}
	if strings.IndexByte(name, '~') >= 0 {
		name, ok = unescapePointerToken(name)
		if !ok {
			return nil, false
		}
	}
	return fc.compileDef(name, depth)
}

func (fc *fastCompiler) compileDef(name string, depth int) (*jsonschema.Schema, bool) {
	if compiled, exists := fc.defsCompiled[name]; exists {
		return compiled, true
	}
	span, exists := fc.defsRaw[name]
	if !exists {
		return nil, false
	}
	if span.kind == 't' {
		fc.defsCompiled[name] = singletonTrue
		return singletonTrue, true
	}
	if span.kind == 'f' {
		fc.defsCompiled[name] = singletonFalse
		return singletonFalse, true
	}
	if span.kind != '{' {
		return nil, false
	}

	// Check cross-document cache for $defs before allocating a slot.
	// If the definition contains $refs, resolve any acyclic #/$defs/ dependencies
	// first and include their compiled target pointers in the cache key so
	// identical definitions across separate version schemas share one pointer.
	rawSlice := fc.raw[span.start:span.end]
	hasRef := bytes.Contains(rawSlice, []byte(`"$ref"`))
	cacheKey := ""
	canCache := fc.cache != nil
	if canCache {
		if !hasRef {
			cacheKey = string(rawSlice)
		} else if key, ok := fc.defCacheKeyWithRefs(name, rawSlice, depth); ok {
			cacheKey = key
		} else {
			canCache = false
		}
	}
	if canCache {
		fc.cache.mu.RLock()
		cached, hit := fc.cache.subtrees[cacheKey]
		fc.cache.mu.RUnlock()
		if hit {
			fc.defsCompiled[name] = cached
			return cached, true
		}
	}

	// Pre-allocate slot before recursing so cyclic $defs resolve to the same pointer.
	slot := fc.allocSchema()
	slot.Location = fc.url + "#/$defs/" + escapePointerToken(name)
	fc.defsCompiled[name] = slot
	fc.defsInProg[name] = true
	ok := fc.compileObjectInto(slot, span.start, span.end, false, depth+1)
	delete(fc.defsInProg, name)
	if !ok {
		return nil, false
	}
	if canCache {
		fc.cache.mu.Lock()
		if existing, exists := fc.cache.subtrees[cacheKey]; exists {
			fc.cache.mu.Unlock()
			fc.defsCompiled[name] = existing
			return existing, true
		}
		fc.cache.subtrees[cacheKey] = slot
		fc.cache.mu.Unlock()
	}
	return slot, true
}

func (fc *fastCompiler) defCacheKeyWithRefs(self string, rawSlice []byte, depth int) (string, bool) {
	if depth > 100 {
		return "", false
	}
	// Find all "$ref" occurrences in rawSlice and resolve each #/$defs/<dep> target.
	var deps []string
	needle := []byte(`"$ref"`)
	for off := 0; ; {
		idx := bytes.Index(rawSlice[off:], needle)
		if idx < 0 {
			break
		}
		p := skipWS(rawSlice, off+idx+len(needle))
		if p >= len(rawSlice) || rawSlice[p] != ':' {
			off += idx + len(needle)
			continue
		}
		p = skipWS(rawSlice, p+1)
		ve, esc, ok := scanString(rawSlice, p)
		if !ok {
			return "", false
		}
		refStr, ok := decodeJSONString(rawSlice, p, ve, esc)
		if !ok {
			return "", false
		}
		depName, ok := strings.CutPrefix(refStr, "#/$defs/")
		if !ok || depName == "" || depName == self || fc.defsInProg[depName] || strings.IndexByte(depName, '/') >= 0 || strings.IndexByte(depName, '%') >= 0 {
			return "", false
		}
		if strings.IndexByte(depName, '~') >= 0 {
			depName, ok = unescapePointerToken(depName)
			if !ok || depName == self || fc.defsInProg[depName] {
				return "", false
			}
		}
		deps = append(deps, depName)
		off = ve
	}
	if len(deps) == 0 {
		return string(rawSlice), true
	}
	// Guard against indirect cycles back to self while resolving dependencies.
	fc.defsInProg[self] = true
	var sb strings.Builder
	sb.Grow(len(rawSlice) + len(deps)*20 + 1)
	sb.Write(rawSlice)
	sb.WriteByte(0)
	for _, dep := range deps {
		if fc.defsInProg[dep] {
			delete(fc.defsInProg, self)
			return "", false
		}
		target, ok := fc.resolveRef("#/$defs/"+escapePointerToken(dep), depth+1)
		if !ok {
			delete(fc.defsInProg, self)
			return "", false
		}
		sb.WriteString(strconv.FormatUint(uint64(reflect.ValueOf(target).Pointer()), 16))
		sb.WriteByte(',')
	}
	delete(fc.defsInProg, self)
	return sb.String(), true
}

func (fc *fastCompiler) compileSubschema(start, end int, kind byte, depth int) (*jsonschema.Schema, bool) {
	if depth > 200 {
		return nil, false
	}
	if kind == 't' {
		return singletonTrue, true
	}
	if kind == 'f' {
		return singletonFalse, true
	}
	if kind != '{' {
		return nil, false
	}
	rawSlice := fc.raw[start:end]
	if len(rawSlice) == 2 {
		return singletonEmpty, true
	}

	// Fast singleton check for simple {"type":"<t>"} leaf schemas.
	if s := matchTypeOnlySingleton(rawSlice); s != nil {
		return s, true
	}

	key := string(rawSlice)
	if cached, hit := fc.localSubtrees[key]; hit {
		return cached, true
	}
	hasRef := bytes.Contains(rawSlice, []byte(`"$ref"`))
	if !hasRef && fc.cache != nil {
		fc.cache.mu.RLock()
		cached, hit := fc.cache.subtrees[key]
		fc.cache.mu.RUnlock()
		if hit {
			fc.localSubtrees[key] = cached
			return cached, true
		}
	}

	// Fast path for pure {"$ref":"#/$defs/Name"} wrappers: compile into a small
	// wrapper Schema (preserving Ref pointer identically to jsonschema/v6).
	s := fc.allocSchema()
	if !fc.compileObjectInto(s, start, end, false, depth+1) {
		return nil, false
	}
	fc.localSubtrees[key] = s
	if !hasRef && fc.cache != nil {
		fc.cache.mu.Lock()
		if existing, exists := fc.cache.subtrees[key]; exists {
			fc.cache.mu.Unlock()
			fc.localSubtrees[key] = existing
			return existing, true
		}
		fc.cache.subtrees[key] = s
		fc.cache.mu.Unlock()
	}
	return s, true
}

func matchTypeOnlySingleton(b []byte) *jsonschema.Schema {
	// Match {"type":"string"} etc. with optional whitespace.
	if len(b) > 32 || bytes.IndexByte(b, ',') >= 0 {
		return nil
	}
	var found *jsonschema.Schema
	count := 0
	ok := forEachObjectField(b, 0, len(b), func(ks, ke int, kEsc bool, vs, ve int, vk byte) bool {
		count++
		if count > 1 || kEsc || vk != '"' || string(b[ks+1:ke-1]) != "type" {
			return false
		}
		if _, vEsc, ok := scanString(b, vs); !ok || vEsc {
			return false
		}
		found = singletonTypes[string(b[vs+1:ve-1])]
		return found != nil
	})
	if ok && count == 1 {
		return found
	}
	return nil
}

func (fc *fastCompiler) compileObjectInto(s *jsonschema.Schema, start, end int, isRoot bool, depth int) bool {
	if depth > 200 {
		return false
	}
	raw := fc.raw
	var (
		hasIf        bool
		ifSpan       byteSpan
		hasThen      bool
		thenSpan     byteSpan
		hasElse      bool
		elseSpan     byteSpan
		hasContains  bool
		minContains  *int
		maxContains  *int
		seenFields   bool
	)

	ok := forEachObjectField(raw, start, end, func(ks, ke int, kEsc bool, vs, ve int, vk byte) bool {
		seenFields = true
		key, ok := decodeJSONString(raw, ks, ke, kEsc)
		if !ok {
			return false
		}
		switch key {
		case "$schema":
			return isRoot
		case "$id":
			if !isRoot || vk != '"' {
				return false
			}
			_, esc, ok := scanString(raw, vs)
			if !ok {
				return false
			}
			id, ok := decodeJSONString(raw, vs, ve, esc)
			if !ok {
				return false
			}
			s.ID = id
			return true
		case "$defs":
			return isRoot
		case "$dynamicRef", "$dynamicAnchor", "$recursiveRef", "$recursiveAnchor", "$anchor", "$vocabulary",
			"unevaluatedProperties", "unevaluatedItems", "definitions", "dependencies", "additionalItems",
			"contentEncoding", "contentMediaType", "contentSchema":
			return false

		case "$ref":
			if vk != '"' {
				return false
			}
			_, esc, ok := scanString(raw, vs)
			if !ok {
				return false
			}
			refStr, ok := decodeJSONString(raw, vs, ve, esc)
			if !ok {
				return false
			}
			target, ok := fc.resolveRef(refStr, depth)
			if !ok {
				return false
			}
			s.Ref = target
			return true

		case "type":
			t := new(jsonschema.Types)
			if vk == '"' {
				_, esc, ok := scanString(raw, vs)
				if !ok {
					return false
				}
				name, ok := decodeJSONString(raw, vs, ve, esc)
				if !ok {
					return false
				}
				t.Add(name)
				if t.IsEmpty() {
					return false
				}
				s.Types = t
				return true
			}
			if vk == '[' {
				ok := forEachArrayElem(raw, vs, ve, func(_ int, es, ee int, ek byte) bool {
					if ek != '"' {
						return false
					}
					_, esc, ok := scanString(raw, es)
					if !ok {
						return false
					}
					name, ok := decodeJSONString(raw, es, ee, esc)
					if !ok {
						return false
					}
					if _, valid := singletonTypes[name]; !valid {
						return false
					}
					before := *t
					t.Add(name)
					return *t != before
				})
				if !ok || t.IsEmpty() {
					return false
				}
				s.Types = t
				return true
			}
			return false

		case "const":
			v, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw[vs:ve]))
			if err != nil {
				return false
			}
			s.Const = &v
			return true

		case "enum":
			if vk != '[' {
				return false
			}
			e, ok := fc.compileEnum(raw[vs:ve])
			if !ok {
				return false
			}
			s.Enum = e
			return true

		case "allOf":
			arr, ok := fc.compileSchemaArray(vs, ve, vk, depth)
			if !ok {
				return false
			}
			s.AllOf = arr
			return true
		case "anyOf":
			arr, ok := fc.compileSchemaArray(vs, ve, vk, depth)
			if !ok {
				return false
			}
			s.AnyOf = arr
			return true
		case "oneOf":
			arr, ok := fc.compileSchemaArray(vs, ve, vk, depth)
			if !ok {
				return false
			}
			s.OneOf = arr
			return true
		case "not":
			sub, ok := fc.compileSubschema(vs, ve, vk, depth)
			if !ok {
				return false
			}
			s.Not = sub
			return true
		case "if":
			hasIf, ifSpan = true, byteSpan{vs, ve, vk}
			return true
		case "then":
			hasThen, thenSpan = true, byteSpan{vs, ve, vk}
			return true
		case "else":
			hasElse, elseSpan = true, byteSpan{vs, ve, vk}
			return true

		case "properties":
			if vk != '{' {
				return false
			}
			props := make(map[string]*jsonschema.Schema, 8)
			ok := forEachObjectField(raw, vs, ve, func(pks, pke int, pkEsc bool, pvs, pve int, pvk byte) bool {
				pname, ok := decodeJSONString(raw, pks, pke, pkEsc)
				if !ok {
					return false
				}
				sub, ok := fc.compileSubschema(pvs, pve, pvk, depth)
				if !ok {
					return false
				}
				props[pname] = sub
				return true
			})
			if !ok {
				return false
			}
			s.Properties = props
			return true

		case "patternProperties":
			if vk != '{' {
				return false
			}
			pats := make(map[jsonschema.Regexp]*jsonschema.Schema, 4)
			ok := forEachObjectField(raw, vs, ve, func(pks, pke int, pkEsc bool, pvs, pve int, pvk byte) bool {
				pat, ok := decodeJSONString(raw, pks, pke, pkEsc)
				if !ok {
					return false
				}
				re, ok := fc.compileRegexp(pat)
				if !ok {
					return false
				}
				sub, ok := fc.compileSubschema(pvs, pve, pvk, depth)
				if !ok {
					return false
				}
				pats[re] = sub
				return true
			})
			if !ok {
				return false
			}
			s.PatternProperties = pats
			return true

		case "additionalProperties":
			if vk == 't' {
				s.AdditionalProperties = true
				return true
			}
			if vk == 'f' {
				s.AdditionalProperties = false
				return true
			}
			if vk == '{' {
				sub, ok := fc.compileSubschema(vs, ve, vk, depth)
				if !ok {
					return false
				}
				s.AdditionalProperties = sub
				return true
			}
			return false

		case "required":
			arr, ok := fc.decodeStringArray(vs, ve, vk)
			if !ok {
				return false
			}
			s.Required = arr
			return true

		case "minProperties":
			n, ok := parseNonNegInt(raw[vs:ve], vk)
			if !ok {
				return false
			}
			s.MinProperties = &n
			return true
		case "maxProperties":
			n, ok := parseNonNegInt(raw[vs:ve], vk)
			if !ok {
				return false
			}
			s.MaxProperties = &n
			return true

		case "propertyNames":
			sub, ok := fc.compileSubschema(vs, ve, vk, depth)
			if !ok {
				return false
			}
			s.PropertyNames = sub
			return true

		case "dependentRequired":
			if vk != '{' {
				return false
			}
			dep := make(map[string][]string, 4)
			ok := forEachObjectField(raw, vs, ve, func(dks, dke int, dkEsc bool, dvs, dve int, dvk byte) bool {
				pname, ok := decodeJSONString(raw, dks, dke, dkEsc)
				if !ok {
					return false
				}
				reqs, ok := fc.decodeStringArray(dvs, dve, dvk)
				if !ok {
					return false
				}
				dep[pname] = reqs
				return true
			})
			if !ok {
				return false
			}
			s.DependentRequired = dep
			return true

		case "dependentSchemas":
			if vk != '{' {
				return false
			}
			dep := make(map[string]*jsonschema.Schema, 4)
			ok := forEachObjectField(raw, vs, ve, func(dks, dke int, dkEsc bool, dvs, dve int, dvk byte) bool {
				pname, ok := decodeJSONString(raw, dks, dke, dkEsc)
				if !ok {
					return false
				}
				sub, ok := fc.compileSubschema(dvs, dve, dvk, depth)
				if !ok {
					return false
				}
				dep[pname] = sub
				return true
			})
			if !ok {
				return false
			}
			s.DependentSchemas = dep
			return true

		case "items":
			sub, ok := fc.compileSubschema(vs, ve, vk, depth)
			if !ok {
				return false
			}
			s.Items2020 = sub
			return true

		case "prefixItems":
			arr, ok := fc.compileSchemaArray(vs, ve, vk, depth)
			if !ok {
				return false
			}
			s.PrefixItems = arr
			return true

		case "minItems":
			n, ok := parseNonNegInt(raw[vs:ve], vk)
			if !ok {
				return false
			}
			s.MinItems = &n
			return true
		case "maxItems":
			n, ok := parseNonNegInt(raw[vs:ve], vk)
			if !ok {
				return false
			}
			s.MaxItems = &n
			return true
		case "uniqueItems":
			if vk == 't' {
				s.UniqueItems = true
				return true
			}
			if vk == 'f' {
				s.UniqueItems = false
				return true
			}
			return false
		case "contains":
			sub, ok := fc.compileSubschema(vs, ve, vk, depth)
			if !ok {
				return false
			}
			hasContains = true
			s.Contains = sub
			return true
		case "minContains":
			n, ok := parseNonNegInt(raw[vs:ve], vk)
			if !ok {
				return false
			}
			minContains = &n
			return true
		case "maxContains":
			n, ok := parseNonNegInt(raw[vs:ve], vk)
			if !ok {
				return false
			}
			maxContains = &n
			return true

		case "minLength":
			n, ok := parseNonNegInt(raw[vs:ve], vk)
			if !ok {
				return false
			}
			s.MinLength = &n
			return true
		case "maxLength":
			n, ok := parseNonNegInt(raw[vs:ve], vk)
			if !ok {
				return false
			}
			s.MaxLength = &n
			return true
		case "pattern":
			if vk != '"' {
				return false
			}
			_, esc, ok := scanString(raw, vs)
			if !ok {
				return false
			}
			pat, ok := decodeJSONString(raw, vs, ve, esc)
			if !ok {
				return false
			}
			re, ok := fc.compileRegexp(pat)
			if !ok {
				return false
			}
			s.Pattern = re
			return true

		case "minimum":
			r, ok := parseRat(raw[vs:ve], vk)
			if !ok {
				return false
			}
			s.Minimum = r
			return true
		case "maximum":
			r, ok := parseRat(raw[vs:ve], vk)
			if !ok {
				return false
			}
			s.Maximum = r
			return true
		case "exclusiveMinimum":
			r, ok := parseRat(raw[vs:ve], vk)
			if !ok {
				return false
			}
			s.ExclusiveMinimum = r
			return true
		case "exclusiveMaximum":
			r, ok := parseRat(raw[vs:ve], vk)
			if !ok {
				return false
			}
			s.ExclusiveMaximum = r
			return true
		case "multipleOf":
			r, ok := parseRat(raw[vs:ve], vk)
			if !ok || r.Sign() <= 0 {
				return false
			}
			s.MultipleOf = r
			return true

		case "title":
			if vk == '"' {
				_, esc, ok := scanString(raw, vs)
				if !ok {
					return false
				}
				str, ok := decodeJSONString(raw, vs, ve, esc)
				if !ok {
					return false
				}
				s.Title = str
				return true
			}
			return false
		case "description":
			if vk == '"' {
				_, esc, ok := scanString(raw, vs)
				if !ok {
					return false
				}
				str, ok := decodeJSONString(raw, vs, ve, esc)
				if !ok {
					return false
				}
				s.Description = str
				return true
			}
			return false
		case "default":
			v, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw[vs:ve]))
			if err != nil {
				return false
			}
			s.Default = &v
			return true
		case "$comment":
			if vk == '"' {
				_, esc, ok := scanString(raw, vs)
				if !ok {
					return false
				}
				str, ok := decodeJSONString(raw, vs, ve, esc)
				if !ok {
					return false
				}
				s.Comment = str
				return true
			}
			return false
		case "readOnly":
			if vk == 't' {
				s.ReadOnly = true
				return true
			}
			if vk == 'f' {
				s.ReadOnly = false
				return true
			}
			return false
		case "writeOnly":
			if vk == 't' {
				s.WriteOnly = true
				return true
			}
			if vk == 'f' {
				s.WriteOnly = false
				return true
			}
			return false
		case "deprecated":
			if vk == 't' {
				s.Deprecated = true
				return true
			}
			if vk == 'f' {
				s.Deprecated = false
				return true
			}
			return false
		case "examples":
			if vk != '[' {
				return false
			}
			v, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw[vs:ve]))
			if err != nil {
				return false
			}
			arr, ok := v.([]any)
			if !ok {
				return false
			}
			s.Examples = arr
			return true
		case "format":
			// In default Draft 2020-12 (assertFormat=false), format is a non-assertive annotation.
			return vk == '"'
		default:
			// Unknown extension annotations (e.g. x-*) are ignored in Draft 2020-12.
			return true
		}
	})
	if !ok {
		return false
	}
	_ = seenFields

	if hasContains {
		s.MinContains = minContains
		s.MaxContains = maxContains
	}
	if hasIf {
		sub, ok := fc.compileSubschema(ifSpan.start, ifSpan.end, ifSpan.kind, depth)
		if !ok {
			return false
		}
		s.If = sub
		if hasThen && (sub.Bool == nil || *sub.Bool) {
			tSub, ok := fc.compileSubschema(thenSpan.start, thenSpan.end, thenSpan.kind, depth)
			if !ok {
				return false
			}
			s.Then = tSub
		}
		if hasElse && (sub.Bool == nil || !*sub.Bool) {
			eSub, ok := fc.compileSubschema(elseSpan.start, elseSpan.end, elseSpan.kind, depth)
			if !ok {
				return false
			}
			s.Else = eSub
		}
	}
	return true
}

func (fc *fastCompiler) compileSchemaArray(vs, ve int, vk byte, depth int) ([]*jsonschema.Schema, bool) {
	if vk != '[' {
		return nil, false
	}
	var out []*jsonschema.Schema
	ok := forEachArrayElem(fc.raw, vs, ve, func(_ int, es, ee int, ek byte) bool {
		sub, ok := fc.compileSubschema(es, ee, ek, depth)
		if !ok {
			return false
		}
		out = append(out, sub)
		return true
	})
	if !ok || len(out) == 0 {
		return nil, false
	}
	return out, true
}

func (fc *fastCompiler) decodeStringArray(vs, ve int, vk byte) ([]string, bool) {
	if vk != '[' {
		return nil, false
	}
	var out []string
	ok := forEachArrayElem(fc.raw, vs, ve, func(_ int, es, ee int, ek byte) bool {
		if ek != '"' {
			return false
		}
		_, esc, ok := scanString(fc.raw, es)
		if !ok {
			return false
		}
		str, ok := decodeJSONString(fc.raw, es, ee, esc)
		if !ok {
			return false
		}
		out = append(out, str)
		return true
	})
	if !ok {
		return nil, false
	}
	return out, true
}

func parseNonNegInt(b []byte, kind byte) (int, bool) {
	if kind != '0' {
		return 0, false
	}
	if n, err := strconv.Atoi(string(b)); err == nil && n >= 0 {
		return n, true
	}
	// Handle integral floats like 2.0.
	r, ok := new(big.Rat).SetString(string(b))
	if !ok || !r.IsInt() || r.Sign() < 0 || !r.Num().IsInt64() {
		return 0, false
	}
	v := r.Num().Int64()
	if v > int64(^uint(0)>>1) {
		return 0, false
	}
	return int(v), true
}

func parseRat(b []byte, kind byte) (*big.Rat, bool) {
	if kind != '0' {
		return nil, false
	}
	r, ok := new(big.Rat).SetString(string(b))
	return r, ok
}

func escapePointerToken(tok string) string {
	if !strings.ContainsAny(tok, "~/") {
		return tok
	}
	tok = strings.ReplaceAll(tok, "~", "~0")
	return strings.ReplaceAll(tok, "/", "~1")
}

func unescapePointerToken(tok string) (string, bool) {
	var sb strings.Builder
	sb.Grow(len(tok))
	for i := 0; i < len(tok); i++ {
		if tok[i] != '~' {
			sb.WriteByte(tok[i])
			continue
		}
		if i+1 >= len(tok) {
			return "", false
		}
		switch tok[i+1] {
		case '0':
			sb.WriteByte('~')
		case '1':
			sb.WriteByte('/')
		default:
			return "", false
		}
		i++
	}
	return sb.String(), true
}
