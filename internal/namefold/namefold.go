// Package namefold holds the rule for when two file names may be one file on
// disk. Both receive (cmd/transfer) and network volume downloads
// (internal/nvtransfer) refuse writes that would collide under it, so it lives
// in one place.
package namefold

import (
	"strings"
	"unicode/utf8"

	"golang.org/x/text/cases"
	"golang.org/x/text/language"
	"golang.org/x/text/unicode/norm"
)

// Key is the index key under which spellings a filesystem may treat as one
// name collide: unicode's canonical caseless match (D145), NFD(fold(NFD(s))).
// APFS ignores normalization, and full folding catches ſ and ς, which
// strings.ToLower leaves alone. The outer NFD is needed because folding can
// emit marks out of order (ẗ folds to t+U+0308). Lowering first works around
// x/text folding uppercase Cherokee to lowercase, the reverse of unicode.
//
// The key over-approximates on purpose (ß matches ss, NTFS is treated as
// normalizing): that only ever refuses.
func Key(name string) string {
	if isASCII(name) {
		return strings.ToLower(name) // what unicodeKey yields for ascii, far cheaper
	}
	return unicodeKey(name)
}

func unicodeKey(name string) string {
	// casers are stateful and must not be shared between goroutines
	lower := cases.Lower(language.Und).String(norm.NFD.String(name))
	return norm.NFD.String(cases.Fold().String(lower))
}

func isASCII(s string) bool {
	for i := range len(s) {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}
