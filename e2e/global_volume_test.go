//go:build e2e

package e2e

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestCLI_GlobalVolume creates a global volume, round-trips a multipart file
// and a nested folder, checks a rerun skips everything, lists and deletes
// nested paths, and deletes the volume. It needs global volume file access on
// the account, and only runs with RUNPOD_E2E_VOLUMES=1.
func TestCLI_GlobalVolume(t *testing.T) {
	if os.Getenv("RUNPOD_E2E_VOLUMES") != "1" {
		t.Skip("set RUNPOD_E2E_VOLUMES=1 to run")
	}
	var volume struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	runJSON(t, &volume, "global-volume", "create", "--name", "e2e-global")
	if volume.ID == "" {
		t.Fatal("create returned no id")
	}
	t.Cleanup(func() {
		if _, stderr, err := runCLI("global-volume", "delete", volume.ID); err != nil {
			t.Errorf("delete volume %s: %v\n%s", volume.ID, err, stderr)
		}
	})
	runJSON(t, &volume, "global-volume", "update", volume.ID, "--name", "e2e-global-renamed")
	if volume.Name != "e2e-global-renamed" {
		t.Fatalf("rename: got name %q", volume.Name)
	}

	src := t.TempDir()
	writeRandom(t, filepath.Join(src, "big.bin"), 150<<20) // over one 64 mib part
	writeRandom(t, filepath.Join(src, "sub", "small.txt"), 1<<10)

	var sum transferSummary
	runJSON(t, &sum, "global-volume", "upload", volume.ID, src, "data")
	dst := filepath.Join(t.TempDir(), "data")
	runJSON(t, &sum, "global-volume", "download", volume.ID, "data/", dst)
	for _, rel := range []string{"big.bin", filepath.Join("sub", "small.txt")} {
		if digest(t, filepath.Join(src, rel)) != digest(t, filepath.Join(dst, rel)) {
			t.Fatalf("%s differs after the round trip", rel)
		}
	}
	runJSON(t, &sum, "global-volume", "upload", volume.ID, src, "data")
	if sum.FilesTransferred != 0 || sum.FilesSkipped != 2 {
		t.Fatalf("a rerun should skip both files, got %+v", sum)
	}

	if got := listPaths(t, volume.ID, "data"); !slices.Equal(got, []string{"data/big.bin", "data/sub/"}) {
		t.Fatalf("ls data = %v", got)
	}
	if got := listPaths(t, volume.ID, "data", "--recursive"); !slices.Equal(got, []string{"data/big.bin", "data/sub/small.txt"}) {
		t.Fatalf("ls data --recursive = %v", got)
	}
	var removed struct {
		DeletedCount int `json:"deletedCount"`
	}
	runJSON(t, &removed, "global-volume", "rm", volume.ID, "data/sub/small.txt")
	if removed.DeletedCount != 1 {
		t.Fatalf("rm one file deleted %d", removed.DeletedCount)
	}
	runJSON(t, &removed, "global-volume", "rm", volume.ID, "data", "--recursive")
	if got := listPaths(t, volume.ID, "data", "--recursive"); len(got) != 0 {
		t.Fatalf("data still lists %v after rm --recursive", got)
	}
}

func listPaths(t *testing.T, volumeID string, args ...string) []string {
	t.Helper()
	var files []struct {
		Path string `json:"path"`
	}
	runJSON(t, &files, append([]string{"global-volume", "ls", volumeID}, args...)...)
	paths := make([]string, 0, len(files))
	for _, f := range files {
		paths = append(paths, f.Path)
	}
	return paths
}

// runJSON runs the cli and decodes its stdout into v.
func runJSON(t *testing.T, v any, args ...string) {
	t.Helper()
	out, stderr, err := runCLI(args...)
	if err != nil {
		t.Fatalf("%s: %v\n%s", strings.Join(args, " "), err, stderr)
	}
	if err := json.Unmarshal([]byte(out), v); err != nil {
		t.Fatalf("%s: unexpected output %q", strings.Join(args, " "), out)
	}
}
