package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
)

// newGraphQLTestClient points the client's graphql calls at a server that
// hands each request's variables to respond and writes back its body.
func newGraphQLTestClient(t *testing.T, respond func(vars map[string]any) string) *Client {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Variables map[string]any `json:"variables"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode request: %v", err)
		}
		writeBody(t, w, respond(req.Variables))
	}))
	t.Cleanup(server.Close)
	t.Setenv("RUNPOD_API_KEY", "test-key")
	t.Setenv("RUNPOD_GRAPHQL_URL", server.URL)
	client, err := NewClient()
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func TestListGlobalVolumeFiles(t *testing.T) {
	var inputs []any
	client := newGraphQLTestClient(t, func(vars map[string]any) string {
		inputs = append(inputs, vars["input"])
		// a short page can still have more after it: keep following the cursor
		if page, ok := vars["pagination"].(map[string]any); !ok || page["cursor"] != "c1" {
			return `{"data":{"globalStoreBucketGetFiles":{"edges":[
				{"path":"models/a.bin","type":"FILE","size":5368709120,"modifiedAt":"2026-11-01T00:00:00.000Z"}],
				"pagination":{"hasNextPage":true,"nextCursor":"c1"}}}}`
		}
		return `{"data":{"globalStoreBucketGetFiles":{"edges":[
			{"path":"models/sub/","type":"DIRECTORY","size":null,"modifiedAt":null}],
			"pagination":{"hasNextPage":false,"nextCursor":null}}}}`
	})

	files, err := client.ListGlobalVolumeFiles("gv-1", "models/", false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	size, modified := int64(5368709120), "2026-11-01T00:00:00.000Z"
	want := []GlobalVolumeFile{
		{Path: "models/a.bin", Type: "file", Size: &size, ModifiedAt: &modified},
		{Path: "models/sub/", Type: "directory"},
	}
	if !reflect.DeepEqual(files, want) {
		t.Fatalf("files = %+v, want %+v", files, want)
	}
	wantInput := map[string]any{"bucketId": "gv-1", "path": "models/", "recursive": false}
	if len(inputs) != 2 || !reflect.DeepEqual(inputs[0], wantInput) || !reflect.DeepEqual(inputs[1], wantInput) {
		t.Fatalf("inputs = %v, want %v on both pages", inputs, wantInput)
	}
}

func TestListGlobalVolumeFilesRefusesARepeatedCursor(t *testing.T) {
	client := newGraphQLTestClient(t, func(map[string]any) string {
		return `{"data":{"globalStoreBucketGetFiles":{"edges":[],"pagination":{"hasNextPage":true,"nextCursor":"c1"}}}}`
	})
	if _, err := client.ListGlobalVolumeFiles("gv-1", "", true); err == nil || !strings.Contains(err.Error(), "repeated page cursor") {
		t.Fatalf("expected a repeated-cursor error, got %v", err)
	}
}

func TestDeleteGlobalVolumeFiles(t *testing.T) {
	var input any
	client := newGraphQLTestClient(t, func(vars map[string]any) string {
		input = vars["input"]
		return `{"data":{"globalStoreBucketDeleteFiles":{"deletedCount":1000,"hasMore":true}}}`
	})

	res, err := client.DeleteGlobalVolumeFiles("gv-1", "outputs/", true)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if *res != (GlobalVolumeFilesDeleted{DeletedCount: 1000, HasMore: true}) {
		t.Fatalf("result = %+v", *res)
	}
	if want := map[string]any{"bucketId": "gv-1", "path": "outputs/", "recursive": true}; !reflect.DeepEqual(input, want) {
		t.Fatalf("input = %v, want %v", input, want)
	}
}

func TestCreateGlobalVolumeSessionToken(t *testing.T) {
	var input any
	client := newGraphQLTestClient(t, func(vars map[string]any) string {
		input = vars["input"]
		return `{"data":{"globalStoreBucketCreateSessionToken":{"accessKeyId":"tid_x","secretAccessKey":"secret",
			"sessionToken":"token","endpointUrl":"https://g1.storage.example","bucketName":"bucket-1","region":"auto",
			"expiresAt":"2026-12-04T16:00:00.000Z"}}}`
	})

	token, err := client.CreateGlobalVolumeSessionToken("gv-1", GlobalVolumeWrite)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := GlobalVolumeSessionToken{
		AccessKeyID: "tid_x", SecretAccessKey: "secret", SessionToken: "token", EndpointURL: "https://g1.storage.example",
		BucketName: "bucket-1", Region: "auto", ExpiresAt: time.Date(2026, 12, 4, 16, 0, 0, 0, time.UTC),
	}
	if *token != want {
		t.Fatalf("token = %+v, want %+v", *token, want)
	}
	if want := map[string]any{"bucketId": "gv-1", "access": "WRITE"}; !reflect.DeepEqual(input, want) {
		t.Fatalf("input = %v, want %v", input, want)
	}
}

// each code the file operations send maps to the cli's vocabulary, so an agent
// can branch on it the same way as on a rest failure.
func TestGlobalVolumeErrorCodes(t *testing.T) {
	cases := []struct {
		extension string
		code      string
	}{
		{"RESOURCE_NOT_FOUND", "not_found"},
		{"INVALID_INPUT", "bad_request"},
		{"UNAUTHORIZED", "forbidden"},
		{"GLOBAL_VOLUME_FILES_NOT_ENABLED", "forbidden"},
		{"INTERNAL_SERVER_ERROR", "graphql_error"},
	}
	for _, c := range cases {
		t.Run(c.extension, func(t *testing.T) {
			client := newGraphQLTestClient(t, func(map[string]any) string {
				return `{"data":null,"errors":[{"message":"nope","extensions":{"code":"` + c.extension + `"}}]}`
			})
			_, err := client.DeleteGlobalVolumeFiles("gv-1", "a", false)
			var coder interface{ ErrorCode() string }
			if !errors.As(err, &coder) || coder.ErrorCode() != c.code {
				t.Fatalf("code = %v, want %s (%v)", coder, c.code, err)
			}
			if c.extension == "GLOBAL_VOLUME_FILES_NOT_ENABLED" && !strings.Contains(err.Error(), "not enabled for this account") {
				t.Fatalf("message must say the feature is off: %v", err)
			}
		})
	}
}
