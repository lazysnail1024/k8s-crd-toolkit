// Package source provides immutable UTF-8 text snapshots and UTF-16 coordinates.
package source

import (
	"fmt"
	"math"
	"math/bits"
	"strings"
	"unicode/utf8"
)

type (
	URI      string
	Revision uint64
	Span     struct{ Start, End int }
	Position struct{ Line, UTF16Column uint32 }
	Change   struct {
		Range Span
		Text  string
	}
	Snapshot struct {
		uri      URI
		revision Revision
		text     string
		starts   []uint32
		starts64 []int
		ascii    bool
	}
)

var emptyStarts = []uint32{0}

func New(uri URI, revision Revision, text string) (Snapshot, error) {
	if len(text) == 0 {
		return Snapshot{uri: uri, revision: revision}, nil
	}
	if len(text) <= math.MaxInt32 {
		nlCount := strings.Count(text, "\n")
		starts := make([]uint32, nlCount+1)
		starts[0] = 0
		k := 1
		var nonASCII uint64
		i, n := 0, len(text)
		for ; i+8 <= n; i += 8 {
			b := text[i : i+8]
			_ = b[7]
			w := uint64(b[0]) | uint64(b[1])<<8 | uint64(b[2])<<16 | uint64(b[3])<<24 |
				uint64(b[4])<<32 | uint64(b[5])<<40 | uint64(b[6])<<48 | uint64(b[7])<<56
			nonASCII |= w
			x := w ^ 0x0a0a0a0a0a0a0a0a
			y := (x & 0x7f7f7f7f7f7f7f7f) + 0x7f7f7f7f7f7f7f7f
			m := ^(y | x | 0x7f7f7f7f7f7f7f7f)
			for m != 0 {
				off := bits.TrailingZeros64(m) >> 3
				starts[k] = uint32(i + off + 1)
				k++
				m &= m - 1
			}
		}
		for ; i < n; i++ {
			b := text[i]
			nonASCII |= uint64(b)
			if b == '\n' {
				starts[k] = uint32(i + 1)
				k++
			}
		}
		isASCII := nonASCII&0x8080808080808080 == 0
		if !isASCII && !utf8.ValidString(text) {
			return Snapshot{}, fmt.Errorf("source: text is not valid UTF-8")
		}
		return Snapshot{uri: uri, revision: revision, text: text, starts: starts, ascii: isASCII}, nil
	}
	if !utf8.ValidString(text) {
		return Snapshot{}, fmt.Errorf("source: text is not valid UTF-8")
	}
	starts64 := make([]int, 0, strings.Count(text, "\n")+1)
	starts64 = append(starts64, 0)
	for start := 0; ; {
		nl := strings.IndexByte(text[start:], '\n')
		if nl < 0 {
			break
		}
		start += nl + 1
		starts64 = append(starts64, start)
	}
	return Snapshot{uri: uri, revision: revision, text: text, starts64: starts64}, nil
}
func (s Snapshot) URI() URI           { return s.uri }
func (s Snapshot) Revision() Revision { return s.revision }
func (s Snapshot) Text() string       { return s.text }
func (s Snapshot) boundary(offset int) bool {
	if offset < 0 || offset > len(s.text) {
		return false
	}
	if s.ascii || offset == len(s.text) {
		return true
	}
	return utf8.RuneStart(s.text[offset])
}
func (s Snapshot) lineCount() int {
	if len(s.starts64) != 0 {
		return len(s.starts64)
	}
	if len(s.starts) != 0 {
		return len(s.starts)
	}
	return len(emptyStarts)
}
func (s Snapshot) lineBounds(i int) (int, int) {
	var start, next int
	if len(s.starts64) != 0 {
		start = s.starts64[i]
		if i+1 < len(s.starts64) {
			next = s.starts64[i+1]
		} else {
			return start, len(s.text)
		}
	} else {
		starts := s.starts
		if len(starts) == 0 {
			starts = emptyStarts
		}
		start = int(starts[i])
		if i+1 < len(starts) {
			next = int(starts[i+1])
		} else {
			return start, len(s.text)
		}
	}
	end := next - 1
	if end > start && s.text[end-1] == '\r' {
		end--
	}
	return start, end
}
func (s Snapshot) findLine(offset int) int {
	if len(s.starts64) != 0 {
		lo, hi := 0, len(s.starts64)
		for lo < hi {
			mid := int(uint(lo+hi) >> 1)
			if s.starts64[mid] <= offset {
				lo = mid + 1
			} else {
				hi = mid
			}
		}
		return lo - 1
	}
	starts := s.starts
	if len(starts) == 0 {
		return 0
	}
	off32 := uint32(offset)
	lo, hi := 0, len(starts)
	for lo < hi {
		mid := int(uint(lo+hi) >> 1)
		if starts[mid] <= off32 {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	return lo - 1
}
func (s Snapshot) Position(offset int) (Position, error) {
	if !s.boundary(offset) {
		return Position{}, fmt.Errorf("source: invalid byte offset %d", offset)
	}
	i := s.findLine(offset)
	start, end := s.lineBounds(i)
	if offset > end {
		return Position{}, fmt.Errorf("source: byte offset %d is inside CRLF", offset)
	}
	if s.ascii {
		col := uint64(offset - start)
		if uint64(i) > uint64(^uint32(0)) || col > uint64(^uint32(0)) {
			return Position{}, fmt.Errorf("source: coordinate exceeds uint32 range")
		}
		return Position{uint32(i), uint32(col)}, nil
	}
	col := uint64(0)
	for _, r := range s.text[start:offset] {
		if col++; r > 0xffff {
			col++
		}
	}
	if uint64(i) > uint64(^uint32(0)) || col > uint64(^uint32(0)) {
		return Position{}, fmt.Errorf("source: coordinate exceeds uint32 range")
	}
	return Position{uint32(i), uint32(col)}, nil
}
func (s Snapshot) Offset(p Position) (int, error) {
	if uint64(p.Line) >= uint64(s.lineCount()) {
		return 0, fmt.Errorf("source: line %d is out of range", p.Line)
	}
	start, end := s.lineBounds(int(p.Line))
	if s.ascii {
		if uint64(p.UTF16Column) > uint64(end-start) {
			return 0, fmt.Errorf("source: column %d is out of range", p.UTF16Column)
		}
		return start + int(p.UTF16Column), nil
	}
	col, want := uint64(0), uint64(p.UTF16Column)
	for i, r := range s.text[start:end] {
		if col == want {
			return start + i, nil
		}
		if col++; r > 0xffff {
			col++
		}
		if col > want {
			return 0, fmt.Errorf("source: column %d is inside a surrogate pair", p.UTF16Column)
		}
	}
	if col == want {
		return end, nil
	}
	return 0, fmt.Errorf("source: column %d is out of range", p.UTF16Column)
}
func (s Snapshot) Slice(span Span) (string, error) {
	if span.Start > span.End || !s.boundary(span.Start) || !s.boundary(span.End) {
		return "", fmt.Errorf("source: invalid byte span [%d,%d)", span.Start, span.End)
	}
	return s.text[span.Start:span.End], nil
}
func (s Snapshot) Apply(next Revision, changes []Change) (Snapshot, error) {
	if next <= s.revision {
		return Snapshot{}, fmt.Errorf("source: next revision must increase")
	}
	if len(changes) == 0 {
		return Snapshot{uri: s.uri, revision: next, text: s.text, starts: s.starts, starts64: s.starts64, ascii: s.ascii}, nil
	}
	text := s.text
	for i, ch := range changes {
		if _, err := (Snapshot{text: text}).Slice(ch.Range); err != nil {
			return Snapshot{}, fmt.Errorf("source: change %d: %w", i, err)
		}
		if !utf8.ValidString(ch.Text) {
			return Snapshot{}, fmt.Errorf("source: change %d is not valid UTF-8", i)
		}
		var b strings.Builder
		b.Grow(len(text) - (ch.Range.End - ch.Range.Start) + len(ch.Text))
		b.WriteString(text[:ch.Range.Start])
		b.WriteString(ch.Text)
		b.WriteString(text[ch.Range.End:])
		text = b.String()
	}
	return New(s.uri, next, text)
}
