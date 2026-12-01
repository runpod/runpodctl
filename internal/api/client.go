package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"runtime"
	"strings"
	"time"

	"github.com/runpod/runpodctl/internal/agent"
	"github.com/runpod/runpodctl/internal/clierr"
	"github.com/runpod/runpodctl/internal/configenv"
	"github.com/runpod/runpodctl/internal/redact"
	"github.com/spf13/viper"
)

// buildUserAgent constructs the User-Agent string, appending a coding agent
// source tag when the CLI is driven by a recognized AI agent.
func buildUserAgent() string {
	return fmt.Sprintf("runpod-cli/%s (%s; %s)", Version, runtime.GOOS, runtime.GOARCH) + agent.Suffix()
}

const (
	// DefaultBaseURL is the production rest control plane.
	DefaultBaseURL = "https://api.runpod.io/v2"
	// DefaultTimeout applies when no timeout is configured.
	DefaultTimeout = 30 * time.Second
)

var Version string

// Client is the REST API client for runpod
type Client struct {
	baseURL    string
	apiKey     string
	httpClient *http.Client
	userAgent  string
}

// NewClient creates a new REST API client
func NewClient() (*Client, error) {
	return NewClientWithAPIKey(configenv.APIKey())
}

// NewClientWithAPIKey is NewClient for a key that is not (yet) the configured
// one, e.g. so `doctor --api-key` can validate a key before saving it.
func NewClientWithAPIKey(apiKey string) (*Client, error) {
	if apiKey == "" {
		return nil, ErrNoCredentials
	}

	timeout := viper.GetDuration("timeout")
	if timeout <= 0 {
		timeout = DefaultTimeout
	}

	return &Client{
		baseURL:    restBaseURL(),
		apiKey:     apiKey,
		httpClient: &http.Client{Timeout: timeout, CheckRedirect: noRedirects},
		userAgent:  buildUserAgent(),
	}, nil
}

// noRedirects stops the client following redirects. go replays a redirected
// delete, patch or post as a get, so following one turns a write into a read of
// whatever the api pointed at and reports it as success.
func noRedirects(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse
}

// ErrRedirectRefused is what a graphql client returns, via RefuseRedirect, when
// the api answers with a redirect. Every client that sends the api key refuses
// redirects: go keeps the Authorization header on a redirect to the same host on
// another port and replays the request as a get, so following one can hand the
// key and body to a different listener or report a write as a read.
var ErrRedirectRefused = errors.New("graphql endpoint responded with a redirect; refusing to follow it (check the configured api url)")

// RefuseRedirect is a CheckRedirect that fails the request instead of following
// a redirect. Use it where the caller has no 3xx handling of its own, so the
// redirect surfaces as an error rather than a status nobody checks; clients whose
// request path reports a 3xx itself use noRedirects.
func RefuseRedirect(*http.Request, []*http.Request) error {
	return ErrRedirectRefused
}

func restBaseURL() string {
	baseURL := configenv.RESTURL()
	if baseURL == "" {
		baseURL = DefaultBaseURL
	}
	return strings.TrimRight(baseURL, "/")
}

// requestURL is request against an already-built absolute url. It exists for the
// few calls that do not live on the rest control plane (the serverless invoke
// service, see InvokeClient.EndpointHealth) but must still share auth, user agent and the
// structured APIError handling.
func (c *Client) requestURL(method, u string, body interface{}) ([]byte, error) {
	ctx, cancel := c.callContext()
	defer cancel()
	return c.requestURLContext(ctx, method, u, body)
}

func (c *Client) requestURLContext(ctx context.Context, method, u string, body any) ([]byte, error) {
	var jsonBody []byte
	if body != nil {
		var err error
		jsonBody, err = json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("failed to marshal request body: %w", err)
		}
	}

	for attempt := 1; ; attempt++ {
		resp, err := c.send(ctx, method, u, jsonBody)
		if resp == nil {
			// a network error may or may not have reached the server; only
			// retry idempotent reads.
			if idempotentMethod(method) && !errors.Is(err, errRequestConstruction) && waitToRetry(ctx, nil, attempt) {
				continue
			}
			return nil, err
		}
		// checked before the read error, so a known 429 or 5xx whose body was
		// cut short still follows the retry policy.
		if retryableStatus(method, resp.status) && waitToRetry(ctx, resp.header, attempt) {
			continue
		}
		if err != nil && resp.status >= 200 && resp.status < 300 {
			return nil, err
		}

		if resp.status >= 300 && resp.status < 400 {
			// redirects are never followed (see noRedirects); name it, or the
			// caller only sees an opaque status or an html body.
			return nil, &APIError{
				Status:  resp.status,
				Code:    codeForStatus(resp.status),
				Message: fmt.Sprintf("api redirected (status %d) to %q; redirects are not followed", resp.status, ErrorMessageExcerpt(redact.URL(redact.Text(resp.header.Get("Location"))))),
			}
		}
		if err != nil {
			// a rejected status whose body was oversized or cut short: the
			// response itself was received, so keep its status and stable code
			// rather than the bare read error. Retries were handled above.
			return nil, unreadableBodyError(resp.status, errors.Unwrap(err))
		}
		if resp.status < 200 || resp.status >= 300 {
			return nil, parseAPIError(resp.body, resp.status)
		}

		return resp.body, nil
	}
}

var errRequestConstruction = errors.New("failed to create request")

// callContext bounds one logical api call, retries included, by the client's
// configured timeout (none when it is unset).
func (c *Client) callContext() (context.Context, context.CancelFunc) {
	if c.httpClient.Timeout <= 0 {
		return context.WithCancel(context.Background())
	}
	return context.WithTimeout(context.Background(), c.httpClient.Timeout)
}

// response is what one attempt got back, with the body already read and closed.
type response struct {
	status int
	header http.Header
	body   []byte
}

// send makes one attempt. The response is nil when none arrived; with a
// response, err reports that its body could not be read.
func (c *Client) send(ctx context.Context, method, u string, jsonBody []byte) (*response, error) {
	var reqBody io.Reader
	if jsonBody != nil {
		reqBody = bytes.NewReader(jsonBody) // fresh reader each attempt
	}

	if err := configenv.CheckAPIURL(u); err != nil {
		return nil, fmt.Errorf("%w: %w", errRequestConstruction, err)
	}

	req, err := http.NewRequestWithContext(ctx, method, u, reqBody)
	if err != nil {
		// a *url.Error quotes the url verbatim, including any credentials in
		// its query string; redact before wrapping it into the chain.
		return nil, fmt.Errorf("%w: %w", errRequestConstruction, redact.Error(err))
	}
	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", c.userAgent)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("request failed: %w", redact.Error(err))
	}
	defer resp.Body.Close()

	got := &response{status: resp.StatusCode, header: resp.Header}
	got.body, err = ReadBounded(resp.Body)
	if err != nil {
		return got, fmt.Errorf("failed to read response: %w", err)
	}
	return got, nil
}

// requestV2 is request against the rest v2 api.
func (c *Client) requestV2(method, endpoint string, params url.Values, body interface{}) ([]byte, error) {
	// an empty id leaves an empty path segment ("/registries/"), which v2
	// redirects to the collection: a get would print an empty object and a
	// delete would report success without deleting anything. an id of "." or
	// ".." is the same hazard once anything on the way resolves dot segments.
	// segments are checked decoded, so a caller that forgets url.PathEscape
	// can't slip "%2e" or "%2f" past the check.
	segs := strings.Split(strings.TrimPrefix(endpoint, "/"), "/")
	for _, seg := range segs {
		decoded, err := url.PathUnescape(seg)
		if err != nil {
			return nil, clierr.Usagef("invalid resource id %q", seg)
		}
		switch {
		case decoded == "":
			return nil, clierr.Usagef("a resource id is required")
		case strings.Contains(decoded, "/") || decoded == "." || decoded == "..":
			return nil, clierr.Usagef("invalid resource id %q", decoded)
		}
	}
	u := strings.TrimRight(c.baseURL, "/") + endpoint
	if len(params) > 0 {
		u += "?" + params.Encode()
	}
	return c.requestURL(method, u, body)
}

// GetV2 makes a GET request against the rest v2 api
func (c *Client) GetV2(endpoint string, params url.Values) ([]byte, error) {
	return c.requestV2(http.MethodGet, endpoint, params, nil)
}

// PostV2 makes a POST request against the rest v2 api
func (c *Client) PostV2(endpoint string, body interface{}) ([]byte, error) {
	return c.requestV2(http.MethodPost, endpoint, nil, body)
}

// PatchV2 makes a PATCH request against the rest v2 api
func (c *Client) PatchV2(endpoint string, body interface{}) ([]byte, error) {
	return c.requestV2(http.MethodPatch, endpoint, nil, body)
}

// PutV2 makes a PUT request against the rest v2 api
func (c *Client) PutV2(endpoint string, body interface{}) ([]byte, error) {
	return c.requestV2(http.MethodPut, endpoint, nil, body)
}

// DeleteV2 makes a DELETE request against the rest v2 api
func (c *Client) DeleteV2(endpoint string) ([]byte, error) {
	return c.requestV2(http.MethodDelete, endpoint, nil, nil)
}

// getV2AllPages walks a cursor-paginated rest v2 list, handing each page body to
// decode. v2 list routes cap a page (1000 by default), so reading only the first
// page silently truncates a large account.
func (c *Client) getV2AllPages(endpoint string, params url.Values, decode func([]byte) error) error {
	query := url.Values{}
	for k, v := range params {
		query[k] = v
	}
	seen := map[string]bool{}
	for {
		data, err := c.GetV2(endpoint, query)
		if err != nil {
			return err
		}
		if err := decode(data); err != nil {
			return err
		}
		var page struct {
			Pagination struct {
				NextCursor  *string `json:"nextCursor"`
				HasNextPage bool    `json:"hasNextPage"`
			} `json:"pagination"`
		}
		if err := json.Unmarshal(data, &page); err != nil {
			return fmt.Errorf("failed to parse response: %w", err)
		}
		if !page.Pagination.HasNextPage {
			return nil
		}
		next := page.Pagination.NextCursor
		// more pages but no way to ask for them: stopping here would hand back
		// a partial list as if it were the whole thing
		if next == nil || *next == "" {
			return fmt.Errorf("the api reported more pages of %s but no cursor to fetch them", endpoint)
		}
		// a cursor the api already handed out would loop forever; the cursor is
		// server-supplied text, so quote the bounded redacted excerpt, not the
		// raw value.
		if seen[*next] {
			return fmt.Errorf("the api repeated page cursor %q while listing %s", ErrorMessageExcerpt(*next), endpoint)
		}
		seen[*next] = true
		query.Set("cursor", *next)
	}
}

// Error codes emitted by the cli via the ErrorCode() interface. These form the
// stable, lowercase vocabulary agents branch on:
//
//	bad_request, unauthorized, forbidden, not_found, conflict, rate_limited,
//	server_error, api_error   -- from a REST APIError (see codeForStatus)
//	graphql_error             -- from a GraphQLError
//	usage_error               -- from a cli usage mistake (see cmd/root.go and
//	                             internal/clierr)
//	timeout                   -- the cli stopped waiting. two cases, told apart by
//	                             the message: a --wait budget ran out with the work
//	                             still running server-side (the message names the
//	                             command to poll it), or one api call exceeded the
//	                             per-call timeout (nothing running; retry). See
//	                             TimeoutError in invoke.go
//	job_failed                -- a serverless job reached a terminal status other
//	                             than COMPLETED (see JobFailedError in invoke.go)
//	no_credentials            -- no api key configured locally (for network
//	                             volume transfers: no s3 api keys)
//	network_error             -- api unreachable (see internal/output)
//	wait_timeout              -- --wait gave up; resource exists (internal/waitfor)
//	wait_interrupted          -- --wait was cancelled; resource exists (ditto)
//	transfer_incomplete       -- a network volume upload/download stopped
//	                             partway; rerunning resumes it (cmd/volume)
//	volume_full               -- a network volume upload hit the volume's size
//	                             (s3 QuotaExceeded); expand it, then rerun
//	cli_error                 -- any other uncoded local failure (fallback)
//
// An explicit code returned by the API is passed through (lowercased) instead
// of the status-derived one, so this is the set the cli generates rather than an
// exhaustive list. Keep README's "error format" table and the runpodctl agent
// skill (AGENTS.md) in sync with any change here.

// APIError is a structured error returned by the runpod API. It implements the
// error interface and exposes a stable machine-readable code plus the HTTP
// status so the cli can emit a single flat JSON error object for agents.
type APIError struct {
	Message string `json:"error"`
	Code    string `json:"code,omitempty"`
	Status  int    `json:"status,omitempty"`
	// cause keeps the underlying failure (e.g. the read error behind an
	// unreadable error body) reachable through errors.Is/As without letting a
	// raw url or body back into the message. Never marshaled.
	cause error
}

// Error implements the error interface.
func (e *APIError) Error() string { return e.Message }

// Unwrap exposes the underlying cause, when one was recorded, so classifiers
// (e.g. the network-error check in output) still see a response whose status
// was received but whose body failed as the network failure it is.
func (e *APIError) Unwrap() error { return e.cause }

// ErrorCode returns a stable machine-readable code for the error, deriving one
// from the HTTP status when the API did not supply an explicit code.
func (e *APIError) ErrorCode() string {
	if e.Code != "" {
		return e.Code
	}
	return codeForStatus(e.Status)
}

// HTTPStatus returns the HTTP status code associated with the error (0 if none).
func (e *APIError) HTTPStatus() int { return e.Status }

// ErrNoCredentials is returned when no api key is configured. It is a
// package-level pointer, so treat it as read-only: mutating its fields would
// change the error every caller sees. Match it with errors.Is, never by message. It carries its own
// code so an agent can tell "you have not authenticated" apart from "your input
// was wrong" — both would otherwise land in the cli_error fallback, and this is
// the most common and most actionable failure an agent hits.
var ErrNoCredentials = &APIError{
	Message: "api key not found. get your key at https://www.runpod.io/console/user/settings then: export RUNPOD_API_KEY=your-key OR run: runpodctl doctor",
	Code:    "no_credentials",
}

// NewNotFoundError builds a typed "not_found" error for lookups that fail
// without an HTTP status to derive one from — graphql answers a missing resource
// with 200 and a null data field, so callers must tag it themselves or agents
// get an error object with no code. Status is deliberately left unset rather
// than faked as 404, since no 404 was received on the wire.
func NewNotFoundError(format string, args ...interface{}) *APIError {
	return &APIError{Message: fmt.Sprintf(format, args...), Code: "not_found"}
}

// codeForStatus maps an HTTP status to a stable, lowercase error code.
func codeForStatus(status int) string {
	switch status {
	// rest v2 answers a schema-invalid body with 422 where v1 used 400; both are
	// the caller's input, so they share a code.
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		return "bad_request"
	case http.StatusUnauthorized:
		return "unauthorized"
	case http.StatusForbidden:
		return "forbidden"
	case http.StatusNotFound:
		return "not_found"
	case http.StatusConflict:
		return "conflict"
	case http.StatusTooManyRequests:
		return "rate_limited"
	}
	switch {
	case status >= 500:
		return "server_error"
	case status != 0:
		return "api_error"
	default:
		return ""
	}
}

// sanitizeAPICode normalizes a server-provided error code. The value is
// echoed verbatim into the JSON error object on stderr (see output.Error), so
// a response-sized or credential-bearing "code" must not pass through: only
// the conventional machine-code shape (lowercase snake/kebab, single line,
// bounded length) is accepted; anything else is dropped and the code is
// derived from the status instead.
func sanitizeAPICode(code string) string {
	code = strings.ToLower(strings.TrimSpace(code))
	// long enough for any real machine code, too short for payload.
	if code == "" || len(code) > 64 || strings.ContainsAny(code, "\r\n") {
		return ""
	}
	for _, r := range code {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '_', r == '.', r == '-':
		default:
			return ""
		}
	}
	return code
}

// parseAPIError builds a structured APIError from a non-2xx response body. It
// unwraps the common {"error": "..."} / {"message": "..."} envelope so the
// message is not double-encoded (e.g. `api error: {"error":"pod not found"}`),
// and preserves any explicit code the API returned.
func parseAPIError(body []byte, status int) *APIError {
	apiErr := &APIError{Status: status}

	trimmed := bytes.TrimSpace(body)
	if len(trimmed) > 0 && trimmed[0] == '{' {
		var envelope struct {
			Error   string `json:"error"`
			Message string `json:"message"`
			Detail  string `json:"detail"`
			Code    string `json:"code"`
			// raw, so an errors[] of objects (or a string) can't fail the
			// decode and throw away the message and code with it.
			Errors json.RawMessage `json:"errors"`
		}
		if err := json.Unmarshal(trimmed, &envelope); err == nil {
			switch {
			case envelope.Error != "":
				apiErr.Message = ErrorMessageExcerpt(envelope.Error)
			case envelope.Message != "":
				apiErr.Message = ErrorMessageExcerpt(envelope.Message)
			case envelope.Detail != "":
				// fastapi-style bodies use "detail"; without this the whole blob
				// used to become the message.
				apiErr.Message = envelope.Detail
				// rest v2 puts the actionable part of a 422 ("additional
				// properties 'x' not allowed") in errors[], with only a generic
				// "Request validation failed." in detail.
				var details []string
				if json.Unmarshal(envelope.Errors, &details) == nil && len(details) > 0 {
					apiErr.Message += " " + strings.Join(details, "; ")
				}
				// bound the joined text as a whole, after the parts are combined.
				apiErr.Message = ErrorMessageExcerpt(apiErr.Message)
			}
			// normalize an explicit api code to the lowercase vocabulary,
			// dropping anything that is not a machine-code shape.
			apiErr.Code = sanitizeAPICode(envelope.Code)
		}
	}

	// a json body we could not find a message in must NOT be dumped verbatim:
	// that reproduces the double-encoded `{"error":"{\"detail\":...}"}` shape this
	// package exists to remove, and contradicts the documented contract that the
	// message is never a nested json blob. Fall back to the status instead.
	trimmedBody := strings.TrimSpace(string(body))
	if apiErr.Message == "" && (len(trimmedBody) == 0 || trimmedBody[0] == '{' || trimmedBody[0] == '[') {
		apiErr.Message = fmt.Sprintf("api request failed with status %d", status)
	}
	if apiErr.Message == "" {
		apiErr.Message = ErrorBodyExcerpt([]byte(trimmedBody))
	}
	if apiErr.Message == "" {
		apiErr.Message = fmt.Sprintf("api request failed with status %d", status)
	}

	return apiErr
}

// GraphQLError is a structured error from a GraphQL response. GraphQL commonly
// returns HTTP 200 with an {"errors":[{message}]} body, so Message is the
// unwrapped errors[0].message rather than the raw envelope. It carries a stable
// code so agents can branch on graphql failures the same way as REST ones.
type GraphQLError struct {
	Message string
	Status  int
}

// Error implements the error interface, preserving the historical
// "graphql error: <message>" text.
func (e *GraphQLError) Error() string { return "graphql error: " + e.Message }

// ErrorCode returns the stable code for a graphql failure.
func (e *GraphQLError) ErrorCode() string { return "graphql_error" }

// HTTPStatus returns the HTTP status associated with the error (0 when the
// failure came back inside a 200 response body).
func (e *GraphQLError) HTTPStatus() int { return e.Status }

// newGraphQLError wraps an already-unwrapped graphql message.
func newGraphQLError(message string) *GraphQLError {
	return &GraphQLError{Message: ErrorMessageExcerpt(message)}
}

// parseGraphQLHTTPError builds a GraphQLError from a non-200 graphql HTTP
// response, unwrapping the errors/error envelope so the body is not
// double-encoded into the message string.
func parseGraphQLHTTPError(body []byte, status int) *GraphQLError {
	msg := extractGraphQLMessage(body)
	if msg == "" {
		msg = ErrorBodyExcerpt(bytes.TrimSpace(body))
	}
	if msg == "" {
		msg = fmt.Sprintf("request failed with status %d", status)
	}
	return &GraphQLError{Message: msg, Status: status}
}

// extractGraphQLMessage pulls the first human-readable message out of a graphql
// error body ({"errors":[{message}]} or {"error"/"message":...}), or "" when
// the body is not that shape.
func extractGraphQLMessage(body []byte) string {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return ""
	}
	var env struct {
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
		Error   string `json:"error"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(trimmed, &env); err != nil {
		return ""
	}
	if len(env.Errors) > 0 && env.Errors[0].Message != "" {
		return ErrorMessageExcerpt(env.Errors[0].Message)
	}
	if env.Error != "" {
		return ErrorMessageExcerpt(env.Error)
	}
	return ErrorMessageExcerpt(env.Message)
}
