package model

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/runpod/runpodctl/api"
	"github.com/runpod/runpodctl/internal/configenv"
	"github.com/runpod/runpodctl/internal/redact"
	"github.com/spf13/viper"
)

const testPresignedQuery = "?partNumber=1&uploadId=U1&X-Amz-Algorithm=AWS4-HMAC-SHA256" +
	"&X-Amz-Credential=AKIAEXAMPLE%2F20260101%2Fus-east-1%2Fs3%2Faws4_request" +
	"&X-Amz-Security-Token=TOKENVALUE&X-Amz-Signature=deadbeef0123456789"

func assertNoPresignedSecrets(t *testing.T, msg string) {
	t.Helper()
	for _, secret := range []string{"deadbeef", "AKIAEXAMPLE", "TOKENVALUE"} {
		if strings.Contains(msg, secret) {
			t.Fatalf("error output leaks %q:\n%s", secret, msg)
		}
	}
}

func writeSmallArtifact(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "model.bin")
	if err := os.WriteFile(path, []byte("abcdef"), 0o600); err != nil {
		t.Fatalf("write artifact: %v", err)
	}
	return path
}

func TestCompleteModelUpload_ConnectionFailureRedactsPresignedURL(t *testing.T) {
	fastUploadBackoff(t)
	closed := httptest.NewServer(http.NotFoundHandler())
	partURL := closed.URL + "/bucket/key.bin" + testPresignedQuery
	closed.Close() // every attempt fails at connect, so *url.Error quotes the URL

	err := completeModelUploadWithProgress(&api.ModelRepoUpload{
		PartSizeBytes: 6,
		CompleteURL:   closed.URL + "/complete" + testPresignedQuery,
		Parts:         []*api.ModelRepoUploadPart{{PartNumber: 1, URL: partURL}},
	}, writeSmallArtifact(t), nil)
	if err == nil {
		t.Fatal("expected a connection failure")
	}
	assertNoPresignedSecrets(t, err.Error())
	if strings.Contains(err.Error(), "uploadId") || strings.Contains(err.Error(), "?") {
		t.Fatalf("the query string should be dropped entirely: %v", err)
	}
	if !strings.Contains(err.Error(), "/bucket/key.bin") {
		t.Fatalf("the host/path should stay for diagnosis: %v", err)
	}
}

func TestCompleteModelUpload_MalformedPresignedURLRedacted(t *testing.T) {
	err := completeModelUploadWithProgress(&api.ModelRepoUpload{
		PartSizeBytes: 6,
		CompleteURL:   "http://127.0.0.1:1",
		Parts:         []*api.ModelRepoUploadPart{{PartNumber: 1, URL: "https://bad host/key" + testPresignedQuery}},
	}, writeSmallArtifact(t), nil)
	if err == nil {
		t.Fatal("expected a request-construction failure")
	}
	assertNoPresignedSecrets(t, err.Error())
}

const s3ErrorBody = `<?xml version="1.0" encoding="UTF-8"?>
<Error><Code>SignatureDoesNotMatch</Code><Message>The request signature we calculated does not match the signature you provided.</Message>` +
	`<AWSAccessKeyId>AKIAEXAMPLE</AWSAccessKeyId><StringToSign>AWS4-HMAC-SHA256 deadbeef0123456789</StringToSign>` +
	`<SignatureProvided>deadbeef0123456789</SignatureProvided><RequestId>R1</RequestId></Error>`

func writeS3ErrorBody(t *testing.T, w http.ResponseWriter) {
	t.Helper()
	if _, err := w.Write([]byte(s3ErrorBody)); err != nil {
		t.Errorf("write error body: %v", err)
	}
}

func TestCompleteModelUpload_StorageErrorBodyIsSummarized(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		writeS3ErrorBody(t, w)
	}))
	t.Cleanup(server.Close)

	err := completeModelUploadWithProgress(&api.ModelRepoUpload{
		PartSizeBytes: 6,
		CompleteURL:   server.URL,
		Parts:         []*api.ModelRepoUploadPart{{PartNumber: 1, URL: server.URL + testPresignedQuery}},
	}, writeSmallArtifact(t), nil)
	if err == nil {
		t.Fatal("expected a 403 to fail the upload")
	}
	msg := err.Error()
	assertNoPresignedSecrets(t, msg)
	for _, leak := range []string{"StringToSign", "SignatureProvided", "<Error>"} {
		if strings.Contains(msg, leak) {
			t.Fatalf("raw storage body leaked %q: %s", leak, msg)
		}
	}
	if !strings.Contains(msg, "status 403") || !strings.Contains(msg, "SignatureDoesNotMatch") ||
		!strings.Contains(msg, "request signature we calculated") {
		t.Fatalf("status, code and message should remain: %s", msg)
	}
}

func TestCompleteModelUpload_CompletionErrorBodyIsSummarized(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut {
			drainRequestBody(t, r)
			w.Header().Set("ETag", `"etag"`)
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusBadRequest)
		writeS3ErrorBody(t, w)
	}))
	t.Cleanup(server.Close)

	err := completeModelUploadWithProgress(&api.ModelRepoUpload{
		PartSizeBytes: 6,
		CompleteURL:   server.URL + "/complete" + testPresignedQuery,
		Parts:         []*api.ModelRepoUploadPart{{PartNumber: 1, URL: server.URL}},
	}, writeSmallArtifact(t), nil)
	if err == nil {
		t.Fatal("expected the completion failure")
	}
	assertNoPresignedSecrets(t, err.Error())
	if strings.Contains(err.Error(), "StringToSign") || !strings.Contains(err.Error(), "SignatureDoesNotMatch") {
		t.Fatalf("unexpected message: %v", err)
	}
}

func TestModelUploadErrorSnippet(t *testing.T) {
	cases := []struct {
		name, body, want string
		notWant          []string
	}{
		{"empty", "", "", nil},
		{"code only", "<Error><Code>AccessDenied</Code></Error>", "AccessDenied", nil},
		{"plain text echoing a URL", "bad request for https://h.example/k" + testPresignedQuery,
			"bad request for https://h.example/k", []string{"deadbeef", "AKIAEXAMPLE"}},
		{"truncated mid-signature", "see https://h.example/k?X-Amz-Signature=deadbeef01", "see https://h.example/k", []string{"deadbeef"}},
		{"unterminated xml", "<Error><Code>Slow</Code><Message>cut off", "Slow", nil},
		{"namespaced code beside an unrecognized element, unwrapped",
			`<Code xmlns="urn:x">AccessDenied</Code><SignatureProvided>deadbeef</SignatureProvided>`,
			"AccessDenied", []string{"deadbeef", "SignatureProvided"}},
		{"namespaced code inside an Error document",
			`<Error><Code xmlns="urn:x">AccessDenied</Code><SignatureProvided>deadbeef</SignatureProvided></Error>`,
			"AccessDenied", []string{"deadbeef", "SignatureProvided"}},
		{"namespaced error document", `<?xml version="1.0"?><Error xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><Code>SignatureDoesNotMatch</Code><Message>bad signature</Message><AWSAccessKeyId>AKIAEXAMPLE</AWSAccessKeyId><StringToSign>deadbeef</StringToSign></Error>`,
			"SignatureDoesNotMatch: bad signature", []string{"deadbeef", "AKIAEXAMPLE", "StringToSign"}},
		{"ErrorResponse document with code and message",
			`<ErrorResponse><Code>AccessDenied</Code><Message>no</Message></ErrorResponse>`,
			"AccessDenied: no", []string{"deadbeef"}},
		{"ErrorResponse document without allowlisted fields is never echoed",
			`<ErrorResponse><SignatureProvided>deadbeef</SignatureProvided></ErrorResponse>`,
			unrecognizedXMLErrorText, []string{"deadbeef", "SignatureProvided"}},
		{"xml without code or message", `<Error><SignatureProvided>deadbeef</SignatureProvided></Error>`,
			unrecognizedXMLErrorText, []string{"deadbeef", "SignatureProvided"}},
		{"xml behind a plain-text prefix", `oops <Error><StringToSign>deadbeef</StringToSign></Error>`,
			unrecognizedXMLErrorText, []string{"deadbeef"}},
		{"storage error document embedded in JSON", `{"detail":"<Error><Code>AccessDenied</Code><Message>no</Message><SignatureProvided>deadbeef</SignatureProvided></Error>"}`,
			"AccessDenied: no", []string{"deadbeef", "SignatureProvided"}},
		{"standalone Code element after a plain-text prefix",
			`oops <Code>AccessDenied</Code><SignatureProvided>deadbeef</SignatureProvided>`,
			"AccessDenied", []string{"deadbeef", "SignatureProvided"}},
		{"standalone leaking element after a plain-text prefix",
			`oops <SignatureProvided>deadbeef</SignatureProvided>`,
			unrecognizedXMLErrorText, []string{"deadbeef", "SignatureProvided"}},
		{"ErrorResponse embedded in JSON",
			`{"detail":"<ErrorResponse><Code>AccessDenied</Code><Message>no</Message><SignatureProvided>deadbeef</SignatureProvided></ErrorResponse>"}`,
			"AccessDenied: no", []string{"deadbeef", "SignatureProvided"}},
		{"HTML page wrapping a storage error document",
			`<html><body><Error><StringToSign>deadbeef</StringToSign></Error></body></html>`,
			unrecognizedXMLErrorText, []string{"deadbeef", "StringToSign"}},
		// the strict decode stops at the first malformed token, so each of these
		// hides the storage document from the structural scan; the lexical
		// backstop on the storage element names must keep the body from being
		// echoed.
		{"storage document after a bare '&' in a plain-text prefix",
			`upstream failed & retrying <Error><Code>AccessDenied</Code><SignatureProvided>deadbeefcafe</SignatureProvided></Error>`,
			unrecognizedXMLErrorText, []string{"deadbeefcafe", "SignatureProvided"}},
		{"storage document after a stray '<' in a plain-text prefix",
			`proxy said 1 < 2 <Error><SignatureProvided>deadbeefcafe</SignatureProvided></Error>`,
			unrecognizedXMLErrorText, []string{"deadbeefcafe", "SignatureProvided"}},
		// the structural scan matches the element's local name, so a namespace
		// prefix does not hide the document from the lexical backstop either.
		{"namespace-prefixed storage document after a plain-text prefix",
			`upstream & <s3:Error><s3:SignatureProvided>deadbeefcafe</s3:SignatureProvided></s3:Error>`,
			unrecognizedXMLErrorText, []string{"deadbeefcafe", "SignatureProvided"}},
		{"HTML page with a prefixed storage document behind a void tag",
			`<!DOCTYPE html><html><head><meta charset="utf-8"></head><body><ns:Error><ns:StringToSign>deadbeefcafe</ns:StringToSign></ns:Error></body></html>`,
			unrecognizedXMLErrorText, []string{"deadbeefcafe", "StringToSign"}},
		{"HTML page with a void tag wrapping a storage document",
			`<!DOCTYPE html><html><head><meta charset="utf-8"></head><body><Error><StringToSign>deadbeefcafe</StringToSign></Error></body></html>`,
			unrecognizedXMLErrorText, []string{"deadbeefcafe", "StringToSign"}},
		{"HTML page with an entity before a storage document",
			`<html><head><meta charset="utf-8"></head><body>&nbsp;<Error><StringToSign>deadbeefcafe</StringToSign></Error></body></html>`,
			unrecognizedXMLErrorText, []string{"deadbeefcafe", "StringToSign"}},
		// the structural scan stops at the first malformed token, so each of
		// these hides the storage document from it; the lexical backstop on
		// the signing element names must still keep the body from being echoed.
		{"storage document after a stray angle bracket in a plain-text prefix",
			`proxy said 1 < 2 <Error><SignatureProvided>deadbeef</SignatureProvided></Error>`,
			unrecognizedXMLErrorText, []string{"deadbeef", "SignatureProvided"}},
		{"HTML page with unbalanced markup wrapping a storage document",
			`<html><body><p>bad gateway<br></p><Error><StringToSign>deadbeef</StringToSign></Error></body></html>`,
			unrecognizedXMLErrorText, []string{"deadbeef", "StringToSign"}},
		{"HTML page quoting an entity-escaped storage document",
			`<html><body><pre>&lt;Error&gt;&lt;StringToSign&gt;deadbeef&lt;/StringToSign&gt;&lt;/Error&gt;</pre></body></html>`,
			unrecognizedXMLErrorText, []string{"deadbeef", "StringToSign"}},
		{"JSON-escaped storage document",
			`{"detail":"\u003cError\u003e\u003cSignatureProvided\u003edeadbeef\u003c/SignatureProvided\u003e\u003c/Error\u003e"}`,
			unrecognizedXMLErrorText, []string{"deadbeef", "SignatureProvided"}},
		{"storage document with JSON-escaped attribute quotes",
			`{"detail":"<Error xmlns=\"urn:x\"><SignatureProvided>deadbeef</SignatureProvided></Error>"}`,
			unrecognizedXMLErrorText, []string{"deadbeef", "SignatureProvided"}},
		{"S3 byte-dump signing elements",
			`oops < <StringToSignBytes>64 65 61 64</StringToSignBytes><CanonicalRequestBytes>50 55</CanonicalRequestBytes>`,
			unrecognizedXMLErrorText, []string{"64 65 61 64", "StringToSignBytes"}},
		{"storage document with uppercase-escaped markup",
			`proxy said: &LT;StringToSign&GT;deadbeef&LT;/StringToSign&GT;`,
			unrecognizedXMLErrorText, []string{"deadbeef", "StringToSign"}},
		{"storage document with decimal character references",
			`proxy said: &#60;SignatureProvided&#62;deadbeef&#60;/SignatureProvided&#62;`,
			unrecognizedXMLErrorText, []string{"deadbeef", "SignatureProvided"}},
		{"storage document with hex character references",
			`proxy said: &#x3c;CanonicalRequest&#x3e;deadbeef&#x3c;/CanonicalRequest&#x3e;`,
			unrecognizedXMLErrorText, []string{"deadbeef", "CanonicalRequest"}},
		{"storage document double-escaped inside a proxy page",
			`proxy said: &amp;lt;StringToSign&amp;gt;deadbeef&amp;lt;/StringToSign&amp;gt;`,
			unrecognizedXMLErrorText, []string{"deadbeef", "StringToSign"}},
		{"percent-encoded storage document",
			`proxy said: %3CStringToSignBytes%3Edeadbeef%3C/StringToSignBytes%3E`,
			unrecognizedXMLErrorText, []string{"deadbeef", "StringToSignBytes"}},
		{"storage signing material as a JSON object",
			`{"StringToSign":"AWS4-HMAC-SHA256 deadbeef0123456789","AWSAccessKeyId":"AKIAEXAMPLE"}`,
			unrecognizedXMLErrorText, []string{"deadbeef", "AKIAEXAMPLE", "StringToSign"}},
		{"storage signing material as an assignment",
			`StringToSign=AWS4-HMAC-SHA256 deadbeef0123456789`,
			unrecognizedXMLErrorText, []string{"deadbeef", "StringToSign"}},
		{"HTML page echoing a storage document in its title is withheld whole",
			`<html><head><title>failed: &#60;StringToSign&#62;deadbeef&#60;/StringToSign&#62;</title></head><body><h1>Bad Gateway</h1></body></html>`,
			unrecognizedXMLErrorText, []string{"deadbeef", "StringToSign", "Bad Gateway"}},
		// a signing field written as bare words (no tag, quote or '=') is not
		// seen by the lexical scans, so the title/h1 text itself is checked.
		{"HTML page naming a signing field in its title text is withheld whole",
			`<html><head><title>AWSAccessKeyId AKIAdeadbeef</title></head><body><h1>Bad Gateway</h1></body></html>`,
			unrecognizedXMLErrorText, []string{"AWSAccessKeyId", "AKIAdeadbeef", "Bad Gateway"}},
		{"HTML page naming a signing field in its first heading is withheld whole",
			`<html><head><title>Proxy Error</title></head><body><h1>failed: AWSAccessKeyId AKIAdeadbeef</h1></body></html>`,
			unrecognizedXMLErrorText, []string{"AWSAccessKeyId", "AKIAdeadbeef", "Proxy Error"}},
		{"HTML page naming a signing field through character references in its title",
			`<html><head><title>failed &#65;WSAccessKeyId AKIAdeadbeef</title></head><body><h1>Bad Gateway</h1></body></html>`,
			unrecognizedXMLErrorText, []string{"AKIAdeadbeef", "Bad Gateway"}},
		{"HTML title naming a signing field inside a JSON wrapper",
			`{"detail":"<html><head><title>failed AWSAccessKeyId AKIAdeadbeef</title></head></html>"}`,
			unrecognizedXMLErrorText, []string{"AWSAccessKeyId", "AKIAdeadbeef"}},
		// letter case is not a hiding place either: the signing names fold on
		// both scans.
		{"lowercase signing element after a plain-text prefix",
			`oops <stringtosign>deadbeef</stringtosign>`,
			unrecognizedXMLErrorText, []string{"deadbeef", "stringtosign"}},
		{"uppercase signing element after a plain-text prefix",
			`oops <SIGNATUREPROVIDED>deadbeef</SIGNATUREPROVIDED>`,
			unrecognizedXMLErrorText, []string{"deadbeef", "SIGNATUREPROVIDED"}},
		{"HTML page wrapping a lowercase signing element",
			`<html><body><stringtosign>deadbeef</stringtosign></body></html>`,
			unrecognizedXMLErrorText, []string{"deadbeef", "stringtosign"}},
		{"lowercase signing element encoded as entities",
			`proxy said &lt;stringtosign&gt;deadbeef&lt;/stringtosign&gt;`,
			unrecognizedXMLErrorText, []string{"deadbeef", "stringtosign"}},
		{"lowercase storage signing material as a JSON object",
			`{"stringtosign":"deadbeef","awsaccesskeyid":"AKIAEXAMPLE"}`,
			unrecognizedXMLErrorText, []string{"deadbeef", "AKIAEXAMPLE", "stringtosign"}},
		{"lowercase storage signing material as an assignment",
			`canonicalrequest=deadbeef`,
			unrecognizedXMLErrorText, []string{"deadbeef", "canonicalrequest"}},
		// the provider presign names (X-Amz-*/X-Goog-*) are withheld like the
		// document signing names in their element, escaped and bare-word
		// forms; only the name=value form keeps an excerpt, with the value
		// redacted in place, because that is the shape the name takes in a
		// presigned URL's query string.
		{"provider presign element after a plain-text prefix",
			`oops <X-Amz-Signature>deadbeef</X-Amz-Signature>`,
			unrecognizedXMLErrorText, []string{"deadbeef", "X-Amz-Signature"}},
		{"lowercase provider presign element after a plain-text prefix",
			`oops <x-amz-signature>deadbeef</x-amz-signature>`,
			unrecognizedXMLErrorText, []string{"deadbeef", "x-amz-signature"}},
		{"HTML page wrapping a provider presign element",
			`<html><body><X-Goog-Signature>deadbeef</X-Goog-Signature></body></html>`,
			unrecognizedXMLErrorText, []string{"deadbeef", "X-Goog-Signature"}},
		{"provider presign element with percent-encoded brackets",
			`proxy said: %3CX-Amz-Credential%3Edeadbeef%3C/X-Amz-Credential%3E`,
			unrecognizedXMLErrorText, []string{"deadbeef", "X-Amz-Credential"}},
		{"provider presign element with JSON unicode-escaped brackets",
			`{"detail":"\u003cX-Amz-Security-Token\u003edeadbeef\u003c/X-Amz-Security-Token\u003e"}`,
			unrecognizedXMLErrorText, []string{"deadbeef", "X-Amz-Security-Token"}},
		{"provider presign material as a JSON object",
			`{"X-Amz-Signature":"deadbeef0123456789","X-Goog-Credential":"AKIAEXAMPLE"}`,
			unrecognizedXMLErrorText, []string{"deadbeef", "AKIAEXAMPLE", "X-Amz-Signature", "X-Goog-Credential"}},
		{"plain text naming a provider presign field as bare words is withheld",
			`see X-Goog-Signature deadbeef here`,
			unrecognizedXMLErrorText, []string{"X-Goog-Signature", "deadbeef"}},
		{"JSON page title naming a provider presign field is withheld",
			`{"detail":"<title>X-Amz-Signature deadbeef</title>"}`,
			unrecognizedXMLErrorText, []string{"X-Amz-Signature", "deadbeef"}},
		{"standalone provider presign assignment redacts the value in place",
			`X-Amz-Signature=deadbeef0123456789`,
			"X-Amz-Signature=" + redact.Placeholder, []string{"deadbeef"}},
		{"storage document carrying provider presign elements drops them",
			`<Error><Code>SignatureDoesNotMatch</Code><Message>bad signature</Message><X-Amz-Signature>deadbeef</X-Amz-Signature><X-Goog-Credential>AKIAEXAMPLE</X-Goog-Credential></Error>`,
			"SignatureDoesNotMatch: bad signature", []string{"deadbeef", "AKIAEXAMPLE", "X-Amz-Signature", "X-Goog-Credential"}},
		// a provider presign name MENTIONED in prose carries no value beside
		// it, so the message is echoed: the region-mismatch message names the
		// parameter it failed to parse, and the required-parameters message
		// lists the missing names. Withholding either loses the diagnostic.
		{"region mismatch message naming the presign parameter echoes",
			`<Error><Code>AuthorizationQueryParametersError</Code><Message>Error parsing the X-Amz-Credential parameter; the region 'us-east-1' is wrong; expecting 'us-west-2'</Message></Error>`,
			"AuthorizationQueryParametersError: Error parsing the X-Amz-Credential parameter; the region 'us-east-1' is wrong; expecting 'us-west-2'", nil},
		{"required-parameters message listing presign parameter names echoes",
			`<Error><Code>AuthorizationQueryParametersError</Code><Message>Query-string authentication version 4 requires the X-Amz-Algorithm, X-Amz-Credential, X-Amz-Signature, X-Amz-Date and X-Amz-SignedHeaders parameters</Message></Error>`,
			"AuthorizationQueryParametersError: Query-string authentication version 4 requires the X-Amz-Algorithm, X-Amz-Credential, X-Amz-Signature, X-Amz-Date and X-Amz-SignedHeaders parameters", nil},
		{"plain text mentioning a presign parameter in prose echoes",
			`Error parsing the X-Amz-Credential parameter; the region 'us-east-1' is wrong; expecting 'us-west-2'`,
			`Error parsing the X-Amz-Credential parameter; the region 'us-east-1' is wrong; expecting 'us-west-2'`, nil},
		{"region mismatch message without the trailing expecting clause echoes",
			`Error parsing the X-Amz-Credential parameter; the region 'us-east-1' is wrong`,
			`Error parsing the X-Amz-Credential parameter; the region 'us-east-1' is wrong`, nil},
		// a value beside the name stays withheld: inside an allowlisted
		// element, and when "parameter" glues the name to an assignment.
		{"presign field named beside its value inside the Message element is withheld whole",
			`<Error><Code>SignatureDoesNotMatch</Code><Message>X-Amz-Signature deadbeefcafe</Message></Error>`,
			unrecognizedXMLErrorText, []string{"deadbeefcafe", "X-Amz-Signature"}},
		{"presign name glued to a value through the word parameter is withheld",
			`see X-Amz-Credential parameter=deadbeef`,
			unrecognizedXMLErrorText, []string{"deadbeef"}},
		// the prose exemption covers only the AWS sentences: a value after
		// "parameter" (quoted, after ':', or as a bare token) or after list
		// punctuation that does not continue a list of presign names stays
		// withheld, inside <Message>, in plain text and in JSON alike.
		{"presign name with parameter then a quoted credential scope is withheld",
			`<Error><Code>AuthorizationQueryParametersError</Code><Message>X-Amz-Credential parameter 'AKIAIOSFODNN7EXAMPLE/20260101/us-east-1/s3/aws4_request' is malformed</Message></Error>`,
			unrecognizedXMLErrorText, []string{"AKIAIOSFODNN7EXAMPLE", "X-Amz-Credential"}},
		{"presign name with parameter colon value is withheld",
			`<Error><Code>SignatureDoesNotMatch</Code><Message>invalid X-Amz-Signature parameter: deadbeefcafe</Message></Error>`,
			unrecognizedXMLErrorText, []string{"deadbeefcafe", "X-Amz-Signature"}},
		{"presign name with comma then a value inside Message is withheld",
			`<Error><Code>SignatureDoesNotMatch</Code><Message>X-Amz-Signature, deadbeefcafe</Message></Error>`,
			unrecognizedXMLErrorText, []string{"deadbeefcafe", "X-Amz-Signature"}},
		{"plain text presign name with semicolon then a value is withheld",
			`X-Amz-Signature; deadbeefcafe`,
			unrecognizedXMLErrorText, []string{"deadbeefcafe"}},
		{"json presign name with parameters then a token is withheld",
			`{"detail":"X-Amz-Security-Token parameters FwoGZXIvYXdzEXAMPLETOKEN"}`,
			unrecognizedXMLErrorText, []string{"FwoGZXIvYXdzEXAMPLETOKEN"}},
		{"presign name with parameter semicolon then a hex run is withheld",
			`X-Amz-Signature parameter; deadbeefcafe`,
			unrecognizedXMLErrorText, []string{"deadbeefcafe"}},
		// the "parameter" clause continuation is an allowlist of the AWS
		// sentences, not a "first token reads as prose" test: a credential can
		// stand in the second token ("parameter; got AKIA..."), so a prose
		// first word is not enough and any other continuation withholds, in
		// plain text like inside <Message>.
		{"presign name with parameter then a prose first word and a credential scope is withheld",
			`Error parsing the X-Amz-Credential parameter; got AKIAIOSFODNN7EXAMPLE/20260101/us-east-1/s3/aws4_request`,
			unrecognizedXMLErrorText, []string{"AKIAIOSFODNN7EXAMPLE", "X-Amz-Credential"}},
		{"presign name with parameter then a prose first word and a session token is withheld",
			`X-Amz-Security-Token parameter; token FwoGZXIvYXdzEXAMPLETOKEN`,
			unrecognizedXMLErrorText, []string{"FwoGZXIvYXdzEXAMPLETOKEN", "X-Amz-Security-Token"}},
		{"presign name with parameter comma then a prose first word and a signature is withheld",
			`X-Amz-Signature parameter, was 9f8e7d6c5b4a39281706`,
			unrecognizedXMLErrorText, []string{"9f8e7d6c5b4a39281706", "X-Amz-Signature"}},
		{"presign name with an AWS sentence first word and a value after it is withheld",
			`X-Amz-Signature parameter; expecting AKIAIOSFODNN7EXAMPLE`,
			unrecognizedXMLErrorText, []string{"AKIAIOSFODNN7EXAMPLE", "X-Amz-Signature"}},
		{"presign name with a period then more text is withheld",
			`X-Amz-Signature. deadbeefcafe`,
			unrecognizedXMLErrorText, []string{"deadbeefcafe"}},
		{"presign name with comma then a value dressed as a presign name is withheld",
			`X-Amz-Signature, X-Amz-deadbeef01`,
			unrecognizedXMLErrorText, []string{"deadbeef01"}},
		// the quoted slots of the AWS sentences accept only a region-shaped
		// name: a 64-hex SigV4 signature or a lowercased access key id in a
		// slot is withheld, while real region names (including a GovCloud
		// region) still echo.
		{"presign expecting clause quoting a 64-hex signature is withheld",
			`X-Amz-Signature parameter; expecting '9f8e7d6c5b4a39281706f5e4d3c2b1a09f8e7d6c5b4a39281706f5e4d3c2b1a0'`,
			unrecognizedXMLErrorText, []string{"9f8e7d6c5b4a39281706f5e4d3c2b1a09f8e7d6c5b4a39281706f5e4d3c2b1a0", "X-Amz-Signature"}},
		{"region mismatch quoting a 64-hex signature as the region is withheld",
			`Error parsing the X-Amz-Credential parameter; the region '9f8e7d6c5b4a39281706f5e4d3c2b1a09f8e7d6c5b4a39281706f5e4d3c2b1a0' is wrong`,
			unrecognizedXMLErrorText, []string{"9f8e7d6c5b4a39281706f5e4d3c2b1a09f8e7d6c5b4a39281706f5e4d3c2b1a0", "X-Amz-Credential"}},
		{"region mismatch quoting a 64-hex signature as the expected region is withheld",
			`<Error><Code>AuthorizationQueryParametersError</Code><Message>Error parsing the X-Amz-Credential parameter; the region 'us-east-1' is wrong; expecting '9f8e7d6c5b4a39281706f5e4d3c2b1a09f8e7d6c5b4a39281706f5e4d3c2b1a0'</Message></Error>`,
			unrecognizedXMLErrorText, []string{"9f8e7d6c5b4a39281706f5e4d3c2b1a09f8e7d6c5b4a39281706f5e4d3c2b1a0", "X-Amz-Credential"}},
		{"presign expecting clause quoting a lowercased access key id is withheld",
			`X-Amz-Credential parameter; expecting 'akiaiosfodnn7example'`,
			unrecognizedXMLErrorText, []string{"akiaiosfodnn7example", "X-Amz-Credential"}},
		{"region mismatch quoting a lowercased access key id is withheld",
			`Error parsing the X-Amz-Credential parameter; the region 'akiaiosfodnn7example' is wrong`,
			unrecognizedXMLErrorText, []string{"akiaiosfodnn7example", "X-Amz-Credential"}},
		{"region mismatch naming GovCloud regions echoes",
			`Error parsing the X-Amz-Credential parameter; the region 'us-gov-west-1' is wrong; expecting 'ap-southeast-2'`,
			`Error parsing the X-Amz-Credential parameter; the region 'us-gov-west-1' is wrong; expecting 'ap-southeast-2'`, nil},
		{"presign expecting clause quoting the auto region echoes",
			`X-Amz-Credential parameter; expecting 'auto'`,
			`X-Amz-Credential parameter; expecting 'auto'`, nil},
		// the sentence allowlist is anchored at end of text: trailing text
		// after a region message is not vetted, so the message is withheld
		// (no leak; the diagnostic is lost).
		{"region mismatch followed by a request id suffix is withheld",
			`Error parsing the X-Amz-Credential parameter; the region 'us-east-1' is wrong; expecting 'us-west-2' (request id ABC123)`,
			unrecognizedXMLErrorText, nil},
		{"region mismatch inside a JSON body is withheld",
			`{"error":"Error parsing the X-Amz-Credential parameter; the region 'us-east-1' is wrong; expecting 'us-west-2'","code":"AuthorizationQueryParametersError"}`,
			unrecognizedXMLErrorText, nil},
		{"malformed-credential message naming the presign parameter echoes",
			`<Error><Code>AuthorizationQueryParametersError</Code><Message>Error parsing the X-Amz-Credential parameter; incorrect date format.</Message></Error>`,
			"AuthorizationQueryParametersError: Error parsing the X-Amz-Credential parameter; incorrect date format.", nil},
		// a bare signing-field name is withheld in a plain or JSON body too, so
		// a value standing beside the name (the shape no tag/quote/'=' scan
		// sees) cannot ride along with the diagnostic excerpt.
		{"plain text naming a signing field as bare words is withheld",
			`check SignatureProvided against your key`,
			unrecognizedXMLErrorText, []string{"SignatureProvided"}},
		{"plain text naming a signing field before its value is withheld",
			`proxy said: StringToSign: AWS4-HMAC-SHA256 20250101 abc`,
			unrecognizedXMLErrorText, []string{"StringToSign", "AWS4-HMAC-SHA256"}},
		{"JSON value naming a signing field is withheld",
			`{"error":"StringToSign 'AWS4-HMAC-SHA256 20250101 abc'"}`,
			unrecognizedXMLErrorText, []string{"StringToSign", "AWS4-HMAC-SHA256"}},
		// the body-level bare-word scan sees through character references too,
		// like the element-text scan does: a gateway quoting the name as
		// entities cannot send the value beside it down the excerpt path.
		{"JSON value naming a signing field through a decimal character reference",
			`{"detail":"&#83;ignatureProvided deadbeef"}`,
			unrecognizedXMLErrorText, []string{"deadbeef", "ignatureProvided"}},
		{"JSON value naming a signing field through a hex character reference",
			`{"detail":"&#x53;ignatureProvided deadbeef"}`,
			unrecognizedXMLErrorText, []string{"deadbeef", "ignatureProvided"}},
		// the lexical marker follows any number of namespace prefixes, with the
		// ':' literal or entity-encoded, so a mangled prefix chain cannot route
		// the document's elements to the plain-text excerpt.
		{"storage marker tags with two namespace prefixes withhold the body",
			`prefix & <a:b:Error><a:b:Code>deadbeef</a:b:Code></a:b:Error>`,
			unrecognizedXMLErrorText, []string{"deadbeef"}},
		{"storage marker tags with entity-encoded namespace colons withhold the body",
			`prefix & <a&#58;b&#58;Code>deadbeef</a&#58;b&#58;Code>`,
			unrecognizedXMLErrorText, []string{"deadbeef"}},
		{"storage marker tags with a hex-encoded namespace colon withhold the body",
			`{"detail":"<a&#x3a;b:Code>deadbeef</a&#x3a;b:Code>"}`,
			unrecognizedXMLErrorText, []string{"deadbeef"}},
		// a bare Credential= assignment (no provider prefix) keeps its name but
		// loses its value, inside an allowlisted element too.
		{"credential assignment inside the Message element is masked",
			`<Error><Code>Bad</Code><Message>Credential=deadbeef/aaa</Message></Error>`,
			"Bad: Credential=" + redact.Placeholder, []string{"deadbeef/aaa"}},
		// a signing-field name inside an allowlisted element is withheld too:
		// the routed branch keeps <Code>/<Message> text, so the bare-word rule
		// has to run against it or the value beside the name rides along.
		{"signing field named inside the Message element is withheld whole",
			`<Error><Code>SignatureDoesNotMatch</Code><Message>SignatureProvided deadbeefcafe</Message></Error>`,
			unrecognizedXMLErrorText, []string{"deadbeefcafe", "SignatureProvided"}},
		{"signing field named inside the Code element is withheld whole",
			`<Error><Code>AWSAccessKeyId AKIAdeadbeef</Code><Message>nope</Message></Error>`,
			unrecognizedXMLErrorText, []string{"AKIAdeadbeef", "AWSAccessKeyId"}},
		{"malformed xml without code or message", `<Error><StringToSign>deadbeef</Str`,
			unrecognizedXMLErrorText, []string{"deadbeef"}},
		{"leading whitespace before the error document", "  \n<Error><Code>AccessDenied</Code></Error>",
			"AccessDenied", nil},
		{"BOM before the error document", "\uFEFF<Error><Code>AccessDenied</Code></Error>",
			"AccessDenied", nil},
		{"markup known by its Code element alone",
			`<Code only="attr">ignored</Code>`,
			"ignored", nil},
		{"proxy HTML error page echoes only title and h1",
			`<html><head><title>502 Bad Gateway</title></head><body><h1>Bad Gateway</h1><p>The proxy server received an invalid response.</p></body></html>`,
			"502 Bad Gateway: Bad Gateway", []string{"<html>", "<title>", "<body>", "invalid response"}},
		{"proxy HTML error page with only a title echoes just the title",
			`<html><head><title>503 Service Temporarily Unavailable</title></head><body><p>body text is not echoed</p></body></html>`,
			"503 Service Temporarily Unavailable", []string{"<title>", "body text"}},
		{"proxy HTML error page with neither title nor h1 falls back and echoes no body text",
			`<html><body><p>502 Bad Gateway from proxy, request line GET /x?a=b</p></body></html>`,
			unrecognizedXMLErrorText, []string{"502", "GET /x", "proxy"}},
		{"json body keeps its angle-bracket text", `{"message":"expected <Part> elements in request"}`,
			`{"message":"expected <Part> elements in request"}`, nil},
		// a bare Code start element routes the body to the storage scan even in
		// JSON prose, where nothing is decoded; the diagnostic text is withheld
		// rather than echoed, which is accepted (no signing material can leak).
		{"json text naming a Code element is withheld", `{"message":"missing <Code> element"}`,
			unrecognizedXMLErrorText, nil},
		{"JSON error fields without signing material stay verbatim",
			`{"Code":"AccessDenied","Message":"nope"}`,
			`{"Code":"AccessDenied","Message":"nope"}`, nil},
		{"code text carrying a signed url", `<Error><Code>Bad</Code><Message>see https://h.example/k` + strings.ReplaceAll(testPresignedQuery, "&", "&amp;") + `</Message></Error>`,
			"Bad: see https://h.example/k", []string{"deadbeef", "AKIAEXAMPLE"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := modelUploadErrorSnippet(strings.NewReader(tc.body))
			if !strings.HasPrefix(got, tc.want) {
				t.Fatalf("got %q, want prefix %q", got, tc.want)
			}
			for _, n := range tc.notWant {
				if strings.Contains(got, n) {
					t.Fatalf("got %q, must not contain %q", got, n)
				}
			}
		})
	}

	t.Run("bounded", func(t *testing.T) {
		got := modelUploadErrorSnippet(strings.NewReader(strings.Repeat("x", 10000)))
		if len([]rune(got)) > modelUploadErrorExcerptRunes+3 {
			t.Fatalf("excerpt not bounded: %d runes", len([]rune(got)))
		}
	})
}

// TestStorageXMLMarkerPatternCoversElementNames keeps storageXMLMarkerPattern in
// step with storageErrorElementNames: every element the structural scan treats as
// a storage marker must also be recognized lexically, or a body the strict
// decoder cannot read past would slip through to the plain-text path and echo
// the document.
func TestStorageXMLMarkerPatternCoversElementNames(t *testing.T) {
	for name := range storageErrorElementNames {
		open := "<" + name + ">"
		if !storageXMLMarkerPattern.MatchString(open) {
			t.Errorf("storageXMLMarkerPattern does not match %q", open)
		}
		closing := "</" + name + ">"
		if !storageXMLMarkerPattern.MatchString(closing) {
			t.Errorf("storageXMLMarkerPattern does not match %q", closing)
		}
		// a namespace prefix marks the same document, however many prefixes a
		// mangled chain carries and whether the ':' arrives literal or as a
		// character reference.
		for _, prefixed := range []string{
			"<s3:" + name + ">",
			"<a:b:" + name + ">",
			"<a&#58;b&#58;" + name + ">",
			"<a&#x3a;" + name + ">",
		} {
			if !storageXMLMarkerPattern.MatchString(prefixed) {
				t.Errorf("storageXMLMarkerPattern does not match %q", prefixed)
			}
		}
	}
}

// signingProbeCaseForms exercises each signing word in canonical, lower and
// upper case, since the scans fold letter case.
var signingProbeCaseForms = []struct {
	name string
	fold func(string) string
}{
	{"canonical", func(w string) string { return w }},
	{"lower", strings.ToLower},
	{"upper", strings.ToUpper},
}

// signingProbeEncodings builds word+value in every encoding a wrapper can
// quote it in, including bare words. The document signing names are withheld
// word-and-value in every one; the provider presign names in every one except
// "assignment" (see TestModelUploadErrorSnippetProviderSigningProbe).
var signingProbeEncodings = []struct {
	name  string
	build func(word, value string) string
}{
	{"tag", func(w, v string) string { return "<" + w + ">" + v + "</" + w + ">" }},
	{"entity tag", func(w, v string) string { return "&lt;" + w + "&gt;" + v + "&lt;/" + w + "&gt;" }},
	{"uppercase entity tag", func(w, v string) string { return "&LT;" + w + "&GT;" + v + "&LT;/" + w + "&GT;" }},
	{"double-escaped tag", func(w, v string) string { return "&amp;lt;" + w + "&amp;gt;" + v + "&amp;lt;/" + w + "&amp;gt;" }},
	{"decimal character reference tag", func(w, v string) string { return "&#60;" + w + "&#62;" + v + "&#60;/" + w + "&#62;" }},
	{"hex character reference tag", func(w, v string) string { return "&#x3c;" + w + "&#x3e;" + v + "&#x3c;/" + w + "&#x3e;" }},
	{"percent-encoded tag", func(w, v string) string { return "%3C" + w + "%3E" + v + "%3C/" + w + "%3E" }},
	{"json unicode-escaped tag", func(w, v string) string { return `\u003c` + w + `\u003e` + v + `\u003c/` + w + `\u003e` }},
	{"json object key", func(w, v string) string { return `"` + w + `":"` + v + `"` }},
	{"assignment", func(w, v string) string { return w + "=" + v }},
	{"bare words", func(w, v string) string { return w + " " + v }},
}

// signingProbeWrappers wraps an encoded word+value in every context a body
// can carry it.
var signingProbeWrappers = []struct {
	name string
	wrap func(encoded string) string
}{
	{"standalone", func(e string) string { return e }},
	{"plain-text prefix", func(e string) string { return "proxy said " + e }},
	{"json wrapper", func(e string) string { return `{"detail":"` + e + `"}` }},
	{"html page body", func(e string) string { return "<html><body>" + e + "</body></html>" }},
	{"html title", func(e string) string {
		return "<html><head><title>failed: " + e + "</title></head><body><h1>Bad Gateway</h1></body></html>"
	}},
	{"html first heading", func(e string) string {
		return "<html><head><title>Proxy Error</title></head><body><h1>" + e + "</h1></body></html>"
	}},
}

// TestModelUploadErrorSnippetSigningProbe enumerates every signing-field word
// in canonical, lower and upper case, times every encoding a wrapper can quote
// it in, times every wrapper context (bare, plain-text prefix, JSON, HTML page
// body, HTML <title>, HTML <h1>), and asserts neither the word nor its value
// ever echoes. Bare words are withheld in every wrapper: a plain or JSON body
// that only names a field (for example "check SignatureProvided against your
// key") gives up its diagnostic excerpt rather than risk the value beside the
// name.
func TestModelUploadErrorSnippetSigningProbe(t *testing.T) {
	words := []string{
		"StringToSign", "StringToSignBytes", "CanonicalRequest",
		"CanonicalRequestBytes", "SignatureProvided", "AWSAccessKeyId",
	}

	const value = "zzSECRET99"
	for _, word := range words {
		for _, cf := range signingProbeCaseForms {
			w := cf.fold(word)
			for _, enc := range signingProbeEncodings {
				for _, wrap := range signingProbeWrappers {
					t.Run(word+"/"+cf.name+"/"+enc.name+"/"+wrap.name, func(t *testing.T) {
						body := wrap.wrap(enc.build(w, value))
						got := modelUploadErrorSnippet(strings.NewReader(body))
						if strings.Contains(got, w) {
							t.Fatalf("signing word %q echoed: %q", w, got)
						}
						if strings.Contains(got, value) {
							t.Fatalf("signing value %q echoed: %q", value, got)
						}
					})
				}
			}
		}
	}
}

// TestModelUploadErrorSnippetProviderSigningProbe runs the provider presign
// names (X-Amz-*/X-Goog-*) through the same case forms, encodings and
// wrappers as the signing probe, with one deliberate exception: the
// "assignment" encoding (name=value) is not withheld, because that is the
// shape the name takes in a presigned URL's query string; there the value is
// redacted by redact.Text and the rest of the excerpt survives (the bounded
// excerpt policy). In every other form the word and its value are withheld,
// exactly like the document signing names.
func TestModelUploadErrorSnippetProviderSigningProbe(t *testing.T) {
	words := []string{
		"X-Amz-Signature", "X-Amz-Credential", "X-Amz-Security-Token",
		"X-Goog-Signature", "X-Goog-Credential",
	}

	const value = "zzSECRET99"
	for _, word := range words {
		for _, cf := range signingProbeCaseForms {
			w := cf.fold(word)
			for _, enc := range signingProbeEncodings {
				for _, wrap := range signingProbeWrappers {
					t.Run(word+"/"+cf.name+"/"+enc.name+"/"+wrap.name, func(t *testing.T) {
						body := wrap.wrap(enc.build(w, value))
						got := modelUploadErrorSnippet(strings.NewReader(body))
						if enc.name == "assignment" {
							// the value must be redacted in place (or the body
							// withheld); the name itself may stay, as it does
							// in a scrubbed URL.
							if strings.Contains(got, value) {
								t.Fatalf("presign value %q echoed unredacted: %q", value, got)
							}
							return
						}
						if strings.Contains(got, w) {
							t.Fatalf("presign word %q echoed: %q", w, got)
						}
						if strings.Contains(got, value) {
							t.Fatalf("presign value %q echoed: %q", value, got)
						}
					})
				}
			}
		}
	}
}

// TestModelUploadErrorSnippetKeyStraddlingTheReadLimit drives the production
// path: the body is cut at modelUploadErrorBodyLimit bytes before any redaction,
// so a configured key (one without an rpa_ prefix) that straddles the limit
// reaches redaction as a bare prefix. No prefix of it may survive, including
// when an earlier long URL shrinks during redaction and pulls that prefix inside
// the excerpt bound.
func TestModelUploadErrorSnippetKeyStraddlingTheReadLimit(t *testing.T) {
	const key = "cfgkey-0123456789-abcdef-ZZ"
	viper.Reset()
	t.Cleanup(viper.Reset)
	t.Setenv(configenv.APIKeyEnv, key)

	// the padding before the key is either plain filler or one long url whose
	// query redaction drops, shrinking the text so the cut-off key prefix moves
	// inside the 256-rune excerpt.
	longURL := func(n int) string {
		const base = "see https://h.example/k?"
		return base + strings.Repeat("q", n-len(base)-1) + " "
	}
	plain := func(n int) string { return strings.Repeat("x", n) }
	cases := map[string]func(n int) string{
		"plain filler": plain,
		"long url":     longURL,
	}
	for name, pad := range cases {
		for _, inside := range []int{1, 5, len(key) / 2, len(key) - 1} {
			t.Run(fmt.Sprintf("%s/%d bytes before the limit", name, inside), func(t *testing.T) {
				// place the key so exactly `inside` of its bytes fall before the limit.
				body := pad(modelUploadErrorBodyLimit-inside) + key + " and more"
				if idx := strings.Index(body, key); idx+inside != modelUploadErrorBodyLimit {
					t.Fatalf("test premise: key at %d, want %d bytes before the limit", idx, inside)
				}
				got := modelUploadErrorSnippet(strings.NewReader(body))
				for n := 4; n < len(key); n++ {
					if strings.Contains(got, key[:n]) {
						t.Fatalf("output keeps the key prefix %q: %q", key[:n], got)
					}
				}
				if name == "long url" && !strings.HasPrefix(got, "see https://h.example/k ") {
					t.Fatalf("premise: the long url should have been shortened, got %q", got)
				}
			})
		}
	}
}
