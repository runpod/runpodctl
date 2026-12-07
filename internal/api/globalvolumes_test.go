package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestListGlobalVolumes(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v2/global-volumes" {
			t.Errorf("expected /v2/global-volumes, got %s", r.URL.Path)
		}
		// two pages: the list must follow the cursor, not stop at the first
		if r.URL.Query().Get("cursor") == "" {
			writeBody(t, w, `{"globalVolumes":[
				{"id":"gv-1","name":"one","createdAt":"2026-11-01T00:00:00.120Z","createdByUserId":"user-1"}],
				"pagination":{"hasNextPage":true,"nextCursor":"c1"}}`)
			return
		}
		if got := r.URL.Query().Get("cursor"); got != "c1" {
			t.Errorf("cursor = %q, want c1", got)
		}
		writeBody(t, w, `{"globalVolumes":[
			{"id":"gv-2","name":"two","createdAt":"2026-11-02T00:00:00Z","createdByUserId":null}],
			"pagination":{"hasNextPage":false}}`)
	}))
	defer server.Close()

	volumes, err := newV2TestClient(t, server).ListGlobalVolumes()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// createdAt and an unknown creator stay as rest v2 sends them
	got, err := json.Marshal(volumes)
	if err != nil {
		t.Fatal(err)
	}
	want := `[{"id":"gv-1","name":"one","createdAt":"2026-11-01T00:00:00.120Z","createdByUserId":"user-1"},` +
		`{"id":"gv-2","name":"two","createdAt":"2026-11-02T00:00:00Z","createdByUserId":null}]`
	if string(got) != want {
		t.Fatalf("volumes = %s, want %s", got, want)
	}
}

func TestGlobalVolumeRequests(t *testing.T) {
	const volume = `{"id":"gv-1","name":"renamed","createdAt":"2026-11-01T00:00:00Z","createdByUserId":"user-1"}`
	tests := []struct {
		name       string
		call       func(c *Client) (*GlobalVolume, error)
		wantMethod string
		wantPath   string
		wantBody   string
	}{
		{"get", func(c *Client) (*GlobalVolume, error) { return c.GetGlobalVolume("gv-1") }, http.MethodGet, "/v2/global-volumes/gv-1", ""},
		{"create", func(c *Client) (*GlobalVolume, error) { return c.CreateGlobalVolume("renamed") }, http.MethodPost, "/v2/global-volumes", `{"name":"renamed"}`},
		{"update", func(c *Client) (*GlobalVolume, error) { return c.UpdateGlobalVolume("gv-1", "renamed") }, http.MethodPatch, "/v2/global-volumes/gv-1", `{"name":"renamed"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var gotMethod, gotPath, gotBody string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotMethod, gotPath = r.Method, r.URL.Path
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
				}
				gotBody = string(body)
				writeBody(t, w, volume)
			}))
			defer server.Close()

			got, err := tt.call(newV2TestClient(t, server))
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if gotMethod != tt.wantMethod || gotPath != tt.wantPath || gotBody != tt.wantBody {
				t.Fatalf("request = %s %s %q, want %s %s %q", gotMethod, gotPath, gotBody, tt.wantMethod, tt.wantPath, tt.wantBody)
			}
			if got.ID != "gv-1" || got.Name != "renamed" || got.CreatedByUserID == nil || *got.CreatedByUserID != "user-1" {
				t.Fatalf("volume = %+v", *got)
			}
		})
	}
}

func TestDeleteGlobalVolume(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete || r.URL.Path != "/v2/global-volumes/gv-1" {
			t.Errorf("expected DELETE /v2/global-volumes/gv-1, got %s %s", r.Method, r.URL.Path)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	if err := newV2TestClient(t, server).DeleteGlobalVolume("gv-1"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

// a mounted volume answers 409, which agents branch on as conflict.
func TestDeleteMountedGlobalVolumeIsConflict(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusConflict)
		writeBody(t, w, `{"error":"global volume is mounted"}`)
	}))
	defer server.Close()

	err := newV2TestClient(t, server).DeleteGlobalVolume("gv-1")
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.ErrorCode() != "conflict" {
		t.Fatalf("expected conflict, got %v", err)
	}
}
