package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	runpod "github.com/runpod/go-sdk/v2"
	"github.com/runpod/go-sdk/v2/lib/types"

	"github.com/runpod/runpodctl/internal/clierr"
)

// newSDK builds the generated SDK client with the SDK's request policy. The
// SDK adds /v2 to every path itself and drops a trailing /v2 from the url.
//
// BREAKING: rest v2 calls retry the way the SDK does: up to 4 attempts, PUT
// and DELETE retried like GET on a 429, 500, 502, 503, 504 or network error
// (POST and PATCH still never are), and Retry-After honored up to 60s or just
// under the timeout. A 404 after a DELETE retry confirms the resource is
// absent and succeeds; a first-attempt 404 remains not_found.
//
// BREAKING: a rest api url the SDK rejects (not an absolute http or https url,
// or ending in another api version such as a REST v1 url) fails with the SDK's
// message instead of a request error, and a url without /v2 gets it added
// (the log streams still use the url as given).
func newSDK(baseURL, apiKey, userAgent string, timeout time.Duration) (*runpod.Client, error) {
	return runpod.New(
		runpod.WithAPIKey(apiKey),
		runpod.WithUserAgent(userAgent),
		runpod.WithBaseURL(baseURL),
		runpod.WithTimeout(timeout),
		runpod.WithNoRedirect(),
		runpod.WithTransport(sdkAttemptTransport{base: http.DefaultTransport}),
	)
}

// sdkAttemptTransport observes actual attempts below the SDK retry layer.
// State belongs to one sdkSendContext call, never to the shared SDK client.
// The SDK still owns retries, rate-limit waits, timeouts and redirects.
type sdkAttemptTransport struct {
	base http.RoundTripper
}

type sdkAttemptKey struct{}

type sdkAttempts struct {
	deletes atomic.Int32
}

func (t sdkAttemptTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if attempts, ok := req.Context().Value(sdkAttemptKey{}).(*sdkAttempts); ok && req.Method == http.MethodDelete {
		attempts.deletes.Add(1)
	}
	return t.base.RoundTrip(req)
}

func (t sdkAttemptTransport) CloseIdleConnections() {
	if closer, ok := t.base.(interface{ CloseIdleConnections() }); ok {
		closer.CloseIdleConnections()
	}
}

// sdkRequest makes one generated-client call.
type sdkRequest func(ctx context.Context, sdk *runpod.Client) (*http.Response, error)

// sdkCall runs one generated-client call and decodes a 2xx body into T. Errors
// come out exactly as the hand-written client reported them (APIError codes,
// redirects named, "request failed" for transport errors).
func sdkCall[T any](c *Client, call sdkRequest) (*T, error) {
	body, err := c.sdkSend(call)
	if err != nil {
		return nil, err
	}
	var out T
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("failed to parse response: %w", err)
	}
	return &out, nil
}

// sdkSend is sdkCall for callers that need the raw 2xx body, e.g. a delete or a
// response the cli checks for emptiness first.
func (c *Client) sdkSend(call sdkRequest) ([]byte, error) {
	if c.sdkErr != nil {
		return nil, c.sdkErr
	}
	ctx, cancel := c.callContext()
	defer cancel()
	return sdkSendContext(ctx, c.sdk, call)
}

// sdkSendContext is sdkSend under the caller's context.
func sdkSendContext(ctx context.Context, sdk *runpod.Client, call sdkRequest) ([]byte, error) {
	attempts := &sdkAttempts{}
	ctx = context.WithValue(ctx, sdkAttemptKey{}, attempts)
	resp, err := call(ctx, sdk)
	if err != nil {
		return nil, fmt.Errorf("request failed: %w", err)
	}
	// The response status and read error determine the result; cleanup must not change it.
	defer resp.Body.Close() //nolint:errcheck // The body is read below or deliberately discarded.
	// A failed response can follow an applied DELETE. A retry that returns 404
	// confirms the requested state (absence), not which attempt removed it.
	// Do not hide a first-attempt 404, a failed read, or an authorization error.
	if resp.StatusCode == http.StatusNotFound && attempts.deletes.Load() > 1 {
		return nil, nil
	}
	body, err := readBoundedBody(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read response: %w", err)
	}

	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		// redirects are never followed (see noRedirects); name it, or the
		// caller only sees an opaque status or an html body.
		return nil, &APIError{
			Status:  resp.StatusCode,
			Code:    codeForStatus(resp.StatusCode),
			Message: fmt.Sprintf("api redirected (status %d) to %q; redirects are not followed", resp.StatusCode, redirectTarget(resp.Header.Get("Location"))),
		}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, parseAPIError(body, resp.StatusCode)
	}
	return body, nil
}

// maxResponseBytes (32 MiB, about 33.5 MB) bounds how much of one response the cli buffers, so a
// hostile or broken server cannot make it hold hundreds of megabytes. Real
// responses (the largest are listings) are far smaller.
const maxResponseBytes = 32 << 20

// readBoundedBody reads body up to maxResponseBytes and fails when the server
// sent more, instead of truncating into invalid json.
func readBoundedBody(body io.Reader) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(body, maxResponseBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxResponseBytes {
		return nil, fmt.Errorf("response exceeds %d MiB limit", maxResponseBytes>>20)
	}
	return data, nil
}

// redirectTarget renders a redirect's Location for an error message. The header
// is server-supplied and can carry credentials (a presigned url's query,
// userinfo), so only the scheme, host and path are kept, cut to a short length.
func redirectTarget(location string) string {
	const maxLen = 256
	u, err := url.Parse(location)
	if err != nil {
		return "(unparseable location)"
	}
	// Opaque URLs do not separate credentials from the rest of the target.
	// Never echo their contents (e.g. https:user:password@host or data:...).
	if u.Opaque != "" {
		return "(redacted location)"
	}
	u.User, u.RawQuery, u.Fragment = nil, "", ""
	out := u.String()
	if len(out) > maxLen {
		out = strings.ToValidUTF8(out[:maxLen], "") + "..."
	}
	return out
}

// sdkAllPages walks a cursor-paginated list. fetch gets the cursor for the next
// page (nil for the first) and returns that page's pagination block; label
// names the list in errors, as the route path did before.
func sdkAllPages(label string, fetch func(cursor *string) (types.Pagination, error)) error {
	seen := map[string]bool{}
	var cursor *string
	for {
		page, err := fetch(cursor)
		if err != nil {
			return err
		}
		if !page.HasNextPage {
			return nil
		}
		next := page.NextCursor
		// more pages but no way to ask for them: stopping here would hand back
		// a partial list as if it were the whole thing
		if next == nil || *next == "" {
			return fmt.Errorf("the api reported more pages of %s but no cursor to fetch them", label)
		}
		// a cursor the api already handed out would loop forever; the cursor is
		// server-supplied text, so quote the bounded redacted excerpt, not the
		// raw value.
		if seen[*next] {
			return fmt.Errorf("the api repeated page cursor %q while listing %s", ErrorMessageExcerpt(*next), label)
		}
		seen[*next] = true
		cursor = next
	}
}

// withCursor asks for the page after cursor, for list operations whose
// generated client takes no cursor parameter. A nil cursor changes nothing.
func withCursor(cursor *string) func(context.Context, *http.Request) error {
	return func(_ context.Context, req *http.Request) error {
		if cursor != nil {
			q := req.URL.Query()
			q.Set("cursor", *cursor)
			req.URL.RawQuery = q.Encode()
		}
		return nil
	}
}

// optional is a pointer to s, or nil for an empty s, for the optional string
// fields the hand-written client left out when empty.
func optional(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// nonEmpty is a pointer to s, or nil for an empty s, for the optional list
// fields the hand-written client left out when empty.
func nonEmpty(s []string) *[]string {
	if len(s) == 0 {
		return nil
	}
	return &s
}

// dropEmptyStrings removes the named top-level fields from a JSON request body
// when they are "". A generated request type always sends its required fields,
// where the hand-written client left an empty one out, and the API rejects the
// two differently; dropping it keeps the error a user gets unchanged.
func dropEmptyStrings(fields ...string) func(context.Context, *http.Request) error {
	return func(_ context.Context, req *http.Request) error {
		if req.Body == nil {
			return nil
		}
		raw, err := io.ReadAll(req.Body)
		if err != nil {
			return err
		}
		var body map[string]json.RawMessage
		if decodeErr := json.Unmarshal(raw, &body); decodeErr != nil {
			return decodeErr
		}
		for _, f := range fields {
			if string(body[f]) == `""` {
				delete(body, f)
			}
		}
		if raw, err = json.Marshal(body); err != nil {
			return err
		}
		req.Body = io.NopCloser(bytes.NewReader(raw))
		req.ContentLength = int64(len(raw))
		req.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(raw)), nil }
		return nil
	}
}

// requireID rejects an id that would leave an empty or dot path segment: v2
// redirects "/registries/" to the collection, so a get would print an empty
// object and a delete would report success without deleting anything.
func requireID(id string) error {
	switch {
	case id == "":
		return clierr.Usagef("a resource id is required")
	case strings.Contains(id, "/") || id == "." || id == "..":
		return clierr.Usagef("invalid resource id %q", id)
	}
	return nil
}
