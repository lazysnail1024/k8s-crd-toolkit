package yamlview

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/lazysnail1024/k8s-crd-toolkit/source"
)

const (
	fastMaxDepth = 240
	fastMaxDocs  = 2000
	maxPoolCap   = 4096
)

// Byte classification flags for single-table inner scanning loops.
// A zero entry in a class mask means the byte can be consumed unconditionally
// as a safe printable ASCII character in that context.
const (
	chBad      uint8 = 1 << 0 // control char (<0x20 except \n\r\t), 0x7f, or >=0x80 (needs unicode line-break check)
	chEOL      uint8 = 1 << 1 // \n, \r
	chTab      uint8 = 1 << 2 // \t
	chColon    uint8 = 1 << 3 // :
	chHash     uint8 = 1 << 4 // #
	chFlowStop uint8 = 1 << 5 // , ] } [ {
)

var charClass [256]uint8

func init() {
	for i := range 256 {
		b := byte(i)
		var f uint8
		if b == '\n' || b == '\r' {
			f |= chEOL
		} else if b == '\t' {
			f |= chTab
		} else if b < 0x20 || b == 0x7f || b >= 0x80 {
			f |= chBad
		}
		switch b {
		case ':':
			f |= chColon
		case '#':
			f |= chHash
		case ',', ']', '}', '[', '{':
			f |= chFlowStop
		}
		charClass[i] = f
	}
}

const (
	blockKeyMask  = chBad | chEOL | chTab | chColon | chHash
	blockValMask  = chBad | chEOL | chTab | chColon | chHash
	flowKeyMask   = chBad | chEOL | chTab | chColon | chHash | chFlowStop
	flowValMask   = chBad | chEOL | chTab | chColon | chHash | chFlowStop
	commentMask   = chBad | chEOL
)

type fastScratch struct {
	members []compactMember
	elems   []compactNode
}

var scratchPool = sync.Pool{
	New: func() any {
		return &fastScratch{
			members: make([]compactMember, 0, 256),
			elems:   make([]compactNode, 0, 256),
		}
	},
}

type fastParser struct {
	ctx        context.Context
	text       string
	pos        int
	n          int
	steps      int
	flowMinCol int
	arena      *viewArena
	scratch    *fastScratch
}

func (p *fastParser) pushMember(m compactMember) {
	p.scratch.members = append(p.scratch.members, m)
}

func (p *fastParser) pushElem(n compactNode) {
	p.scratch.elems = append(p.scratch.elems, n)
}

func (p *fastParser) commitMembers(base int, depth int) (uint32, uint32) {
	cnt := len(p.scratch.members) - base
	if cnt == 0 {
		return 0, 0
	}
	if p.arena.members == nil {
		var capHint int
		if depth == 1 {
			capHint = cnt
		} else {
			capHint = max(min(p.n/24+8, 4096), cnt)
		}
		p.arena.members = make([]compactMember, 0, capHint)
	}
	start := uint32(len(p.arena.members))
	p.arena.members = append(p.arena.members, p.scratch.members[base:]...)
	p.scratch.members = p.scratch.members[:base]
	return start, uint32(cnt)
}

func (p *fastParser) commitElems(base int, depth int) (uint32, uint32) {
	cnt := len(p.scratch.elems) - base
	if cnt == 0 {
		return 0, 0
	}
	if p.arena.nodes == nil {
		var capHint int
		if depth == 1 {
			capHint = cnt
		} else {
			capHint = max(min(p.n/8+16, 4096), cnt)
		}
		p.arena.nodes = make([]compactNode, 0, capHint)
	}
	start := uint32(len(p.arena.nodes))
	p.arena.nodes = append(p.arena.nodes, p.scratch.elems[base:]...)
	p.scratch.elems = p.scratch.elems[:base]
	return start, uint32(cnt)
}

// fastParse attempts a zero-CGO single-pass CST parse for well-formed YAML.
// On any syntax error, ambiguity, or uncommon YAML construct, it returns
// ok=false so Parse falls back to the Tree-sitter parser without loss.
func fastParse(ctx context.Context, text string) (View, bool, error) {
	if len(text) == 0 {
		return View{}, true, nil
	}
	if len(text) >= 3 && text[0] == 0xef && text[1] == 0xbb && text[2] == 0xbf {
		return View{}, false, nil
	}
	sc := scratchPool.Get().(*fastScratch)
	sc.members = sc.members[:0]
	sc.elems = sc.elems[:0]
	defer func() {
		sc.members = sc.members[:0]
		sc.elems = sc.elems[:0]
		if cap(sc.members) <= maxPoolCap && cap(sc.elems) <= maxPoolCap {
			scratchPool.Put(sc)
		}
	}()

	arena := &viewArena{text: text}
	p := fastParser{
		ctx:        ctx,
		text:       text,
		n:          len(text),
		flowMinCol: -1,
		arena:      arena,
		scratch:    sc,
	}

	var docs []Document
	for {
		if err := p.checkCtx(); err != nil {
			return View{}, true, err
		}
		lineStart, contentPos, col, eof, docStartMark, ok := p.skipTrivia()
		if !ok {
			return View{}, false, nil
		}
		if eof {
			break
		}
		if len(docs) >= fastMaxDocs {
			return View{}, false, nil
		}

		docStart := contentPos
		hasMarker := false
		markerEnd := 0
		if docStartMark {
			hasMarker = true
			docStart = lineStart
			markerEnd = lineStart + 3
			p.pos = markerEnd
			if !p.consumeRestOfLineOnlyComment() {
				return View{}, false, nil
			}
			lineStart, contentPos, col, eof, docStartMark, ok = p.skipTrivia()
			if !ok {
				return View{}, false, nil
			}
			if eof || docStartMark {
				raw := text[docStart:markerEnd]
				docs = append(docs, Document{
					root:       Node{arena: arena, data: makeCompactNode(Empty, markerEnd, markerEnd, 0, 0, false)},
					span:       source.Span{Start: docStart, End: markerEnd},
					raw:        raw,
					contentEnd: markerEnd,
					complete:   true,
				})
				if eof {
					break
				}
				continue
			}
		}

		p.pos = contentPos
		root, isBlock, ok := p.parseRoot(col)
		if !ok {
			if err := p.ctx.Err(); err != nil {
				return View{}, true, err
			}
			return View{}, false, nil
		}

		nextLineStart, _, _, nextEOF, nextMark, ok := p.skipTrivia()
		if !ok {
			return View{}, false, nil
		}
		if !nextEOF && !nextMark {
			return View{}, false, nil
		}
		chunkEnd := p.n
		if nextMark {
			chunkEnd = nextLineStart
		}

		var docEnd int
		if isBlock {
			docEnd = chunkEnd
			if docEnd > int(root.end) {
				extendRightmostBlock(&root, arena, docEnd)
			}
		} else {
			if hasMarker {
				return View{}, false, nil
			}
			docEnd = int(root.end)
		}

		dRaw := text[docStart:docEnd]
		contentEnd := docEnd
		if isBlock {
			contentEnd = trimTrailingASCIIComments(text, rootContentEnd(&root, arena), docEnd, dRaw)
		}
		docs = append(docs, Document{
			root:       Node{arena: arena, data: root},
			span:       source.Span{Start: docStart, End: docEnd},
			raw:        dRaw,
			contentEnd: contentEnd,
			complete:   true,
		})
		if nextEOF {
			break
		}
	}

	if len(docs) > fastMaxDocs {
		return View{}, true, fmt.Errorf("yamlview: stream exceeds 2000 documents")
	}
	if err := ctx.Err(); err != nil {
		return View{}, true, err
	}
	return View{documents: docs}, true, nil
}

func (p *fastParser) checkCtx() error {
	p.steps++
	if p.steps&255 == 0 {
		return p.ctx.Err()
	}
	return nil
}

func isBadSlow(text string, i int) bool {
	b := text[i]
	if b < 0x80 {
		return true // already filtered via chBad: control char or 0x7f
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

func isDocMarker(text string, i int, mark byte) bool {
	if i+3 > len(text) || text[i] != mark || text[i+1] != mark || text[i+2] != mark {
		return false
	}
	if i+3 == len(text) {
		return true
	}
	c := text[i+3]
	return c == ' ' || c == '\t' || c == '\r' || c == '\n'
}

func isSeqDash(text string, i int) bool {
	if i >= len(text) || text[i] != '-' {
		return false
	}
	if i+1 == len(text) {
		return true
	}
	c := text[i+1]
	return c == ' ' || c == '\r' || c == '\n'
}

func isSpaceOrBreak(c byte) bool {
	return c == ' ' || c == '\r' || c == '\n'
}

func (p *fastParser) consumeEOL() bool {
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

func (p *fastParser) consumeRestOfLineOnlyComment() bool {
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
			if f := charClass[text[i]]; f&commentMask != 0 {
				if f&chEOL != 0 {
					break
				}
				if isBadSlow(text, i) {
					return false
				}
			}
			i++
		}
	}
	p.pos = i
	return p.consumeEOL()
}

func (p *fastParser) skipTrivia() (int, int, int, bool, bool, bool) {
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
			if err := p.checkCtx(); err != nil {
				return 0, 0, 0, false, false, false
			}
			for i < n {
				if f := charClass[text[i]]; f&commentMask != 0 {
					if f&chEOL != 0 {
						break
					}
					if isBadSlow(text, i) {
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
			if c == '-' && isDocMarker(text, lineStart, '-') {
				p.pos = lineStart
				return lineStart, lineStart, 0, false, true, true
			}
			if c == '.' && isDocMarker(text, lineStart, '.') {
				return 0, 0, 0, false, false, false
			}
		}
		p.pos = lineStart
		return lineStart, i, col, false, false, true
	}
}

func (p *fastParser) parseRoot(col int) (compactNode, bool, bool) {
	c := p.text[p.pos]
	if isSeqDash(p.text, p.pos) {
		n, ok := p.parseBlockSequence(col, 1)
		return n, true, ok
	}
	if c == '{' {
		n, ok := p.parseFlowMapping(1)
		if !ok || !p.consumeRestOfLineOnlyComment() {
			return compactNode{}, false, false
		}
		return n, false, true
	}
	if c == '[' {
		n, ok := p.parseFlowSequence(1)
		if !ok || !p.consumeRestOfLineOnlyComment() {
			return compactNode{}, false, false
		}
		return n, false, true
	}
	if c == '!' || c == '?' || c == '&' || c == '@' || c == '`' || c == '|' || c == '>' {
		return compactNode{}, false, false
	}
	if p.looksLikeMappingLine(p.pos) {
		n, ok := p.parseBlockMapping(col, 1)
		return n, true, ok
	}
	return compactNode{}, false, false
}

func (p *fastParser) looksLikeMappingLine(start int) bool {
	text, n := p.text, p.n
	if start >= n {
		return false
	}
	c := text[start]
	switch c {
	case '"':
		end, ok := scanDoubleQuotedSingleLine(text, start)
		if !ok {
			return false
		}
		return isKeyColonAfter(text, end)
	case '\'':
		end, ok := scanSingleQuotedSingleLine(text, start)
		if !ok {
			return false
		}
		return isKeyColonAfter(text, end)
	case '*':
		end, ok := scanAnchorName(text, start+1)
		if !ok {
			return false
		}
		return isKeyColonAfter(text, end)
	case '{', '[', '}', ']', '?', '!', '&', '|', '>', '@', '`', '%', '#', ',', '-', ':':
		return false
	}
	i := start
	for i < n {
		f := charClass[text[i]]
		if f&blockKeyMask == 0 {
			i++
			continue
		}
		if f&chColon != 0 {
			if i+1 == n || isSpaceOrBreak(text[i+1]) {
				return i > start
			}
			i++
			continue
		}
		if f&chHash != 0 {
			if i > start && text[i-1] == ' ' {
				return false
			}
			i++
			continue
		}
		if f&chBad != 0 && !isBadSlow(text, i) {
			i++
			continue
		}
		return false
	}
	return false
}

func isKeyColonAfter(text string, i int) bool {
	n := len(text)
	for i < n && text[i] == ' ' {
		i++
	}
	return i < n && text[i] == ':' && (i+1 == n || isSpaceOrBreak(text[i+1]))
}

func isValidSimpleEscape(c byte) bool {
	switch c {
	case '0', 'a', 'b', 't', 'n', 'v', 'f', 'r', 'e', ' ', '"', '/', '\\', 'N', '_', 'L', 'P':
		return true
	}
	return false
}

func scanDoubleQuotedSingleLine(text string, start int) (int, bool) {
	n := len(text)
	i := start + 1
	for i < n {
		b := text[i]
		if b == '"' {
			return i + 1, true
		}
		if b == '\\' {
			if i+1 >= n || !isValidSimpleEscape(text[i+1]) {
				return 0, false
			}
			i += 2
			continue
		}
		f := charClass[b]
		if f&chEOL != 0 || (f&chBad != 0 && isBadSlow(text, i)) {
			return 0, false
		}
		i++
	}
	return 0, false
}

func scanSingleQuotedSingleLine(text string, start int) (int, bool) {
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
		f := charClass[b]
		if f&chEOL != 0 || (f&chBad != 0 && isBadSlow(text, i)) {
			return 0, false
		}
		i++
	}
	return 0, false
}

func scanAnchorName(text string, start int) (int, bool) {
	n := len(text)
	i := start
	for i < n {
		b := text[i]
		if b == ' ' || b == '\t' || b == '\r' || b == '\n' || b == ',' || b == '[' || b == ']' || b == '{' || b == '}' {
			break
		}
		if charClass[b]&chBad != 0 && isBadSlow(text, i) {
			return 0, false
		}
		i++
	}
	return i, i > start
}

// fastNextSameCol checks if p.pos directly begins another line at exact indent col
// with an ordinary key character, avoiding skipTrivia for consecutive lines.
func (p *fastParser) fastNextSameCol(col int) (int, bool) {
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

func (p *fastParser) parseBlockMapping(col int, depth int) (compactNode, bool) {
	if depth > fastMaxDepth {
		return compactNode{}, false
	}
	base := len(p.scratch.members)
	mapStart := p.pos
	lastEnd := mapStart
	text, n := p.text, p.n

	for {
		if err := p.checkCtx(); err != nil {
			return compactNode{}, false
		}
		keyNode, ok := p.parseBlockKey()
		if !ok {
			return compactNode{}, false
		}
		for p.pos < n && text[p.pos] == ' ' {
			p.pos++
		}
		if p.pos >= n || text[p.pos] != ':' {
			return compactNode{}, false
		}
		colonEnd := p.pos + 1
		if colonEnd < n && !isSpaceOrBreak(text[colonEnd]) {
			return compactNode{}, false
		}
		p.pos = colonEnd
		lastEnd = colonEnd

		for p.pos < n && text[p.pos] == ' ' {
			p.pos++
		}

		var valNode compactNode
		if p.pos >= n || text[p.pos] == '\n' || text[p.pos] == '\r' || text[p.pos] == '#' {
			if !p.consumeRestOfLineOnlyComment() {
				return compactNode{}, false
			}
			saved := p.pos
			_, nextContent, nextCol, nextEOF, nextMark, ok := p.skipTrivia()
			if !ok {
				return compactNode{}, false
			}
			if !nextEOF && !nextMark && (nextCol > col || (nextCol == col && isSeqDash(text, nextContent))) {
				p.pos = nextContent
				valNode, ok = p.parseIndentedBlockValue(nextCol, col, true, depth)
				if !ok {
					return compactNode{}, false
				}
				lastEnd = int(valNode.end)
			} else {
				p.pos = saved
				valNode = compactNode{}
			}
		} else {
			if text[p.pos] == '\t' {
				return compactNode{}, false
			}
			valNode, ok = p.parseInlineValue(col, true, depth)
			if !ok {
				return compactNode{}, false
			}
			if ve := int(valNode.end); ve > lastEnd {
				lastEnd = ve
			}
		}

		p.pushMember(compactMember{key: keyNode, value: valNode})

		if nextPos, fast := p.fastNextSameCol(col); fast {
			p.pos = nextPos
			continue
		}
		saved := p.pos
		_, nextContent, nextCol, nextEOF, nextMark, ok := p.skipTrivia()
		if !ok {
			return compactNode{}, false
		}
		if nextEOF || nextMark || nextCol < col {
			p.pos = saved
			break
		}
		if nextCol > col {
			return compactNode{}, false
		}
		if isSeqDash(text, nextContent) {
			return compactNode{}, false
		}
		p.pos = nextContent
	}

	childStart, childCount := p.commitMembers(base, depth)
	return makeCompactNode(Mapping, mapStart, lastEnd, childStart, childCount, false), true
}

func (p *fastParser) parseBlockKey() (compactNode, bool) {
	text, n, start := p.text, p.n, p.pos
	if start >= n {
		return compactNode{}, false
	}
	c := text[start]
	switch c {
	case '"':
		end, ok := scanDoubleQuotedSingleLine(text, start)
		if !ok {
			return compactNode{}, false
		}
		p.pos = end
		return makeCompactNode(Scalar, start, end, 0, 0, false), true
	case '\'':
		end, ok := scanSingleQuotedSingleLine(text, start)
		if !ok {
			return compactNode{}, false
		}
		p.pos = end
		return makeCompactNode(Scalar, start, end, 0, 0, false), true
	case '*':
		end, ok := scanAnchorName(text, start+1)
		if !ok {
			return compactNode{}, false
		}
		p.pos = end
		return makeCompactNode(Alias, start, end, 0, 0, false), true
	case '{', '[', '}', ']', '?', '!', '&', '|', '>', '@', '`', '%', '#', ',', '-', ':':
		return compactNode{}, false
	}
	i := start
	for i < n {
		f := charClass[text[i]]
		if f&blockKeyMask == 0 {
			i++
			continue
		}
		if f&chColon != 0 {
			if i+1 == n || isSpaceOrBreak(text[i+1]) {
				end := i
				for end > start && text[end-1] == ' ' {
					end--
				}
				if end == start {
					return compactNode{}, false
				}
				p.pos = i
				return makeCompactNode(Scalar, start, end, 0, 0, false), true
			}
			i++
			continue
		}
		if f&chHash != 0 {
			if i > start && text[i-1] == ' ' {
				return compactNode{}, false
			}
			i++
			continue
		}
		if f&chBad != 0 && !isBadSlow(text, i) {
			i++
			continue
		}
		return compactNode{}, false
	}
	return compactNode{}, false
}

func (p *fastParser) parseIndentedBlockValue(col, parentCol int, allowSameIndentSeq bool, depth int) (compactNode, bool) {
	text := p.text
	c := text[p.pos]
	if isSeqDash(text, p.pos) {
		if col > parentCol || (allowSameIndentSeq && col == parentCol) {
			return p.parseBlockSequence(col, depth+1)
		}
		return compactNode{}, false
	}
	if col <= parentCol {
		return compactNode{}, false
	}
	if c == '{' || c == '[' || c == '|' || c == '>' || c == '&' || c == '!' || c == '?' || c == '@' || c == '`' {
		if c == '{' {
			prevMin := p.flowMinCol
			p.flowMinCol = parentCol
			n, ok := p.parseFlowMapping(depth + 1)
			p.flowMinCol = prevMin
			if !ok || !p.consumeRestOfLineOnlyComment() {
				return compactNode{}, false
			}
			return n, true
		}
		if c == '[' {
			prevMin := p.flowMinCol
			p.flowMinCol = parentCol
			n, ok := p.parseFlowSequence(depth + 1)
			p.flowMinCol = prevMin
			if !ok || !p.consumeRestOfLineOnlyComment() {
				return compactNode{}, false
			}
			return n, true
		}
		return compactNode{}, false
	}
	if p.looksLikeMappingLine(p.pos) {
		return p.parseBlockMapping(col, depth+1)
	}
	return p.parseInlineValue(parentCol, false, depth)
}

func (p *fastParser) parseInlineValue(parentCol int, allowSameIndentSeq bool, depth int) (compactNode, bool) {
	text, n := p.text, p.n
	if p.pos >= n {
		return compactNode{}, false
	}
	if text[p.pos] == '&' {
		end, ok := scanAnchorName(text, p.pos+1)
		if !ok {
			return compactNode{}, false
		}
		p.pos = end
		for p.pos < n && text[p.pos] == ' ' {
			p.pos++
		}
		if p.pos >= n || text[p.pos] == '\n' || text[p.pos] == '\r' || text[p.pos] == '#' {
			if !p.consumeRestOfLineOnlyComment() {
				return compactNode{}, false
			}
			_, nextContent, nextCol, nextEOF, nextMark, ok := p.skipTrivia()
			if !ok || nextEOF || nextMark {
				return compactNode{}, false
			}
			p.pos = nextContent
			return p.parseIndentedBlockValue(nextCol, parentCol, allowSameIndentSeq, depth)
		}
		if text[p.pos] == '&' || text[p.pos] == '!' || text[p.pos] == '*' {
			return compactNode{}, false
		}
	}

	c := text[p.pos]
	switch c {
	case '{':
		prevMin := p.flowMinCol
		p.flowMinCol = parentCol
		node, ok := p.parseFlowMapping(depth + 1)
		p.flowMinCol = prevMin
		if !ok || !p.consumeRestOfLineOnlyComment() {
			return compactNode{}, false
		}
		return node, true
	case '[':
		prevMin := p.flowMinCol
		p.flowMinCol = parentCol
		node, ok := p.parseFlowSequence(depth + 1)
		p.flowMinCol = prevMin
		if !ok || !p.consumeRestOfLineOnlyComment() {
			return compactNode{}, false
		}
		return node, true
	case '"':
		node, ok := p.parseDoubleQuoted(parentCol)
		if !ok || !p.consumeRestOfLineOnlyComment() {
			return compactNode{}, false
		}
		return node, true
	case '\'':
		node, ok := p.parseSingleQuoted(parentCol)
		if !ok || !p.consumeRestOfLineOnlyComment() {
			return compactNode{}, false
		}
		return node, true
	case '|', '>':
		return p.parseBlockScalar(parentCol)
	case '*':
		start := p.pos
		end, ok := scanAnchorName(text, start+1)
		if !ok {
			return compactNode{}, false
		}
		p.pos = end
		if !p.consumeRestOfLineOnlyComment() {
			return compactNode{}, false
		}
		return makeCompactNode(Alias, start, end, 0, 0, false), true
	case '!', '?', '@', '`', '%', '&', ',', '}', ']', '#':
		return compactNode{}, false
	case '-', ':':
		if p.pos+1 == n || isSpaceOrBreak(text[p.pos+1]) {
			return compactNode{}, false
		}
	}

	start := p.pos
	i := start
	for i < n {
		f := charClass[text[i]]
		if f&blockValMask == 0 {
			i++
			continue
		}
		if f&chEOL != 0 {
			break
		}
		if f&chTab != 0 {
			return compactNode{}, false
		}
		if f&chHash != 0 {
			if i > start && text[i-1] == ' ' {
				break
			}
			i++
			continue
		}
		if f&chColon != 0 {
			if i+1 == n || isSpaceOrBreak(text[i+1]) {
				return compactNode{}, false
			}
			i++
			continue
		}
		if isBadSlow(text, i) {
			return compactNode{}, false
		}
		i++
	}
	end := i
	for end > start && text[end-1] == ' ' {
		end--
	}
	if end == start {
		return compactNode{}, false
	}
	p.pos = i
	if !p.consumeRestOfLineOnlyComment() {
		return compactNode{}, false
	}
	return makeCompactNode(Scalar, start, end, 0, 0, false), true
}

func (p *fastParser) parseBlockSequence(col int, depth int) (compactNode, bool) {
	if depth > fastMaxDepth {
		return compactNode{}, false
	}
	base := len(p.scratch.elems)
	seqStart := p.pos
	lastEnd := seqStart
	text, n := p.text, p.n

	for {
		if err := p.checkCtx(); err != nil {
			return compactNode{}, false
		}
		if !isSeqDash(text, p.pos) {
			return compactNode{}, false
		}
		dashEnd := p.pos + 1
		p.pos = dashEnd
		spaces := 0
		for p.pos < n && text[p.pos] == ' ' {
			p.pos++
			spaces++
		}

		var elem compactNode
		var ok bool
		if p.pos >= n || text[p.pos] == '\n' || text[p.pos] == '\r' || text[p.pos] == '#' {
			hadComment := p.pos < n && text[p.pos] == '#'
			if !p.consumeRestOfLineOnlyComment() {
				return compactNode{}, false
			}
			saved := p.pos
			_, nextContent, nextCol, nextEOF, nextMark, ok2 := p.skipTrivia()
			if !ok2 {
				return compactNode{}, false
			}
			if !nextEOF && !nextMark && nextCol > col {
				p.pos = nextContent
				elem, ok = p.parseIndentedBlockValue(nextCol, col, false, depth)
				if !ok {
					return compactNode{}, false
				}
				lastEnd = int(elem.end)
			} else {
				if hadComment {
					return compactNode{}, false
				}
				p.pos = saved
				elem = makeCompactNode(Empty, dashEnd, dashEnd, 0, 0, false)
				lastEnd = dashEnd
			}
		} else {
			if text[p.pos] == '\t' {
				return compactNode{}, false
			}
			itemCol := col + 1 + spaces
			if isSeqDash(text, p.pos) {
				elem, ok = p.parseBlockSequence(itemCol, depth+1)
			} else if p.looksLikeMappingLine(p.pos) {
				elem, ok = p.parseBlockMapping(itemCol, depth+1)
			} else {
				elem, ok = p.parseInlineValue(col, false, depth)
			}
			if !ok {
				return compactNode{}, false
			}
			lastEnd = int(elem.end)
		}

		p.pushElem(elem)

		saved := p.pos
		_, nextContent, nextCol, nextEOF, nextMark, ok2 := p.skipTrivia()
		if !ok2 {
			return compactNode{}, false
		}
		if nextEOF || nextMark || nextCol < col {
			p.pos = saved
			break
		}
		if nextCol > col {
			return compactNode{}, false
		}
		if !isSeqDash(text, nextContent) {
			p.pos = saved
			break
		}
		p.pos = nextContent
	}

	childStart, childCount := p.commitElems(base, depth)
	return makeCompactNode(Sequence, seqStart, lastEnd, childStart, childCount, false), true
}

func (p *fastParser) parseDoubleQuoted(minCol int) (compactNode, bool) {
	text, n, start := p.text, p.n, p.pos
	i := start + 1
	for i < n {
		b := text[i]
		if b == '"' {
			p.pos = i + 1
			return makeCompactNode(Scalar, start, i+1, 0, 0, false), true
		}
		if b == '\\' {
			if i+1 >= n || !isValidSimpleEscape(text[i+1]) {
				return compactNode{}, false
			}
			i += 2
			continue
		}
		if b == '\n' {
			if isDocMarker(text, i+1, '-') || isDocMarker(text, i+1, '.') {
				return compactNode{}, false
			}
			if minCol >= 0 {
				j := i + 1
				for j < n && text[j] == ' ' {
					j++
				}
				if j < n && text[j] != '\n' && text[j] != '\r' && j-(i+1) <= minCol {
					return compactNode{}, false
				}
			}
		} else if b == '\r' {
			if i+1 >= n || text[i+1] != '\n' {
				return compactNode{}, false
			}
		} else if charClass[b]&chBad != 0 && isBadSlow(text, i) {
			return compactNode{}, false
		}
		i++
	}
	return compactNode{}, false
}

func (p *fastParser) parseSingleQuoted(minCol int) (compactNode, bool) {
	text, n, start := p.text, p.n, p.pos
	i := start + 1
	for i < n {
		b := text[i]
		if b == '\'' {
			if i+1 < n && text[i+1] == '\'' {
				i += 2
				continue
			}
			p.pos = i + 1
			return makeCompactNode(Scalar, start, i+1, 0, 0, false), true
		}
		if b == '\n' {
			if isDocMarker(text, i+1, '-') || isDocMarker(text, i+1, '.') {
				return compactNode{}, false
			}
			if minCol >= 0 {
				j := i + 1
				for j < n && text[j] == ' ' {
					j++
				}
				if j < n && text[j] != '\n' && text[j] != '\r' && j-(i+1) <= minCol {
					return compactNode{}, false
				}
			}
		} else if b == '\r' {
			if i+1 >= n || text[i+1] != '\n' {
				return compactNode{}, false
			}
		} else if charClass[b]&chBad != 0 && isBadSlow(text, i) {
			return compactNode{}, false
		}
		i++
	}
	return compactNode{}, false
}

func (p *fastParser) parseBlockScalar(parentCol int) (compactNode, bool) {
	text, n, start := p.text, p.n, p.pos
	i := start + 1
	explicitIndent := 0
	seenChomp := false
	for i < n && (text[i] == '-' || text[i] == '+' || (text[i] >= '1' && text[i] <= '9')) {
		if text[i] == '-' || text[i] == '+' {
			if seenChomp {
				return compactNode{}, false
			}
			seenChomp = true
		} else {
			if explicitIndent != 0 {
				return compactNode{}, false
			}
			explicitIndent = int(text[i] - '0')
		}
		i++
	}
	p.pos = i
	if !p.consumeRestOfLineOnlyComment() {
		return compactNode{}, false
	}

	contentIndent := -1
	maxBlankIndent := -1
	if explicitIndent > 0 {
		contentIndent = parentCol + explicitIndent
	}
	lastContentEnd := i
	for p.pos < n {
		if err := p.checkCtx(); err != nil {
			return compactNode{}, false
		}
		lineStart := p.pos
		j := lineStart
		for j < n && text[j] == ' ' {
			j++
		}
		spaces := j - lineStart
		if j >= n || text[j] == '\n' || text[j] == '\r' {
			if contentIndent >= 0 {
				if spaces > contentIndent {
					return compactNode{}, false
				}
			} else if spaces > maxBlankIndent {
				maxBlankIndent = spaces
			}
			p.pos = j
			if !p.consumeEOL() {
				return compactNode{}, false
			}
			continue
		}
		if contentIndent < 0 {
			if spaces <= parentCol || maxBlankIndent > spaces {
				p.pos = lineStart
				if maxBlankIndent > spaces {
					return compactNode{}, false
				}
				break
			}
			contentIndent = spaces
		} else if spaces < contentIndent {
			p.pos = lineStart
			break
		}
		for j < n {
			if f := charClass[text[j]]; f&commentMask != 0 {
				if f&chEOL != 0 {
					break
				}
				if isBadSlow(text, j) {
					return compactNode{}, false
				}
			}
			j++
		}
		lastContentEnd = j
		p.pos = j
		if !p.consumeEOL() {
			return compactNode{}, false
		}
	}
	if lastContentEnd == i {
		return compactNode{}, false
	}
	if p.pos == n {
		lastContentEnd = n
	}
	return makeCompactNode(Scalar, start, lastContentEnd, 0, 0, false), true
}

func (p *fastParser) skipFlowSpace() bool {
	text, n := p.text, p.n
	atLineStart := false
	lineSpaces := 0
	for p.pos < n {
		c := text[p.pos]
		if c == ' ' {
			p.pos++
			if atLineStart {
				lineSpaces++
			}
			continue
		}
		if c == '\n' {
			p.pos++
			atLineStart = true
			lineSpaces = 0
			if isDocMarker(text, p.pos, '-') || isDocMarker(text, p.pos, '.') {
				return false
			}
			continue
		}
		if c == '\r' {
			if p.pos+1 < n && text[p.pos+1] == '\n' {
				p.pos += 2
				atLineStart = true
				lineSpaces = 0
				if isDocMarker(text, p.pos, '-') || isDocMarker(text, p.pos, '.') {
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
			atLineStart = false
			for p.pos < n {
				if f := charClass[text[p.pos]]; f&commentMask != 0 {
					if f&chEOL != 0 {
						break
					}
					if isBadSlow(text, p.pos) {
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
		if atLineStart && p.flowMinCol >= 0 && lineSpaces <= p.flowMinCol {
			return false
		}
		break
	}
	return true
}

func (p *fastParser) parseFlowSequence(depth int) (compactNode, bool) {
	if depth > fastMaxDepth {
		return compactNode{}, false
	}
	text, n := p.text, p.n
	start := p.pos
	p.pos++
	if !p.skipFlowSpace() {
		return compactNode{}, false
	}
	if p.pos < n && text[p.pos] == ']' {
		p.pos++
		return makeCompactNode(Sequence, start, p.pos, 0, 0, false), true
	}

	base := len(p.scratch.elems)
	for {
		if err := p.checkCtx(); err != nil {
			return compactNode{}, false
		}
		elem, ok := p.parseFlowValue(depth)
		if !ok {
			return compactNode{}, false
		}
		p.pushElem(elem)
		if !p.skipFlowSpace() || p.pos >= n {
			return compactNode{}, false
		}
		if text[p.pos] == ',' {
			p.pos++
			if !p.skipFlowSpace() || p.pos >= n {
				return compactNode{}, false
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
		return compactNode{}, false
	}

	childStart, childCount := p.commitElems(base, depth)
	return makeCompactNode(Sequence, start, p.pos, childStart, childCount, false), true
}

func (p *fastParser) parseFlowMapping(depth int) (compactNode, bool) {
	if depth > fastMaxDepth {
		return compactNode{}, false
	}
	text, n := p.text, p.n
	start := p.pos
	p.pos++
	if !p.skipFlowSpace() {
		return compactNode{}, false
	}
	if p.pos < n && text[p.pos] == '}' {
		p.pos++
		return makeCompactNode(Mapping, start, p.pos, 0, 0, false), true
	}

	base := len(p.scratch.members)
	for {
		if err := p.checkCtx(); err != nil {
			return compactNode{}, false
		}
		key, quoted, ok := p.parseFlowKey()
		if !ok {
			return compactNode{}, false
		}
		if !p.skipFlowSpace() || p.pos >= n || text[p.pos] != ':' {
			return compactNode{}, false
		}
		p.pos++
		if !quoted && p.pos < n && !isFlowColonFollow(text[p.pos]) {
			return compactNode{}, false
		}
		if !p.skipFlowSpace() || p.pos >= n {
			return compactNode{}, false
		}
		var val compactNode
		if text[p.pos] == ',' || text[p.pos] == '}' {
			val = compactNode{}
		} else {
			val, ok = p.parseFlowValue(depth)
			if !ok {
				return compactNode{}, false
			}
		}
		p.pushMember(compactMember{key: key, value: val})
		if !p.skipFlowSpace() || p.pos >= n {
			return compactNode{}, false
		}
		if text[p.pos] == ',' {
			p.pos++
			if !p.skipFlowSpace() || p.pos >= n {
				return compactNode{}, false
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
		return compactNode{}, false
	}

	childStart, childCount := p.commitMembers(base, depth)
	return makeCompactNode(Mapping, start, p.pos, childStart, childCount, false), true
}

func isFlowColonFollow(c byte) bool {
	return c == ' ' || c == '\r' || c == '\n' || c == ',' || c == '}' || c == ']'
}

func (p *fastParser) parseFlowKey() (compactNode, bool, bool) {
	text, n, start := p.text, p.n, p.pos
	if start >= n {
		return compactNode{}, false, false
	}
	switch text[start] {
	case '"':
		node, ok := p.parseDoubleQuoted(p.flowMinCol)
		return node, true, ok
	case '\'':
		node, ok := p.parseSingleQuoted(p.flowMinCol)
		return node, true, ok
	case '*':
		end, ok := scanAnchorName(text, start+1)
		if !ok {
			return compactNode{}, false, false
		}
		p.pos = end
		return makeCompactNode(Alias, start, end, 0, 0, false), false, true
	case '{', '[', '}', ']', ',', '?', '!', '&', '|', '>', '@', '`', '%', '#':
		return compactNode{}, false, false
	case '-', ':':
		if start+1 == n || isFlowColonFollow(text[start+1]) || text[start+1] == '[' || text[start+1] == '{' {
			return compactNode{}, false, false
		}
	}
	i := start
	for i < n {
		f := charClass[text[i]]
		if f&flowKeyMask == 0 {
			i++
			continue
		}
		if f&chColon != 0 {
			if i+1 == n || isFlowColonFollow(text[i+1]) {
				break
			}
			i++
			continue
		}
		if f&chHash != 0 {
			if i > start && text[i-1] == ' ' {
				return compactNode{}, false, false
			}
			i++
			continue
		}
		if f&chBad != 0 && !isBadSlow(text, i) {
			i++
			continue
		}
		return compactNode{}, false, false
	}
	end := i
	for end > start && text[end-1] == ' ' {
		end--
	}
	if end == start {
		return compactNode{}, false, false
	}
	p.pos = i
	return makeCompactNode(Scalar, start, end, 0, 0, false), false, true
}

func (p *fastParser) parseFlowValue(depth int) (compactNode, bool) {
	text, n := p.text, p.n
	if p.pos >= n {
		return compactNode{}, false
	}
	if text[p.pos] == '&' {
		end, ok := scanAnchorName(text, p.pos+1)
		if !ok {
			return compactNode{}, false
		}
		p.pos = end
		if !p.skipFlowSpace() || p.pos >= n {
			return compactNode{}, false
		}
		if text[p.pos] == '&' || text[p.pos] == '!' || text[p.pos] == '*' {
			return compactNode{}, false
		}
	}
	switch text[p.pos] {
	case '{':
		return p.parseFlowMapping(depth + 1)
	case '[':
		return p.parseFlowSequence(depth + 1)
	case '"':
		return p.parseDoubleQuoted(p.flowMinCol)
	case '\'':
		return p.parseSingleQuoted(p.flowMinCol)
	case '*':
		start := p.pos
		end, ok := scanAnchorName(text, start+1)
		if !ok {
			return compactNode{}, false
		}
		p.pos = end
		return makeCompactNode(Alias, start, end, 0, 0, false), true
	case '}', ']', ',', '?', '!', '&', '|', '>', '@', '`', '%', '#':
		return compactNode{}, false
	case '-', ':':
		if p.pos+1 == n || isFlowColonFollow(text[p.pos+1]) || text[p.pos+1] == '[' || text[p.pos+1] == '{' {
			return compactNode{}, false
		}
	}
	start := p.pos
	i := start
	for i < n {
		f := charClass[text[i]]
		if f&flowValMask == 0 {
			i++
			continue
		}
		b := text[i]
		if b == ',' || b == ']' || b == '}' || f&chEOL != 0 {
			break
		}
		if f&chTab != 0 || b == '[' || b == '{' {
			return compactNode{}, false
		}
		if f&chHash != 0 {
			if i > start && text[i-1] == ' ' {
				break
			}
			i++
			continue
		}
		if f&chColon != 0 {
			if i+1 == n || isFlowColonFollow(text[i+1]) {
				return compactNode{}, false
			}
			i++
			continue
		}
		if isBadSlow(text, i) {
			return compactNode{}, false
		}
		i++
	}
	end := i
	for end > start && text[end-1] == ' ' {
		end--
	}
	if end == start {
		return compactNode{}, false
	}
	p.pos = i
	if p.pos < n && (text[p.pos] == '\n' || text[p.pos] == '\r') {
		saved := p.pos
		if !p.skipFlowSpace() {
			return compactNode{}, false
		}
		if p.pos >= n || (text[p.pos] != ',' && text[p.pos] != ']' && text[p.pos] != '}') {
			return compactNode{}, false
		}
		p.pos = saved
	}
	return makeCompactNode(Scalar, start, end, 0, 0, false), true
}

func isBlockContainer(n *compactNode, text string) bool {
	if n.start == n.end {
		return false
	}
	k := n.kind()
	if k == Mapping {
		return text[n.start] != '{'
	}
	if k == Sequence {
		return text[n.start] != '['
	}
	return false
}

func extendRightmostBlock(n *compactNode, arena *viewArena, docEnd int) {
	cur := n
	for isBlockContainer(cur, arena.text) {
		cur.end = uint32(docEnd)
		cnt := cur.childCount()
		if cnt == 0 {
			break
		}
		if cur.kind() == Mapping {
			cur = &arena.members[int(cur.childStart)+cnt-1].value
		} else if cur.kind() == Sequence {
			cur = &arena.nodes[int(cur.childStart)+cnt-1]
		} else {
			break
		}
	}
}

func rootContentEnd(n *compactNode, arena *viewArena) int {
	cur := n
	for {
		cnt := cur.childCount()
		if cnt > 0 {
			if cur.kind() == Mapping {
				m := &arena.members[int(cur.childStart)+cnt-1]
				if m.value.kind() == Empty && m.value.start == 0 && m.value.end == 0 {
					return int(m.key.end)
				}
				cur = &m.value
				continue
			}
			if cur.kind() == Sequence {
				cur = &arena.nodes[int(cur.childStart)+cnt-1]
				continue
			}
		}
		return int(cur.end)
	}
}

func trimTrailingASCIIComments(text string, minEnd, docEnd int, dRaw string) int {
	if !(Document{raw: dRaw, complete: true}).allowsCommentTrim() {
		return docEnd
	}
	for minEnd < docEnd && text[minEnd] == ' ' {
		minEnd++
	}
	if minEnd < docEnd && text[minEnd] == ':' {
		minEnd++
	}
	contentEnd := docEnd
	for {
		i := contentEnd
		for i > minEnd && (text[i-1] == ' ' || text[i-1] == '\r' || text[i-1] == '\n') {
			i--
		}
		if i <= minEnd {
			return contentEnd
		}
		lineStart := strings.LastIndexByte(text[:i], '\n') + 1
		searchFrom := max(lineStart, minEnd)
		hash := -1
		for j := searchFrom; j < i; j++ {
			if text[j] == '#' && (j == lineStart || text[j-1] == ' ') {
				hash = j
				break
			}
		}
		if hash < 0 {
			return contentEnd
		}
		for j := searchFrom; j < hash; j++ {
			if text[j] != ' ' {
				return contentEnd
			}
		}
		if !isPrintableASCIIComment(text, hash, i) {
			return contentEnd
		}
		contentEnd = hash
	}
}
