// Package source provides immutable UTF-8 text snapshots and UTF-16 coordinates.
package source

import (
	"fmt"
	"sort"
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
	line     struct{ start, end int }
	Snapshot struct {
		uri      URI
		revision Revision
		text     string
		lines    []line
	}
)

var emptyLines = []line{{}}

func New(uri URI, revision Revision, text string) (Snapshot, error) {
	if !utf8.ValidString(text) {
		return Snapshot{}, fmt.Errorf("source: text is not valid UTF-8")
	}
	s := Snapshot{uri: uri, revision: revision, text: text}
	if len(text) == 0 {
		return s, nil
	}
	s.lines = make([]line, 0, strings.Count(text, "\n")+1)
	for start := 0; ; {
		nl := strings.IndexByte(text[start:], '\n')
		if nl < 0 {
			s.lines = append(s.lines, line{start, len(text)})
			return s, nil
		}
		i, end := start+nl, start+nl
		if i > start && text[i-1] == '\r' {
			end--
		}
		s.lines, start = append(s.lines, line{start, end}), i+1
	}
}
func (s Snapshot) URI() URI           { return s.uri }
func (s Snapshot) Revision() Revision { return s.revision }
func (s Snapshot) Text() string       { return s.text }
func (s Snapshot) lineIndex() []line {
	if len(s.lines) == 0 {
		return emptyLines
	}
	return s.lines
}
func (s Snapshot) boundary(offset int) bool {
	return offset >= 0 && offset <= len(s.text) && (offset == len(s.text) || utf8.RuneStart(s.text[offset]))
}
func (s Snapshot) Position(offset int) (Position, error) {
	if !s.boundary(offset) {
		return Position{}, fmt.Errorf("source: invalid byte offset %d", offset)
	}
	lines := s.lineIndex()
	i := sort.Search(len(lines), func(i int) bool { return lines[i].start > offset }) - 1
	if offset > lines[i].end {
		return Position{}, fmt.Errorf("source: byte offset %d is inside CRLF", offset)
	}
	col := uint64(0)
	for _, r := range s.text[lines[i].start:offset] {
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
	lines := s.lineIndex()
	if uint64(p.Line) >= uint64(len(lines)) {
		return 0, fmt.Errorf("source: line %d is out of range", p.Line)
	}
	l, col, want := lines[p.Line], uint64(0), uint64(p.UTF16Column)
	for i, r := range s.text[l.start:l.end] {
		if col == want {
			return l.start + i, nil
		}
		if col++; r > 0xffff {
			col++
		}
		if col > want {
			return 0, fmt.Errorf("source: column %d is inside a surrogate pair", p.UTF16Column)
		}
	}
	if col == want {
		return l.end, nil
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
	text := s.text
	for i, ch := range changes {
		if _, err := (Snapshot{text: text}).Slice(ch.Range); err != nil {
			return Snapshot{}, fmt.Errorf("source: change %d: %w", i, err)
		}
		if !utf8.ValidString(ch.Text) {
			return Snapshot{}, fmt.Errorf("source: change %d is not valid UTF-8", i)
		}
		text = text[:ch.Range.Start] + ch.Text + text[ch.Range.End:]
	}
	return New(s.uri, next, text)
}
