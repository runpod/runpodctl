package namefold

import (
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

func TestKey(t *testing.T) {
	tests := []struct {
		description string
		a, b        string
		expected    bool // whether Key(a) == Key(b)
	}{
		{description: "ascii case variants collide", a: "Model.bin", b: "model.bin", expected: true},
		{description: "long s folds to s", a: "d/\u017f", b: "d/s", expected: true},
		{description: "final sigma folds to sigma", a: "\u03c2", b: "\u03c3", expected: true},
		{description: "nfc and nfd spellings collide", a: "\u00e9", b: "e\u0301", expected: true},
		{description: "sharp s over-approximates to ss", a: "\u00df", b: "ss", expected: true},
		{description: "kelvin sign folds to k", a: "\u212a", b: "k", expected: true},
		{description: "fold expanding into marks out of canonical order", a: "\u1e97\u031b", b: "T\u031b\u0308", expected: true},
		{description: "same marks in either input order", a: "t\u0308\u031b", b: "t\u031b\u0308", expected: true},
		{description: "cherokee case pair", a: "\u13a0", b: "\uab70", expected: true},
		{description: "cherokee case pair outside the ab70 block", a: "\u13f0", b: "\u13f8", expected: true},
		{description: "ypogegrammeni folds to iota", a: "\u0345", b: "\u03b9", expected: true},
		{description: "empty name is its own key", a: "", b: "", expected: true},
		{description: "invalid utf-8 is its own key", a: "a\xffb", b: "a\xffb", expected: true},
		{description: "distinct letters stay distinct", a: "a", b: "b", expected: false},
		{description: "dotless i is not i", a: "\u0131", b: "i", expected: false},
		{description: "accent is not dropped", a: "\u00e9", b: "e", expected: false},
		{description: "different marks stay distinct", a: "t\u0308", b: "t\u031b", expected: false},
		{description: "distinct cherokee letters stay distinct", a: "\u13a0", b: "\u13a1", expected: false},
		{description: "ypogegrammeni is reordered as a mark, not matched as a letter", a: "\u0345\u0353", b: "\u0399\u0353", expected: false},
		{description: "distinct invalid bytes stay distinct", a: "a\xffb", b: "a\xfeb", expected: false},
		{description: "path separator position matters", a: "a/bc", b: "ab/c", expected: false},
	}
	for _, tt := range tests {
		t.Run(tt.description, func(t *testing.T) {
			if got := Key(tt.a) == Key(tt.b); got != tt.expected {
				t.Errorf("Key(%+q) == Key(%+q): got %v, expected %v (%+q vs %+q)", tt.a, tt.b, got, tt.expected, Key(tt.a), Key(tt.b))
			}
		})
	}
}

// FuzzKey checks that a name's aliases share its key: its NFC and NFD
// spellings, and its case variants (caseAlias). The ascii fast path must agree
// with the unicode one.
func FuzzKey(f *testing.F) {
	for _, s := range []string{"a", "Readme.md", "d/\u017f", "\u00e9", "e\u0301", "\u00df", "\u0131", "\u212a", "\u00c5/x", "\u1e97\u031b", "\u13a0\uab70", "\u0345\u0353"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if !utf8.ValidString(s) {
			return
		}
		key := Key(s)
		if isASCII(s) && key != unicodeKey(s) {
			t.Fatalf("Key(%+q) = %+q, but the unicode path gives %+q", s, key, unicodeKey(s))
		}
		for _, alias := range []string{norm.NFC.String(s), norm.NFD.String(s), strings.Map(caseAlias, s)} {
			if got := Key(alias); got != key {
				t.Fatalf("Key(%+q) = %+q, but its alias %+q has key %+q", s, key, alias, got)
			}
		}
	})
}

// caseAlias swaps r for the next rune in its case orbit. U+0345 is left alone:
// it is a combining mark that NFD reorders, while the rest of its orbit (ι, Ι)
// are letters, so swapping it changes the name, not just its case.
func caseAlias(r rune) rune {
	if f := unicode.SimpleFold(r); r != '\u0345' && f != '\u0345' {
		return f
	}
	return r
}

func BenchmarkKey(b *testing.B) {
	for _, bm := range []struct{ description, name string }{
		{description: "ascii", name: "models/checkpoints/Model-00001-of-00004.safetensors"},
		{description: "non-ascii", name: "donn\u00e9es/R\u00e9sum\u00e9/\u13a0\uab70_\u1e97\u031b_\u017f.txt"},
	} {
		b.Run(bm.description, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				Key(bm.name)
			}
		})
	}
}
