package schemacompile

import (
	"encoding/json"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

const upperHex = "0123456789ABCDEF"

var (
	// safePathSegChar matches Go net/url.PathEscape (encodePathSegment)
	// unescaped bytes, excluding '~' and '/' which require JSON Pointer
	// escaping (~0 / ~1) first.
	safePathSegChar [256]bool
	wsChar          [256]bool
	hexVal          [256]int8
)

func init() {
	wsChar[' '] = true
	wsChar['\t'] = true
	wsChar['\n'] = true
	wsChar['\r'] = true

	for i := range hexVal {
		hexVal[i] = -1
	}
	for c := byte('0'); c <= '9'; c++ {
		hexVal[c] = int8(c - '0')
		safePathSegChar[c] = true
	}
	for c := byte('a'); c <= 'f'; c++ {
		hexVal[c] = int8(c - 'a' + 10)
	}
	for c := byte('A'); c <= 'F'; c++ {
		hexVal[c] = int8(c - 'A' + 10)
	}
	for c := byte('a'); c <= 'z'; c++ {
		safePathSegChar[c] = true
	}
	for c := byte('A'); c <= 'Z'; c++ {
		safePathSegChar[c] = true
	}
	// RFC 3986 unreserved + allowed path-segment sub-delims in Go url.PathEscape
	// (excluding '~' and '/' which are JSON Pointer escaped separately).
	for _, c := range []byte{'-', '_', '.', '$', '&', '+', ':', '=', '@'} {
		safePathSegChar[c] = true
	}
}

func skipWS(s string, i int) int {
	n := len(s)
	for i < n && wsChar[s[i]] {
		i++
	}
	return i
}

// parseString scans a JSON string starting at s[i] == '"' and returns the
// decoded Go string plus the byte offset immediately after the closing '"'.
// Unescaped valid UTF-8 strings are returned as zero-allocation slices of s.
func parseString(s string, i int) (val string, next int, ok bool) {
	n := len(s)
	if i >= n || s[i] != '"' {
		return "", 0, false
	}
	start := i + 1
	j := start
	nonASCII := false
	for j < n {
		c := s[j]
		if c == '"' {
			raw := s[start:j]
			if nonASCII && !utf8.ValidString(raw) {
				return coerceUTF8(raw), j + 1, true
			}
			return raw, j + 1, true
		}
		if c == '\\' {
			return parseStringEscaped(s, start, j)
		}
		if c < 0x20 {
			return "", 0, false
		}
		if c >= 0x80 {
			nonASCII = true
		}
		j++
	}
	return "", 0, false
}

// coerceUTF8 replaces invalid UTF-8 sequences with U+FFFD to match encoding/json.
func coerceUTF8(raw string) string {
	var b strings.Builder
	b.Grow(len(raw))
	for i := 0; i < len(raw); {
		r, sz := utf8.DecodeRuneInString(raw[i:])
		b.WriteRune(r)
		i += sz
	}
	return b.String()
}

func parseHex4(s string, i int) (rune, bool) {
	if i+4 > len(s) {
		return 0, false
	}
	h0, h1, h2, h3 := hexVal[s[i]], hexVal[s[i+1]], hexVal[s[i+2]], hexVal[s[i+3]]
	if (h0 | h1 | h2 | h3) < 0 {
		return 0, false
	}
	return rune(h0)<<12 | rune(h1)<<8 | rune(h2)<<4 | rune(h3), true
}

func parseStringEscaped(s string, contentStart, firstBackslash int) (string, int, bool) {
	n := len(s)
	var stackBuf [128]byte
	buf := stackBuf[:0]
	// Copy unescaped prefix up to firstBackslash, coercing invalid UTF-8 if any.
	prefix := s[contentStart:firstBackslash]
	if utf8.ValidString(prefix) {
		buf = append(buf, prefix...)
	} else {
		for k := 0; k < len(prefix); {
			r, sz := utf8.DecodeRuneInString(prefix[k:])
			buf = utf8.AppendRune(buf, r)
			k += sz
		}
	}

	i := firstBackslash
	for i < n {
		c := s[i]
		if c == '"' {
			return string(buf), i + 1, true
		}
		if c == '\\' {
			i++
			if i >= n {
				return "", 0, false
			}
			switch s[i] {
			case '"':
				buf = append(buf, '"')
				i++
			case '\\':
				buf = append(buf, '\\')
				i++
			case '/':
				buf = append(buf, '/')
				i++
			case 'b':
				buf = append(buf, '\b')
				i++
			case 'f':
				buf = append(buf, '\f')
				i++
			case 'n':
				buf = append(buf, '\n')
				i++
			case 'r':
				buf = append(buf, '\r')
				i++
			case 't':
				buf = append(buf, '\t')
				i++
			case 'u':
				r1, ok := parseHex4(s, i+1)
				if !ok {
					return "", 0, false
				}
				i += 5
				if utf16.IsSurrogate(r1) {
					if r1 >= 0xD800 && r1 <= 0xDBFF && i+6 <= n && s[i] == '\\' && s[i+1] == 'u' {
						r2, ok := parseHex4(s, i+2)
						if ok && r2 >= 0xDC00 && r2 <= 0xDFFF {
							buf = utf8.AppendRune(buf, utf16.DecodeRune(r1, r2))
							i += 6
							continue
						}
					}
					buf = utf8.AppendRune(buf, utf8.RuneError)
					continue
				}
				buf = utf8.AppendRune(buf, r1)
			default:
				return "", 0, false
			}
			continue
		}
		if c < 0x20 {
			return "", 0, false
		}
		if c < 0x80 {
			buf = append(buf, c)
			i++
			continue
		}
		r, sz := utf8.DecodeRuneInString(s[i:])
		buf = utf8.AppendRune(buf, r)
		i += sz
	}
	return "", 0, false
}

// skipString advances past a JSON string starting at s[i] == '"', validating
// RFC 8259 string syntax without allocating.
func skipString(s string, i int) (int, bool) {
	n := len(s)
	if i >= n || s[i] != '"' {
		return 0, false
	}
	i++
	for i < n {
		c := s[i]
		if c == '"' {
			return i + 1, true
		}
		if c == '\\' {
			i++
			if i >= n {
				return 0, false
			}
			switch s[i] {
			case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
				i++
			case 'u':
				if i+4 >= n {
					return 0, false
				}
				if (hexVal[s[i+1]] | hexVal[s[i+2]] | hexVal[s[i+3]] | hexVal[s[i+4]]) < 0 {
					return 0, false
				}
				i += 5
			default:
				return 0, false
			}
			continue
		}
		if c < 0x20 {
			return 0, false
		}
		i++
	}
	return 0, false
}

func scanNumber(s string, i int) (int, bool) {
	n := len(s)
	if i < n && s[i] == '-' {
		i++
	}
	if i >= n {
		return 0, false
	}
	if s[i] == '0' {
		i++
	} else if s[i] >= '1' && s[i] <= '9' {
		i++
		for i < n && s[i] >= '0' && s[i] <= '9' {
			i++
		}
	} else {
		return 0, false
	}
	if i < n && s[i] == '.' {
		i++
		if i >= n || s[i] < '0' || s[i] > '9' {
			return 0, false
		}
		for i < n && s[i] >= '0' && s[i] <= '9' {
			i++
		}
	}
	if i < n && (s[i] == 'e' || s[i] == 'E') {
		i++
		if i < n && (s[i] == '+' || s[i] == '-') {
			i++
		}
		if i >= n || s[i] < '0' || s[i] > '9' {
			return 0, false
		}
		for i < n && s[i] >= '0' && s[i] <= '9' {
			i++
		}
	}
	return i, true
}

// skipValue validates and skips one complete JSON value starting at (or after
// whitespace from) i, returning the byte index immediately following the value.
func skipValue(s string, i, depth int) (int, bool) {
	if depth > 256 {
		return 0, false
	}
	i = skipWS(s, i)
	n := len(s)
	if i >= n {
		return 0, false
	}
	switch s[i] {
	case '{':
		i = skipWS(s, i+1)
		if i < n && s[i] == '}' {
			return i + 1, true
		}
		for {
			var ok bool
			i, ok = skipString(s, i)
			if !ok {
				return 0, false
			}
			i = skipWS(s, i)
			if i >= n || s[i] != ':' {
				return 0, false
			}
			i, ok = skipValue(s, i+1, depth+1)
			if !ok {
				return 0, false
			}
			i = skipWS(s, i)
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
	case '[':
		i = skipWS(s, i+1)
		if i < n && s[i] == ']' {
			return i + 1, true
		}
		for {
			var ok bool
			i, ok = skipValue(s, i, depth+1)
			if !ok {
				return 0, false
			}
			i = skipWS(s, i)
			if i >= n {
				return 0, false
			}
			if s[i] == ',' {
				i = skipWS(s, i+1)
				continue
			}
			if s[i] == ']' {
				return i + 1, true
			}
			return 0, false
		}
	case '"':
		return skipString(s, i)
	case 't':
		if i+4 <= n && s[i:i+4] == "true" {
			return i + 4, true
		}
		return 0, false
	case 'f':
		if i+5 <= n && s[i:i+5] == "false" {
			return i + 5, true
		}
		return 0, false
	case 'n':
		if i+4 <= n && s[i:i+4] == "null" {
			return i + 4, true
		}
		return 0, false
	case '-', '0', '1', '2', '3', '4', '5', '6', '7', '8', '9':
		return scanNumber(s, i)
	default:
		return 0, false
	}
}

// parseJSONValue parses one JSON value starting at i into Go values matching
// jsonschema.UnmarshalJSON (nil, bool, json.Number, string, []any, map[string]any).
func parseJSONValue(s string, i, depth int) (any, int, bool) {
	if depth > 256 {
		return nil, 0, false
	}
	i = skipWS(s, i)
	n := len(s)
	if i >= n {
		return nil, 0, false
	}
	switch s[i] {
	case '"':
		str, next, ok := parseString(s, i)
		if !ok {
			return nil, 0, false
		}
		return str, next, true
	case 't':
		if i+4 <= n && s[i:i+4] == "true" {
			return true, i + 4, true
		}
		return nil, 0, false
	case 'f':
		if i+5 <= n && s[i:i+5] == "false" {
			return false, i + 5, true
		}
		return nil, 0, false
	case 'n':
		if i+4 <= n && s[i:i+4] == "null" {
			return nil, i + 4, true
		}
		return nil, 0, false
	case '-', '0', '1', '2', '3', '4', '5', '6', '7', '8', '9':
		end, ok := scanNumber(s, i)
		if !ok {
			return nil, 0, false
		}
		return json.Number(s[i:end]), end, true
	case '[':
		i = skipWS(s, i+1)
		if i < n && s[i] == ']' {
			return []any{}, i + 1, true
		}
		out := make([]any, 0, 4)
		for {
			v, next, ok := parseJSONValue(s, i, depth+1)
			if !ok {
				return nil, 0, false
			}
			out = append(out, v)
			i = skipWS(s, next)
			if i >= n {
				return nil, 0, false
			}
			if s[i] == ',' {
				i = skipWS(s, i+1)
				continue
			}
			if s[i] == ']' {
				return out, i + 1, true
			}
			return nil, 0, false
		}
	case '{':
		i = skipWS(s, i+1)
		if i < n && s[i] == '}' {
			return map[string]any{}, i + 1, true
		}
		out := make(map[string]any, 4)
		for {
			k, next, ok := parseString(s, i)
			if !ok {
				return nil, 0, false
			}
			i = skipWS(s, next)
			if i >= n || s[i] != ':' {
				return nil, 0, false
			}
			v, next, ok := parseJSONValue(s, i+1, depth+1)
			if !ok {
				return nil, 0, false
			}
			out[k] = v
			i = skipWS(s, next)
			if i >= n {
				return nil, 0, false
			}
			if s[i] == ',' {
				i = skipWS(s, i+1)
				continue
			}
			if s[i] == '}' {
				return out, i + 1, true
			}
			return nil, 0, false
		}
	default:
		return nil, 0, false
	}
}

// appendEscapedPointerToken appends RFC 6901 JSON Pointer + RFC 3986 path
// segment escaping of tok to dst, matching jsonschema/v6 encode(escape(tok)).
func appendEscapedPointerToken(dst []byte, tok string) []byte {
	fast := true
	for i := range len(tok) {
		if !safePathSegChar[tok[i]] {
			fast = false
			break
		}
	}
	if fast {
		return append(dst, tok...)
	}
	for i := range len(tok) {
		c := tok[i]
		if safePathSegChar[c] {
			dst = append(dst, c)
			continue
		}
		if c == '~' {
			dst = append(dst, '~', '0')
			continue
		}
		if c == '/' {
			dst = append(dst, '~', '1')
			continue
		}
		dst = append(dst, '%', upperHex[c>>4], upperHex[c&0x0F])
	}
	return dst
}

// unescapePercent decodes RFC 3986 %XX sequences (matching url.PathUnescape).
func unescapePercent(s string) (string, bool) {
	if strings.IndexByte(s, '%') < 0 {
		return s, true
	}
	buf := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		if s[i] != '%' {
			buf = append(buf, s[i])
			continue
		}
		if i+2 >= len(s) {
			return "", false
		}
		h0, h1 := hexVal[s[i+1]], hexVal[s[i+2]]
		if (h0 | h1) < 0 {
			return "", false
		}
		buf = append(buf, byte(h0<<4|h1))
		i += 2
	}
	return string(buf), true
}

func unescapePointerToken(tok string) (string, bool) {
	if strings.IndexByte(tok, '~') < 0 {
		return tok, true
	}
	buf := make([]byte, 0, len(tok))
	for i := 0; i < len(tok); i++ {
		if tok[i] != '~' {
			buf = append(buf, tok[i])
			continue
		}
		if i+1 >= len(tok) {
			return "", false
		}
		switch tok[i+1] {
		case '0':
			buf = append(buf, '~')
		case '1':
			buf = append(buf, '/')
		default:
			return "", false
		}
		i++
	}
	return string(buf), true
}

// decodeDefRef parses a local #/$defs/<name> reference, applying URL
// percent-decoding then JSON Pointer unescaping identically to jsonschema/v6.
func decodeDefRef(ref string) (string, bool) {
	raw, ok := strings.CutPrefix(ref, "#/$defs/")
	if !ok || raw == "" {
		return "", false
	}
	if strings.IndexByte(raw, '/') >= 0 {
		return "", false
	}
	if strings.IndexByte(raw, '%') >= 0 {
		raw, ok = unescapePercent(raw)
		if !ok || strings.IndexByte(raw, '/') >= 0 {
			return "", false
		}
	}
	return unescapePointerToken(raw)
}
