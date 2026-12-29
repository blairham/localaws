// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package s3

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/localcloud-io/localcloud-aws/internal/awsproto"
)

// Authentication is opt-in: a Service with no Authenticator serves every
// request, signed or not, as S3 always has here. With one, every request
// must be signed (in its Authorization header or presigned in its query) by
// a key the Authenticator knows, and its principal must be allowed the IAM
// action the request is, on the bucket or object it names.
//
// The signature and the policy are never checked here: an Authenticator
// does both (see NewAuthenticator in authconfig.go), so the code that
// verifies a credential lives in one place for every localcloud service.

// Authenticator verifies who signed a request.
type Authenticator interface {
	// Authenticate checks r's SigV4 signature, in its headers or presigned in
	// its query, as of now, and returns the principal that signed it. The
	// body is not read: Authenticate replaces r.Body with a VerifiedBody,
	// which checks it as it is read. A request with no signature at all is
	// ErrAnonymous.
	Authenticate(r *http.Request, now time.Time) (Principal, error)
}

// VerifiedBody is a request body an Authenticator checks as it is read:
// undone from any aws-chunked framing, each chunk's signature checked, and
// its hash and checksums compared at the end. Read reports a body that fails
// as an *AuthError or a *BodyError in place of io.EOF, so nothing it read is
// trusted until it has returned io.EOF.
type VerifiedBody interface {
	io.ReadCloser
	// Trailer is an aws-chunked body's trailing headers (its
	// x-amz-checksum-* values), complete once Read has returned io.EOF.
	Trailer() http.Header
}

// Principal is a verified caller.
type Principal interface {
	// Name is the principal's name, for errors and logs.
	Name() string
	// Allowed reports whether the principal may perform an IAM action
	// ("s3:GetObject") on a resource ("arn:aws:s3:::bucket/key").
	Allowed(action, resource string) bool
}

// AuthError is an Authenticator's refusal, with the S3 error code it is
// answered with (AccessDenied, InvalidAccessKeyId, SignatureDoesNotMatch,
// ExpiredToken, InvalidToken, RequestTimeTooSkewed ...). Every one is a 403.
type AuthError struct {
	Code, Message string
}

func (e *AuthError) Error() string { return e.Code + ": " + e.Message }

// BodyError is a body a VerifiedBody refused as it was read for what it
// holds rather than who signed it (BadDigest, XAmzContentSHA256Mismatch,
// IncompleteBody), with its S3 error code. Every one is a 400.
type BodyError struct {
	Code, Message string
}

func (e *BodyError) Error() string { return e.Code + ": " + e.Message }

// ErrAnonymous is the refusal of an unsigned request.
var ErrAnonymous = &AuthError{Code: codeAccessDenied, Message: "Anonymous access is not allowed."}

// codeAccessDenied is S3's error code for a request its caller may not make.
const codeAccessDenied = "AccessDenied"

func authErr(err error) *awsproto.Error {
	var ae *AuthError
	if errors.As(err, &ae) {
		return s3err(http.StatusForbidden, ae.Code, ae.Message)
	}
	return s3err(http.StatusForbidden, codeAccessDenied, err.Error())
}

// bodyErr is the answer to a body that could not be read: an
// Authenticator's refusal, or a body that is not what it was sent as.
func bodyErr(err error) *awsproto.Error {
	var be *BodyError
	if errors.As(err, &be) {
		return s3err(http.StatusBadRequest, be.Code, be.Message)
	}
	var ae *AuthError
	if errors.As(err, &ae) {
		return authErr(err)
	}
	return s3err(http.StatusBadRequest, "IncompleteBody", err.Error())
}

func accessDenied() *awsproto.Error {
	return s3err(http.StatusForbidden, codeAccessDenied, "Access Denied")
}

type principalKey struct{}

// principal is the request's verified caller, nil when auth is off.
func principal(r *http.Request) Principal {
	if p, ok := r.Context().Value(principalKey{}).(Principal); ok {
		return p
	}
	return nil
}

// allowed reports whether the request's caller may perform action on the
// resource; with auth off, always.
func allowed(r *http.Request, action, resource string) bool {
	p := principal(r)
	return p == nil || p.Allowed(action, resource)
}

// bucketARN and objectARN are the resources IAM policies name.
func bucketARN(bucket string) string      { return "arn:aws:s3:::" + bucket }
func objectARN(bucket, key string) string { return "arn:aws:s3:::" + bucket + "/" + key }

// authenticate verifies r and checks the action it is, before any handler
// runs. DeleteObjects is checked again per key by its handler, and a copy's
// source by copySource.
func (s *Service) authenticate(r *http.Request, bucketName, key string, q url.Values) (*http.Request, *awsproto.Error) {
	if s.auth == nil {
		return r, nil
	}
	p, err := s.auth.Authenticate(r, s.now())
	if err != nil {
		return r, authErr(err)
	}
	r = r.WithContext(context.WithValue(r.Context(), principalKey{}, p))
	action, resource := requiredAction(r, bucketName, key, q)
	if action != "" && !p.Allowed(action, resource) {
		return r, accessDenied()
	}
	return r, nil
}

// requiredAction is the IAM action a request is, and the resource it acts
// on, as AWS authorizes S3: object operations on the object's ARN, bucket
// operations on the bucket's. Empty for DeleteObjects, which is authorized
// per key.
func requiredAction(r *http.Request, bucketName, key string, q url.Values) (string, string) {
	versioned := q.Get("versionId") != ""
	switch {
	case bucketName == "":
		return "s3:ListAllMyBuckets", "*"
	case key == "":
		return bucketAction(r, bucketName, q)
	}
	res := objectARN(bucketName, key)
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		switch {
		case q.Has("uploadId"):
			return "s3:ListMultipartUploadParts", res
		case q.Has("tagging"):
			return pick(versioned, "s3:GetObjectVersionTagging", "s3:GetObjectTagging"), res
		case q.Has("acl"):
			return pick(versioned, "s3:GetObjectVersionAcl", "s3:GetObjectAcl"), res
		}
		return pick(versioned, "s3:GetObjectVersion", "s3:GetObject"), res
	case http.MethodPut:
		switch {
		case q.Has("tagging"):
			return pick(versioned, "s3:PutObjectVersionTagging", "s3:PutObjectTagging"), res
		case q.Has("acl"):
			return "s3:PutObjectAcl", res
		}
		return "s3:PutObject", res
	case http.MethodPost:
		return "s3:PutObject", res
	case http.MethodDelete:
		switch {
		case q.Has("uploadId"):
			return "s3:AbortMultipartUpload", res
		case q.Has("tagging"):
			return pick(versioned, "s3:DeleteObjectVersionTagging", "s3:DeleteObjectTagging"), res
		}
		return pick(versioned, "s3:DeleteObjectVersion", "s3:DeleteObject"), res
	}
	return "s3:" + strings.ToLower(r.Method), res
}

func bucketAction(r *http.Request, bucketName string, q url.Values) (string, string) {
	res := bucketARN(bucketName)
	for sub := range bucketSubresources {
		if q.Has(sub) {
			return subresourceAction(r.Method, sub), res
		}
	}
	switch r.Method {
	case http.MethodPut:
		return "s3:CreateBucket", res
	case http.MethodDelete:
		return "s3:DeleteBucket", res
	case http.MethodPost:
		return "", res // DeleteObjects: per key
	}
	switch {
	case q.Has("location"):
		return "s3:GetBucketLocation", res
	case q.Has("uploads"):
		return "s3:ListBucketMultipartUploads", res
	case q.Has("versions"):
		return "s3:ListBucketVersions", res
	}
	return "s3:ListBucket", res // ListObjects, ListObjectsV2, HeadBucket
}

// subresourceAction is the IAM action of a bucket configuration call.
func subresourceAction(method, sub string) string {
	name := map[string]string{
		"versioning": "BucketVersioning", "acl": "BucketAcl", "policy": "BucketPolicy",
		"tagging": "BucketTagging", "cors": "BucketCORS", "website": "BucketWebsite",
		"lifecycle": "LifecycleConfiguration", "encryption": "EncryptionConfiguration",
		"replication": "ReplicationConfiguration", "publicAccessBlock": "BucketPublicAccessBlock",
		"ownershipControls": "BucketOwnershipControls", "object-lock": "BucketObjectLockConfiguration",
		"notification": "BucketNotification", "logging": "BucketLogging", "accelerate": "AccelerateConfiguration",
		"requestPayment": "BucketRequestPayment", "intelligent-tiering": "IntelligentTieringConfiguration",
	}[sub]
	switch method {
	case http.MethodPut:
		return "s3:Put" + name
	case http.MethodDelete:
		if sub == policySub {
			return "s3:DeleteBucketPolicy"
		}
		return "s3:Put" + name // AWS authorizes most configuration deletes as puts
	}
	return "s3:Get" + name
}

func pick(cond bool, a, b string) string {
	if cond {
		return a
	}
	return b
}
