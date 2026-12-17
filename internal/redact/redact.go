// Package redact removes secrets that ride along in URLs (presigned-URL
// signatures, credentials, userinfo) from text and errors before they are
// printed or logged.
//
// Presigned object-storage URLs are bearer credentials: anyone holding one can
// perform the signed operation until it expires. Go's *url.Error quotes the full
// URL, and storage/API error bodies often echo it, so error output has to be
// scrubbed at the point where those errors are produced.
package redact

import (
	"errors"
	"net/url"
	"regexp"
	"strings"
)

// Placeholder replaces every redacted secret value.
const Placeholder = "REDACTED"

// urlPattern matches an http(s) URL embedded in text. Backslash is deliberately
// part of the match so JSON-escaped separators such as "\u0026" do not end the
// URL early and leave the tail of the query string behind.
var urlPattern = regexp.MustCompile(`(?i)https?://[^\s"'<>]+`)

// secretParamPattern matches well-known signing parameters outside of a
// well-formed URL, e.g. in a body excerpt that was cut off mid-URL or in a URL
// without a scheme. Bare Credential pairs with the provider-prefixed forms: an
// S3-style error can echo the Authorization header's Credential=... scope (or
// its MinIO-style credential field) without an X-Amz-/X-Goog- prefix.
var secretParamPattern = regexp.MustCompile(
	`(?i)\b(X-Amz-(?:Signature|Credential|Security-Token|Algorithm|Date|Expires|SignedHeaders)` +
		`|X-Goog-(?:Signature|Credential)|AWSAccessKeyId|Credential|Signature)=[^&\s"'<>\\]*`)

// URL returns raw reduced to scheme://host/path: userinfo, query string and
// fragment are dropped. A network-path reference ("//user:pw@host/p?q") is
// reduced the same way and stays scheme-relative ("//host/p"); a Location header
// may hold one, and net/http resolves it against the request's scheme. A value
// with no host is returned with everything from the first '?' or '#' removed,
// and with userinfo removed on a best-effort basis, never unchanged if it
// carried a query.
func URL(raw string) string {
	if u, err := url.Parse(raw); err == nil && u.Host != "" {
		u.User = nil
		u.RawQuery = ""
		u.ForceQuery = false
		u.Fragment = ""
		u.RawFragment = ""
		return u.String()
	}
	return stripURLText(raw)
}

// stripURLText removes userinfo, query and fragment from a URL-shaped string
// without parsing it. It handles an absolute URL ("scheme://authority/...") and
// a network-path reference ("//authority/...").
func stripURLText(s string) string {
	if i := strings.IndexAny(s, "?#"); i >= 0 {
		s = s[:i]
	}
	start := -1
	if scheme := strings.Index(s, "://"); scheme >= 0 {
		start = scheme + 3
	} else if strings.HasPrefix(s, "//") {
		start = 2
	}
	if start >= 0 {
		rest := s[start:]
		authority, _, _ := strings.Cut(rest, "/")
		if at := strings.LastIndexByte(authority, '@'); at >= 0 {
			s = s[:start] + rest[at+1:]
		}
	}
	return s
}

// Text redacts the secrets in free-form text: bearer tokens, rpa_ API keys and
// the configured API key are masked, every http(s) URL is reduced to
// scheme://host/path, and any leftover signing parameter keeps its name but
// loses its value.
func Text(s string) string {
	if s == "" {
		return s
	}
	s = maskTokens(s)
	s = urlPattern.ReplaceAllStringFunc(s, func(m string) string {
		// keep a trailing JSON escape ("\") that is not part of the URL.
		suffix := ""
		if trimmed, ok := strings.CutSuffix(m, `\`); ok {
			m = trimmed
			suffix = `\`
		}
		return stripURLText(m) + suffix
	})
	return secretParamPattern.ReplaceAllString(s, "${1}="+Placeholder)
}

// Error returns an error that carries the same chain as err (errors.Is and
// errors.As still work for its causes) but whose message has been redacted.
// Every *url.Error anywhere in the chain, including behind fmt.Errorf("%w") and
// errors.Join wrappers, has its URL field rewritten to scheme://host/path, so
// neither the message nor a typed errors.As lookup can recover the signature.
// A wrapper that sits above a *url.Error is replaced by a plain wrapper that
// keeps its (redacted) message and its causes, so errors.As to the wrapper's own
// concrete type no longer succeeds; wrappers with no *url.Error beneath them are
// kept as they are. Error(nil) is nil.
func Error(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := err.(*redactedError); ok { //nolint:errorlint // only an already-redacted outermost error is reused
		return err
	}
	_, clean := sanitizeChain(err)
	return wrapCause(errorText(err), clean)
}

// errorText renders err with the URL of every *url.Error in its chain reduced
// first (the quoted URL may contain characters, such as the spaces of a malformed
// URL, that end the text patterns early), then redacts the whole text.
func errorText(err error) string {
	msg := err.Error()
	walkChain(err, func(e error) {
		if ue, ok := e.(*url.Error); ok { //nolint:errorlint // every node of the chain is inspected on purpose
			clean := &url.Error{Op: ue.Op, URL: URL(ue.URL), Err: ue.Err}
			msg = strings.ReplaceAll(msg, ue.Error(), clean.Error())
		}
	})
	return Text(msg)
}

// walkChain calls fn on err and on every error reachable through Unwrap() error
// and Unwrap() []error, depth first.
func walkChain(err error, fn func(error)) {
	if err == nil {
		return
	}
	fn(err)
	switch u := err.(type) { //nolint:errorlint // walking the chain by hand
	case interface{ Unwrap() error }:
		walkChain(u.Unwrap(), fn)
	case interface{ Unwrap() []error }:
		for _, c := range u.Unwrap() {
			walkChain(c, fn)
		}
	}
}

// sanitizeChain returns err with every *url.Error in its chain replaced by a
// copy whose URL is redacted; changed is false (and err is returned as is) when
// the chain holds none.
func sanitizeChain(err error) (changed bool, clean error) {
	switch e := err.(type) { //nolint:errorlint // walking the chain by hand
	case nil:
		return false, nil
	case *url.Error:
		// Error(e.Err) also redacts the cause's own message, which can quote a URL.
		return true, &url.Error{Op: e.Op, URL: URL(e.URL), Err: Error(e.Err)}
	case interface{ Unwrap() error }:
		inner := e.Unwrap()
		ch, cleanInner := sanitizeChain(inner)
		if !ch {
			return false, err
		}
		return true, wrapCause(errorText(err), cleanInner)
	case interface{ Unwrap() []error }:
		children := e.Unwrap()
		cleaned := make([]error, len(children))
		found := false
		for i, c := range children {
			var ch bool
			ch, cleaned[i] = sanitizeChain(c)
			found = found || ch
		}
		if !found {
			return false, err
		}
		return true, wrapCauses(errorText(err), cleaned)
	}
	return false, err
}

// redactedError carries an already-redacted message and the (sanitized) cause. It
// also stands in for a single-cause wrapper above a sanitized *url.Error.
type redactedError struct {
	msg string
	err error
}

func (e *redactedError) Error() string { return e.msg }
func (e *redactedError) Unwrap() error { return e.err }

// joinError stands in for a multi-cause wrapper above a sanitized *url.Error.
type joinError struct {
	msg  string
	errs []error
}

func (e *joinError) Error() string   { return e.msg }
func (e *joinError) Unwrap() []error { return e.errs }

// A *url.Error answers Timeout and Temporary by asking its Err, and callers
// (retry logic, errors.As to net.Error) rely on both, so a wrapper that sits in
// a chain holding such an error has to keep answering them. A wrapper that does
// not sit above one must not gain the methods: it would then satisfy net.Error
// and look like a network failure to errors.As.

// timeoutError is a redactedError above a cause that reports Timeout/Temporary.
type timeoutError struct{ redactedError }

func (e *timeoutError) Timeout() bool   { return timeoutOf(e.err) }
func (e *timeoutError) Temporary() bool { return temporaryOf(e.err) }

// joinTimeoutError is a joinError above causes that report Timeout/Temporary.
type joinTimeoutError struct{ joinError }

func (e *joinTimeoutError) Timeout() bool   { return timeoutOf(errors.Join(e.errs...)) }
func (e *joinTimeoutError) Temporary() bool { return temporaryOf(errors.Join(e.errs...)) }

// wrapCause returns a wrapper carrying msg over cause, which answers
// Timeout/Temporary like cause does when something in cause's chain does.
func wrapCause(msg string, cause error) error {
	if hasNetMethods(cause) {
		return &timeoutError{redactedError{msg: msg, err: cause}}
	}
	return &redactedError{msg: msg, err: cause}
}

// wrapCauses is wrapCause for a multi-cause wrapper.
func wrapCauses(msg string, causes []error) error {
	if hasNetMethods(errors.Join(causes...)) {
		return &joinTimeoutError{joinError{msg: msg, errs: causes}}
	}
	return &joinError{msg: msg, errs: causes}
}

type (
	timeouter  interface{ Timeout() bool }
	temporizer interface{ Temporary() bool }
)

func hasNetMethods(err error) bool {
	var to timeouter
	var tmp temporizer
	return errors.As(err, &to) || errors.As(err, &tmp)
}

// timeoutOf reports Timeout() of the first error in err's chain that has it.
func timeoutOf(err error) bool {
	var to timeouter
	return errors.As(err, &to) && to.Timeout()
}

// temporaryOf reports Temporary() of the first error in err's chain that has it.
func temporaryOf(err error) bool {
	var tmp temporizer
	return errors.As(err, &tmp) && tmp.Temporary()
}
