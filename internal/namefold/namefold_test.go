package namefold

import "testing"

func TestKey(t *testing.T) {
	tests := []struct {
		description string
		a, b        string
		expected    bool // whether Key(a) == Key(b)
	}{
		{description: "ascii case variants collide", a: "Model.bin", b: "model.bin", expected: true},
		{description: "long s folds to s", a: "d/ſ", b: "d/s", expected: true},
		{description: "final sigma folds to sigma", a: "ς", b: "σ", expected: true},
		{description: "nfc and nfd spellings collide", a: "é", b: "é", expected: true},
		{description: "sharp s over-approximates to ss", a: "ß", b: "ss", expected: true},
		{description: "kelvin sign folds to k", a: "K", b: "k", expected: true},
		{description: "fold expanding into marks out of canonical order", a: "ẗ̛", b: "T̛̈", expected: true},
		{description: "same marks in either input order", a: "ẗ̛", b: "ẗ̛", expected: true},
		{description: "empty name is its own key", a: "", b: "", expected: true},
		{description: "distinct letters stay distinct", a: "a", b: "b", expected: false},
		{description: "dotless i is not i", a: "ı", b: "i", expected: false},
		{description: "accent is not dropped", a: "é", b: "e", expected: false},
		{description: "different marks stay distinct", a: "ẗ", b: "t̛", expected: false},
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
