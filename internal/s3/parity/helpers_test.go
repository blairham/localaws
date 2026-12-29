// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package parity

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
	smithyhttp "github.com/aws/smithy-go/transport/http"
)

var ctx = context.Background()

// must(call)(t) fails the case if call returned an error, and returns its value.
func must[T any](v T, err error) func(*testing.T) T {
	return func(t *testing.T) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
}

// status is the HTTP status an SDK error carries, 0 if none.
func status(err error) int {
	var re *smithyhttp.ResponseError
	if errors.As(err, &re) {
		return re.HTTPStatusCode()
	}
	return 0
}

// wantStatus fails unless err is an S3 error with that HTTP status.
func wantStatus(t *testing.T, err error, want int) {
	t.Helper()
	if err == nil {
		t.Fatalf("want HTTP %d, got success", want)
	}
	if got := status(err); got != want {
		t.Fatalf("want HTTP %d, got %d: %v", want, got, err)
	}
}

// wantCode fails unless err is an S3 error with that code.
func wantCode(t *testing.T, err error, code string) {
	t.Helper()
	var ae smithy.APIError
	if !errors.As(err, &ae) {
		t.Fatalf("want error %s, got %v", code, err)
	}
	if ae.ErrorCode() != code {
		t.Fatalf("want error %s, got %s: %s", code, ae.ErrorCode(), ae.ErrorMessage())
	}
}

// newBucket creates a bucket for one case, as the admin, and deletes it and
// everything in it when the case ends.
func (tg *target) newBucket(t *testing.T, what string) string {
	t.Helper()
	name := "parity-" + what + "-" + strings.ToLower(randomText(8))
	c := tg.adminClient(t)
	must(c.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String(name)}))(t)
	t.Cleanup(func() { tg.dropBucket(t, name) })
	return name
}

// ensureBucket creates a bucket if it is not there yet, leaving it in place.
func (tg *target) ensureBucket(t *testing.T, name string) {
	t.Helper()
	c := tg.adminClient(t)
	if _, err := c.HeadBucket(ctx, &s3.HeadBucketInput{Bucket: aws.String(name)}); err == nil {
		return
	}
	if _, err := c.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String(name)}); err != nil {
		var owned *types.BucketAlreadyOwnedByYou
		if !errors.As(err, &owned) {
			t.Fatal(err)
		}
	}
}

// dropBucket deletes every version, delete marker and upload in a bucket,
// and the bucket.
func (tg *target) dropBucket(t *testing.T, name string) {
	t.Helper()
	c := tg.adminClient(t)
	b := aws.String(name)
	ups, err := c.ListMultipartUploads(ctx, &s3.ListMultipartUploadsInput{Bucket: b})
	if err == nil {
		for _, u := range ups.Uploads {
			_, _ = c.AbortMultipartUpload(ctx, &s3.AbortMultipartUploadInput{Bucket: b, Key: u.Key, UploadId: u.UploadId})
		}
	}
	p := s3.NewListObjectVersionsPaginator(c, &s3.ListObjectVersionsInput{Bucket: b})
	for p.HasMorePages() {
		page, err := p.NextPage(ctx)
		if err != nil {
			break
		}
		var ids []types.ObjectIdentifier
		for _, v := range page.Versions {
			ids = append(ids, types.ObjectIdentifier{Key: v.Key, VersionId: v.VersionId})
		}
		for _, m := range page.DeleteMarkers {
			ids = append(ids, types.ObjectIdentifier{Key: m.Key, VersionId: m.VersionId})
		}
		for len(ids) > 0 {
			n := min(len(ids), 1000)
			_, _ = c.DeleteObjects(
				ctx,
				&s3.DeleteObjectsInput{Bucket: b, Delete: &types.Delete{Objects: ids[:n], Quiet: aws.Bool(true)}},
			)
			ids = ids[n:]
		}
	}
	// Objects a version listing missed (an unversioned object on a target
	// that lists none) go by key.
	lp := s3.NewListObjectsV2Paginator(c, &s3.ListObjectsV2Input{Bucket: b})
	for lp.HasMorePages() {
		page, err := lp.NextPage(ctx)
		if err != nil {
			break
		}
		for _, o := range page.Contents {
			_, _ = c.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: b, Key: o.Key})
		}
	}
	if _, err := c.DeleteBucket(ctx, &s3.DeleteBucketInput{Bucket: b}); err != nil {
		t.Logf("cleanup: deleting bucket %s: %v", name, err)
	}
}

func put(t *testing.T, c *s3.Client, bucket, key, body string) *s3.PutObjectOutput {
	t.Helper()
	return must(c.PutObject(ctx, &s3.PutObjectInput{
		Bucket: aws.String(bucket), Key: aws.String(key), Body: strings.NewReader(body),
	}))(t)
}

func get(t *testing.T, c *s3.Client, in *s3.GetObjectInput) ([]byte, *s3.GetObjectOutput) {
	t.Helper()
	out := must(c.GetObject(ctx, in))(t)
	defer func() { _ = out.Body.Close() }()
	data := must(io.ReadAll(out.Body))(t)
	return data, out
}

func getText(t *testing.T, c *s3.Client, bucket, key string) string {
	t.Helper()
	data, _ := get(t, c, &s3.GetObjectInput{Bucket: aws.String(bucket), Key: aws.String(key)})
	return string(data)
}

func randomBytes(n int) []byte {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return b
}

func sameBytes(t *testing.T, what string, got, want []byte) {
	t.Helper()
	if !bytes.Equal(got, want) {
		t.Fatalf("%s: got %d bytes, want %d (or the contents differ)", what, len(got), len(want))
	}
}

// ---- Pod Identity sessions ----
//
// A session as kind-aws's pod identity agent mints it (kind-aws
// addons/podidentity/session.go): an HS256 JWT signed with the session key,
// naming the base policy and carrying the association's grants as its
// session policy, whose access key and secret derive from its session id.
// This mints test fixtures; it verifies nothing.

// basePolicy is the one policy a session names, allowing every S3 action.
const basePolicy = "kind-aws-pod-identity"

// sessionLife is how long a minted session is valid: kind-aws's
// tokenDuration.
const sessionLife = time.Hour

// session mints a session with a session policy, valid from iat for
// sessionLife.
func (tg *target) session(t *testing.T, spol string, iat time.Time) creds {
	t.Helper()
	if tg.sessionKey == nil {
		t.Skip("the target has no session key (S3_PARITY_SESSION_KEY)")
	}
	sid := hex.EncodeToString(randomBytes(16))
	name := "eks-parity-pod-" + sid[:8]
	role := "arn:aws:iam::000000000000:role/parity"
	assumed := "arn:aws:sts::000000000000:assumed-role/parity/" + name
	claims := map[string]any{
		"iss": tg.issuer, "sub": sid, "jti": sid, "sid": sid, "snam": name, "typ": "session",
		"role": role, "assumed": assumed, "principal": assumed, "idp": tg.issuer,
		"svc": "default.parity", "pol": []string{basePolicy}, "spol": spol,
		"iat": iat.Unix(), "exp": iat.Add(sessionLife).Unix(),
	}
	token := signJWT(t, tg.sessionKey, claims)
	sum := sha256.Sum256([]byte("access-key:" + sid))
	mac := hmac.New(sha256.New, tg.sessionKey)
	mac.Write([]byte("secret-key:" + sid))
	return creds{
		key: "ASIA" + hex.EncodeToString(sum[:8]), secret: base64.StdEncoding.EncodeToString(mac.Sum(nil)), token: token,
	}
}

func signJWT(t *testing.T, key []byte, claims map[string]any) string {
	t.Helper()
	body := must(json.Marshal(claims))(t)
	enc := base64.RawURLEncoding
	signing := enc.EncodeToString([]byte(`{"alg":"HS256","typ":"JWT"}`)) + "." + enc.EncodeToString(body)
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(signing))
	return signing + "." + enc.EncodeToString(mac.Sum(nil))
}

// tamper swaps a session token's claims for ones whose session policy
// allows everything, keeping the original signature.
func tamper(t *testing.T, token string) string {
	t.Helper()
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatalf("not a JWT: %q", token)
	}
	raw := must(base64.RawURLEncoding.DecodeString(parts[1]))(t)
	var claims map[string]any
	if err := json.Unmarshal(raw, &claims); err != nil {
		t.Fatal(err)
	}
	claims["spol"] = `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":["s3:*"],"Resource":["*"]}]}`
	parts[1] = base64.RawURLEncoding.EncodeToString(must(json.Marshal(claims))(t))
	return strings.Join(parts, ".")
}

// grantPolicy is the session policy of an association with read on
// readBucket and write on writeBucket, as kind-aws's SessionPolicy writes it.
func grantPolicy() string {
	return `{"Statement":[` +
		`{"Effect":"Allow","Action":["s3:GetObject*","s3:ListBucket*"],"Resource":["arn:aws:s3:::` + readBucket + `","arn:aws:s3:::` + readBucket + `/*","arn:aws:s3:::` + writeBucket + `","arn:aws:s3:::` + writeBucket + `/*"]},` +
		`{"Effect":"Allow","Action":["s3:PutObject*","s3:DeleteObject*","s3:AbortMultipartUpload","s3:ListMultipartUploadParts"],"Resource":["arn:aws:s3:::` + writeBucket + `/*"]}` +
		`],"Version":"2012-10-17"}`
}
