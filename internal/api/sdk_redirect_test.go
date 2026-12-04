package api

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSDKRedirectOpaqueLocationDoesNotLeak(t *testing.T) {
	for _, location := range []string{
		"https:user:pw@example.com/token",
		"mailto:user:pw@example.com",
		"data:text/plain,secret-token",
	} {
		t.Run(strings.SplitN(location, ":", 2)[0], func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Location", location)
				w.WriteHeader(http.StatusFound)
			}))
			defer server.Close()
			err := newV2TestClient(t, server).DeleteNetworkVolume("vol-1")
			t.Logf("redirect error: %v", err)
			var apiErr *APIError
			if !errors.As(err, &apiErr) || apiErr.Status != http.StatusFound {
				t.Fatalf("expected redirect error, got %v", err)
			}
			if strings.Contains(err.Error(), "pw") || strings.Contains(err.Error(), "secret-token") {
				t.Fatal("opaque redirect credentials leaked")
			}
		})
	}
}
