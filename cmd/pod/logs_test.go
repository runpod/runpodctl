package pod

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/runpod/runpodctl/internal/api"
)

func TestLogsCmdRegistered(t *testing.T) {
	found := false
	for _, cmd := range Cmd.Commands() {
		if cmd.Use == "logs <pod-id>" {
			found = true
		}
	}
	if !found {
		t.Error("pod logs is not registered on the pod command")
	}
}

// The shared flags have to actually reach this command; a missing Register call
// would only show up as a cobra "unknown flag" at runtime.
func TestLogsCmdHasSharedFlags(t *testing.T) {
	for _, name := range []string{"tail", "since", "source", "follow", "max-wait"} {
		if logsCmd.Flags().Lookup(name) == nil {
			t.Errorf("--%s is not registered", name)
		}
	}
	if logsCmd.Flags().ShorthandLookup("f") == nil {
		t.Error("-f shorthand for --follow is missing")
	}
}

// Help text is the only place a user learns these two non-obvious behaviors, and
// both cost real debugging time when unknown: that a stopped pod still has logs,
// and that system lines are where a failed deploy explains itself.
func TestLogsCmdHelpExplainsSources(t *testing.T) {
	help := logsCmd.Long + logsCmd.Example
	for _, want := range []string{"container", "system", "json lines"} {
		if !strings.Contains(help, want) {
			t.Errorf("help text does not mention %q", want)
		}
	}
}

// Repo constraint: all cli text is lowercase.
func TestLogsCmdTextIsLowercase(t *testing.T) {
	if logsCmd.Short != strings.ToLower(logsCmd.Short) {
		t.Errorf("short description is not lowercase: %q", logsCmd.Short)
	}
}

// CON-2361: --follow on a terminated pod must fail with a permanent not_found
// that tells the caller not to retry, and must not block on a transient lookup
// failure.
func TestCheckPodFollowable(t *testing.T) {
	cases := []struct {
		name     string
		status   int
		body     string
		wantCode string
	}{
		{"missing pod is not_found", http.StatusNotFound, `{"error":"pod not found"}`, "not_found"},
		{"terminated pod is not_found", http.StatusOK, `{"id":"pod-1","status":"TERMINATED"}`, "not_found"},
		{"stopped pod still follows", http.StatusOK, `{"id":"pod-1","status":"EXITED"}`, ""},
		{"running pod follows", http.StatusOK, `{"id":"pod-1","status":"RUNNING"}`, ""},
		{"lookup 5xx falls through", http.StatusBadGateway, `{"error":"bad gateway"}`, ""},
		{"auth failure is returned", http.StatusUnauthorized, `{"error":"unauthorized"}`, "unauthorized"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/pods/pod-1" {
					t.Errorf("unexpected request %s", r.URL.Path)
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				if _, err := fmt.Fprint(w, tc.body); err != nil {
					t.Errorf("write: %v", err)
				}
			}))
			defer server.Close()
			t.Setenv("RUNPOD_API_KEY", "test-key")
			t.Setenv("RUNPOD_API_URL", server.URL)

			err := checkPodFollowable(context.Background(), "pod-1")
			if tc.wantCode == "" {
				if err != nil {
					t.Fatalf("err = %v, want nil", err)
				}
				return
			}
			var apiErr *api.APIError
			if !errors.As(err, &apiErr) || apiErr.ErrorCode() != tc.wantCode {
				t.Fatalf("err = %v, want code %s", err, tc.wantCode)
			}
			if !api.IsPermanentStreamError(err) {
				t.Errorf("err = %v is not permanent", err)
			}
			if tc.wantCode == "not_found" {
				if !strings.Contains(err.Error(), "do not retry") {
					t.Errorf("message %q does not say not to retry", err.Error())
				}
				if err.Error() != strings.ToLower(err.Error()) {
					t.Errorf("message is not lowercase: %q", err.Error())
				}
			}
		})
	}
}

// CON-2361: mid-follow, only a pod that is gone may end the stream; a
// transient or auth failure of the poll is left to the stream itself.
func TestPodWatchOnlyEndsOnGone(t *testing.T) {
	cases := []struct {
		name     string
		status   int
		body     string
		wantGone bool
	}{
		{"deleted pod ends", http.StatusNotFound, `{"error":"pod not found"}`, true},
		{"terminated pod ends", http.StatusOK, `{"id":"pod-1","status":"TERMINATED"}`, true},
		{"stopped pod keeps going", http.StatusOK, `{"id":"pod-1","status":"EXITED"}`, false},
		{"5xx keeps going", http.StatusBadGateway, `{"error":"bad gateway"}`, false},
		{"401 keeps going", http.StatusUnauthorized, `{"error":"unauthorized"}`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				if _, err := fmt.Fprint(w, tc.body); err != nil {
					t.Errorf("write: %v", err)
				}
			}))
			defer server.Close()
			t.Setenv("RUNPOD_API_KEY", "test-key")
			t.Setenv("RUNPOD_API_URL", server.URL)

			alive := podWatch("pod-1").Alive
			// one gone read is not a verdict: it takes podGoneReads in a row.
			if err := alive(context.Background()); err != nil {
				t.Fatalf("first poll ended the follow: %v", err)
			}
			err := alive(context.Background())
			if (err != nil) != tc.wantGone {
				t.Fatalf("err = %v, want gone=%v", err, tc.wantGone)
			}
		})
	}
}

// CON-2361: a single 404 between healthy reads must not end a running follow
// with "do not retry"; only consecutive gone reads do.
func TestPodWatchNeedsConsecutiveGoneReads(t *testing.T) {
	statuses := []int{http.StatusNotFound, http.StatusOK, http.StatusNotFound, http.StatusNotFound}
	call := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		status := statuses[call]
		call++
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		body := `{"id":"pod-1","status":"RUNNING"}`
		if status == http.StatusNotFound {
			body = `{"error":"pod not found"}`
		}
		if _, err := fmt.Fprint(w, body); err != nil {
			t.Errorf("write: %v", err)
		}
	}))
	defer server.Close()
	t.Setenv("RUNPOD_API_KEY", "test-key")
	t.Setenv("RUNPOD_API_URL", server.URL)

	alive := podWatch("pod-1").Alive
	for i, wantGone := range []bool{false, false, false, true} {
		err := alive(context.Background())
		if (err != nil) != wantGone {
			t.Fatalf("poll %d: err = %v, want gone=%v", i+1, err, wantGone)
		}
	}
}

// CON-2361: a 404 from the log route itself (a snapshot of a deleted pod) gets
// the same permanent "do not retry" message; other errors pass through.
func TestPodLogsErrorMarksMissingPodPermanent(t *testing.T) {
	err := podLogsError("pod-1", &api.APIError{Message: "not found", Status: http.StatusNotFound})
	var apiErr *api.APIError
	if !errors.As(err, &apiErr) || apiErr.ErrorCode() != "not_found" || !strings.Contains(err.Error(), "do not retry") {
		t.Fatalf("err = %v, want a not_found that says not to retry", err)
	}
	other := &api.APIError{Message: "bad gateway", Status: http.StatusBadGateway}
	if got := podLogsError("pod-1", other); !errors.Is(got, other) {
		t.Fatalf("err = %v, want the 502 unchanged", got)
	}
	if got := podLogsError("pod-1", nil); got != nil {
		t.Fatalf("err = %v, want nil", got)
	}
}
