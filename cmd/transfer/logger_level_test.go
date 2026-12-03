package transfer

import (
	"os"
	"os/exec"
	"strings"
	"testing"

	log "github.com/schollz/logger"
)

// TestNewLeavesLoggerLevel pins that New writes croc's process-wide log level
// only when the Debug option changes: on for a debug client, back to warn for
// the next client without debug. Every endpoint in a process shares that logger,
// so a client that sets it unasked races with any other client or relay
// logging at the same time.
//
// It runs in a child process of its own, because setting the level here would
// itself race with the receivers earlier transfers in this binary leave
// running.
func TestNewLeavesLoggerLevel(t *testing.T) {
	const childEnv = "RUNPODCTL_TEST_LOGGER_LEVEL"
	if os.Getenv(childEnv) == "" {
		child := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestNewLeavesLoggerLevel$") //nolint:gosec // re-runs this test binary
		// LOGGER would turn every SetLevel into a no-op
		for _, kv := range os.Environ() {
			if !strings.HasPrefix(kv, "LOGGER=") {
				child.Env = append(child.Env, kv)
			}
		}
		child.Env = append(child.Env, childEnv+"=1")
		if out, err := child.CombinedOutput(); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		return
	}
	tests := []struct {
		description string
		debug       bool
		secret      string
		rejected    bool   // whether New refuses the secret
		afterDebug  bool   // whether a debug client was made first
		expected    string // the level after New, starting from "error"
	}{
		{description: "not debugging leaves the level alone", debug: false, secret: "1234-level", expected: "error"},
		{description: "debugging turns on debug output", debug: true, secret: "1234-level", expected: "debug"},
		{description: "a rejected code leaves the level alone", debug: false, secret: "123", rejected: true, expected: "error"},
		{description: "not debugging after a debug client goes back to warn", debug: false, secret: "1234-level", afterDebug: true, expected: "warn"},
	}
	saved := log.GetLevel()
	t.Cleanup(func() { log.SetLevel(saved) })
	for _, tt := range tests {
		t.Run(tt.description, func(t *testing.T) {
			if tt.afterDebug {
				if _, err := New(Options{IsSender: true, Debug: true, SharedSecret: tt.secret}); err != nil {
					t.Fatalf("New with debug: %v", err)
				}
			}
			log.SetLevel("error")
			if _, err := New(Options{IsSender: true, Debug: tt.debug, SharedSecret: tt.secret}); (err != nil) != tt.rejected {
				t.Fatalf("New: got error %v, expected rejected=%v", err, tt.rejected)
			}
			if got := log.GetLevel(); got != tt.expected {
				t.Errorf("level after New: got %q, expected %q", got, tt.expected)
			}
		})
	}
}
