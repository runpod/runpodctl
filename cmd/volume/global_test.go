package volume

import (
	"slices"
	"testing"
)

func TestGlobalVolumeCmd_Structure(t *testing.T) {
	if GlobalCmd.Use != "global-volume" || !slices.Contains(GlobalCmd.Aliases, "gv") {
		t.Fatalf("expected global-volume with alias gv, got %s %v", GlobalCmd.Use, GlobalCmd.Aliases)
	}
	uses := make([]string, 0, len(GlobalCmd.Commands()))
	for _, c := range GlobalCmd.Commands() {
		uses = append(uses, c.Use)
	}
	for _, want := range []string{
		"list", "get <volume-id>", "create", "update <volume-id>", "delete <volume-id>",
	} {
		if !slices.Contains(uses, want) {
			t.Errorf("expected subcommand %q, got %v", want, uses)
		}
	}
}

func TestGlobalVolumeFlags(t *testing.T) {
	for _, c := range []struct {
		name    string
		flags   []string
		without []string
	}{
		{"create", []string{"name"}, nil},
		{"update", []string{"name"}, nil},
	} {
		cmd, _, err := GlobalCmd.Find([]string{c.name})
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range c.flags {
			if cmd.Flags().Lookup(name) == nil {
				t.Errorf("%s: expected --%s", c.name, name)
			}
		}
		for _, name := range c.without {
			if cmd.Flags().Lookup(name) != nil {
				t.Errorf("%s: unexpected --%s", c.name, name)
			}
		}
	}
}
