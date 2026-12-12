// Package schemacompile compiles JSON Schema documents into jsonschema/v6
// graphs using a single-pass forward-cursor parser, slab allocation, and
// optional cross-document $defs caching, falling back transparently to an
// offline Draft 2020-12 jsonschema.NewCompiler for unsupported dialects or
// keywords.
package schemacompile

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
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
	boxedTrue  any = true
	boxedFalse any = false
	boxedNil   any = nil

	singleTypePtrs map[string]*jsonschema.Types
	smallInts      [256]int
	smallIntStrs   [256]string
	ratZero        = big.NewRat(0, 1)
	ratOne         = big.NewRat(1, 1)

	smallEnumMu    sync.RWMutex
	smallEnumCache = make(map[string]*jsonschema.Enum, 64)
)

const maxSmallEnumCacheEntries = 256
const maxSmallEnumRawLen = 256

func init() {
	singleTypePtrs = make(map[string]*jsonschema.Types, 7)
	for _, name := range []string{"null", "boolean", "number", "integer", "string", "array", "object"} {
		t := new(jsonschema.Types)
		t.Add(name)
		singleTypePtrs[name] = t
	}
	for i := range smallInts {
		smallInts[i] = i
		smallIntStrs[i] = strconv.Itoa(i)
	}
}

func smallItoa(i int) string {
	if i >= 0 && i < len(smallIntStrs) {
		return smallIntStrs[i]
	}
	return strconv.Itoa(i)
}

func boxAny(v any) *any {
	switch x := v.(type) {
	case nil:
		return &boxedNil
	case bool:
		if x {
			return &boxedTrue
		}
		return &boxedFalse
	default:
		out := v
		return &out
	}
}

// offlineLoader rejects all external schema URL loads to preserve the
// toolkit's offline / no-network and no-filesystem-read boundaries.
type offlineLoader struct{}

func (offlineLoader) Load(url string) (any, error) {
	return nil, fmt.Errorf("schemacompile: external schema loading is disabled for %s", url)
}

// Cache safely shares compiled cross-document $defs, enums, and regular
// expressions across multiple Compile / CompileValue calls.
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

// Options configures compilation behavior for CompileWithOptions.
type Options struct {
	// DeduplicateSubtrees shares a single *jsonschema.Schema pointer for
	// identical inline subschemas within a document using a single-pass
	// prefix-indexed matcher. This significantly reduces compile time, heap
	// usage, and GC pressure on large flattened CRD schemas without $defs;
	// deduplicated inline subschemas retain the Location of their first
	// occurrence rather than distinct per-path Locations.
	//
	// When false (the default for Compile and CompileValue), every inline
	// node receives its exact jsonschema/v6 JSON Pointer Location.
	DeduplicateSubtrees bool
}

// Compile compiles raw JSON Schema bytes into a *jsonschema.Schema, preserving
// exact jsonschema/v6 JSON Pointer Locations on every node. Unsupported
// dialects, external references, or complex keywords fall back transparently
// to an offline Draft 2020-12 jsonschema.NewCompiler.
func Compile(url string, raw []byte) (*jsonschema.Schema, error) {
	return (*Cache)(nil).CompileWithOptions(url, raw, Options{})
}

// CompileWithOptions compiles raw JSON Schema bytes with the given Options.
func CompileWithOptions(url string, raw []byte, opts Options) (*jsonschema.Schema, error) {
	return (*Cache)(nil).CompileWithOptions(url, raw, opts)
}

// Compile compiles raw JSON Schema bytes using c to share identical $defs,
// enums, and regular expressions across schemas.
func (c *Cache) Compile(url string, raw []byte) (*jsonschema.Schema, error) {
	return c.CompileWithOptions(url, raw, Options{})
}

// CompileWithOptions compiles raw JSON Schema bytes using c and opts.
func (c *Cache) CompileWithOptions(url string, raw []byte, opts Options) (*jsonschema.Schema, error) {
	if s, ok := c.tryFastCompile(url, raw, opts); ok {
		return s, nil
	}
	return fallbackCompile(url, raw)
}

func fallbackCompile(url string, raw []byte) (*jsonschema.Schema, error) {
	val, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	return fallbackCompileValue(url, val)
}

func fallbackCompileValue(url string, val any) (*jsonschema.Schema, error) {
	comp := jsonschema.NewCompiler()
	comp.DefaultDraft(jsonschema.Draft2020)
	comp.UseLoader(offlineLoader{})
	if err := comp.AddResource(url, val); err != nil {
		return nil, err
	}
	return comp.Compile(url)
}

func isHexDigit(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

func hasValidPercentEscapes(s string) bool {
	for i := strings.IndexByte(s, '%'); i >= 0; {
		if i+2 >= len(s) || !isHexDigit(s[i+1]) || !isHexDigit(s[i+2]) {
			return false
		}
		next := strings.IndexByte(s[i+3:], '%')
		if next < 0 {
			return true
		}
		i += 3 + next
	}
	return true
}

func isSafeFastAuthority(auth string) bool {
	if auth == "" {
		return true
	}
	host := auth
	if colon := strings.IndexByte(auth, ':'); colon >= 0 {
		host = auth[:colon]
		port := auth[colon+1:]
		if port == "" {
			return false
		}
		for i := range len(port) {
			if port[i] < '0' || port[i] > '9' {
				return false
			}
		}
	}
	for i := range len(host) {
		c := host[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '.' || c == '_' || c == '~') {
			return false
		}
	}
	return true
}

func isMetaSchemaHostURL(u string) bool {
	colon := strings.IndexByte(u, ':')
	if colon <= 0 {
		return false
	}
	scheme := u[:colon]
	if !strings.EqualFold(scheme, "http") && !strings.EqualFold(scheme, "https") {
		return false
	}
	rest := u[colon+1:]
	if !strings.HasPrefix(rest, "//") {
		return false
	}
	auth := rest[2:]
	if idx := strings.IndexAny(auth, "/?"); idx >= 0 {
		auth = auth[:idx]
	}
	if port := strings.IndexByte(auth, ':'); port >= 0 {
		auth = auth[:port]
	}
	return strings.EqualFold(auth, "json-schema.org")
}

// isSafeFastURI checks a strict ASCII subset of URIs / URI references that
// net/url.Parse and jsonschema/v6 uri-reference validation are guaranteed to
// accept without error. Anything outside this subset returns false so callers
// fall back to jsonschema/v6 for authoritative validation.
func isSafeFastURI(s string, requireScheme bool) bool {
	if s == "" || strings.IndexByte(s, '#') >= 0 || !hasValidPercentEscapes(s) {
		return false
	}
	if len(s) >= 3 && s[1] == ':' && s[2] == '\\' {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if c <= ' ' || c >= 0x7f || c == '\\' {
			return false
		}
	}
	rest := s
	hasScheme := false
	for i := range len(s) {
		c := s[i]
		if c == ':' {
			if i == 0 {
				return false
			}
			hasScheme = true
			rest = s[i+1:]
			break
		}
		if c == '/' || c == '?' {
			break
		}
		if i == 0 {
			if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')) {
				break
			}
		} else if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '+' || c == '-' || c == '.') {
			break
		}
	}
	if requireScheme && !hasScheme {
		return false
	}
	if !hasScheme {
		// Go's net/url.Parse rejects ':' in the first path segment of a relative URI.
		for i := 0; i < len(rest) && rest[i] != '/' && rest[i] != '?'; i++ {
			if rest[i] == ':' {
				return false
			}
		}
	}
	if q := strings.IndexByte(rest, '?'); q >= 0 {
		rest = rest[:q]
	}
	if strings.HasPrefix(rest, "//") {
		auth := rest[2:]
		if slash := strings.IndexByte(auth, '/'); slash >= 0 {
			auth = auth[:slash]
		}
		if !isSafeFastAuthority(auth) {
			return false
		}
	}
	return true
}

// hasURIScheme checks whether u is an absolute URI safe for the fast path:
// valid RFC 3986 scheme, safe authority/port, no control characters or
// fragment, excluding Windows drive-letter paths and json-schema.org URLs
// (which include built-in metaschemas rejected by jsonschema/v6 AddResource).
func hasURIScheme(u string) bool {
	if !isSafeFastURI(u, true) || isMetaSchemaHostURL(u) {
		return false
	}
	return true
}

func isDraft2020URL(s string) bool {
	s = strings.TrimSuffix(s, "#")
	return s == "https://json-schema.org/draft/2020-12/schema" || s == "http://json-schema.org/draft/2020-12/schema"
}

func isValidFastID(id string) bool {
	return isSafeFastURI(id, false)
}

type rawSpan struct {
	start, end int
	kind       byte
}

type pendingRef struct {
	owner   *jsonschema.Schema
	defName string
}

type locFixup struct {
	s        *jsonschema.Schema
	off, end int
}

const locChunkLimit = 64 * 1024

type schemaAlloc struct {
	slab            []jsonschema.Schema
	nextSlabSize    int
	schemaSliceSlab []*jsonschema.Schema
	strSliceSlab    []string
	intSlab         []int
	pathBuf         []byte
	locBuf          []byte
	locFixups       []locFixup
}

func (a *schemaAlloc) initPath(baseURL string) {
	a.nextSlabSize = 64
	a.pathBuf = make([]byte, 0, len(baseURL)+128)
	a.pathBuf = append(a.pathBuf, baseURL...)
	a.pathBuf = append(a.pathBuf, '#')
	a.locBuf = make([]byte, 0, 4096)
	a.locFixups = make([]locFixup, 0, 64)
}

func (a *schemaAlloc) allocSchema() *jsonschema.Schema {
	if len(a.slab) == 0 {
		sz := a.nextSlabSize
		if sz <= 0 {
			sz = 64
		}
		a.slab = make([]jsonschema.Schema, sz)
		if sz < 256 {
			a.nextSlabSize = sz * 2
		}
	}
	s := &a.slab[0]
	a.slab = a.slab[1:]
	s.DraftVersion = draft2020Version
	off := len(a.locBuf)
	a.locBuf = append(a.locBuf, a.pathBuf...)
	a.locFixups = append(a.locFixups, locFixup{s: s, off: off, end: len(a.locBuf)})
	if len(a.locBuf) >= locChunkLimit {
		a.flushLocations()
	}
	return s
}

func (a *schemaAlloc) flushLocations() {
	if len(a.locFixups) == 0 {
		return
	}
	chunk := string(a.locBuf)
	for _, f := range a.locFixups {
		f.s.Location = chunk[f.off:f.end]
	}
	a.locBuf = a.locBuf[:0]
	a.locFixups = a.locFixups[:0]
}

func (a *schemaAlloc) allocInt(n int) *int {
	if n >= 0 && n < len(smallInts) {
		return &smallInts[n]
	}
	if len(a.intSlab) == 0 {
		a.intSlab = make([]int, 256)
	}
	p := &a.intSlab[0]
	a.intSlab = a.intSlab[1:]
	*p = n
	return p
}

func (a *schemaAlloc) copySchemaSlice(items []*jsonschema.Schema) []*jsonschema.Schema {
	n := len(items)
	if n == 0 {
		return nil
	}
	if n > len(a.schemaSliceSlab) {
		sz := 512
		if n > sz {
			sz = n
		}
		a.schemaSliceSlab = make([]*jsonschema.Schema, sz)
	}
	out := a.schemaSliceSlab[:n:n]
	copy(out, items)
	a.schemaSliceSlab = a.schemaSliceSlab[n:]
	return out
}

func (a *schemaAlloc) copyStringSlice(items []string) []string {
	n := len(items)
	if n == 0 {
		return nil
	}
	if n > len(a.strSliceSlab) {
		sz := 512
		if n > sz {
			sz = n
		}
		a.strSliceSlab = make([]string, sz)
	}
	out := a.strSliceSlab[:n:n]
	copy(out, items)
	a.strSliceSlab = a.strSliceSlab[n:]
	return out
}

const dedupPrefixLen = 40

type dedupEntry struct {
	start, end int
	schema     *jsonschema.Schema
}

type dedupBucket struct {
	first dedupEntry
	extra []dedupEntry
}

type fastCompiler struct {
	schemaAlloc
	url          string
	src          string
	cache        *Cache
	dedup        bool
	dedupPrefix  map[string]dedupBucket
	dedupEmpty   *jsonschema.Schema
	dedupTrue    *jsonschema.Schema
	dedupFalse   *jsonschema.Schema
	dedupTypes   map[string]*jsonschema.Schema
	defsRaw      map[string]rawSpan
	defsCompiled  map[string]*jsonschema.Schema
	defsInProg    map[string]bool
	pendingRefs   []pendingRef
	boundRefCount int
	localEnums    map[string]*jsonschema.Enum
	localRegexps map[string]*regexp.Regexp
	rootSchema   *jsonschema.Schema
	rootSeenDefs bool
}

func (fc *fastCompiler) compileEnum(rawArr string) (*jsonschema.Enum, bool) {
	if fc.localEnums != nil {
		if e, ok := fc.localEnums[rawArr]; ok {
			return e, true
		}
	}
	if fc.cache != nil {
		fc.cache.mu.RLock()
		e, ok := fc.cache.enums[rawArr]
		fc.cache.mu.RUnlock()
		if ok {
			if fc.localEnums == nil {
				fc.localEnums = make(map[string]*jsonschema.Enum, 16)
			}
			fc.localEnums[rawArr] = e
			return e, true
		}
	}
	if len(rawArr) <= maxSmallEnumRawLen {
		smallEnumMu.RLock()
		e, ok := smallEnumCache[rawArr]
		smallEnumMu.RUnlock()
		if ok {
			if fc.localEnums == nil {
				fc.localEnums = make(map[string]*jsonschema.Enum, 16)
			}
			fc.localEnums[rawArr] = e
			return e, true
		}
	}
	// Compile via offline jsonschema.NewCompiler so unexported Enum.types is exact.
	var buf bytes.Buffer
	buf.Grow(len(rawArr) + 10)
	buf.WriteString(`{"enum":`)
	buf.WriteString(rawArr)
	buf.WriteByte('}')
	s, err := fallbackCompile("urn:schemacompile:enum", buf.Bytes())
	if err != nil || s.Enum == nil {
		return nil, false
	}
	if fc.localEnums == nil {
		fc.localEnums = make(map[string]*jsonschema.Enum, 16)
	}
	key := rawArr
	if fc.cache != nil || len(rawArr) <= maxSmallEnumRawLen {
		key = strings.Clone(rawArr)
	}
	fc.localEnums[key] = s.Enum
	if fc.cache != nil {
		fc.cache.mu.Lock()
		fc.cache.enums[key] = s.Enum
		fc.cache.mu.Unlock()
	}
	if len(rawArr) <= maxSmallEnumRawLen {
		smallEnumMu.Lock()
		if len(smallEnumCache) < maxSmallEnumCacheEntries {
			smallEnumCache[key] = s.Enum
		}
		smallEnumMu.Unlock()
	}
	return s.Enum, true
}

func (fc *fastCompiler) compileRegexp(pat string) (*regexp.Regexp, bool) {
	if fc.localRegexps != nil {
		if re, ok := fc.localRegexps[pat]; ok {
			return re, true
		}
	}
	if fc.cache != nil {
		fc.cache.mu.RLock()
		re, ok := fc.cache.regexps[pat]
		fc.cache.mu.RUnlock()
		if ok {
			if fc.localRegexps == nil {
				fc.localRegexps = make(map[string]*regexp.Regexp, 16)
			}
			fc.localRegexps[pat] = re
			return re, true
		}
	}
	re, err := regexp.Compile(pat)
	if err != nil {
		return nil, false
	}
	if fc.localRegexps == nil {
		fc.localRegexps = make(map[string]*regexp.Regexp, 16)
	}
	key := pat
	if fc.cache != nil {
		key = strings.Clone(pat)
	}
	fc.localRegexps[key] = re
	if fc.cache != nil {
		fc.cache.mu.Lock()
		fc.cache.regexps[key] = re
		fc.cache.mu.Unlock()
	}
	return re, true
}

func (c *Cache) tryFastCompile(url string, raw []byte, opts Options) (*jsonschema.Schema, bool) {
	if !hasURIScheme(url) || len(raw) == 0 {
		return nil, false
	}
	src := string(raw)
	i := skipWS(src, 0)
	n := len(src)
	if i >= n {
		return nil, false
	}
	switch src[i] {
	case 't':
		if i+4 <= n && src[i:i+4] == "true" && skipWS(src, i+4) == n {
			return &jsonschema.Schema{DraftVersion: draft2020Version, Location: url + "#", Bool: &boolTrue}, true
		}
		return nil, false
	case 'f':
		if i+5 <= n && src[i:i+5] == "false" && skipWS(src, i+5) == n {
			return &jsonschema.Schema{DraftVersion: draft2020Version, Location: url + "#", Bool: &boolFalse}, true
		}
		return nil, false
	case '{':
	default:
		return nil, false
	}

	fc := &fastCompiler{
		url:   url,
		src:   src,
		cache: c,
		dedup: opts.DeduplicateSubtrees,
	}
	if fc.dedup {
		fc.dedupPrefix = make(map[string]dedupBucket, 64)
		fc.dedupTypes = make(map[string]*jsonschema.Schema, 7)
	}
	fc.initPath(url)

	fc.rootSchema = fc.allocSchema()
	next, ok := fc.compileObjectAt(fc.rootSchema, i, true, 0)
	if !ok || skipWS(src, next) != n {
		return nil, false
	}

	// If Cache is enabled and root had $defs, compile all $defs through Cache
	// (using isolated per-def string copies on cache miss so Cache never pins src).
	if len(fc.defsRaw) > 0 {
		if fc.defsCompiled == nil {
			fc.defsCompiled = make(map[string]*jsonschema.Schema, len(fc.defsRaw))
		}
		fc.defsInProg = make(map[string]bool, 8)
		for name := range fc.defsRaw {
			if _, done := fc.defsCompiled[name]; !done {
				if _, ok := fc.compileDefCached(name, 0); !ok {
					return nil, false
				}
			}
		}
	}

	// Patch all deferred #/$defs/<name> references collected during the single pass.
	for _, pr := range fc.pendingRefs {
		target, exists := fc.defsCompiled[pr.defName]
		if !exists {
			return nil, false
		}
		pr.owner.Ref = target
	}

	fc.flushLocations()
	return fc.rootSchema, true
}

func (fc *fastCompiler) bindRef(owner *jsonschema.Schema, refStr string) bool {
	fc.boundRefCount++
	if refStr == "#" {
		owner.Ref = fc.rootSchema
		return true
	}
	name, ok := decodeDefRef(refStr)
	if !ok {
		return false
	}
	if fc.defsCompiled != nil {
		if target, exists := fc.defsCompiled[name]; exists {
			owner.Ref = target
			return true
		}
	}
	fc.pendingRefs = append(fc.pendingRefs, pendingRef{owner: owner, defName: name})
	return true
}

// parseDefsDirect compiles the root "$defs" object in a single forward pass
// when no cross-document Cache is active.
func (fc *fastCompiler) parseDefsDirect(i int, depth int) (int, bool) {
	s := fc.src
	n := len(s)
	if i >= n || s[i] != '{' {
		return 0, false
	}
	if fc.defsCompiled == nil {
		fc.defsCompiled = make(map[string]*jsonschema.Schema, 32)
	}
	i = skipWS(s, i+1)
	if i < n && s[i] == '}' {
		return i + 1, true
	}
	baseMark := len(fc.pathBuf)
	fc.pathBuf = append(fc.pathBuf, "/$defs/"...)
	prefixMark := len(fc.pathBuf)
	for {
		name, next, ok := parseString(s, i)
		if !ok {
			fc.pathBuf = fc.pathBuf[:baseMark]
			return 0, false
		}
		i = skipWS(s, next)
		if i >= n || s[i] != ':' {
			fc.pathBuf = fc.pathBuf[:baseMark]
			return 0, false
		}
		i = skipWS(s, i+1)
		if i >= n {
			fc.pathBuf = fc.pathBuf[:baseMark]
			return 0, false
		}
		fc.pathBuf = appendEscapedPointerToken(fc.pathBuf[:prefixMark], name)
		if _, dup := fc.defsCompiled[name]; dup {
			fc.pathBuf = fc.pathBuf[:baseMark]
			return 0, false
		}
		slot := fc.allocSchema()
		fc.defsCompiled[name] = slot
		switch s[i] {
		case 't':
			if i+4 > n || s[i:i+4] != "true" {
				fc.pathBuf = fc.pathBuf[:baseMark]
				return 0, false
			}
			slot.Bool = &boolTrue
			i += 4
		case 'f':
			if i+5 > n || s[i:i+5] != "false" {
				fc.pathBuf = fc.pathBuf[:baseMark]
				return 0, false
			}
			slot.Bool = &boolFalse
			i += 5
		case '{':
			i, ok = fc.compileObjectAt(slot, i, false, depth+1)
			if !ok {
				fc.pathBuf = fc.pathBuf[:baseMark]
				return 0, false
			}
		default:
			fc.pathBuf = fc.pathBuf[:baseMark]
			return 0, false
		}
		i = skipWS(s, i)
		if i >= n {
			fc.pathBuf = fc.pathBuf[:baseMark]
			return 0, false
		}
		if s[i] == ',' {
			i = skipWS(s, i+1)
			continue
		}
		if s[i] == '}' {
			fc.pathBuf = fc.pathBuf[:baseMark]
			return i + 1, true
		}
		fc.pathBuf = fc.pathBuf[:baseMark]
		return 0, false
	}
}

// indexDefsForCache records byte spans of each root "$defs" entry so
// cross-document Cache lookups can skip parsing cached definitions entirely.
func (fc *fastCompiler) indexDefsForCache(i int) (int, bool) {
	s := fc.src
	n := len(s)
	if i >= n || s[i] != '{' {
		return 0, false
	}
	if fc.defsRaw == nil {
		fc.defsRaw = make(map[string]rawSpan, 32)
	}
	i = skipWS(s, i+1)
	if i < n && s[i] == '}' {
		return i + 1, true
	}
	for {
		name, next, ok := parseString(s, i)
		if !ok {
			return 0, false
		}
		i = skipWS(s, next)
		if i >= n || s[i] != ':' {
			return 0, false
		}
		vs := skipWS(s, i+1)
		if vs >= n {
			return 0, false
		}
		vk := s[vs]
		ve, ok := skipValue(s, vs, 0)
		if !ok {
			return 0, false
		}
		fc.defsRaw[name] = rawSpan{start: vs, end: ve, kind: vk}
		i = skipWS(s, ve)
		if i >= n {
			return 0, false
		}
		if s[i] == ',' {
			i = skipWS(s, i+1)
			continue
		}
		if s[i] == '}' {
			return i + 1, true
		}
		return 0, false
	}
}

func (fc *fastCompiler) compileDefCached(name string, depth int) (*jsonschema.Schema, bool) {
	if compiled, exists := fc.defsCompiled[name]; exists {
		return compiled, true
	}
	span, exists := fc.defsRaw[name]
	if !exists {
		return nil, false
	}
	if span.kind == 't' {
		mark := len(fc.pathBuf)
		fc.pathBuf = append(fc.pathBuf, "/$defs/"...)
		fc.pathBuf = appendEscapedPointerToken(fc.pathBuf, name)
		slot := fc.allocSchema()
		slot.Bool = &boolTrue
		fc.pathBuf = fc.pathBuf[:mark]
		fc.defsCompiled[name] = slot
		return slot, true
	}
	if span.kind == 'f' {
		mark := len(fc.pathBuf)
		fc.pathBuf = append(fc.pathBuf, "/$defs/"...)
		fc.pathBuf = appendEscapedPointerToken(fc.pathBuf, name)
		slot := fc.allocSchema()
		slot.Bool = &boolFalse
		fc.pathBuf = fc.pathBuf[:mark]
		fc.defsCompiled[name] = slot
		return slot, true
	}
	if span.kind != '{' {
		return nil, false
	}

	rawSlice := fc.src[span.start:span.end]
	hasRef := strings.Index(rawSlice, `"$ref"`) >= 0
	hasUnicodeEscape := strings.Index(rawSlice, `\u`) >= 0
	cacheKey := ""
	canCache := fc.cache != nil && !hasUnicodeEscape
	if canCache {
		if !hasRef {
			cacheKey = rawSlice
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

	// On cache miss, compile from an isolated clone of this definition's JSON
	// so cached schemas never pin the parent document's byte buffer.
	defSrc := strings.Clone(rawSlice)
	sub := &fastCompiler{
		url:          fc.url,
		src:          defSrc,
		cache:        fc.cache,
		dedup:        fc.dedup,
		defsRaw:      fc.defsRaw,
		defsCompiled: fc.defsCompiled,
		defsInProg:   fc.defsInProg,
		localEnums:   fc.localEnums,
		localRegexps: fc.localRegexps,
		rootSchema:   fc.rootSchema,
	}
	if sub.dedup {
		sub.dedupPrefix = make(map[string]dedupBucket, 8)
		sub.dedupTypes = make(map[string]*jsonschema.Schema, 7)
	}
	sub.nextSlabSize = 16
	sub.pathBuf = make([]byte, 0, len(fc.url)+len(name)+64)
	sub.pathBuf = append(sub.pathBuf, fc.url...)
	sub.pathBuf = append(sub.pathBuf, "#/$defs/"...)
	sub.pathBuf = appendEscapedPointerToken(sub.pathBuf, name)
	sub.locBuf = make([]byte, 0, 512)
	sub.locFixups = make([]locFixup, 0, 16)

	slot := sub.allocSchema()
	fc.defsCompiled[name] = slot
	fc.defsInProg[name] = true
	next, ok := sub.compileObjectAt(slot, 0, false, depth+1)
	delete(fc.defsInProg, name)
	if !ok || next != len(defSrc) {
		return nil, false
	}
	// Defer any unresolved refs (e.g. mutual cycles between uncached $defs)
	// to the root resolution pass after all $defs have been compiled.
	if len(sub.pendingRefs) > 0 {
		if canCache {
			return nil, false
		}
		fc.pendingRefs = append(fc.pendingRefs, sub.pendingRefs...)
	}
	sub.flushLocations()
	fc.localEnums = sub.localEnums
	fc.localRegexps = sub.localRegexps

	if canCache && (hasRef || sub.boundRefCount == 0) {
		storedKey := cacheKey
		if !hasRef {
			storedKey = defSrc
		}
		fc.cache.mu.Lock()
		if existing, exists := fc.cache.subtrees[storedKey]; exists {
			fc.cache.mu.Unlock()
			fc.defsCompiled[name] = existing
			return existing, true
		}
		fc.cache.subtrees[storedKey] = slot
		fc.cache.mu.Unlock()
	}
	return slot, true
}

func (fc *fastCompiler) defCacheKeyWithRefs(self string, rawSlice string, depth int) (string, bool) {
	if depth > 100 {
		return "", false
	}
	const needle = `"$ref"`
	var deps []string
	for off := 0; ; {
		idx := strings.Index(rawSlice[off:], needle)
		if idx < 0 {
			break
		}
		p := skipWS(rawSlice, off+idx+len(needle))
		if p >= len(rawSlice) || rawSlice[p] != ':' {
			off += idx + len(needle)
			continue
		}
		p = skipWS(rawSlice, p+1)
		refStr, next, ok := parseString(rawSlice, p)
		if !ok {
			return "", false
		}
		depName, ok := decodeDefRef(refStr)
		if !ok || depName == self || fc.defsInProg[depName] {
			return "", false
		}
		deps = append(deps, depName)
		off = next
	}
	if len(deps) == 0 {
		return strings.Clone(rawSlice), true
	}
	fc.defsInProg[self] = true
	var sb strings.Builder
	sb.Grow(len(rawSlice) + len(deps)*20 + 1)
	sb.WriteString(rawSlice)
	sb.WriteByte(0)
	for _, dep := range deps {
		if fc.defsInProg[dep] {
			delete(fc.defsInProg, self)
			return "", false
		}
		target, ok := fc.compileDefCached(dep, depth+1)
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

// matchTypeOnlyAt checks whether s[i:] starts with a simple {"type":"<t>"}
// object (with optional whitespace) and returns the type name and end offset.
func matchTypeOnlyAt(s string, i int) (string, int, bool) {
	n := len(s)
	j := skipWS(s, i+1)
	if j+7 >= n || s[j] != '"' || s[j+1:j+6] != `type"` {
		return "", 0, false
	}
	j = skipWS(s, j+6)
	if j >= n || s[j] != ':' {
		return "", 0, false
	}
	j = skipWS(s, j+1)
	if j >= n || s[j] != '"' {
		return "", 0, false
	}
	tStart := j + 1
	k := tStart
	for k < n && k-tStart <= 8 && s[k] != '"' && s[k] != '\\' && s[k] >= 0x20 {
		k++
	}
	if k >= n || s[k] != '"' {
		return "", 0, false
	}
	tname := s[tStart:k]
	if _, valid := singleTypePtrs[tname]; !valid {
		return "", 0, false
	}
	j = skipWS(s, k+1)
	if j >= n || s[j] != '}' {
		return "", 0, false
	}
	return tname, j + 1, true
}

func (fc *fastCompiler) compileSubschemaAt(i int, depth int) (*jsonschema.Schema, int, bool) {
	if depth > 200 {
		return nil, 0, false
	}
	s := fc.src
	n := len(s)
	i = skipWS(s, i)
	if i >= n {
		return nil, 0, false
	}
	switch s[i] {
	case 't':
		if i+4 > n || s[i:i+4] != "true" {
			return nil, 0, false
		}
		if fc.dedup && fc.dedupTrue != nil {
			return fc.dedupTrue, i + 4, true
		}
		sch := fc.allocSchema()
		sch.Bool = &boolTrue
		if fc.dedup {
			fc.dedupTrue = sch
		}
		return sch, i + 4, true
	case 'f':
		if i+5 > n || s[i:i+5] != "false" {
			return nil, 0, false
		}
		if fc.dedup && fc.dedupFalse != nil {
			return fc.dedupFalse, i + 5, true
		}
		sch := fc.allocSchema()
		sch.Bool = &boolFalse
		if fc.dedup {
			fc.dedupFalse = sch
		}
		return sch, i + 5, true
	case '{':
		if fc.dedup {
			// Fast path 1: empty {} object.
			if j := skipWS(s, i+1); j < n && s[j] == '}' {
				if fc.dedupEmpty != nil {
					return fc.dedupEmpty, j + 1, true
				}
				sch := fc.allocSchema()
				fc.dedupEmpty = sch
				return sch, j + 1, true
			}
			// Fast path 2: simple {"type":"<t>"} leaf schema (0 pre-scan).
			if tname, end, ok := matchTypeOnlyAt(s, i); ok {
				if existing := fc.dedupTypes[tname]; existing != nil {
					return existing, end, true
				}
				sch := fc.allocSchema()
				sch.Types = singleTypePtrs[tname]
				fc.dedupTypes[tname] = sch
				return sch, end, true
			}
			// Fast path 3: 40-byte prefix index lookup. Unique subtrees skip
			// pre-scanning completely; prefix hits check exact byte equality
			// directly against already-validated candidate spans (no skipValue!).
			pfxEnd := i + dedupPrefixLen
			if pfxEnd > n {
				pfxEnd = n
			}
			pfx := s[i:pfxEnd]
			if bucket, hit := fc.dedupPrefix[pfx]; hit {
				candLen := bucket.first.end - bucket.first.start
				if i+candLen <= n && s[i:i+candLen] == s[bucket.first.start:bucket.first.end] {
					return bucket.first.schema, i + candLen, true
				}
				for _, cand := range bucket.extra {
					cl := cand.end - cand.start
					if i+cl <= n && s[i:i+cl] == s[cand.start:cand.end] {
						return cand.schema, i + cl, true
					}
				}
				// Prefix collision with distinct body: compile normally and register.
				sch := fc.allocSchema()
				next, ok := fc.compileObjectAt(sch, i, false, depth+1)
				if !ok {
					return nil, 0, false
				}
				bucket.extra = append(bucket.extra, dedupEntry{start: i, end: next, schema: sch})
				fc.dedupPrefix[pfx] = bucket
				return sch, next, true
			}
			sch := fc.allocSchema()
			next, ok := fc.compileObjectAt(sch, i, false, depth+1)
			if !ok {
				return nil, 0, false
			}
			if next-i >= 16 {
				fc.dedupPrefix[pfx] = dedupBucket{first: dedupEntry{start: i, end: next, schema: sch}}
			}
			return sch, next, true
		}
		sch := fc.allocSchema()
		next, ok := fc.compileObjectAt(sch, i, false, depth+1)
		if !ok {
			return nil, 0, false
		}
		return sch, next, true
	default:
		return nil, 0, false
	}
}

func (fc *fastCompiler) compileObjectAt(sch *jsonschema.Schema, i int, isRoot bool, depth int) (int, bool) {
	if depth > 200 {
		return 0, false
	}
	src := fc.src
	n := len(src)
	i = skipWS(src, i+1)
	if i < n && src[i] == '}' {
		return i + 1, true
	}

	var (
		refStr      string
		hasRef      bool
		thenSub     *jsonschema.Schema
		elseSub     *jsonschema.Schema
		minContains *int
		maxContains *int
	)
	baseMark := len(fc.pathBuf)

	for {
		key, next, ok := parseString(src, i)
		if !ok {
			return 0, false
		}
		i = skipWS(src, next)
		if i >= n || src[i] != ':' {
			return 0, false
		}
		i = skipWS(src, i+1)
		if i >= n {
			return 0, false
		}

		switch key {
		case "$schema":
			if !isRoot {
				return 0, false
			}
			val, next, ok := parseString(src, i)
			if !ok || !isDraft2020URL(val) {
				return 0, false
			}
			i = next

		case "$id":
			if !isRoot {
				return 0, false
			}
			id, next, ok := parseString(src, i)
			if !ok || !isValidFastID(id) {
				return 0, false
			}
			sch.ID = id
			i = next

		case "$defs":
			if !isRoot || fc.rootSeenDefs {
				return 0, false
			}
			fc.rootSeenDefs = true
			if fc.cache != nil {
				i, ok = fc.indexDefsForCache(i)
			} else {
				i, ok = fc.parseDefsDirect(i, depth)
			}
			if !ok {
				return 0, false
			}

		case "$dynamicRef", "$dynamicAnchor", "$recursiveRef", "$recursiveAnchor", "$anchor", "$vocabulary",
			"unevaluatedProperties", "unevaluatedItems", "definitions", "dependencies", "additionalItems",
			"contentEncoding", "contentMediaType", "contentSchema":
			return 0, false

		case "$ref":
			parsedRef, next, ok := parseString(src, i)
			if !ok {
				return 0, false
			}
			// Defer binding until object end so duplicate "$ref" keys follow
			// encoding/json last-key-wins semantics without leaving stale pendingRefs.
			refStr = parsedRef
			hasRef = true
			i = next

		case "type":
			if src[i] == '"' {
				tname, next, ok := parseString(src, i)
				if !ok {
					return 0, false
				}
				tp, valid := singleTypePtrs[tname]
				if !valid {
					return 0, false
				}
				sch.Types = tp
				i = next
			} else if src[i] == '[' {
				i = skipWS(src, i+1)
				if i >= n || src[i] == ']' {
					return 0, false
				}
				t := new(jsonschema.Types)
				for {
					tname, next, ok := parseString(src, i)
					if !ok {
						return 0, false
					}
					if _, valid := singleTypePtrs[tname]; !valid {
						return 0, false
					}
					before := *t
					t.Add(tname)
					if *t == before {
						return 0, false
					}
					i = skipWS(src, next)
					if i >= n {
						return 0, false
					}
					if src[i] == ',' {
						i = skipWS(src, i+1)
						continue
					}
					if src[i] == ']' {
						i++
						break
					}
					return 0, false
				}
				if t.IsEmpty() {
					return 0, false
				}
				sch.Types = t
			} else {
				return 0, false
			}

		case "const":
			v, next, ok := parseJSONValue(src, i, 0)
			if !ok {
				return 0, false
			}
			sch.Const = boxAny(v)
			i = next

		case "enum":
			if src[i] != '[' {
				return 0, false
			}
			end, ok := skipValue(src, i, 0)
			if !ok {
				return 0, false
			}
			e, ok := fc.compileEnum(src[i:end])
			if !ok {
				return 0, false
			}
			sch.Enum = e
			i = end

		case "allOf":
			arr, next, ok := fc.compileSchemaArrayAt(i, "/allOf/", depth)
			if !ok {
				return 0, false
			}
			sch.AllOf = arr
			i = next

		case "anyOf":
			arr, next, ok := fc.compileSchemaArrayAt(i, "/anyOf/", depth)
			if !ok {
				return 0, false
			}
			sch.AnyOf = arr
			i = next

		case "oneOf":
			arr, next, ok := fc.compileSchemaArrayAt(i, "/oneOf/", depth)
			if !ok {
				return 0, false
			}
			sch.OneOf = arr
			i = next

		case "not":
			fc.pathBuf = append(fc.pathBuf, "/not"...)
			sub, next, ok := fc.compileSubschemaAt(i, depth)
			fc.pathBuf = fc.pathBuf[:baseMark]
			if !ok {
				return 0, false
			}
			sch.Not = sub
			i = next

		case "if":
			fc.pathBuf = append(fc.pathBuf, "/if"...)
			sub, next, ok := fc.compileSubschemaAt(i, depth)
			fc.pathBuf = fc.pathBuf[:baseMark]
			if !ok {
				return 0, false
			}
			sch.If = sub
			i = next

		case "then":
			fc.pathBuf = append(fc.pathBuf, "/then"...)
			sub, next, ok := fc.compileSubschemaAt(i, depth)
			fc.pathBuf = fc.pathBuf[:baseMark]
			if !ok {
				return 0, false
			}
			thenSub = sub
			i = next

		case "else":
			fc.pathBuf = append(fc.pathBuf, "/else"...)
			sub, next, ok := fc.compileSubschemaAt(i, depth)
			fc.pathBuf = fc.pathBuf[:baseMark]
			if !ok {
				return 0, false
			}
			elseSub = sub
			i = next

		case "properties":
			if src[i] != '{' {
				return 0, false
			}
			i = skipWS(src, i+1)
			if i < n && src[i] == '}' {
				sch.Properties = make(map[string]*jsonschema.Schema)
				i++
			} else {
				props := make(map[string]*jsonschema.Schema)
				fc.pathBuf = append(fc.pathBuf, "/properties/"...)
				pMark := len(fc.pathBuf)
				for {
					pname, next, ok := parseString(src, i)
					if !ok {
						fc.pathBuf = fc.pathBuf[:baseMark]
						return 0, false
					}
					i = skipWS(src, next)
					if i >= n || src[i] != ':' {
						fc.pathBuf = fc.pathBuf[:baseMark]
						return 0, false
					}
					fc.pathBuf = appendEscapedPointerToken(fc.pathBuf[:pMark], pname)
					sub, next, ok := fc.compileSubschemaAt(i+1, depth)
					if !ok {
						fc.pathBuf = fc.pathBuf[:baseMark]
						return 0, false
					}
					props[pname] = sub
					i = skipWS(src, next)
					if i >= n {
						fc.pathBuf = fc.pathBuf[:baseMark]
						return 0, false
					}
					if src[i] == ',' {
						i = skipWS(src, i+1)
						continue
					}
					if src[i] == '}' {
						i++
						break
					}
					fc.pathBuf = fc.pathBuf[:baseMark]
					return 0, false
				}
				fc.pathBuf = fc.pathBuf[:baseMark]
				sch.Properties = props
			}

		case "patternProperties":
			if src[i] != '{' {
				return 0, false
			}
			i = skipWS(src, i+1)
			if i < n && src[i] == '}' {
				sch.PatternProperties = make(map[jsonschema.Regexp]*jsonschema.Schema)
				i++
			} else {
				pats := make(map[jsonschema.Regexp]*jsonschema.Schema)
				fc.pathBuf = append(fc.pathBuf, "/patternProperties/"...)
				pMark := len(fc.pathBuf)
				for {
					pat, next, ok := parseString(src, i)
					if !ok {
						fc.pathBuf = fc.pathBuf[:baseMark]
						return 0, false
					}
					re, ok := fc.compileRegexp(pat)
					if !ok {
						fc.pathBuf = fc.pathBuf[:baseMark]
						return 0, false
					}
					i = skipWS(src, next)
					if i >= n || src[i] != ':' {
						fc.pathBuf = fc.pathBuf[:baseMark]
						return 0, false
					}
					fc.pathBuf = appendEscapedPointerToken(fc.pathBuf[:pMark], pat)
					sub, next, ok := fc.compileSubschemaAt(i+1, depth)
					if !ok {
						fc.pathBuf = fc.pathBuf[:baseMark]
						return 0, false
					}
					pats[re] = sub
					i = skipWS(src, next)
					if i >= n {
						fc.pathBuf = fc.pathBuf[:baseMark]
						return 0, false
					}
					if src[i] == ',' {
						i = skipWS(src, i+1)
						continue
					}
					if src[i] == '}' {
						i++
						break
					}
					fc.pathBuf = fc.pathBuf[:baseMark]
					return 0, false
				}
				fc.pathBuf = fc.pathBuf[:baseMark]
				sch.PatternProperties = pats
			}

		case "additionalProperties":
			switch src[i] {
			case 't':
				if i+4 > n || src[i:i+4] != "true" {
					return 0, false
				}
				sch.AdditionalProperties = true
				i += 4
			case 'f':
				if i+5 > n || src[i:i+5] != "false" {
					return 0, false
				}
				sch.AdditionalProperties = false
				i += 5
			case '{':
				fc.pathBuf = append(fc.pathBuf, "/additionalProperties"...)
				sub, next, ok := fc.compileSubschemaAt(i, depth)
				fc.pathBuf = fc.pathBuf[:baseMark]
				if !ok {
					return 0, false
				}
				sch.AdditionalProperties = sub
				i = next
			default:
				return 0, false
			}

		case "required":
			arr, next, ok := fc.decodeStringArrayAt(i)
			if !ok {
				return 0, false
			}
			sch.Required = arr
			i = next

		case "minProperties":
			val, next, ok := fc.parseNonNegIntAt(i)
			if !ok {
				return 0, false
			}
			sch.MinProperties = val
			i = next

		case "maxProperties":
			val, next, ok := fc.parseNonNegIntAt(i)
			if !ok {
				return 0, false
			}
			sch.MaxProperties = val
			i = next

		case "propertyNames":
			fc.pathBuf = append(fc.pathBuf, "/propertyNames"...)
			sub, next, ok := fc.compileSubschemaAt(i, depth)
			fc.pathBuf = fc.pathBuf[:baseMark]
			if !ok {
				return 0, false
			}
			sch.PropertyNames = sub
			i = next

		case "dependentRequired":
			if src[i] != '{' {
				return 0, false
			}
			i = skipWS(src, i+1)
			dep := make(map[string][]string)
			if i < n && src[i] == '}' {
				i++
			} else {
				for {
					pname, next, ok := parseString(src, i)
					if !ok {
						return 0, false
					}
					i = skipWS(src, next)
					if i >= n || src[i] != ':' {
						return 0, false
					}
					reqs, next, ok := fc.decodeStringArrayAt(skipWS(src, i+1))
					if !ok {
						return 0, false
					}
					dep[pname] = reqs
					i = skipWS(src, next)
					if i >= n {
						return 0, false
					}
					if src[i] == ',' {
						i = skipWS(src, i+1)
						continue
					}
					if src[i] == '}' {
						i++
						break
					}
					return 0, false
				}
			}
			sch.DependentRequired = dep

		case "dependentSchemas":
			if src[i] != '{' {
				return 0, false
			}
			i = skipWS(src, i+1)
			dep := make(map[string]*jsonschema.Schema)
			if i < n && src[i] == '}' {
				i++
			} else {
				fc.pathBuf = append(fc.pathBuf, "/dependentSchemas/"...)
				dMark := len(fc.pathBuf)
				for {
					pname, next, ok := parseString(src, i)
					if !ok {
						fc.pathBuf = fc.pathBuf[:baseMark]
						return 0, false
					}
					i = skipWS(src, next)
					if i >= n || src[i] != ':' {
						fc.pathBuf = fc.pathBuf[:baseMark]
						return 0, false
					}
					fc.pathBuf = appendEscapedPointerToken(fc.pathBuf[:dMark], pname)
					sub, next, ok := fc.compileSubschemaAt(i+1, depth)
					if !ok {
						fc.pathBuf = fc.pathBuf[:baseMark]
						return 0, false
					}
					dep[pname] = sub
					i = skipWS(src, next)
					if i >= n {
						fc.pathBuf = fc.pathBuf[:baseMark]
						return 0, false
					}
					if src[i] == ',' {
						i = skipWS(src, i+1)
						continue
					}
					if src[i] == '}' {
						i++
						break
					}
					fc.pathBuf = fc.pathBuf[:baseMark]
					return 0, false
				}
				fc.pathBuf = fc.pathBuf[:baseMark]
			}
			sch.DependentSchemas = dep

		case "items":
			fc.pathBuf = append(fc.pathBuf, "/items"...)
			sub, next, ok := fc.compileSubschemaAt(i, depth)
			fc.pathBuf = fc.pathBuf[:baseMark]
			if !ok {
				return 0, false
			}
			sch.Items2020 = sub
			i = next

		case "prefixItems":
			arr, next, ok := fc.compileSchemaArrayAt(i, "/prefixItems/", depth)
			if !ok {
				return 0, false
			}
			sch.PrefixItems = arr
			i = next

		case "minItems":
			val, next, ok := fc.parseNonNegIntAt(i)
			if !ok {
				return 0, false
			}
			sch.MinItems = val
			i = next

		case "maxItems":
			val, next, ok := fc.parseNonNegIntAt(i)
			if !ok {
				return 0, false
			}
			sch.MaxItems = val
			i = next

		case "uniqueItems":
			b, next, ok := parseBoolAt(src, i)
			if !ok {
				return 0, false
			}
			sch.UniqueItems = b
			i = next

		case "contains":
			fc.pathBuf = append(fc.pathBuf, "/contains"...)
			sub, next, ok := fc.compileSubschemaAt(i, depth)
			fc.pathBuf = fc.pathBuf[:baseMark]
			if !ok {
				return 0, false
			}
			sch.Contains = sub
			i = next

		case "minContains":
			val, next, ok := fc.parseNonNegIntAt(i)
			if !ok {
				return 0, false
			}
			minContains = val
			i = next

		case "maxContains":
			val, next, ok := fc.parseNonNegIntAt(i)
			if !ok {
				return 0, false
			}
			maxContains = val
			i = next

		case "minLength":
			val, next, ok := fc.parseNonNegIntAt(i)
			if !ok {
				return 0, false
			}
			sch.MinLength = val
			i = next

		case "maxLength":
			val, next, ok := fc.parseNonNegIntAt(i)
			if !ok {
				return 0, false
			}
			sch.MaxLength = val
			i = next

		case "pattern":
			pat, next, ok := parseString(src, i)
			if !ok {
				return 0, false
			}
			re, ok := fc.compileRegexp(pat)
			if !ok {
				return 0, false
			}
			sch.Pattern = re
			i = next

		case "minimum":
			r, next, ok := parseRatAt(src, i)
			if !ok {
				return 0, false
			}
			sch.Minimum = r
			i = next

		case "maximum":
			r, next, ok := parseRatAt(src, i)
			if !ok {
				return 0, false
			}
			sch.Maximum = r
			i = next

		case "exclusiveMinimum":
			r, next, ok := parseRatAt(src, i)
			if !ok {
				return 0, false
			}
			sch.ExclusiveMinimum = r
			i = next

		case "exclusiveMaximum":
			r, next, ok := parseRatAt(src, i)
			if !ok {
				return 0, false
			}
			sch.ExclusiveMaximum = r
			i = next

		case "multipleOf":
			r, next, ok := parseRatAt(src, i)
			if !ok || r.Sign() <= 0 {
				return 0, false
			}
			sch.MultipleOf = r
			i = next

		case "title":
			str, next, ok := parseString(src, i)
			if !ok {
				return 0, false
			}
			sch.Title = str
			i = next

		case "description":
			str, next, ok := parseString(src, i)
			if !ok {
				return 0, false
			}
			sch.Description = str
			i = next

		case "default":
			v, next, ok := parseJSONValue(src, i, 0)
			if !ok {
				return 0, false
			}
			sch.Default = boxAny(v)
			i = next

		case "$comment":
			str, next, ok := parseString(src, i)
			if !ok {
				return 0, false
			}
			sch.Comment = str
			i = next

		case "readOnly":
			b, next, ok := parseBoolAt(src, i)
			if !ok {
				return 0, false
			}
			sch.ReadOnly = b
			i = next

		case "writeOnly":
			b, next, ok := parseBoolAt(src, i)
			if !ok {
				return 0, false
			}
			sch.WriteOnly = b
			i = next

		case "deprecated":
			b, next, ok := parseBoolAt(src, i)
			if !ok {
				return 0, false
			}
			sch.Deprecated = b
			i = next

		case "examples":
			if src[i] != '[' {
				return 0, false
			}
			v, next, ok := parseJSONValue(src, i, 0)
			if !ok {
				return 0, false
			}
			arr, ok := v.([]any)
			if !ok {
				return 0, false
			}
			sch.Examples = arr
			i = next

		case "format":
			// In default Draft 2020-12 (assertFormat=false), format is an annotation
			// whose metaschema type is string.
			next, ok := skipString(src, i)
			if !ok {
				return 0, false
			}
			i = next

		default:
			// Unknown extension annotations (e.g. x-*) are ignored in Draft 2020-12,
			// but must still be valid JSON.
			next, ok := skipValue(src, i, 0)
			if !ok {
				return 0, false
			}
			i = next
		}

		i = skipWS(src, i)
		if i >= n {
			return 0, false
		}
		if src[i] == ',' {
			i = skipWS(src, i+1)
			continue
		}
		if src[i] == '}' {
			i++
			break
		}
		return 0, false
	}

	if hasRef && !fc.bindRef(sch, refStr) {
		return 0, false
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
	return i, true
}

func (fc *fastCompiler) compileSchemaArrayAt(i int, pointerPrefix string, depth int) ([]*jsonschema.Schema, int, bool) {
	src := fc.src
	n := len(src)
	if i >= n || src[i] != '[' {
		return nil, 0, false
	}
	i = skipWS(src, i+1)
	if i >= n || src[i] == ']' {
		return nil, 0, false
	}
	baseMark := len(fc.pathBuf)
	fc.pathBuf = append(fc.pathBuf, pointerPrefix...)
	idxMark := len(fc.pathBuf)

	var buf [16]*jsonschema.Schema
	items := buf[:0]
	for idx := 0; ; idx++ {
		fc.pathBuf = append(fc.pathBuf[:idxMark], smallItoa(idx)...)
		sub, next, ok := fc.compileSubschemaAt(i, depth)
		if !ok {
			fc.pathBuf = fc.pathBuf[:baseMark]
			return nil, 0, false
		}
		items = append(items, sub)
		i = skipWS(src, next)
		if i >= n {
			fc.pathBuf = fc.pathBuf[:baseMark]
			return nil, 0, false
		}
		if src[i] == ',' {
			i = skipWS(src, i+1)
			continue
		}
		if src[i] == ']' {
			fc.pathBuf = fc.pathBuf[:baseMark]
			return fc.copySchemaSlice(items), i + 1, true
		}
		fc.pathBuf = fc.pathBuf[:baseMark]
		return nil, 0, false
	}
}

func (fc *fastCompiler) decodeStringArrayAt(i int) ([]string, int, bool) {
	src := fc.src
	n := len(src)
	if i >= n || src[i] != '[' {
		return nil, 0, false
	}
	i = skipWS(src, i+1)
	if i < n && src[i] == ']' {
		return []string{}, i + 1, true
	}
	var buf [16]string
	items := buf[:0]
	var seen map[string]struct{}
	for {
		str, next, ok := parseString(src, i)
		if !ok {
			return nil, 0, false
		}
		if seen == nil {
			for _, prev := range items {
				if prev == str {
					return nil, 0, false
				}
			}
			if len(items) == 16 {
				seen = make(map[string]struct{}, 32)
				for _, prev := range items {
					seen[prev] = struct{}{}
				}
				seen[str] = struct{}{}
			}
		} else {
			if _, dup := seen[str]; dup {
				return nil, 0, false
			}
			seen[str] = struct{}{}
		}
		items = append(items, str)
		i = skipWS(src, next)
		if i >= n {
			return nil, 0, false
		}
		if src[i] == ',' {
			i = skipWS(src, i+1)
			continue
		}
		if src[i] == ']' {
			return fc.copyStringSlice(items), i + 1, true
		}
		return nil, 0, false
	}
}

func parseBoolAt(s string, i int) (bool, int, bool) {
	n := len(s)
	if i+4 <= n && s[i:i+4] == "true" {
		return true, i + 4, true
	}
	if i+5 <= n && s[i:i+5] == "false" {
		return false, i + 5, true
	}
	return false, 0, false
}

func (fc *fastCompiler) parseNonNegIntAt(i int) (*int, int, bool) {
	end, ok := scanNumber(fc.src, i)
	if !ok {
		return nil, 0, false
	}
	numStr := fc.src[i:end]
	if n, ok := parseFastNonNegInt(numStr); ok {
		return fc.allocInt(n), end, true
	}
	// Handle integral floats like 2.0 or 1e2.
	r, ok := new(big.Rat).SetString(numStr)
	if !ok || !r.IsInt() || r.Sign() < 0 || !r.Num().IsInt64() {
		return nil, 0, false
	}
	v := r.Num().Int64()
	if v > int64(^uint(0)>>1) {
		return nil, 0, false
	}
	return fc.allocInt(int(v)), end, true
}

func parseFastNonNegInt(s string) (int, bool) {
	if len(s) == 0 || len(s) > 18 {
		return 0, false
	}
	n := 0
	for i := range len(s) {
		c := s[i]
		if c < '0' || c > '9' {
			return 0, false
		}
		n = n*10 + int(c-'0')
	}
	return n, true
}

func parseRatAt(s string, i int) (*big.Rat, int, bool) {
	end, ok := scanNumber(s, i)
	if !ok {
		return nil, 0, false
	}
	numStr := s[i:end]
	if numStr == "0" {
		return ratZero, end, true
	}
	if numStr == "1" {
		return ratOne, end, true
	}
	r, ok := new(big.Rat).SetString(numStr)
	if !ok {
		return nil, 0, false
	}
	return r, end, true
}

func parseJSONNumberRat(v any) (*big.Rat, bool) {
	switch x := v.(type) {
	case json.Number:
		return new(big.Rat).SetString(string(x))
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return nil, false
		}
		return new(big.Rat).SetString(strconv.FormatFloat(x, 'g', -1, 64))
	case int:
		return big.NewRat(int64(x), 1), true
	case int64:
		return big.NewRat(x, 1), true
	default:
		return nil, false
	}
}
