package pod

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/runpod/runpodctl/internal/api"
	"github.com/runpod/runpodctl/internal/logstream"
	"github.com/runpod/runpodctl/internal/output"
	"github.com/runpod/runpodctl/internal/podstate"

	"github.com/spf13/cobra"
)

var logsCmd = &cobra.Command{
	Use:   "logs <pod-id>",
	Short: "read a pod's logs",
	Long: `read a pod's container and system logs.

output is json lines: one {source,line,ts} object per line, so it can be piped
straight into jq or read by an agent.

source is either container (your workload's own output) or system (the platform
narrating image pull, container create and start). a stalled deploy usually shows
up in the system lines: repeated pull progress, or a create that never reaches
start.

without --follow this replays recent lines and exits as soon as they stop
arriving. with --follow it keeps streaming, reconnecting on its own if the
connection drops.

--follow first checks that the pod still exists, and keeps checking while it
streams: a terminated pod can never produce new lines, so the command fails
with not_found instead of waiting forever. a stopped pod still follows, since
it can be started again.`,
	Example: `  # last 100 lines, then exit
  runpodctl pod logs abc123

  # follow live output
  runpodctl pod logs abc123 --follow

  # the last 30 minutes of platform lines only
  runpodctl pod logs abc123 --since 30m --source system

  # live output only, no history
  runpodctl pod logs abc123 --tail 0 --follow`,
	Args: cobra.ExactArgs(1),
	RunE: runLogs,
}

var logsFlags logstream.Flags

func init() {
	logsFlags.Register(logsCmd)
}

func runLogs(cmd *cobra.Command, args []string) error {
	opts, err := logsFlags.Resolve(cmd, time.Now())
	if err != nil {
		return err
	}

	client, err := api.NewLogClient()
	if err != nil {
		return err
	}

	if logsFlags.Follow {
		if err := checkPodFollowable(cmd.Context(), args[0]); err != nil {
			return err
		}
	}

	format := output.ParseFormat(cmd.Flag("output").Value.String())
	// a pod is exactly one log stream and keeps its id, so there is nothing to
	// re-discover; the only thing to watch is whether the pod is still there.
	targets := []logstream.Target{{Path: api.PodLogsPath(args[0])}}
	return podLogsError(args[0], logstream.Run(client, targets, opts, &logsFlags, format, podWatch(args[0])))
}

// podLogsError gives a 404 from the log route the same permanent message as the
// pod check. the ticket's 404 storm was agents re-running the command on a
// terminated pod, and a bare 404 does not tell them that a retry cannot help.
func podLogsError(podID string, err error) error {
	var apiErr *api.APIError
	if errors.As(err, &apiErr) && apiErr.HTTPStatus() == http.StatusNotFound {
		return podGoneError(podID, apiErr.HTTPStatus())
	}
	return err
}

// podGoneReads is how many consecutive polls must find the pod gone before a
// running follow ends, the same two-read rule the waits use: one 404 can be a
// blip, and ending a healthy follow with "do not retry" would be wrong.
const podGoneReads = 2

// podWatch ends a follow once the pod is terminated. the log route does not
// close when that happens (verified live: the stream sat open with no lines
// for minutes after a terminate), so without it the command never returns.
// only "gone" ends it; any other lookup failure is left to the stream. Alive is
// called from one goroutine, so the miss counter needs no lock.
func podWatch(podID string) *logstream.Discovery {
	misses := 0
	return &logstream.Discovery{
		Alive: func(ctx context.Context) error {
			err := checkPodFollowable(ctx, podID)
			if !isPodGone(err) {
				misses = 0
				return nil
			}
			misses++
			if misses < podGoneReads {
				return nil
			}
			return err
		},
	}
}

func isPodGone(err error) bool {
	var apiErr *api.APIError
	return errors.As(err, &apiErr) && apiErr.ErrorCode() == "not_found"
}

// checkPodFollowable refuses to follow a pod that is gone. the log route would
// answer it with a 404 anyway, but an agent that re-runs the command on exit
// then polls a dead pod forever, so the error has to say plainly that a retry
// cannot help. only a permanent answer blocks: a lookup that fails for a
// transient reason (network, 429, 5xx) falls through to the stream, which has
// its own reconnect handling.
func checkPodFollowable(ctx context.Context, podID string) error {
	client, err := api.NewClient()
	if err != nil {
		return err
	}
	pod, err := client.GetPodContext(ctx, podID)
	if err != nil {
		var apiErr *api.APIError
		if errors.As(err, &apiErr) && apiErr.HTTPStatus() == http.StatusNotFound {
			return podGoneError(podID, apiErr.HTTPStatus())
		}
		if api.IsPermanentStreamError(err) {
			return err
		}
		return nil
	}
	// a user terminate is recorded as EXITED and the pod then 404s, so
	// TERMINATED (outbid) is the only terminal status a read can still report.
	state := podstate.Derive(podstate.Signals{DesiredStatus: pod.DesiredStatus})
	if state.Status == podstate.StatusTerminated {
		return podGoneError(podID, 0)
	}
	return nil
}

func podGoneError(podID string, status int) *api.APIError {
	return &api.APIError{
		Message: fmt.Sprintf("pod %s not found or terminated: it will never produce new logs, do not retry", podID),
		Code:    "not_found",
		Status:  status,
	}
}
