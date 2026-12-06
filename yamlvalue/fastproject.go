package yamlvalue

import (
	"context"
	"strings"
)

const fastProjMaxDepth = 240

const (
	fpBad      uint8 = 1 << 0
	fpEOL      uint8 = 1 << 1
	fpTab      uint8 = 1 << 2
	fpColon    uint8 = 1 << 3
	fpHash     uint8 = 1 << 4
	fpFlowStop uint8 = 1 << 5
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
		switch b {
		case ':':
			f |= fpColon
		case '#':
			f |= fpHash
		case ',', ']', '}', '[', '{', '?':
			f |= fpFlowStop
		}
		fpClass[i] = f
	}
}

const (
	fpBlockKeyMask = fpBad | fpEOL | fpTab | fpColon | fpHash
	fpBlockValMask = fpBad | fpEOL | fpTab | fpColon | fpHash
	fpFlowKeyMask  = fpBad | fpEOL | fpTab | fpColon | fpHash | fpFlowStop
	fpFlowValMask  = fpBad | fpEOL | fpTab | fpColon | fpHash | fpFlowStop
	fpCommentMask  = fpBad | fpEOL
)

type fastProjector struct {
	ctx       context.Context
	text      string
	pos       int
	n         int
	visits    int
	maxVisits int
}

// fastProjectOrdinary parses an ordinary single YAML document (no tags,
// anchors, aliases, or merges) directly into JSON-compatible Go values in one
// pass, avoiding yaml.v3 + yaml/v2 + json.Marshal + json.Decoder round-trips.
// On any error, ambiguity, or uncommon construct, it returns ok=false so
// Project falls back to the pinned decoder path.
func fastProjectOrdinary(ctx context.Context, raw string, maxVisits int) (any, bool, error) {
	if len(raw) == 0 || len(raw) > 1024*1024 {
		return nil, false, nil
	}
	if len(raw) >= 3 && raw[0] == 0xef && raw[1] == 0xbb && raw[2] == 0xbf {
		return nil, false, nil
	}
	p := fastProjector{
		ctx:       ctx,
		text:      raw,
		n:         len(raw),
		maxVisits: maxVisits,
	}
	_, contentPos, col, eof, docMark, ok := p.skipTrivia()
	if !ok {
		return nil, false, p.ctx.Err()
	}
	if docMark {
		p.pos = contentPos + 3
		if !p.consumeRestOfLine() {
			return nil, false, p.ctx.Err()
		}
		_, contentPos, col, eof, docMark, ok = p.skipTrivia()
		if !ok || docMark {
			return nil, false, p.ctx.Err()
		}
	}
	if eof {
		// Empty document projects to nil; delegate to fallback for exact visit/empty rules.
		return nil, false, nil
	}
	p.pos = contentPos
	val, ok := p.parseRoot(col)
	if !ok {
		return nil, false, p.ctx.Err()
	}
	_, _, _, nextEOF, _, ok := p.skipTrivia()
	if !ok || !nextEOF {
		return nil, false, p.ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return nil, true, err
	}
	return val, true, nil
}

func (p *fastProjector) visit() bool {
	p.visits++
	if p.maxVisits > 0 && p.visits > p.maxVisits {
		return false
	}
	if p.visits&255 == 0 && p.ctx.Err() != nil {
		return false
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

func fpIsDash(text string, i int) bool {
	if i >= len(text) || text[i] != '-' {
		return false
	}
	if i+1 == len(text) {
		return true
	}
	c := text[i+1]
	return c == ' ' || c == '\r' || c == '\n'
}

func fpSpaceOrBreak(c byte) bool {
	return c == ' ' || c == '\r' || c == '\n'
}

func fpFlowColonFollow(c byte) bool {
	return c == ' ' || c == '\r' || c == '\n' || c == ',' || c == '}' || c == ']'
}

func (p *fastProjector) consumeEOL() bool {
	if p.pos >= p.n {
		return true
	}
	if p.text[p.pos] == '\n' {
		p.pos++
		return true
	}
	if p.text[p.pos] == '\r' && p.pos+1 < p.n && p.text[p.pos+1] == '\n' {
		p.pos += 2
		return true
	}
	return false
}

func (p *fastProjector) consumeRestOfLine() bool {
	text, n, i := p.text, p.n, p.pos
	if i < n && text[i] == '\n' {
		p.pos = i + 1
		return true
	}
	for i < n && text[i] == ' ' {
		i++
	}
	if i < n && text[i] == '#' {
		if i == p.pos && (i == 0 || (text[i-1] != ' ' && text[i-1] != '\n')) {
			return false
		}
		for i < n {
			if f := fpClass[text[i]]; f&fpCommentMask != 0 {
				if f&fpEOL != 0 {
					break
				}
				if fpIsBadSlow(text, i) {
					return false
				}
			}
			i++
		}
	}
	p.pos = i
	return p.consumeEOL()
}

func (p *fastProjector) skipTrivia() (int, int, int, bool, bool, bool) {
	text, n := p.text, p.n
	for {
		if p.pos >= n {
			return n, n, 0, true, false, true
		}
		lineStart := p.pos
		i := lineStart
		for i < n && text[i] == ' ' {
			i++
		}
		if i >= n {
			p.pos = n
			return n, n, 0, true, false, true
		}
		c := text[i]
		if c == '\n' {
			p.pos = i + 1
			continue
		}
		if c == '\r' {
			if i+1 < n && text[i+1] == '\n' {
				p.pos = i + 2
				continue
			}
			return 0, 0, 0, false, false, false
		}
		if c == '\t' {
			return 0, 0, 0, false, false, false
		}
		if c == '#' {
			for i < n {
				if f := fpClass[text[i]]; f&fpCommentMask != 0 {
					if f&fpEOL != 0 {
						break
					}
					if fpIsBadSlow(text, i) {
						return 0, 0, 0, false, false, false
					}
				}
				i++
			}
			p.pos = i
			if !p.consumeEOL() {
				return 0, 0, 0, false, false, false
			}
			continue
		}
		col := i - lineStart
		if col == 0 {
			if c == '%' {
				return 0, 0, 0, false, false, false
			}
			if c == '-' && fpIsMarker(text, lineStart, '-') {
				p.pos = lineStart
				return lineStart, lineStart, 0, false, true, true
			}
			if c == '.' && fpIsMarker(text, lineStart, '.') {
				return 0, 0, 0, false, false, false
			}
		}
		p.pos = lineStart
		return lineStart, i, col, false, false, true
	}
}

func (p *fastProjector) parseRoot(col int) (any, bool) {
	c := p.text[p.pos]
	if fpIsDash(p.text, p.pos) {
		return p.parseBlockSeq(col, 1)
	}
	if c == '{' {
		v, ok := p.parseFlowMap(1)
		if !ok || !p.consumeRestOfLine() {
			return nil, false
		}
		return v, true
	}
	if c == '[' {
		v, ok := p.parseFlowSeq(1)
		if !ok || !p.consumeRestOfLine() {
			return nil, false
		}
		return v, true
	}
	if c == '!' || c == '?' || c == '&' || c == '*' || c == '@' || c == '`' || c == '%' || c == '|' || c == '>' {
		return nil, false
	}
	if p.looksLikeMap(p.pos) {
		return p.parseBlockMap(col, 1)
	}
	return nil, false
}

func (p *fastProjector) looksLikeMap(start int) bool {
	text, n := p.text, p.n
	if start >= n {
		return false
	}
	switch text[start] {
	case '"':
		end, ok := fpScanDoubleQuoted(text, start)
		return ok && fpHasColonAfter(text, end)
	case '\'':
		end, ok := fpScanSingleQuoted(text, start)
		return ok && fpHasColonAfter(text, end)
	case '{', '[', '}', ']', '?', '!', '&', '*', '|', '>', '@', '`', '%', '#', ',', '-', ':':
		return false
	}
	i := start
	for i < n {
		f := fpClass[text[i]]
		if f&fpBlockKeyMask == 0 {
			i++
			continue
		}
		if f&fpColon != 0 {
			if i+1 == n || fpSpaceOrBreak(text[i+1]) {
				return i > start
			}
			i++
			continue
		}
		if f&fpHash != 0 {
			if i > start && text[i-1] == ' ' {
				return false
			}
			i++
			continue
		}
		if f&fpBad != 0 && !fpIsBadSlow(text, i) {
			i++
			continue
		}
		return false
	}
	return false
}

func fpHasColonAfter(text string, i int) bool {
	n := len(text)
	for i < n && text[i] == ' ' {
		i++
	}
	return i < n && text[i] == ':' && (i+1 == n || fpSpaceOrBreak(text[i+1]))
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

func (p *fastProjector) fastNextSameCol(col int) (int, bool) {
	text, n, i := p.text, p.n, p.pos
	if i+col >= n {
		return 0, false
	}
	for k := range col {
		if text[i+k] != ' ' {
			return 0, false
		}
	}
	c := text[i+col]
	if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_' || (c >= '0' && c <= '9') {
		return i + col, true
	}
	return 0, false
}

func (p *fastProjector) parseBlockMap(col int, depth int) (map[string]any, bool) {
	if depth > fastProjMaxDepth || !p.visit() {
		return nil, false
	}
	out := make(map[string]any, 4)
	text, n := p.text, p.n

	for {
		key, ok := p.parseBlockKey()
		if !ok {
			return nil, false
		}
		if _, dup := out[key]; dup {
			return nil, false
		}
		for p.pos < n && text[p.pos] == ' ' {
			p.pos++
		}
		if p.pos >= n || text[p.pos] != ':' {
			return nil, false
		}
		p.pos++
		if p.pos < n && !fpSpaceOrBreak(text[p.pos]) {
			return nil, false
		}
		for p.pos < n && text[p.pos] == ' ' {
			p.pos++
		}

		var val any
		if p.pos >= n || text[p.pos] == '\n' || text[p.pos] == '\r' || text[p.pos] == '#' {
			if !p.consumeRestOfLine() {
				return nil, false
			}
			saved := p.pos
			_, nextContent, nextCol, nextEOF, nextMark, ok := p.skipTrivia()
			if !ok {
				return nil, false
			}
			if !nextEOF && !nextMark && (nextCol > col || (nextCol == col && fpIsDash(text, nextContent))) {
				p.pos = nextContent
				val, ok = p.parseIndentedBlock(nextCol, col, true, depth)
				if !ok {
					return nil, false
				}
			} else {
				p.pos = saved
				if !p.visit() {
					return nil, false
				}
				val = nil
			}
		} else {
			if text[p.pos] == '\t' {
				return nil, false
			}
			val, ok = p.parseInlineVal(col, depth)
			if !ok {
				return nil, false
			}
		}

		out[key] = val

		if nextPos, fast := p.fastNextSameCol(col); fast {
			p.pos = nextPos
			continue
		}
		saved := p.pos
		_, nextContent, nextCol, nextEOF, nextMark, ok := p.skipTrivia()
		if !ok {
			return nil, false
		}
		if nextEOF || nextMark || nextCol < col {
			p.pos = saved
			break
		}
		if nextCol > col || fpIsDash(text, nextContent) {
			return nil, false
		}
		p.pos = nextContent
	}
	return out, true
}

func (p *fastProjector) parseBlockKey() (string, bool) {
	if !p.visit() {
		return "", false
	}
	text, n, start := p.text, p.n, p.pos
	if start >= n {
		return "", false
	}
	switch text[start] {
	case '"':
		end, ok := fpScanDoubleQuoted(text, start)
		if !ok {
			return "", false
		}
		p.pos = end
		return fpDecodeDoubleQuoted(text, start, end)
	case '\'':
		end, ok := fpScanSingleQuoted(text, start)
		if !ok {
			return "", false
		}
		p.pos = end
		return fpDecodeSingleQuoted(text, start, end), true
	case '{', '[', '}', ']', '?', '!', '&', '*', '|', '>', '@', '`', '%', '#', ',', '-', ':':
		return "", false
	}
	i := start
	for i < n {
		f := fpClass[text[i]]
		if f&fpBlockKeyMask == 0 {
			i++
			continue
		}
		if f&fpColon != 0 {
			if i+1 == n || fpSpaceOrBreak(text[i+1]) {
				end := i
				for end > start && text[end-1] == ' ' {
					end--
				}
				if end == start {
					return "", false
				}
				p.pos = i
				return resolvePlainKey(text[start:end])
			}
			i++
			continue
		}
		if f&fpHash != 0 {
			if i > start && text[i-1] == ' ' {
				return "", false
			}
			i++
			continue
		}
		if f&fpBad != 0 && !fpIsBadSlow(text, i) {
			i++
			continue
		}
		return "", false
	}
	return "", false
}

func (p *fastProjector) parseIndentedBlock(col, parentCol int, allowSameIndentSeq bool, depth int) (any, bool) {
	text := p.text
	if fpIsDash(text, p.pos) {
		if col > parentCol || (allowSameIndentSeq && col == parentCol) {
			return p.parseBlockSeq(col, depth+1)
		}
		return nil, false
	}
	if col <= parentCol {
		return nil, false
	}
	c := text[p.pos]
	if c == '{' {
		v, ok := p.parseFlowMap(depth + 1)
		if !ok || !p.consumeRestOfLine() {
			return nil, false
		}
		return v, true
	}
	if c == '[' {
		v, ok := p.parseFlowSeq(depth + 1)
		if !ok || !p.consumeRestOfLine() {
			return nil, false
		}
		return v, true
	}
	if c == '|' || c == '>' || c == '&' || c == '*' || c == '!' || c == '?' || c == '@' || c == '`' || c == '%' {
		return nil, false
	}
	if p.looksLikeMap(p.pos) {
		return p.parseBlockMap(col, depth+1)
	}
	return p.parseInlineVal(parentCol, depth)
}

func (p *fastProjector) parseInlineVal(parentCol int, depth int) (any, bool) {
	text, n := p.text, p.n
	if p.pos >= n {
		return nil, false
	}
	switch text[p.pos] {
	case '{':
		v, ok := p.parseFlowMap(depth + 1)
		if !ok || !p.consumeRestOfLine() {
			return nil, false
		}
		return v, true
	case '[':
		v, ok := p.parseFlowSeq(depth + 1)
		if !ok || !p.consumeRestOfLine() {
			return nil, false
		}
		return v, true
	case '"':
		if !p.visit() {
			return nil, false
		}
		end, ok := fpScanDoubleQuoted(text, p.pos)
		if !ok {
			return nil, false
		}
		s, ok := fpDecodeDoubleQuoted(text, p.pos, end)
		if !ok {
			return nil, false
		}
		p.pos = end
		if !p.consumeRestOfLine() {
			return nil, false
		}
		return s, true
	case '\'':
		if !p.visit() {
			return nil, false
		}
		end, ok := fpScanSingleQuoted(text, p.pos)
		if !ok {
			return nil, false
		}
		s := fpDecodeSingleQuoted(text, p.pos, end)
		p.pos = end
		if !p.consumeRestOfLine() {
			return nil, false
		}
		return s, true
	case '|', '>', '*', '&', '!', '?', '@', '`', '%', ',', '}', ']', '#':
		return nil, false
	case '-', ':':
		if p.pos+1 == n || fpSpaceOrBreak(text[p.pos+1]) {
			return nil, false
		}
	}

	if !p.visit() {
		return nil, false
	}
	start := p.pos
	i := start
	for i < n {
		f := fpClass[text[i]]
		if f&fpBlockValMask == 0 {
			i++
			continue
		}
		if f&fpEOL != 0 {
			break
		}
		if f&fpTab != 0 {
			return nil, false
		}
		if f&fpHash != 0 {
			if i > start && text[i-1] == ' ' {
				break
			}
			i++
			continue
		}
		if f&fpColon != 0 {
			if i+1 == n || fpSpaceOrBreak(text[i+1]) {
				return nil, false
			}
			i++
			continue
		}
		if fpIsBadSlow(text, i) {
			return nil, false
		}
		i++
	}
	end := i
	for end > start && text[end-1] == ' ' {
		end--
	}
	if end == start {
		return nil, false
	}
	val, ok := resolveYAML11Plain(text[start:end])
	if !ok {
		return nil, false
	}
	p.pos = i
	if !p.consumeRestOfLine() {
		return nil, false
	}
	return val, true
}

func (p *fastProjector) parseBlockSeq(col int, depth int) ([]any, bool) {
	if depth > fastProjMaxDepth || !p.visit() {
		return nil, false
	}
	out := make([]any, 0, 4)
	text, n := p.text, p.n

	for {
		if !fpIsDash(text, p.pos) {
			return nil, false
		}
		p.pos++
		spaces := 0
		for p.pos < n && text[p.pos] == ' ' {
			p.pos++
			spaces++
		}

		var elem any
		var ok bool
		if p.pos >= n || text[p.pos] == '\n' || text[p.pos] == '\r' || text[p.pos] == '#' {
			if !p.consumeRestOfLine() {
				return nil, false
			}
			saved := p.pos
			_, nextContent, nextCol, nextEOF, nextMark, ok2 := p.skipTrivia()
			if !ok2 {
				return nil, false
			}
			if !nextEOF && !nextMark && nextCol > col {
				p.pos = nextContent
				elem, ok = p.parseIndentedBlock(nextCol, col, false, depth)
				if !ok {
					return nil, false
				}
			} else {
				p.pos = saved
				if !p.visit() {
					return nil, false
				}
				elem = nil
			}
		} else {
			if text[p.pos] == '\t' {
				return nil, false
			}
			itemCol := col + 1 + spaces
			if fpIsDash(text, p.pos) {
				elem, ok = p.parseBlockSeq(itemCol, depth+1)
			} else if p.looksLikeMap(p.pos) {
				elem, ok = p.parseBlockMap(itemCol, depth+1)
			} else {
				elem, ok = p.parseInlineVal(col, depth)
			}
			if !ok {
				return nil, false
			}
		}
		out = append(out, elem)

		// Fast path: next line starts with exact col spaces + "- ".
		if p.pos+col+1 < n {
			sameDash := true
			for k := range col {
				if text[p.pos+k] != ' ' {
					sameDash = false
					break
				}
			}
			if sameDash && fpIsDash(text, p.pos+col) && !(col == 0 && fpIsMarker(text, p.pos, '-')) {
				p.pos += col
				continue
			}
		}
		saved := p.pos
		_, nextContent, nextCol, nextEOF, nextMark, ok2 := p.skipTrivia()
		if !ok2 {
			return nil, false
		}
		if nextEOF || nextMark || nextCol < col {
			p.pos = saved
			break
		}
		if nextCol > col {
			return nil, false
		}
		if !fpIsDash(text, nextContent) {
			p.pos = saved
			break
		}
		p.pos = nextContent
	}
	return out, true
}

func (p *fastProjector) skipFlowSpace() bool {
	text, n := p.text, p.n
	for p.pos < n {
		c := text[p.pos]
		if c == ' ' {
			p.pos++
			continue
		}
		if c == '\n' {
			p.pos++
			if fpIsMarker(text, p.pos, '-') || fpIsMarker(text, p.pos, '.') {
				return false
			}
			continue
		}
		if c == '\r' {
			if p.pos+1 < n && text[p.pos+1] == '\n' {
				p.pos += 2
				if fpIsMarker(text, p.pos, '-') || fpIsMarker(text, p.pos, '.') {
					return false
				}
				continue
			}
			return false
		}
		if c == '#' {
			if p.pos > 0 && text[p.pos-1] != ' ' && text[p.pos-1] != '\n' {
				return false
			}
			for p.pos < n {
				if f := fpClass[text[p.pos]]; f&fpCommentMask != 0 {
					if f&fpEOL != 0 {
						break
					}
					if fpIsBadSlow(text, p.pos) {
						return false
					}
				}
				p.pos++
			}
			continue
		}
		if c == '\t' {
			return false
		}
		break
	}
	return true
}

func (p *fastProjector) parseFlowSeq(depth int) ([]any, bool) {
	if depth > fastProjMaxDepth || !p.visit() {
		return nil, false
	}
	text, n := p.text, p.n
	p.pos++ // '['
	if !p.skipFlowSpace() {
		return nil, false
	}
	if p.pos < n && text[p.pos] == ']' {
		p.pos++
		return []any{}, true
	}
	out := make([]any, 0, 4)
	for {
		elem, ok := p.parseFlowVal(depth)
		if !ok {
			return nil, false
		}
		out = append(out, elem)
		if !p.skipFlowSpace() || p.pos >= n {
			return nil, false
		}
		if text[p.pos] == ',' {
			p.pos++
			if !p.skipFlowSpace() || p.pos >= n {
				return nil, false
			}
			if text[p.pos] == ']' {
				p.pos++
				break
			}
			continue
		}
		if text[p.pos] == ']' {
			p.pos++
			break
		}
		return nil, false
	}
	return out, true
}

func (p *fastProjector) parseFlowMap(depth int) (map[string]any, bool) {
	if depth > fastProjMaxDepth || !p.visit() {
		return nil, false
	}
	text, n := p.text, p.n
	p.pos++ // '{'
	if !p.skipFlowSpace() {
		return nil, false
	}
	if p.pos < n && text[p.pos] == '}' {
		p.pos++
		return map[string]any{}, true
	}
	out := make(map[string]any, 6)
	for {
		key, quoted, ok := p.parseFlowKey()
		if !ok {
			return nil, false
		}
		if _, dup := out[key]; dup {
			return nil, false
		}
		if !p.skipFlowSpace() || p.pos >= n || text[p.pos] != ':' {
			return nil, false
		}
		p.pos++
		if !quoted && p.pos < n && !fpSpaceOrBreak(text[p.pos]) {
			return nil, false
		}
		if !p.skipFlowSpace() || p.pos >= n {
			return nil, false
		}
		var val any
		if text[p.pos] == ',' || text[p.pos] == '}' {
			if !p.visit() {
				return nil, false
			}
			val = nil
		} else {
			val, ok = p.parseFlowVal(depth)
			if !ok {
				return nil, false
			}
		}
		out[key] = val
		if !p.skipFlowSpace() || p.pos >= n {
			return nil, false
		}
		if text[p.pos] == ',' {
			p.pos++
			if !p.skipFlowSpace() || p.pos >= n {
				return nil, false
			}
			if text[p.pos] == '}' {
				p.pos++
				break
			}
			continue
		}
		if text[p.pos] == '}' {
			p.pos++
			break
		}
		return nil, false
	}
	return out, true
}

func (p *fastProjector) parseFlowKey() (string, bool, bool) {
	if !p.visit() {
		return "", false, false
	}
	text, n, start := p.text, p.n, p.pos
	if start >= n {
		return "", false, false
	}
	switch text[start] {
	case '"':
		end, ok := fpScanDoubleQuoted(text, start)
		if !ok {
			return "", false, false
		}
		s, ok := fpDecodeDoubleQuoted(text, start, end)
		if !ok {
			return "", false, false
		}
		p.pos = end
		return s, true, true
	case '\'':
		end, ok := fpScanSingleQuoted(text, start)
		if !ok {
			return "", false, false
		}
		p.pos = end
		return fpDecodeSingleQuoted(text, start, end), true, true
	case '{', '[', '}', ']', ',', '?', '!', '&', '*', '|', '>', '@', '`', '%', '#':
		return "", false, false
	case '-', ':':
		if start+1 == n || fpFlowColonFollow(text[start+1]) || text[start+1] == '[' || text[start+1] == '{' {
			return "", false, false
		}
	}
	i := start
	for i < n {
		f := fpClass[text[i]]
		if f&fpFlowKeyMask == 0 {
			i++
			continue
		}
		if f&fpColon != 0 {
			if i+1 == n || fpSpaceOrBreak(text[i+1]) {
				break
			}
			if fpFlowColonFollow(text[i+1]) {
				return "", false, false
			}
			i++
			continue
		}
		if f&fpHash != 0 {
			if i > start && text[i-1] == ' ' {
				return "", false, false
			}
			i++
			continue
		}
		if f&fpBad != 0 && !fpIsBadSlow(text, i) {
			i++
			continue
		}
		return "", false, false
	}
	end := i
	for end > start && text[end-1] == ' ' {
		end--
	}
	if end == start {
		return "", false, false
	}
	p.pos = i
	k, ok := resolvePlainKey(text[start:end])
	return k, false, ok
}

func (p *fastProjector) parseFlowVal(depth int) (any, bool) {
	text, n := p.text, p.n
	if p.pos >= n {
		return nil, false
	}
	switch text[p.pos] {
	case '{':
		return p.parseFlowMap(depth + 1)
	case '[':
		return p.parseFlowSeq(depth + 1)
	case '"':
		if !p.visit() {
			return nil, false
		}
		end, ok := fpScanDoubleQuoted(text, p.pos)
		if !ok {
			return nil, false
		}
		s, ok := fpDecodeDoubleQuoted(text, p.pos, end)
		if !ok {
			return nil, false
		}
		p.pos = end
		return s, true
	case '\'':
		if !p.visit() {
			return nil, false
		}
		end, ok := fpScanSingleQuoted(text, p.pos)
		if !ok {
			return nil, false
		}
		s := fpDecodeSingleQuoted(text, p.pos, end)
		p.pos = end
		return s, true
	case '}', ']', ',', '?', '!', '&', '*', '|', '>', '@', '`', '%', '#':
		return nil, false
	case '-', ':':
		if p.pos+1 == n || fpFlowColonFollow(text[p.pos+1]) || text[p.pos+1] == '[' || text[p.pos+1] == '{' {
			return nil, false
		}
	}
	if !p.visit() {
		return nil, false
	}
	start := p.pos
	i := start
	for i < n {
		f := fpClass[text[i]]
		if f&fpFlowValMask == 0 {
			i++
			continue
		}
		b := text[i]
		if b == ',' || b == ']' || b == '}' || f&fpEOL != 0 {
			break
		}
		if f&fpTab != 0 || b == '[' || b == '{' {
			return nil, false
		}
		if f&fpHash != 0 {
			if i > start && text[i-1] == ' ' {
				break
			}
			i++
			continue
		}
		if f&fpColon != 0 {
			if i+1 == n || fpFlowColonFollow(text[i+1]) {
				return nil, false
			}
			i++
			continue
		}
		if fpIsBadSlow(text, i) {
			return nil, false
		}
		i++
	}
	end := i
	for end > start && text[end-1] == ' ' {
		end--
	}
	if end == start {
		return nil, false
	}
	p.pos = i
	if p.pos < n && (text[p.pos] == '\n' || text[p.pos] == '\r') {
		saved := p.pos
		if !p.skipFlowSpace() {
			return nil, false
		}
		if p.pos >= n || (text[p.pos] != ',' && text[p.pos] != ']' && text[p.pos] != '}') {
			return nil, false
		}
		p.pos = saved
	}
	return resolveYAML11Plain(text[start:end])
}
