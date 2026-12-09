//go:build e2e

package e2e

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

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
