package source

import (
	"strings"
	"testing"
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
