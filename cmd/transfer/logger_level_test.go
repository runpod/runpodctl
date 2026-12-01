package transfer

import (
	"os"
	"testing"

	log "github.com/schollz/logger"
)

// TestNewLeavesLoggerLevel pins that New only writes croc's process-wide log
// level when asked to debug. Every endpoint in a process shares that logger,
// so a client that sets it unasked races with any other client or relay
// logging at the same time.
func TestNewLeavesLoggerLevel(t *testing.T) {
	if os.Getenv("LOGGER") != "" {
		t.Skip("LOGGER is set, and it overrides every SetLevel")
	}
	tests := []struct {
		description string
		debug       bool
		secret      string
		rejected    bool   // whether New refuses the secret
		expected    string // the level after New, starting from "error"
	}{
		{description: "not debugging leaves the level alone", debug: false, secret: "1234-level", expected: "error"},
		{description: "debugging turns on debug output", debug: true, secret: "1234-level", expected: "debug"},
		{description: "a rejected code leaves the level alone", debug: false, secret: "123", rejected: true, expected: "error"},
	}
	saved := log.GetLevel()
	t.Cleanup(func() { log.SetLevel(saved) })
	for _, tt := range tests {
		t.Run(tt.description, func(t *testing.T) {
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
