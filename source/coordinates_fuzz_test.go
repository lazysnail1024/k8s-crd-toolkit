package source_test

import (
	"strings"
	"testing"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/lazysnail1024/k8s-crd-toolkit/source"
)

func FuzzCoordinates(f *testing.F) {
	for _, s := range []string{"", "a\r\nb", "\ufeff\u4e2d\U0001f600\n", "\xff"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, text string) {
		if len(text) > 4096 {
			t.Skip()
		}
		s, err := source.New("file:///fuzz", 1, text)
		if !utf8.ValidString(text) {
			if err == nil {
				t.Fatal("invalid UTF-8 accepted")
			}
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		for off := 0; off <= len(text); off++ {
			valid := utf8.ValidString(text[:off]) && !(off > 0 && off < len(text) && text[off-1] == '\r' && text[off] == '\n')
			p, e := s.Position(off)
			if !valid {
				if e == nil {
					t.Fatalf("invalid boundary %d accepted", off)
				}
				continue
			}
			lines := strings.Split(text[:off], "\n")
			want := source.Position{Line: uint32(len(lines) - 1), UTF16Column: uint32(len(utf16.Encode([]rune(lines[len(lines)-1]))))}
			if e != nil || p != want {
				t.Fatalf("position %d: got %v err=%v want %v", off, p, e, want)
			}
			if got, e := s.Offset(p); e != nil || got != off {
				t.Fatalf("round trip %d -> %v -> %d: %v", off, p, got, e)
			}
		}
	})
}
