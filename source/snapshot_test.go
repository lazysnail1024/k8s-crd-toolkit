package source

import (
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestSWARNewlineAdjacentBytes(t *testing.T) {
	// Verify every ASCII byte (including 0x0b, which triggers borrow false
	// positives in naive SWAR zero-byte checks) adjacent to '\n' at every
	// offset within an 8-byte word.
	for align := range 8 {
		prefix := strings.Repeat("a", align)
		for b := range 128 {
			text := prefix + "\n" + string(byte(b)) + "01234567"
			snap, err := New("file:///swar.yaml", 1, text)
			if err != nil {
				t.Fatalf("align=%d byte=0x%02x: New failed: %v", align, b, err)
			}
			wantLines := strings.Count(text, "\n") + 1
			if len(snap.starts) != wantLines {
				t.Fatalf("align=%d byte=0x%02x: starts=%d want=%d", align, b, len(snap.starts), wantLines)
			}
			for off := range len(text) + 1 {
				p, err := snap.Position(off)
				if err != nil {
					t.Fatalf("align=%d byte=0x%02x off=%d: Position: %v", align, b, off, err)
				}
				back, err := snap.Offset(p)
				if err != nil || back != off {
					t.Fatalf("align=%d byte=0x%02x off=%d: Offset(%v)=(%d,%v)", align, b, off, p, back, err)
				}
			}
		}
	}
}

func scalarLineStarts(text string) ([]uint32, bool) {
	if len(text) == 0 {
		return nil, false
	}
	starts := []uint32{0}
	isASCII := true
	for i := range len(text) {
		if text[i] >= 0x80 {
			isASCII = false
		}
		if text[i] == '\n' {
			starts = append(starts, uint32(i+1))
		}
	}
	return starts, isASCII
}

func scalarPosition(text string, starts []uint32, offset int) (Position, bool) {
	if offset < 0 || offset > len(text) {
		return Position{}, false
	}
	if offset < len(text) && !utf8.RuneStart(text[offset]) {
		return Position{}, false
	}
	if len(text) == 0 {
		return Position{0, 0}, true
	}
	line := 0
	for i := 1; i < len(starts); i++ {
		if int(starts[i]) <= offset {
			line = i
		} else {
			break
		}
	}
	start := int(starts[line])
	end := len(text)
	if line+1 < len(starts) {
		end = int(starts[line+1]) - 1
		if end > start && text[end-1] == '\r' {
			end--
		}
	}
	if offset > end {
		return Position{}, false
	}
	var col uint32
	for _, r := range text[start:offset] {
		col++
		if r > 0xffff {
			col++
		}
	}
	return Position{Line: uint32(line), UTF16Column: col}, true
}

func TestDifferentialSWARvsScalarAndCoordBijection(t *testing.T) {
	rng := rand.New(rand.NewPCG(2026, 7001))
	alphabet := []string{
		"a", "z", "0", " ", "\t", "\n", "\r", "\r\n", "\x0b",
		"\u00e9", "\u4e2d", "\U0001f600",
	}
	cases := []string{
		"", "\n", "\r\n", "\r", "\n\n\n",
		"0123456\n", "01234567\n", "012345678\n",
		"a\r\nb\r\n\U0001f600\u4e2d\n",
		strings.Repeat("x", 15) + "\u00e9" + strings.Repeat("y", 16),
	}
	for range 200 {
		n := rng.IntN(48)
		var sb strings.Builder
		for range n {
			sb.WriteString(alphabet[rng.IntN(len(alphabet))])
		}
		cases = append(cases, sb.String())
	}

	for ci, text := range cases {
		snap, err := New("file:///diff.yaml", 1, text)
		if err != nil {
			t.Fatalf("case %d: New failed: %v", ci, err)
		}
		wantStarts, wantASCII := scalarLineStarts(text)
		if !slices.Equal(snap.starts, wantStarts) {
			t.Fatalf("case %d (%q): SWAR starts=%v != scalar starts=%v", ci, text, snap.starts, wantStarts)
		}
		if snap.ascii != wantASCII {
			t.Fatalf("case %d (%q): SWAR ascii=%v != scalar ascii=%v", ci, text, snap.ascii, wantASCII)
		}
		// Check every byte offset including out-of-bounds (-1, len+1).
		for off := -1; off <= len(text)+1; off++ {
			gotPos, gotErr := snap.Position(off)
			wantPos, wantOK := scalarPosition(text, wantStarts, off)
			if (gotErr == nil) != wantOK {
				t.Fatalf("case %d off=%d: Position err=%v wantOK=%v", ci, off, gotErr, wantOK)
			}
			if wantOK {
				if gotPos != wantPos {
					t.Fatalf("case %d off=%d: Position=%v want=%v", ci, off, gotPos, wantPos)
				}
				back, berr := snap.Offset(gotPos)
				if berr != nil || back != off {
					t.Fatalf("case %d off=%d: Offset(%v)=(%d,%v) want (%d,nil)", ci, off, gotPos, back, berr, off)
				}
			}
		}
		// Check surrogate-pair interior rejection & out-of-range lines/columns.
		if _, err := snap.Offset(Position{Line: uint32(snap.lineCount()), UTF16Column: 0}); err == nil {
			t.Fatalf("case %d: expected out-of-range line error", ci)
		}
		for li := range snap.lineCount() {
			st, en := snap.lineBounds(li)
			var col uint32
			for _, r := range text[st:en] {
				if r > 0xffff {
					if _, err := snap.Offset(Position{Line: uint32(li), UTF16Column: col + 1}); err == nil {
						t.Fatalf("case %d line=%d col=%d: expected surrogate interior error", ci, li, col+1)
					}
					col += 2
				} else {
					col++
				}
			}
			if _, err := snap.Offset(Position{Line: uint32(li), UTF16Column: col + 1}); err == nil {
				t.Fatalf("case %d line=%d col=%d: expected out-of-range col error", ci, li, col+1)
			}
		}
		// Verify sequential Apply parity and atomic rejection on invalid UTF-8 / bad rev.
		if _, err := snap.Apply(1, []Change{{Range: Span{0, 0}, Text: "x"}}); err == nil {
			t.Fatalf("case %d: expected non-increasing revision rejection", ci)
		}
		if _, err := snap.Apply(2, []Change{{Range: Span{0, 0}, Text: string([]byte{0xff})}}); err == nil {
			t.Fatalf("case %d: expected invalid UTF-8 change rejection", ci)
		}
		applied, err := snap.Apply(2, []Change{
			{Range: Span{0, 0}, Text: "P\n"},
			{Range: Span{len(text) + 2, len(text) + 2}, Text: "\nS"},
		})
		if err != nil {
			t.Fatalf("case %d: Apply failed: %v", ci, err)
		}
		if applied.Text() != "P\n"+text+"\nS" || applied.Revision() != 2 {
			t.Fatalf("case %d: Apply text/rev mismatch", ci)
		}
	}
}
