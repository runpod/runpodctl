package volume

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/runpod/runpodctl/internal/api"
	"github.com/runpod/runpodctl/internal/nvtransfer"

	"github.com/spf13/cobra"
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
		"upload <volume-id> <local-path> [remote-path]", "download <volume-id> <remote-path> [local-path]",
		"ls <volume-id> [path]", "rm <volume-id> <path>",
	} {
		if !slices.Contains(uses, want) {
			t.Errorf("expected subcommand %q, got %v", want, uses)
		}
	}
	// gv rm <id> must fail on the missing path, never delete the volume
	if len(globalDeleteCmd.Aliases) != 0 {
		t.Errorf("delete must have no aliases, got %v", globalDeleteCmd.Aliases)
	}
}

// the flags match rp's, so the two clis take the same invocation, and a
// global volume transfer takes none of the s3 key flags.
func TestGlobalVolumeFlags(t *testing.T) {
	for _, c := range []struct {
		name    string
		flags   []string
		without []string
	}{
		{"create", []string{"name"}, nil},
		{"update", []string{"name"}, nil},
		{"upload", []string{"concurrency", "force"}, []string{"s3-access-key", "s3-secret-key", "data-center-id", "endpoint-url"}},
		{"download", []string{"concurrency", "force"}, []string{"s3-access-key", "s3-secret-key", "data-center-id", "endpoint-url"}},
		{"ls", []string{"recursive"}, nil},
		{"rm", []string{"recursive"}, nil},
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

// the json keys are the contract shared with rp.
func TestGlobalVolumeOutputKeys(t *testing.T) {
	cases := []struct {
		value any
		want  string
	}{
		{
			&transferResult{VolumeID: "gv-1", Source: "./data", Destination: "data", Summary: nvtransfer.Summary{FilesTransferred: 2, FilesSkipped: 1, BytesTransferred: 10}},
			`{"volumeId":"gv-1","source":"./data","destination":"data","filesTransferred":2,"filesSkipped":1,"bytesTransferred":10}`,
		},
		{&rmResult{VolumeID: "gv-1", Path: "data/", DeletedCount: 3}, `{"volumeId":"gv-1","path":"data/","deletedCount":3}`},
		{api.GlobalVolumeFile{Path: "data/", Type: "directory"}, `{"path":"data/","type":"directory","size":null,"modifiedAt":null}`},
	}
	for _, c := range cases {
		got, err := json.Marshal(c.value)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != c.want {
			t.Errorf("got %s, want %s", got, c.want)
		}
	}
}

func TestFolderPath(t *testing.T) {
	for in, want := range map[string]string{"": "", "/": "", "models": "models/", "/models/": "models/", "a/b": "a/b/"} {
		if got := folderPath(in); got != want {
			t.Errorf("folderPath(%q) = %q, want %q", in, got, want)
		}
	}
}

// upload mints a write token and download a read one, and every s3 request
// goes to the token's endpoint and bucket with its session token. a renewal
// the api refuses ends the transfer with the api's code.
func TestGlobalTransferUsesTheSessionToken(t *testing.T) {
	local := filepath.Join(t.TempDir(), "a.bin")
	if err := os.WriteFile(local, []byte("alpha"), 0o600); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name    string
		run     func(*cobra.Command, []string) error
		args    []string
		refuse  bool // storage answers 403
		renewal bool // the token is due for renewal and the api refuses it
		access  string
		wantErr string
	}{
		{"upload", runGlobalUpload, []string{"gv-1", local}, false, false, "WRITE", ""},
		{"refused download", runGlobalDownload, []string{"gv-1", "data/a.bin", t.TempDir()}, true, false, "READ", "the global volume's s3 api rejected the session token (403)"},
		{"refused renewal", runGlobalUpload, []string{"gv-1", local}, false, true, "WRITE", "renew the session token: global volume file access is not enabled"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var requests atomic.Int32
			storage := fakeGlobalStorage(t, c.refuse, &requests)
			var access any
			graphql := fakeTokenAPI(t, storage.URL, c.renewal, &access)
			t.Setenv("HOME", t.TempDir())
			t.Setenv("USERPROFILE", t.TempDir())
			t.Setenv("RUNPOD_API_KEY", "test-key")
			t.Setenv("RUNPOD_GRAPHQL_URL", graphql.URL)
			cmd := &cobra.Command{}
			cmd.Flags().String("output", "json", "")

			err := c.run(cmd, c.args)
			if access != c.access || requests.Load() == 0 {
				t.Fatalf("access = %v after %d s3 requests, want %s", access, requests.Load(), c.access)
			}
			switch {
			case c.wantErr == "" && err != nil:
				t.Fatal(err)
			case c.wantErr != "" && (err == nil || !strings.Contains(err.Error(), c.wantErr)):
				t.Fatalf("err = %v, want %q", err, c.wantErr)
			}
			// a refusal is never transfer_incomplete: a rerun is refused too
			var coder interface{ ErrorCode() string }
			if c.wantErr != "" && (!errors.As(err, &coder) || coder.ErrorCode() != "forbidden") {
				t.Fatalf("code = %v, want forbidden (%v)", coder, err)
			}
		})
	}
}

// fakeGlobalStorage is s3 for the transfer tests. Every request must name
// bucket-1 and carry session-1; it is counted, and refused with 403 when
// refuse is set.
func fakeGlobalStorage(t *testing.T, refuse bool, requests *atomic.Int32) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		// path style: /<bucket>/<key>
		if bucket, _, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/"); bucket != "bucket-1" {
			t.Errorf("%s %s: want bucket-1", r.Method, r.URL.Path)
		}
		if r.Header.Get("X-Amz-Security-Token") != "session-1" {
			t.Errorf("%s %s: session token not sent", r.Method, r.URL.Path)
		}
		switch {
		case refuse:
			w.WriteHeader(http.StatusForbidden)
		case r.Method == http.MethodHead:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	return server
}

// fakeTokenAPI is the graphql api minting session-1 tokens for storage, and
// records the access each mint asks for. With renewal, its first token is due
// for renewal and it refuses the second mint.
func fakeTokenAPI(t *testing.T, storage string, renewal bool, access *any) *httptest.Server {
	t.Helper()
	var mints atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Variables struct {
				Input map[string]any `json:"input"`
			} `json:"variables"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		*access = req.Variables.Input["access"]
		expires := time.Now().Add(time.Hour)
		if renewal {
			if mints.Add(1) > 1 {
				if _, err := fmt.Fprint(w, `{"data":null,"errors":[{"message":"Global volume files are not enabled for this account","extensions":{"code":"GLOBAL_VOLUME_FILES_NOT_ENABLED"}}]}`); err != nil {
					t.Error(err)
				}
				return
			}
			expires = time.Now().Add(time.Minute) // inside tokenRefreshWindow
		}
		if _, err := fmt.Fprintf(w, `{"data":{"globalStoreBucketCreateSessionToken":{"accessKeyId":"tid_x","secretAccessKey":"secret","sessionToken":"session-1","endpointUrl":%q,"bucketName":"bucket-1","region":"auto","expiresAt":%q}}}`,
			storage, expires.Format(time.RFC3339)); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(server.Close)
	return server
}

func TestGlobalRmRefusesTheVolumeRoot(t *testing.T) {
	err := runGlobalRm(globalRmCmd, []string{"gv-1", "/"})
	var coder interface{ ErrorCode() string }
	if !errors.As(err, &coder) || coder.ErrorCode() != "usage_error" {
		t.Fatalf("expected usage_error, got %v", err)
	}
}

// rm repeats the delete while the api reports more, and an answer that reports
// more without deleting anything ends it instead of looping.
func TestDeleteAll(t *testing.T) {
	cases := []struct {
		name    string
		answers []api.GlobalVolumeFilesDeleted
		total   int
		code    string
	}{
		{"one call", []api.GlobalVolumeFilesDeleted{{DeletedCount: 3}}, 3, ""},
		{"repeats while more", []api.GlobalVolumeFilesDeleted{{DeletedCount: 2, HasMore: true}, {DeletedCount: 4, HasMore: true}, {DeletedCount: 1}}, 7, ""},
		{"more left but nothing deleted", []api.GlobalVolumeFilesDeleted{{DeletedCount: 5, HasMore: true}, {HasMore: true}, {DeletedCount: 9}}, 5, "transfer_incomplete"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			calls := 0
			total, err := deleteAll(func() (*api.GlobalVolumeFilesDeleted, error) {
				answer := c.answers[calls]
				calls++
				return &answer, nil
			})
			if total != c.total {
				t.Errorf("total = %d, want %d", total, c.total)
			}
			if c.code == "" {
				if err != nil || calls != len(c.answers) {
					t.Fatalf("err = %v after %d of %d calls", err, calls, len(c.answers))
				}
				return
			}
			var coder interface{ ErrorCode() string }
			if !errors.As(err, &coder) || coder.ErrorCode() != c.code || !strings.Contains(err.Error(), "re-run the same command") {
				t.Fatalf("expected %s with the resume hint, got %v", c.code, err)
			}
		})
	}
}

func TestDeleteAllKeepsTheErrorCode(t *testing.T) {
	calls := 0
	total, err := deleteAll(func() (*api.GlobalVolumeFilesDeleted, error) {
		calls++
		if calls == 1 {
			return &api.GlobalVolumeFilesDeleted{DeletedCount: 4, HasMore: true}, nil
		}
		return nil, api.NewNotFoundError("global volume not found")
	})
	var coder interface{ ErrorCode() string }
	if total != 4 || !errors.As(err, &coder) || coder.ErrorCode() != "not_found" || !strings.Contains(err.Error(), "after deleting 4") {
		t.Fatalf("total = %d, err = %v", total, err)
	}
}

func TestSessionCredentialsRenewBeforeExpiry(t *testing.T) {
	// the sdk's cache treats credentials without both keys as none at all
	token := func(key, bucket string, expires time.Time) *api.GlobalVolumeSessionToken {
		return &api.GlobalVolumeSessionToken{AccessKeyID: key, SecretAccessKey: "secret", SessionToken: "token-" + key, EndpointURL: "https://e", BucketName: bucket, ExpiresAt: expires}
	}
	first := token("key-1", "b", time.Now().Add(time.Minute))

	t.Run("first token is used, then renewed inside the window", func(t *testing.T) {
		mints := 0
		creds := sessionCredentials(first, func() (*api.GlobalVolumeSessionToken, error) {
			mints++
			return token("key-2", "b", time.Now().Add(time.Hour)), nil
		})
		got, err := creds.Retrieve(context.Background())
		if err != nil || got.SessionToken != "token-key-1" || mints != 0 {
			t.Fatalf("first retrieve = %+v, %v after %d mints", got, err, mints)
		}
		// first expires within the window, so the next request renews it once
		for range 3 {
			if got, err = creds.Retrieve(context.Background()); err != nil || got.AccessKeyID != "key-2" {
				t.Fatalf("renewed retrieve = %+v, %v", got, err)
			}
		}
		if mints != 1 {
			t.Fatalf("mints = %d, want 1", mints)
		}
	})

	t.Run("a token for another bucket fails", func(t *testing.T) {
		creds := sessionCredentials(first, func() (*api.GlobalVolumeSessionToken, error) {
			return token("key-2", "other", time.Now().Add(time.Hour)), nil
		})
		if _, err := creds.Retrieve(context.Background()); err != nil {
			t.Fatal(err)
		}
		if _, err := creds.Retrieve(context.Background()); err == nil || !strings.Contains(err.Error(), "different endpoint or bucket") {
			t.Fatalf("expected the bucket change to fail, got %v", err)
		}
	})
}
