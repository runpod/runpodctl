package transfer

import (
	"encoding/binary"
	"math"
	"math/big"
	"os"
	"path"
	"path/filepath"
	"testing"

	"github.com/schollz/croc/v9/src/models"
)

// FuzzValidateManifest declares two files, either of which may be a symlink,
// into an empty destination. Whatever validateManifest accepts is then created
// through the root exactly as declared, and nothing may resolve outside it:
// os.Root creates an escaping link without complaint, so this is the property
// the validator alone provides.
func FuzzValidateManifest(f *testing.F) {
	for _, seed := range [][6]string{
		{"", "a", "", "sub", "b", ""},
		{"", "esc", "../outside", "", "b", ""},
		{"d", "link", "../x", "", "x", ""},
		{"d", "ſ", "..", "d/s", "pwn", "../.."},
		{"", "sub", "dir", "sub", "esc", "../.."},
		{"", "pwn", "sub/esc", "", "sub", "."},
		{"./a/../b", "c", "", "/abs", "d", ""},
		{"", "abs", "/etc", "", "x", "a\\..\\.."},
	} {
		f.Add(seed[0], seed[1], seed[2], seed[3], seed[4], seed[5])
	}
	f.Fuzz(func(t *testing.T, folderA, nameA, linkA, folderB, nameB, linkB string) {
		dest := t.TempDir()
		root, err := os.OpenRoot(dest)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if closeErr := root.Close(); closeErr != nil {
				t.Error(closeErr)
			}
		})

		info := SenderInfo{FilesToTransfer: []FileInfo{
			{FolderRemote: folderA, Name: nameA, Symlink: linkA},
			{FolderRemote: folderB, Name: nameB, Symlink: linkB},
		}}
		paths, _, err := validateManifest(root, info)
		if err != nil {
			return
		}
		for i, rel := range paths {
			if !filepath.IsLocal(filepath.FromSlash(rel)) {
				t.Fatalf("file %d accepted at %q", i, rel)
			}
			// creation may fail (e.g. a name declared twice); the escape check
			// below is the property, so failures are only logged
			if parent := path.Dir(rel); parent != "." {
				if err := root.MkdirAll(parent, 0o700); err != nil {
					t.Logf("mkdir %q: %v", parent, err)
				}
			}
			if err := createDeclared(root, rel, info.FilesToTransfer[i].Symlink); err != nil {
				t.Logf("create %q: %v", rel, err)
			}
		}
		for i, rel := range paths {
			if _, err := root.Stat(rel); escapesRoot(err) {
				t.Fatalf("file %d at %q resolves outside the destination (manifest %+v)", i, rel, info.FilesToTransfer)
			}
		}
	})
}

// FuzzValidateChunkRanges decodes the peer's resume request from raw bytes and
// checks that anything accepted is well-formed and names no more chunks than
// the file has, summed without overflow.
func FuzzValidateChunkRanges(f *testing.F) {
	const chunk = models.TCP_BUFFER_SIZE / 2
	for _, ranges := range [][]int64{
		{},
		{chunk, 0, 1},
		{chunk, 0, 3},
		{chunk, 0, 1, chunk * 2, 1},
		{chunk, 0},
		{0, 0, 1},
		{chunk, 0, 1 << 40},
		{chunk, 0, 1, chunk, math.MaxInt64},
	} {
		f.Add(encodeInt64s(f, ranges), int64(3*chunk))
	}
	f.Fuzz(func(t *testing.T, data []byte, size int64) {
		ranges := decodeInt64s(t, data)
		if validateChunkRanges(ranges, size) != nil || len(ranges) == 0 {
			return
		}
		if len(ranges)%2 != 1 || ranges[0] <= 0 {
			t.Fatalf("accepted malformed ranges %v", ranges)
		}
		total := new(big.Int)
		for i := 1; i < len(ranges); i += 2 {
			if ranges[i] < 0 || ranges[i+1] < 0 {
				t.Fatalf("accepted negative values in %v", ranges)
			}
			total.Add(total, big.NewInt(ranges[i+1]))
		}
		limit := min(fileChunks(size), maxResumeChunks)
		if total.Cmp(big.NewInt(limit)) > 0 {
			t.Fatalf("accepted %v chunks of a file with %d (size %d): %v", total, limit, size, ranges)
		}
	})
}

// createDeclared makes rel as declared: a symlink to target, or an empty file.
func createDeclared(root *os.Root, rel, target string) error {
	if target != "" {
		return root.Symlink(target, rel)
	}
	file, err := root.Create(rel)
	if err != nil {
		return err
	}
	return file.Close()
}

func encodeInt64s(tb testing.TB, values []int64) []byte {
	tb.Helper()
	out, err := binary.Append(nil, binary.LittleEndian, values)
	if err != nil {
		tb.Fatal(err)
	}
	return out
}

// decodeInt64s reads whole little-endian int64s, ignoring a trailing partial one.
func decodeInt64s(tb testing.TB, data []byte) []int64 {
	tb.Helper()
	values := make([]int64, len(data)/8)
	if _, err := binary.Decode(data, binary.LittleEndian, values); err != nil {
		tb.Fatal(err)
	}
	return values
}
