package volume

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/runpod/runpodctl/internal/api"
	"github.com/runpod/runpodctl/internal/clierr"
	"github.com/runpod/runpodctl/internal/configenv"
	"github.com/runpod/runpodctl/internal/nvtransfer"
	"github.com/runpod/runpodctl/internal/waitfor"

	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/smithy-go"
	"github.com/spf13/cobra"
	"golang.org/x/term"
)

const s3KeysURL = "https://console.runpod.io/user/settings"

const transferLong = `%s

uses the network volume's s3-compatible api, which needs s3 api keys (separate
from your runpod api key): create them at %s
and set RUNPOD_S3_ACCESS_KEY and RUNPOD_S3_SECRET_KEY, pass the flags, or set
s3AccessKey and s3SecretKey in ~/.runpod/config.toml.

the volume's data center is looked up with your runpod api key; pass
--data-center-id to skip the lookup. only data centers with the s3 api are
supported: https://docs.runpod.io/storage/s3-api

` + resumeLong

// resumeLong ends the help of every network and global volume transfer.
const resumeLong = `transfers resume: if one stops (network drop, ctrl-c, crash), run the same
command again. finished files are skipped, a large upload continues from its
uploaded parts, and a large download continues from its finished chunks.
--force sends every file again, for same-size edits the time check misses.`

var uploadCmd = &cobra.Command{
	Use:   "upload <volume-id> <local-path> [remote-path]",
	Short: "upload a file or folder to a network volume",
	Long: fmt.Sprintf(transferLong, `upload a file or folder to a network volume.

remote-path defaults to the local name. a file uploaded to a remote path ending
in "/" keeps its name inside that folder; a folder's contents land under
remote-path. files whose remote copy has the same size and is not older are
skipped.`, s3KeysURL),
	Example: `  runpodctl network-volume upload abc123 ./model.safetensors models/
  runpodctl network-volume upload abc123 ./dataset datasets/dataset`,
	Args: cobra.RangeArgs(2, 3),
	RunE: runUpload,
}

var downloadCmd = &cobra.Command{
	Use:   "download <volume-id> <remote-path> [local-path]",
	Short: "download a file or folder from a network volume",
	Long: fmt.Sprintf(transferLong, `download a file or folder from a network volume.

remote-path is a folder when it ends in "/" or has files under it. local-path
defaults to the remote name; a file downloaded into an existing local folder
keeps its name. local files with the remote size that are not older than the
remote copy are skipped. use "/" as remote-path to download the whole volume.`, s3KeysURL),
	Example: `  runpodctl network-volume download abc123 models/model.safetensors
  runpodctl network-volume download abc123 outputs/ ./outputs`,
	Args: cobra.RangeArgs(2, 3),
	RunE: runDownload,
}

var (
	transferDataCenterID string
	transferAccessKey    string
	transferSecretKey    string
	transferEndpointURL  string
	transferConcurrency  int
	transferForce        bool
)

func init() {
	for _, c := range []*cobra.Command{uploadCmd, downloadCmd} {
		c.Flags().StringVar(&transferDataCenterID, "data-center-id", "", "volume data center id, e.g. EU-RO-1 (default: looked up from the volume)")
		c.Flags().StringVar(&transferAccessKey, "s3-access-key", "", "s3 api access key (default: $RUNPOD_S3_ACCESS_KEY)")
		c.Flags().StringVar(&transferSecretKey, "s3-secret-key", "", "s3 api secret key (default: $RUNPOD_S3_SECRET_KEY)")
		addTransferFlags(c)
		c.Flags().StringVar(&transferEndpointURL, "endpoint-url", "", "s3 endpoint url override")
		// #nosec G104 -- the flag is defined on the line above, so MarkHidden cannot fail
		c.Flags().MarkHidden("endpoint-url") //nolint:errcheck // see the #nosec reason above
	}
}

// addTransferFlags adds the flags network and global volume transfers share.
func addTransferFlags(c *cobra.Command) {
	c.Flags().IntVar(&transferConcurrency, "concurrency", 4, "parallel requests (1-64)")
	c.Flags().BoolVar(&transferForce, "force", false, "transfer every file, even ones the size and time check calls unchanged")
}

// transferResult is printed on success.
type transferResult struct {
	VolumeID     string `json:"volumeId"`
	DataCenterID string `json:"dataCenterId,omitempty"`
	Source       string `json:"source"`
	Destination  string `json:"destination"`
	nvtransfer.Summary
}

// incompleteError is a transfer that stopped partway. Rerunning the same
// command resumes it, which is what the code tells an agent.
type incompleteError struct {
	err     error
	summary *nvtransfer.Summary
}

func (e *incompleteError) Error() string {
	msg := e.err.Error()
	if e.summary != nil && e.summary.FilesTransferred > 0 {
		msg = fmt.Sprintf("%s (%d files finished first)", msg, e.summary.FilesTransferred)
	}
	return msg + "; re-run the same command to resume"
}

func (e *incompleteError) Unwrap() error     { return e.err }
func (e *incompleteError) ErrorCode() string { return "transfer_incomplete" }

// errMissingS3Keys reuses no_credentials: the fix is the same kind of local
// setup.
var errMissingS3Keys = &api.APIError{
	Message: "s3 api keys not found. create them at " + s3KeysURL + " then: export RUNPOD_S3_ACCESS_KEY=... RUNPOD_S3_SECRET_KEY=... (or pass --s3-access-key/--s3-secret-key, or set s3AccessKey/s3SecretKey in ~/.runpod/config.toml)",
	Code:    "no_credentials",
}

// errAPIKeyRejected replaces the api's bare 401 text with the fix.
var errAPIKeyRejected = &api.APIError{
	Message: "the runpod api rejected the api key (401): run runpodctl doctor or check RUNPOD_API_KEY or ~/.runpod/config.toml",
	Status:  http.StatusUnauthorized,
}

func runUpload(cmd *cobra.Command, args []string) error {
	remote, err := uploadRemotePath(args)
	if err != nil {
		return err
	}
	return runTransfer(cmd, args[0], args[1], remote, (*nvtransfer.Volume).Upload)
}

// uploadRemotePath checks that an upload's local path exists and returns its
// remote path, "" when none was given.
func uploadRemotePath(args []string) (string, error) {
	if _, err := os.Stat(args[1]); err != nil {
		return "", clierr.Usagef("local path %s: %v", args[1], errors.Unwrap(err))
	}
	if len(args) == 3 {
		return args[2], nil
	}
	return "", nil
}

func runDownload(cmd *cobra.Command, args []string) error {
	local := ""
	if len(args) == 3 {
		local = args[2]
	}
	return runTransfer(cmd, args[0], args[1], local, (*nvtransfer.Volume).Download)
}

// transferFunc is (*nvtransfer.Volume).Upload or (*nvtransfer.Volume).Download.
type transferFunc func(v *nvtransfer.Volume, ctx context.Context, src, dst string) (*nvtransfer.Summary, error)

func runTransfer(cmd *cobra.Command, volumeID, src, dst string, transfer transferFunc) error {
	if err := checkConcurrency(); err != nil {
		return err
	}
	dataCenterID, endpoint, err := resolveEndpoint(volumeID)
	if err != nil {
		return err
	}
	accessKey := cmp.Or(transferAccessKey, configenv.S3AccessKey())
	secretKey := cmp.Or(transferSecretKey, configenv.S3SecretKey())
	if accessKey == "" || secretKey == "" {
		return errMissingS3Keys
	}

	vol := nvtransfer.Volume{
		Client:   nvtransfer.NewS3Client(endpoint, cmp.Or(dataCenterID, "us-east-1"), credentials.NewStaticCredentialsProvider(accessKey, secretKey, "")),
		Endpoint: endpoint,
		ID:       volumeID,
	}
	result := transferResult{VolumeID: volumeID, DataCenterID: dataCenterID}
	return runEngine(cmd, &vol, &result, src, dst, transfer, networkVolumeErrors)
}

func checkConcurrency() error {
	if transferConcurrency < 1 || transferConcurrency > 64 {
		return clierr.Usagef("--concurrency must be between 1 and 64")
	}
	return nil
}

// runEngine runs transfer on vol with the shared flags and a progress line,
// and prints result completed with the summary.
func runEngine(cmd *cobra.Command, vol *nvtransfer.Volume, result *transferResult, src, dst string, transfer transferFunc, wording volumeErrors) error {
	// the first ctrl-c stops the transfer and keeps its resume state; a second
	// one exits at once, even during a long abort or complete
	ctx, stop := waitfor.SignalContext(context.Background(), signal.NotifyContext, os.Interrupt, syscall.SIGTERM)
	defer stop()

	progress := newProgress(os.Stderr)
	vol.Concurrency = transferConcurrency
	vol.Force = transferForce
	vol.Reporter = progress
	summary, err := transfer(vol, ctx, src, dst)
	progress.stop()
	if err != nil {
		return transferError(ctx, err, summary, wording)
	}

	result.Source = src
	result.Destination = cmp.Or(dst, "(default)")
	result.Summary = *summary
	return printResult(cmd, result)
}

// resolveEndpoint returns the volume's data center and s3 endpoint. An
// explicit --endpoint-url is used as given; otherwise the data center comes
// from --data-center-id or the api, and its endpoint must resolve.
func resolveEndpoint(volumeID string) (dataCenterID, endpoint string, err error) {
	if transferEndpointURL != "" {
		return transferDataCenterID, transferEndpointURL, nil
	}
	dataCenterID = transferDataCenterID
	if dataCenterID == "" {
		if dataCenterID, err = lookupDataCenter(volumeID); err != nil {
			return "", "", err
		}
	}
	endpoint = nvtransfer.EndpointURL(dataCenterID)
	return dataCenterID, endpoint, checkEndpointResolves(endpoint)
}

func lookupDataCenter(volumeID string) (string, error) {
	client, err := api.NewClient()
	if err != nil {
		return "", err
	}
	volume, err := client.GetNetworkVolume(volumeID)
	var apiErr *api.APIError
	if errors.As(err, &apiErr) && apiErr.Status == http.StatusUnauthorized {
		return "", fmt.Errorf("%w: %w", errAPIKeyRejected, err)
	}
	if err != nil {
		return "", fmt.Errorf("failed to get volume: %w", err)
	}
	return volume.DataCenterID, nil
}

// lookupHost and proxyFor are the resolver and the proxy choice the s3
// client's transport uses; tests replace them (net/http caches the proxy
// environment on first use).
var (
	lookupHost = net.DefaultResolver.LookupHost
	proxyFor   = http.ProxyFromEnvironment
)

// checkEndpointResolves fails fast on a data center whose s3 endpoint does
// not resolve, before any transfer starts. Once a transfer is running, a
// failed lookup is a network drop and is retried like any other. Behind an
// https proxy the proxy resolves the name, so the local lookup is skipped.
func checkEndpointResolves(endpoint string) error {
	u, err := url.Parse(endpoint)
	if err != nil || u.Hostname() == "" {
		return clierr.Usagef("invalid s3 endpoint %q", endpoint)
	}
	if proxy, perr := proxyFor(&http.Request{URL: u}); perr == nil && proxy != nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_, err = lookupHost(ctx, u.Hostname())
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) && dnsErr.IsNotFound {
		return clierr.Usagef("the s3 endpoint %s does not resolve: check --data-center-id (only data centers with the s3 api are supported) or your network connection", u.Hostname())
	}
	// any other lookup failure is left to the transfer's retries
	return nil
}

// transferError codes a failed transfer. Only a transfer that stopped for a
// reason that can pass (interrupted, a network failure or 5xx that outlasted
// the retries, a file changed mid-transfer) is transfer_incomplete with the
// resume hint. Anything a rerun would hit identically gets the code for its
// cause, so an agent following the code does not loop.
func transferError(ctx context.Context, err error, summary *nvtransfer.Summary, wording volumeErrors) error {
	if ctx.Err() != nil {
		return &incompleteError{err: errors.New("interrupted"), summary: summary}
	}
	switch {
	case errors.Is(err, nvtransfer.ErrInvalidPath):
		return &clierr.UsageError{Err: err}
	case errors.Is(err, nvtransfer.ErrNotFound):
		return api.NewNotFoundError("%s", err.Error())
	case errors.As(err, new(*nvtransfer.RefusedError)):
		return &waitfor.FatalError{Code: "cli_error", Err: err}
	case nvtransfer.Resumable(err):
		return &incompleteError{err: err, summary: summary}
	}
	// the api refused to renew a global volume's session token, and would
	// refuse a rerun's first token the same way
	if apiErr, ok := errors.AsType[*api.APIError](err); ok {
		switch code := apiErr.ErrorCode(); code {
		case "unauthorized", "forbidden", "not_found", "bad_request":
			return &api.APIError{Message: err.Error(), Code: code, Status: apiErr.Status}
		}
	}
	if apiErr := clientError(err, wording); apiErr != nil {
		return apiErr
	}
	// a local filesystem failure (permissions, a full disk, a rename that
	// cannot happen) needs fixing first
	if errors.As(err, new(*fs.PathError)) || errors.As(err, new(*os.LinkError)) {
		return &waitfor.FatalError{Code: "cli_error", Err: err}
	}
	return &incompleteError{err: err, summary: summary}
}

// volumeErrors words the s3 api answers that depend on the kind of volume.
type volumeErrors struct {
	// rejected words a 401 or 403, naming the credential the transfer used
	rejected func(status int, err error) string
	// full words a QuotaExceeded; empty for a volume with no size to grow
	full string
}

var networkVolumeErrors = volumeErrors{
	rejected: rejectedS3Keys,
	full:     "the network volume is full (parts of an unfinished multipart upload count toward its size too): expand it with runpodctl network-volume update <volume-id> --size <gb> and re-run to resume",
}

func rejectedS3Keys(status int, err error) string {
	return fmt.Sprintf("the volume's s3 api rejected the keys (%d): check --s3-access-key/--s3-secret-key, RUNPOD_S3_ACCESS_KEY/RUNPOD_S3_SECRET_KEY, or s3AccessKey/s3SecretKey in ~/.runpod/config.toml (create keys at %s): %v", status, s3KeysURL, err)
}

// clientError codes a 4xx the server will repeat on a rerun (not 408 or
// 429, which pass) as an api error with its status, or returns nil.
func clientError(err error, wording volumeErrors) error {
	status := nvtransfer.HTTPStatus(err)
	if status < 400 || status >= 500 || status == http.StatusRequestTimeout || status == http.StatusTooManyRequests {
		return nil
	}
	msg := err.Error()
	// runpod answers a full volume with 403 QuotaExceeded; the keys are fine
	if apiErr, ok := errors.AsType[smithy.APIError](err); ok && apiErr.ErrorCode() == "QuotaExceeded" && wording.full != "" {
		return &api.APIError{
			Message: fmt.Sprintf("%s: %v", wording.full, err),
			Code:    "volume_full",
			Status:  status,
		}
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		msg = wording.rejected(status, err)
	}
	return &api.APIError{Message: msg, Status: status}
}

// progress prints transfer progress to stderr: a line redrawn in place on a
// terminal, otherwise a plain line every 30s so logs stay readable.
type progress struct {
	out      *os.File
	tty      bool
	started  time.Time
	files    atomic.Int64
	total    atomic.Int64
	done     atomic.Int64
	reused   atomic.Int64
	finished atomic.Int64

	writeMu sync.Mutex // serializes redraws and warnings on out
	once    sync.Once
	quit    chan struct{}
	wg      sync.WaitGroup
}

func newProgress(out *os.File) *progress {
	return &progress{out: out, tty: term.IsTerminal(int(out.Fd())), quit: make(chan struct{})}
}

func (p *progress) Start(files int, bytes int64) {
	p.files.Store(int64(files))
	p.total.Store(bytes)
	p.started = time.Now()
	if files == 0 {
		return
	}
	interval := 30 * time.Second
	if p.tty {
		interval = 500 * time.Millisecond
	}
	p.wg.Go(func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				p.print()
			case <-p.quit:
				return
			}
		}
	})
}

func (p *progress) Add(bytes int64) { p.done.Add(bytes) }

// Reused counts toward done but not toward the rate, so a resume does not
// open with a burst.
func (p *progress) Reused(bytes int64) {
	p.done.Add(bytes)
	p.reused.Add(bytes)
}
func (p *progress) FileDone(string) { p.finished.Add(1) }

// Warn clears a redrawn progress line first, so the warning gets its own line.
func (p *progress) Warn(msg string) {
	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	if p.tty {
		p.write("\r\033[K")
	}
	p.write("warning: " + msg + "\n")
}

func (p *progress) print() {
	done, total := p.done.Load(), p.total.Load()
	pct := 100.0
	if total > 0 {
		pct = float64(done) / float64(total) * 100
	}
	rate := float64(done-p.reused.Load()) / time.Since(p.started).Seconds()
	line := fmt.Sprintf("%s / %s (%.1f%%) at %s/s, files %d/%d",
		humanBytes(float64(done)), humanBytes(float64(total)), pct, humanBytes(rate), p.finished.Load(), p.files.Load())
	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	if p.tty {
		p.write("\r\033[K" + line)
	} else {
		p.write(line + "\n")
	}
}

func (p *progress) stop() {
	p.once.Do(func() {
		close(p.quit)
		p.wg.Wait()
		if p.files.Load() > 0 {
			p.print()
			if p.tty {
				p.write("\n")
			}
		}
	})
}

// write prints progress, which is best effort: a closed stderr must not fail
// the transfer.
func (p *progress) write(s string) {
	// #nosec G104 -- see the function comment
	p.out.WriteString(s) //nolint:errcheck // see the #nosec reason above
}

func humanBytes(b float64) string {
	units := []string{"b", "kb", "mb", "gb", "tb"}
	i := 0
	for b >= 1000 && i < len(units)-1 {
		b /= 1000
		i++
	}
	if i == 0 {
		return fmt.Sprintf("%.0f %s", b, units[i])
	}
	return fmt.Sprintf("%.1f %s", b, units[i])
}
