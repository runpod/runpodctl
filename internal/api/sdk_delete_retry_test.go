package api

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestSDKDeleteRetryConfirmsAbsence(t *testing.T) {
	for _, resource := range []struct {
		name   string
		delete func(*Client) error
	}{
		{"volume", func(c *Client) error { return c.DeleteNetworkVolume("resource-1") }},
		{"pod", func(c *Client) error { return c.DeletePod("resource-1") }},
		{"endpoint", func(c *Client) error { return c.DeleteEndpoint("resource-1") }},
		{"template", func(c *Client) error { return c.DeleteTemplate("resource-1") }},
		{"registry", func(c *Client) error { return c.DeleteContainerRegistryAuth("resource-1") }},
	} {
		for _, first := range []int{500, 502, 503, 504, 429, 0} {
			t.Run(fmt.Sprintf("%s/first_%d", resource.name, first), func(t *testing.T) {
				var attempts atomic.Int32
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					n := attempts.Add(1)
					if n == 1 {
						// The server applies the delete, but its response fails or is lost.
						if first == 0 {
							conn, _, err := w.(http.Hijacker).Hijack()
							if err != nil {
								t.Error(err)
								return
							}
							_ = conn.Close()
							return
						}
						w.Header().Set("Retry-After", "0")
						w.WriteHeader(first)
						return
					}
					w.WriteHeader(http.StatusNotFound)
					_, _ = io.WriteString(w, `{"error":"not found"}`)
				}))
				defer server.Close()
				client := newV2TestClient(t, server)
				err := resource.delete(client)
				t.Logf("attempts=%d, final HTTP=404, delete error=%v", attempts.Load(), err)
				if err != nil || attempts.Load() != 2 {
					t.Fatalf("confirmed absence after retry must succeed; attempts=%d error=%v", attempts.Load(), err)
				}
				// A new call on the same client must not inherit the previous retry.
				err = resource.delete(client)
				var apiErr *APIError
				if !errors.As(err, &apiErr) || apiErr.Status != http.StatusNotFound {
					t.Fatalf("a fresh delete of a missing resource must fail: %v", err)
				}
			})
		}
	}
}

func TestSDKDeleteRetryPreservesOtherErrors(t *testing.T) {
	for _, status := range []int{401, 403, 500} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			var attempts atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				n := attempts.Add(1)
				w.Header().Set("Retry-After", "0")
				if n == 1 {
					w.WriteHeader(503)
					return
				}
				w.WriteHeader(status)
			}))
			defer server.Close()
			err := newV2TestClient(t, server).DeleteNetworkVolume("vol-1")
			var apiErr *APIError
			if !errors.As(err, &apiErr) || apiErr.Status != status {
				t.Fatalf("expected status %d, got %v", status, err)
			}
			t.Logf("attempts=%d, final HTTP=%d, error preserved", attempts.Load(), apiErr.Status)
		})
	}
}

func TestSDKGetRetryStillReportsNotFound(t *testing.T) {
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "0")
		if attempts.Add(1) == 1 {
			w.WriteHeader(503)
			return
		}
		w.WriteHeader(404)
	}))
	defer server.Close()
	_, err := newV2TestClient(t, server).GetNetworkVolume("vol-1")
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusNotFound {
		t.Fatalf("get must still report not found after retry: %v", err)
	}
}
