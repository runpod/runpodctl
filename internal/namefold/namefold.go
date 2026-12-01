// Package namefold holds the rule for when two file names may be one file on
// disk. Both receive (cmd/transfer) and network volume downloads
// (internal/nvtransfer) refuse writes that would collide under it, so it lives
// in one place.
package namefold

import (
	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

// Key is the index key under which two spellings that a filesystem may treat
// as one name collide. It is unicode's canonical caseless match (D145),
// NFD(fold(NFD(name))). The inner NFD comes first because folding does not
// normalize, and APFS compares names normalization-insensitively, so
// "é" and "é" are one file there. Then full unicode case folding;
// strings.ToLower is not enough: it leaves ſ (U+017F) and ς (U+03C2) as they
// are, while a case-insensitive filesystem reads them as s and σ.
//
// The outer NFD is needed because folding can expand a character into marks
// out of canonical order: ẗ (U+1E97) folds to t+U+0308, so ẗ+horn folds to
// t+diaeresis+horn while its alias T+horn+diaeresis folds to t+horn+diaeresis.
// Without it those keys differ (found by FuzzFoldKey).
//
// The key over-approximates on purpose: full folding maps ß to ss, and a
// case-insensitive filesystem that keeps normalization forms apart (NTFS) is
// still treated as normalizing. Both only ever refuse.
func Key(name string) string {
	// a Caser is stateful and must not be shared between goroutines
	return norm.NFD.String(cases.Fold().String(norm.NFD.String(name)))
}
