// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package s3

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/blairham/localiam/policy"
	"github.com/blairham/localiam/verify"
)

// This file is the one place S3 meets localiam. SigV4 (header-signed and
// presigned, static keys and session tokens, aws-chunked bodies and their
// chunk and trailer signatures) is localiam's verify package, and IAM policy
// evaluation its policy package: neither is written again here.

// accountID is the account every principal here belongs to.
const accountID = "000000000000"

// NewAuthenticator is the Authenticator for an -auth-config: SigV4
// signatures checked by localiam's verify package, and policies evaluated by
// its policy package.
func NewAuthenticator(c *AuthConfig) (Authenticator, error) {
	a := &localiamAuth{store: verify.NewStore(), identities: map[string]*staticPrincipal{}}
	for _, id := range c.Identities {
		raw, err := id.Policies()
		if err != nil {
			return nil, fmt.Errorf("auth config: identity %q: %w", id.Name, err)
		}
		docs, err := parseDocuments(raw)
		if err != nil {
			return nil, fmt.Errorf("auth config: identity %q: %w", id.Name, err)
		}
		arn := "arn:aws:iam::" + accountID + ":user/" + id.Name
		a.store.Add(verify.Principal{AccessKeyID: id.AccessKeyID, SecretKey: id.SecretAccessKey, ARN: arn})
		a.identities[id.AccessKeyID] = &staticPrincipal{name: arn, docs: docs}
	}
	if s := c.Sessions; s != nil {
		key, err := base64.StdEncoding.DecodeString(s.Key)
		if err != nil {
			return nil, fmt.Errorf("auth config: sessions.key: %w", err)
		}
		if a.sessions, err = verify.NewSessionKey(key, s.Issuer); err != nil {
			return nil, fmt.Errorf("auth config: %w", err)
		}
		a.policies = make(map[string]*policy.Document, len(s.Policies))
		for name, raw := range s.Policies {
			d, err := policy.ParseDocument(raw)
			if err != nil {
				return nil, fmt.Errorf("auth config: sessions.policies[%q]: %w", name, err)
			}
			a.policies[name] = d
		}
	}
	return a, nil
}

func parseDocuments(raw []json.RawMessage) ([]*policy.Document, error) {
	docs := make([]*policy.Document, 0, len(raw))
	for _, r := range raw {
		d, err := policy.ParseDocument(r)
		if err != nil {
			return nil, err
		}
		docs = append(docs, d)
	}
	return docs, nil
}

type localiamAuth struct {
	store      *verify.Store
	sessions   *verify.SessionKey
	identities map[string]*staticPrincipal
	// policies are the documents a session's pol claim names.
	policies map[string]*policy.Document
}

// s3Scope is what an S3 request must be signed for: S3, in any region.
var s3Scope = verify.RequestExpectation{Service: "s3"}

func (a *localiamAuth) Authenticate(r *http.Request, now time.Time) (Principal, error) {
	presigned := false
	res, err := verify.S3Request(r, s3Scope, a.store, a.sessions, now)
	if errors.Is(err, verify.ErrMissingAuth) {
		presigned = true
		res, err = verify.S3Presigned(r, s3Scope, a.store, a.sessions, now)
	}
	switch {
	case errors.Is(err, verify.ErrMissingAuth):
		return nil, ErrAnonymous
	case err != nil:
		return nil, refusal(err, presigned)
	}
	r.Body = &verifiedBody{body: res.Body, trailer: res.Trailer}
	if res.Session != nil {
		return a.session(res.Session), nil
	}
	if p, ok := a.identities[res.AccessKeyID]; ok {
		return p, nil
	}
	// verify resolved a key the store holds that no identity added: none can.
	return nil, &AuthError{
		Code:    "InvalidAccessKeyId",
		Message: "The AWS Access Key Id you provided does not exist in our records.",
	}
}

// session is the principal a verified session token stands for: allowed
// what both the policies its pol claim names and its session policy allow,
// as STS intersects them.
func (a *localiamAuth) session(c *verify.SessionClaims) Principal {
	p := &sessionPrincipal{name: c.Assumed}
	if p.name == "" {
		p.name = c.Principal
	}
	for _, name := range c.Policies {
		if d, ok := a.policies[name]; ok {
			p.base = append(p.base, d)
		}
	}
	if c.SessionPolicy != "" {
		d, err := policy.ParseDocument([]byte(c.SessionPolicy))
		if err != nil {
			// A session policy this evaluator cannot read allows nothing.
			p.broken = true
		} else {
			p.session = []*policy.Document{d}
		}
	}
	return p
}

// refusal is the S3 error for a request verify refused.
func refusal(err error, presigned bool) error {
	code, msg := codeAccessDenied, err.Error()
	switch {
	case errors.Is(err, verify.ErrUnknownKey):
		code, msg = "InvalidAccessKeyId", "The AWS Access Key Id you provided does not exist in our records."
	case errors.Is(err, verify.ErrBadSignature):
		code, msg = "SignatureDoesNotMatch",
			"The request signature we calculated does not match the signature you provided. Check your key and signing method."
	case errors.Is(err, verify.ErrSessionMismatch):
		code, msg = "InvalidToken", "The provided token is malformed or otherwise invalid."
	case errors.Is(err, verify.ErrCredExpired):
		code, msg = "ExpiredToken", "The provided token has expired."
	case errors.Is(err, verify.ErrExpired) && presigned:
		msg = "Request has expired"
	case errors.Is(err, verify.ErrNotYetValid) && presigned:
		msg = "Request is not valid yet"
	case errors.Is(err, verify.ErrExpired), errors.Is(err, verify.ErrNotYetValid):
		code, msg = "RequestTimeTooSkewed", "The difference between the request time and the current time is too large."
	}
	return &AuthError{Code: code, Message: msg}
}

// verifiedBody is verify's checked body, its errors as S3 answers them.
type verifiedBody struct {
	body    io.ReadCloser
	trailer http.Header
}

func (b *verifiedBody) Read(p []byte) (int, error) {
	n, err := b.body.Read(p)
	if err == nil || errors.Is(err, io.EOF) {
		return n, err
	}
	switch {
	case errors.Is(err, verify.ErrBadSignature):
		err = &AuthError{Code: "SignatureDoesNotMatch", Message: "A chunk or trailer signature does not match."}
	case errors.Is(err, verify.ErrContentSHA256Mismatch):
		err = &BodyError{
			Code:    "XAmzContentSHA256Mismatch",
			Message: "The provided 'x-amz-content-sha256' header does not match what was computed.",
		}
	case errors.Is(err, verify.ErrBadDigest):
		err = &BodyError{Code: "BadDigest", Message: "The checksum you specified did not match what we received."}
	case errors.Is(err, verify.ErrIncompleteBody):
		err = &BodyError{Code: "IncompleteBody", Message: "The request body does not match its declared length."}
	default:
		err = &BodyError{Code: "IncompleteBody", Message: err.Error()}
	}
	return n, err
}

func (b *verifiedBody) Close() error { return b.body.Close() }

func (b *verifiedBody) Trailer() http.Header { return b.trailer }

// staticPrincipal is an -auth-config identity.
type staticPrincipal struct {
	name string
	docs []*policy.Document
}

func (p *staticPrincipal) Name() string { return p.name }

func (p *staticPrincipal) Allowed(action, resource string) bool {
	return policy.Evaluate(action, resource, p.docs...) == policy.Allow
}

// sessionPrincipal is a Pod Identity session.
type sessionPrincipal struct {
	name    string
	base    []*policy.Document
	session []*policy.Document
	broken  bool
}

func (p *sessionPrincipal) Name() string { return p.name }

func (p *sessionPrincipal) Allowed(action, resource string) bool {
	return !p.broken && policy.Authorize(action, resource, p.base, p.session) == policy.Allow
}
