package yamlvalue

import (
	"context"
	"strings"

	"github.com/lazysnail1024/k8s-crd-toolkit/yamlview"
)

const fastProjMaxDepth = 240

const (
	fpBad uint8 = 1 << 0
	fpEOL uint8 = 1 << 1
	fpTab uint8 = 1 << 2
)

var fpClass [256]uint8

func init() {
	for i := range 256 {
		b := byte(i)
		var f uint8
		if b == '\n' || b == '\r' {
			f |= fpEOL
		} else if b == '\t' {
			f |= fpTab
		} else if b < 0x20 || b == 0x7f || b >= 0x80 {
			f |= fpBad
		}
		fpClass[i] = f
	}
}

type viewProjector struct {
	ctx       context.Context
	raw       string
	rawStart  int
	visits    int
	maxVisits int
}

// fastProjectFromView projects an ordinary single YAML document (no tags,
// anchors, aliases, or merges) directly from its already-parsed yamlview CST,
// avoiding both a second full-text YAML lexing pass and multi-pass yaml.v3 /
// yaml/v2 / json round-trips. On any ambiguity or uncommon construct, it
// returns ok=false so Project falls back to the pinned decoder path.
func fastProjectFromView(ctx context.Context, raw string, rawStart int, root yamlview.Node, maxVisits int) (any, bool, error) {
	if len(raw) == 0 || len(raw) > 1024*1024 {
		return nil, false, nil
	}
	if len(raw) >= 3 && raw[0] == 0xef && raw[1] == 0xbb && raw[2] == 0xbf {
		return nil, false, nil
	}
	kind := root.Kind()
	if kind != yamlview.Mapping && kind != yamlview.Sequence {
		return nil, false, nil
	}
	if !fpPreflightRaw(raw) {
		return nil, false, nil
	}
	p := viewProjector{
		ctx:       ctx,
		raw:       raw,
		rawStart:  rawStart,
		maxVisits: maxVisits,
	}
	val, ok := p.projectNode(root, 0, false, false)
	if !ok {
		return nil, false, p.ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return nil, true, err
	}
	return val, true, nil
}

// fpPreflightRaw checks that raw contains no tabs, unsafe control/Unicode
// line-break bytes, directives, explicit keys, or document end markers that
// could cause YAML 1.1 strict decoding to diverge from the yamlview CST.
func fpPreflightRaw(raw string) bool {
	n := len(raw)
	atLineStart := true
	seenDocStart := false
	seenContent := false
	for i := 0; i < n; i++ {
		b := raw[i]
		if f := fpClass[b]; f != 0 {
			if f&fpTab != 0 {
				return false
			}
			if f&fpEOL != 0 {
				if b == '\r' {
					if i+1 >= n || raw[i+1] != '\n' {
						return false
					}
					i++
				}
				atLineStart = true
				continue
			}
			if fpIsBadSlow(raw, i) {
				return false
			}
		}
		if atLineStart {
			if b == '%' || b == '?' {
				return false
			}
			if b == '.' && fpIsMarker(raw, i, '.') {
				return false
			}
			if b == '-' && fpIsMarker(raw, i, '-') {
				if seenDocStart || seenContent {
					return false
				}
				seenDocStart = true
				atLineStart = false
				continue
			}
			if b != ' ' && b != '#' {
				seenContent = true
			}
			atLineStart = false
		}
	}
	return true
}

func (p *viewProjector) visit() bool {
	p.visits++
	if p.maxVisits > 0 && p.visits > p.maxVisits {
		return false
	}
	if p.visits&255 == 0 && p.ctx.Err() != nil {
		return false
	}
	return true
}

func (p *viewProjector) projectNode(n yamlview.Node, depth int, inFlow bool, inFlowMapVal bool) (any, bool) {
	if depth > fastProjMaxDepth || n.Damaged() {
		return nil, false
	}
	switch n.Kind() {
	case yamlview.Empty:
		if inFlowMapVal {
			return nil, false
		}
		if !p.visit() {
			return nil, false
		}
		return nil, true

	case yamlview.Mapping:
		if !p.visit() {
			return nil, false
		}
		nRaw := n.Raw()
		isFlow := len(nRaw) > 0 && nRaw[0] == '{'
		childFlow := inFlow || isFlow
		cnt := n.MemberCount()
		if isFlow && !p.verifyFlowMapStructure(n) {
			return nil, false
		}
		out := make(map[string]any, cnt)
		for i := range cnt {
			m := n.MemberAt(i)
			key, ok := p.decodeKey(m.Key, childFlow)
			if !ok {
				return nil, false
			}
			if _, dup := out[key]; dup {
				return nil, false
			}
			var val any
			if isFlow && m.Value.Kind() == yamlview.Empty {
				if !p.visit() {
					return nil, false
				}
				val = nil
			} else {
				val, ok = p.projectNode(m.Value, depth+1, childFlow, isFlow)
				if !ok {
					return nil, false
				}
			}
			out[key] = val
		}
		return out, true

	case yamlview.Sequence:
		if !p.visit() {
			return nil, false
		}
		nRaw := n.Raw()
		isFlow := len(nRaw) > 0 && nRaw[0] == '['
		childFlow := inFlow || isFlow
		cnt := n.ElementCount()
		if isFlow && cnt == 0 && (len(nRaw) < 2 || nRaw[len(nRaw)-1] != ']' || strings.Trim(nRaw[1:len(nRaw)-1], " \r\n") != "") {
			return nil, false
		}
		out := make([]any, cnt)
		for i := range cnt {
			val, ok := p.projectNode(n.ElementAt(i), depth+1, childFlow, false)
			if !ok {
				return nil, false
			}
			out[i] = val
		}
		return out, true

	case yamlview.Scalar:
		if !p.visit() {
			return nil, false
		}
		return decodeScalarNode(n.Raw(), inFlow)

	default:
		return nil, false
	}
}

func fpSkipFlowWS(s string, i, end int) int {
	for i < end {
		c := s[i]
		if c == ' ' || c == '\n' || c == '\r' {
			i++
			continue
		}
		if c == '#' && (i == 0 || s[i-1] == ' ' || s[i-1] == '\n' || s[i-1] == '\r') {
			for i < end && s[i] != '\n' {
				i++
			}
			continue
		}
		break
	}
	return i
}

// verifyFlowMapStructure checks that a flow mapping CST contains no omitted
// bare entries (such as "{00, a: 1}") and that empty flow values have valid
// whitespace after ':'.
func (p *viewProjector) verifyFlowMapStructure(n yamlview.Node) bool {
	s := n.Raw()
	if len(s) < 2 || s[0] != '{' || s[len(s)-1] != '}' {
		return false
	}
	base := n.Span().Start
	end := len(s) - 1
	pos := 1
	cnt := n.MemberCount()
	for i := range cnt {
		m := n.MemberAt(i)
		ks := m.Key.Span()
		kStart, kEnd := ks.Start-base, ks.End-base
		if kStart < pos || kEnd > end || kStart >= kEnd {
			return false
		}
		pos = fpSkipFlowWS(s, pos, kStart)
		if i > 0 {
			if pos >= kStart || s[pos] != ',' {
				return false
			}
			pos = fpSkipFlowWS(s, pos+1, kStart)
		}
		if pos != kStart {
			return false
		}
		pos = fpSkipFlowWS(s, kEnd, end)
		if pos >= end || s[pos] != ':' {
			return false
		}
		pos++
		if m.Value.Kind() == yamlview.Empty {
			if pos >= end || (s[pos] != ' ' && s[pos] != '\n' && s[pos] != '\r') {
				return false
			}
			continue
		}
		vs := m.Value.Span()
		vStart, vEnd := vs.Start-base, vs.End-base
		if vStart < pos || vEnd > end || vStart >= vEnd {
			return false
		}
		if m.Key.Raw()[0] != '"' && m.Key.Raw()[0] != '\'' && pos == vStart {
			return false
		}
		if fpSkipFlowWS(s, pos, vStart) != vStart {
			return false
		}
		pos = vEnd
	}
	pos = fpSkipFlowWS(s, pos, end)
	if cnt > 0 && pos < end && s[pos] == ',' {
		pos = fpSkipFlowWS(s, pos+1, end)
	}
	return pos == end
}

func (p *viewProjector) decodeKey(k yamlview.Node, inFlow bool) (string, bool) {
	if k.Damaged() || k.Kind() != yamlview.Scalar {
		return "", false
	}
	if !p.visit() {
		return "", false
	}
	s := k.Raw()
	if len(s) == 0 || len(s) >= 1000 {
		return "", false
	}
	switch s[0] {
	case '"':
		end, ok := fpScanDoubleQuoted(s, 0)
		if !ok || end != len(s) {
			return "", false
		}
		return fpDecodeDoubleQuoted(s, 0, end)
	case '\'':
		end, ok := fpScanSingleQuoted(s, 0)
		if !ok || end != len(s) {
			return "", false
		}
		return fpDecodeSingleQuoted(s, 0, end), true
	case '|', '>', '{', '[', '}', ']', ',', '?', '!', '&', '*', '@', '`', '%', '#', ':':
		return "", false
	}
	if !isSafePlainScalar(s, inFlow) {
		return "", false
	}
	return resolvePlainKey(s)
}

func decodeScalarNode(s string, inFlow bool) (any, bool) {
	if len(s) == 0 {
		return nil, false
	}
	switch s[0] {
	case '"':
		end, ok := fpScanDoubleQuoted(s, 0)
		if !ok || end != len(s) {
			return nil, false
		}
		return fpDecodeDoubleQuoted(s, 0, end)
	case '\'':
		end, ok := fpScanSingleQuoted(s, 0)
		if !ok || end != len(s) {
			return nil, false
		}
		return fpDecodeSingleQuoted(s, 0, end), true
	case '|', '>', '{', '[', '}', ']', ',', '?', '!', '&', '*', '@', '`', '%', '#':
		return nil, false
	case ':':
		if inFlow || len(s) == 1 || s[1] == ' ' || s[1] == '\n' || s[1] == '\r' || s[1] == ':' {
			return nil, false
		}
	case '-':
		if len(s) == 1 || s[1] == ' ' || s[1] == '\n' || s[1] == '\r' || (inFlow && (s[1] == ',' || s[1] == ']' || s[1] == '}' || s[1] == '[' || s[1] == '{')) {
			return nil, false
		}
	}
	if !isSafePlainScalar(s, inFlow) {
		return nil, false
	}
	return resolveYAML11Plain(s)
}

func isSafePlainScalar(s string, inFlow bool) bool {
	n := len(s)
	for i := 0; i < n; i++ {
		b := s[i]
		if b == '\n' || b == '\r' || b == '\t' {
			return false
		}
		if b == ':' {
			if i+1 == n || s[i+1] == ' ' {
				return false
			}
			if inFlow && (s[i+1] == ',' || s[i+1] == ']' || s[i+1] == '}') {
				return false
			}
		}
		if b == '#' && i > 0 && s[i-1] == ' ' {
			return false
		}
		if inFlow && (b == '?' || b == ',' || b == '[' || b == ']' || b == '{' || b == '}') {
			return false
		}
	}
	return true
}

func fpIsBadSlow(text string, i int) bool {
	b := text[i]
	if b < 0x80 {
		return true
	}
	if b == 0xc2 && i+1 < len(text) && text[i+1] >= 0x80 && text[i+1] <= 0x9f {
		return true
	}
	if b == 0xe2 && i+2 < len(text) && text[i+1] == 0x80 && (text[i+2] == 0xa8 || text[i+2] == 0xa9) {
		return true
	}
	if b == 0xef && i+2 < len(text) && ((text[i+1] == 0xbf && (text[i+2] == 0xbe || text[i+2] == 0xbf)) || (text[i+1] == 0xbb && text[i+2] == 0xbf)) {
		return true
	}
	return false
}

func fpIsMarker(text string, i int, mark byte) bool {
	if i+3 > len(text) || text[i] != mark || text[i+1] != mark || text[i+2] != mark {
		return false
	}
	if i+3 == len(text) {
		return true
	}
	c := text[i+3]
	return c == ' ' || c == '\t' || c == '\r' || c == '\n'
}

func fpScanDoubleQuoted(text string, start int) (int, bool) {
	n := len(text)
	i := start + 1
	for i < n {
		b := text[i]
		if b == '"' {
			return i + 1, true
		}
		if b == '\\' {
			if i+1 >= n {
				return 0, false
			}
			switch text[i+1] {
			case '"', '\\', '/', 'n', 'r', 't', 'b', 'f':
				i += 2
				continue
			default:
				return 0, false
			}
		}
		f := fpClass[b]
		if f&fpEOL != 0 || (f&fpBad != 0 && fpIsBadSlow(text, i)) {
			return 0, false
		}
		i++
	}
	return 0, false
}

func fpDecodeDoubleQuoted(text string, start, end int) (string, bool) {
	inner := text[start+1 : end-1]
	if strings.IndexByte(inner, '\\') < 0 {
		return inner, true
	}
	var sb strings.Builder
	sb.Grow(len(inner))
	for i := 0; i < len(inner); i++ {
		if inner[i] != '\\' {
			sb.WriteByte(inner[i])
			continue
		}
		i++
		switch inner[i] {
		case '"':
			sb.WriteByte('"')
		case '\\':
			sb.WriteByte('\\')
		case '/':
			sb.WriteByte('/')
		case 'n':
			sb.WriteByte('\n')
		case 'r':
			sb.WriteByte('\r')
		case 't':
			sb.WriteByte('\t')
		case 'b':
			sb.WriteByte('\b')
		case 'f':
			sb.WriteByte('\f')
		default:
			return "", false
		}
	}
	return sb.String(), true
}

func fpScanSingleQuoted(text string, start int) (int, bool) {
	n := len(text)
	i := start + 1
	for i < n {
		b := text[i]
		if b == '\'' {
			if i+1 < n && text[i+1] == '\'' {
				i += 2
				continue
			}
			return i + 1, true
		}
		f := fpClass[b]
		if f&fpEOL != 0 || (f&fpBad != 0 && fpIsBadSlow(text, i)) {
			return 0, false
		}
		i++
	}
	return 0, false
}

func fpDecodeSingleQuoted(text string, start, end int) string {
	inner := text[start+1 : end-1]
	if strings.IndexByte(inner, '\'') < 0 {
		return inner
	}
	return strings.ReplaceAll(inner, "''", "'")
}

func resolvePlainKey(rawKey string) (string, bool) {
	if rawKey == "<<" {
		return "", false
	}
	if name, ok := plainIdentifierKeyStr(rawKey); ok {
		return name, true
	}
	v, ok := resolveYAML11Plain(rawKey)
	if !ok {
		return "", false
	}
	s, isStr := v.(string)
	return s, isStr
}
