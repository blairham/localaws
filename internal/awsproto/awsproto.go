// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package awsproto holds what every emulated service shares: the account and
// region a request is for, request IDs, the JSON and query/XML wire formats and
// their error shapes, and the aws-chunked body encoding the SDKs stream uploads in.
package awsproto

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
)

// AccountID is the account every resource belongs to, as LocalStack's is.
const AccountID = "000000000000"

// DefaultRegion is the region of a request that names none.
const DefaultRegion = "us-east-1"

// Error is an AWS error: an HTTP status, the error code SDKs match on, and a message.
type Error struct {
	Status  int
	Code    string
	Message string
	// Sender marks a client fault (the default for 4xx statuses).
	Sender bool
	// QueryCode, when set, is sent in x-amzn-query-error for services that moved
	// from the query protocol to JSON and kept their old codes (SQS).
	QueryCode string
	// Fields are extra members of a JSON error body (DynamoDB's CancellationReasons, Item).
	Fields map[string]any
}

func (e *Error) Error() string { return e.Code + ": " + e.Message }

// Errorf makes an Error with a formatted message.
func Errorf(status int, code, format string, args ...any) *Error {
	return &Error{Status: status, Code: code, Message: fmt.Sprintf(format, args...), Sender: status < 500}
}

// Validation is the ValidationException every JSON service uses for bad input.
func Validation(format string, args ...any) *Error {
	return Errorf(http.StatusBadRequest, "ValidationException", format, args...)
}

// asError turns any error into an *Error, internal failures included.
func asError(err error) *Error {
	var e *Error
	if errors.As(err, &e) {
		return e
	}
	return &Error{Status: http.StatusInternalServerError, Code: "InternalFailure", Message: err.Error()}
}

// NewID returns a random UUID (version 4), the shape of AWS request and message IDs.
func NewID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	h := hex.EncodeToString(b[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

// RandomString returns n random characters from alphabet.
func RandomString(n int, alphabet string) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	for i := range b {
		b[i] = alphabet[int(b[i])%len(alphabet)]
	}
	return string(b)
}

// credentialScope returns the parts of a SigV4 credential scope:
// access key, date, region, service, "aws4_request".
func credentialScope(r *http.Request) []string {
	if auth := r.Header.Get("Authorization"); auth != "" {
		if i := strings.Index(auth, "Credential="); i >= 0 {
			cred := auth[i+len("Credential="):]
			if j := strings.IndexAny(cred, ", "); j >= 0 {
				cred = cred[:j]
			}
			return strings.Split(cred, "/")
		}
	}
	if cred := r.URL.Query().Get("X-Amz-Credential"); cred != "" {
		return strings.Split(cred, "/")
	}
	return nil
}

// SigningService is the service a request was signed for, or "".
func SigningService(r *http.Request) string {
	if s := credentialScope(r); len(s) == 5 {
		return s[3]
	}
	return ""
}

// Region is the region a request was signed for, or DefaultRegion.
func Region(r *http.Request) string {
	if s := credentialScope(r); len(s) == 5 && s[2] != "" {
		return s[2]
	}
	return DefaultRegion
}

// AccessKey is the access key a request was signed with, or "".
func AccessKey(r *http.Request) string {
	if s := credentialScope(r); len(s) == 5 {
		return s[0]
	}
	return ""
}

// ARN builds an ARN in the emulated account.
func ARN(service, region, resource string) string {
	return "arn:aws:" + service + ":" + region + ":" + AccountID + ":" + resource
}

type opKey struct{}

// WithOperation returns a context whose requests can record their operation name.
func WithOperation(ctx context.Context) (context.Context, *string) {
	op := new(string)
	return context.WithValue(ctx, opKey{}, op), op
}

// SetOperation records the operation a request is, for the request log.
func SetOperation(r *http.Request, op string) {
	if p, ok := r.Context().Value(opKey{}).(*string); ok {
		*p = op
	}
}

// ReadBody reads a request body, undoing the aws-chunked encoding the SDKs
// stream uploads in (with or without chunk signatures and trailing checksums).
func ReadBody(r *http.Request) ([]byte, error) {
	if r.Body == nil {
		return nil, nil
	}
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}
	if !IsAWSChunked(r) {
		return raw, nil
	}
	return decodeAWSChunked(raw)
}

// IsAWSChunked reports whether a request body is aws-chunked.
func IsAWSChunked(r *http.Request) bool {
	return strings.HasPrefix(r.Header.Get("X-Amz-Content-Sha256"), "STREAMING-") ||
		strings.Contains(r.Header.Get("Content-Encoding"), "aws-chunked")
}

func decodeAWSChunked(raw []byte) ([]byte, error) {
	br := bufio.NewReader(bytes.NewReader(raw))
	var out bytes.Buffer
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			return nil, fmt.Errorf("aws-chunked: reading chunk header: %w", err)
		}
		line = strings.TrimRight(line, "\r\n")
		if i := strings.IndexByte(line, ';'); i >= 0 {
			line = line[:i]
		}
		size, err := strconv.ParseInt(strings.TrimSpace(line), 16, 64)
		if err != nil {
			return nil, fmt.Errorf("aws-chunked: bad chunk size %q", line)
		}
		if size == 0 {
			return out.Bytes(), nil // trailers (checksums) follow; they are not checked
		}
		if _, err := io.CopyN(&out, br, size); err != nil {
			return nil, fmt.Errorf("aws-chunked: short chunk: %w", err)
		}
		if _, err := br.ReadString('\n'); err != nil {
			return nil, fmt.Errorf("aws-chunked: missing chunk terminator: %w", err)
		}
	}
}

// ---- JSON protocol (DynamoDB, SQS, Secrets Manager, SSM) ----

// JSONOp handles one operation of a JSON-protocol service.
type JSONOp func(r *http.Request, body []byte) (any, error)

// JSONService dispatches X-Amz-Target operations to their handlers.
type JSONService struct {
	// ErrorPrefix is prepended to error codes in __type, e.g. "com.amazonaws.dynamodb.v20120810#".
	ErrorPrefix string
	Ops         map[string]JSONOp
}

func (s *JSONService) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	target := r.Header.Get("X-Amz-Target")
	op := target[strings.LastIndexByte(target, '.')+1:]
	SetOperation(r, op)
	ct := r.Header.Get("Content-Type")
	if !strings.HasPrefix(ct, "application/x-amz-json") {
		ct = "application/x-amz-json-1.0"
	}
	w.Header().Set("Content-Type", ct)
	h, ok := s.Ops[op]
	if !ok {
		s.writeError(
			w,
			Errorf(http.StatusBadRequest, "UnknownOperationException", "operation %q is not supported by localaws", op),
		)
		return
	}
	body, err := ReadBody(r)
	if err != nil {
		s.writeError(w, Errorf(http.StatusBadRequest, "SerializationException", "%v", err))
		return
	}
	if len(bytes.TrimSpace(body)) == 0 {
		body = []byte("{}")
	}
	out, err := h(r, body)
	if err != nil {
		s.writeError(w, err)
		return
	}
	if out == nil {
		out = struct{}{}
	}
	buf, err := json.Marshal(out)
	if err != nil {
		s.writeError(w, err)
		return
	}
	w.Header().Set("X-Amzn-Requestid", NewID())
	_, _ = w.Write(buf)
}

func (s *JSONService) writeError(w http.ResponseWriter, err error) {
	e := asError(err)
	if e.QueryCode != "" {
		fault := "Sender"
		if !e.Sender {
			fault = "Receiver"
		}
		w.Header().Set("X-Amzn-Query-Error", e.QueryCode+";"+fault)
	}
	w.Header().Set("X-Amzn-Errortype", e.Code)
	w.Header().Set("X-Amzn-Requestid", NewID())
	w.WriteHeader(e.Status)
	body := map[string]any{"__type": s.ErrorPrefix + e.Code, "message": e.Message}
	for k, v := range e.Fields {
		body[k] = v
	}
	_ = json.NewEncoder(w).Encode(body)
}

// Decode unmarshals a JSON request body, as a SerializationException on failure.
func Decode(body []byte, v any) error {
	if err := json.Unmarshal(body, v); err != nil {
		return Errorf(http.StatusBadRequest, "SerializationException", "%v", err)
	}
	return nil
}

// ---- query protocol with XML responses (SNS, STS) ----

// QueryOp handles one operation of a query-protocol service. It returns the
// value marshalled inside <ActionResult>, or nil for an empty result.
type QueryOp func(r *http.Request) (any, error)

// QueryService dispatches the Action form parameter to its handler.
type QueryService struct {
	XMLNS string
	Ops   map[string]QueryOp
}

func (s *QueryService) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if err := ParseForm(r); err != nil {
		s.writeError(w, Errorf(http.StatusBadRequest, "MalformedQueryString", "%v", err))
		return
	}
	action := r.Form.Get("Action")
	SetOperation(r, action)
	h, ok := s.Ops[action]
	if !ok {
		s.writeError(w, Errorf(http.StatusBadRequest, "InvalidAction", "action %q is not supported by localaws", action))
		return
	}
	out, err := h(r)
	if err != nil {
		s.writeError(w, err)
		return
	}
	var buf bytes.Buffer
	buf.WriteString(xml.Header)
	fmt.Fprintf(&buf, `<%sResponse xmlns="%s">`, action, s.XMLNS)
	if out != nil {
		var inner bytes.Buffer
		if err := xml.NewEncoder(&inner).
			EncodeElement(out, xml.StartElement{Name: xml.Name{Local: action + "Result"}}); err != nil {
			s.writeError(w, err)
			return
		}
		buf.Write(inner.Bytes())
	}
	fmt.Fprintf(&buf, "<ResponseMetadata><RequestId>%s</RequestId></ResponseMetadata></%sResponse>", NewID(), action)
	w.Header().Set("Content-Type", "text/xml")
	_, _ = w.Write(buf.Bytes())
}

func (s *QueryService) writeError(w http.ResponseWriter, err error) {
	e := asError(err)
	fault := "Sender"
	if !e.Sender {
		fault = "Receiver"
	}
	w.Header().Set("Content-Type", "text/xml")
	w.WriteHeader(e.Status)
	// The status is already sent; a write that fails here has no one left to tell.
	_, _ = fmt.Fprintf( //nolint:errcheck // see above
		w,
		`%s<ErrorResponse xmlns="%s"><Error><Type>%s</Type><Code>%s</Code><Message>%s</Message></Error><RequestId>%s</RequestId></ErrorResponse>`,
		xml.Header,
		s.XMLNS,
		fault,
		e.Code,
		EscapeXML(e.Message),
		NewID(),
	)
}

// ParseForm parses a query-protocol request's parameters, which arrive in the
// form body or the URL, keeping the body readable for logging-free reuse.
func ParseForm(r *http.Request) error {
	if r.Form != nil {
		return nil
	}
	if r.Body != nil && IsAWSChunked(r) {
		body, err := ReadBody(r)
		if err != nil {
			return err
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
	}
	return r.ParseForm()
}

// EscapeXML escapes text for an XML element body.
func EscapeXML(s string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

// WriteXML writes v as an XML document with the given status.
func WriteXML(w http.ResponseWriter, status int, v any) {
	buf, err := xml.Marshal(v)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, xml.Header)
	_, _ = w.Write(buf)
}

// IndexedParams collects query parameters of the shape Prefix.N.Suffix... into
// one map per N, in N order, keyed by the part after "Prefix.N.".
func IndexedParams(form map[string][]string, prefix string) []map[string]string {
	byIndex := map[int]map[string]string{}
	maxIndex := 0
	for k, v := range form {
		if !strings.HasPrefix(k, prefix+".") || len(v) == 0 {
			continue
		}
		rest := k[len(prefix)+1:]
		dot := strings.IndexByte(rest, '.')
		idxStr, field := rest, ""
		if dot >= 0 {
			idxStr, field = rest[:dot], rest[dot+1:]
		}
		n, err := strconv.Atoi(idxStr)
		if err != nil {
			continue
		}
		if byIndex[n] == nil {
			byIndex[n] = map[string]string{}
		}
		byIndex[n][field] = v[0]
		maxIndex = max(maxIndex, n)
	}
	var out []map[string]string
	for i := 0; i <= maxIndex; i++ {
		if m, ok := byIndex[i]; ok {
			out = append(out, m)
		}
	}
	return out
}
