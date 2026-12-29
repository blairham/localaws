// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package parity

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
)

var authCases = []namedCase{
	{name: "StaticKeyScoped", run: (*target).TestStaticKeyScoped},
	{name: "UnknownKeyAndWrongSecret", run: (*target).TestBadKeys},
	{name: "SessionScoped", run: (*target).TestSessionScoped},
	{name: "SessionTampered", run: (*target).TestSessionTampered},
	{name: "SessionExpired", run: (*target).TestSessionExpired},
	{name: "Anonymous", run: (*target).TestAnonymous},
	{name: "UnsignedPayload", run: (*target).TestUnsignedPayload},
	{name: "StreamingSignedChunks", run: (*target).TestStreamingSigned},
	{name: "ChecksumTrailers", run: (*target).TestChecksumTrailers},
	{name: "ChecksumHeaders", run: (*target).TestChecksumHeaders},
}

// scopedChecks drives a principal with read on readBucket and write on
// writeBucket: what it may do succeeds, and the rest is a 403.
func scopedChecks(t *testing.T, tg *target, c *s3.Client) {
	t.Helper()
	tg.ensureBucket(t, readBucket)
	tg.ensureBucket(t, writeBucket)
	outside := tg.newBucket(t, "outside")
	admin := tg.adminClient(t)
	readKey := "scoped-" + strings.ToLower(randomText(6)) + ".txt"
	put(t, admin, readBucket, readKey, "readable")
	put(t, admin, outside, "secret.txt", "secret")
	t.Cleanup(func() {
		_, _ = admin.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: aws.String(readBucket), Key: aws.String(readKey)})
	})

	// Read on readBucket: get, head, list.
	if got := getText(t, c, readBucket, readKey); got != "readable" {
		t.Fatalf("read on %s got %q", readBucket, got)
	}
	must(c.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String(readBucket), Key: aws.String(readKey)}))(t)
	must(c.ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: aws.String(readBucket)}))(t)
	// ... and no write there.
	_, err := c.PutObject(
		ctx,
		&s3.PutObjectInput{Bucket: aws.String(readBucket), Key: aws.String("w.txt"), Body: strings.NewReader("x")},
	)
	wantStatus(t, err, http.StatusForbidden)
	_, err = c.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: aws.String(readBucket), Key: aws.String(readKey)})
	wantStatus(t, err, http.StatusForbidden)

	// Write on writeBucket: put, get, list, multipart, delete.
	key := "scoped-" + strings.ToLower(randomText(6)) + ".txt"
	put(t, c, writeBucket, key, "written")
	if got := getText(t, c, writeBucket, key); got != "written" {
		t.Fatalf("read back from %s got %q", writeBucket, got)
	}
	must(c.ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: aws.String(writeBucket), Prefix: aws.String("scoped-")}))(t)
	up := must(
		c.CreateMultipartUpload(
			ctx,
			&s3.CreateMultipartUploadInput{Bucket: aws.String(writeBucket), Key: aws.String(key + ".mpu")},
		),
	)(
		t,
	)
	part := uploadPart(t, c, writeBucket, key+".mpu", aws.ToString(up.UploadId), 1, []byte("one part"))
	must(
		c.ListParts(
			ctx,
			&s3.ListPartsInput{Bucket: aws.String(writeBucket), Key: aws.String(key + ".mpu"), UploadId: up.UploadId},
		),
	)(
		t,
	)
	must(c.CompleteMultipartUpload(ctx, &s3.CompleteMultipartUploadInput{
		Bucket: aws.String(writeBucket), Key: aws.String(key + ".mpu"), UploadId: up.UploadId,
		MultipartUpload: &types.CompletedMultipartUpload{Parts: []types.CompletedPart{part}},
	}))(t)
	must(c.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: aws.String(writeBucket), Key: aws.String(key)}))(t)
	must(c.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: aws.String(writeBucket), Key: aws.String(key + ".mpu")}))(t)

	// Nothing on any other bucket.
	_, err = c.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String(outside), Key: aws.String("secret.txt")})
	wantStatus(t, err, http.StatusForbidden)
	_, err = c.ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: aws.String(outside)})
	wantStatus(t, err, http.StatusForbidden)
	_, err = c.PutObject(
		ctx,
		&s3.PutObjectInput{Bucket: aws.String(outside), Key: aws.String("w.txt"), Body: strings.NewReader("x")},
	)
	wantStatus(t, err, http.StatusForbidden)
	_, err = c.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: aws.String(outside), Key: aws.String("secret.txt")})
	wantStatus(t, err, http.StatusForbidden)
	// Copying out of a bucket it cannot read is refused even into one it can write.
	_, err = c.CopyObject(ctx, &s3.CopyObjectInput{
		Bucket: aws.String(writeBucket), Key: aws.String("stolen.txt"), CopySource: aws.String(outside + "/secret.txt"),
	})
	wantStatus(t, err, http.StatusForbidden)
	// Nor may it make or delete buckets.
	_, err = c.CreateBucket(
		ctx,
		&s3.CreateBucketInput{Bucket: aws.String("parity-made-" + strings.ToLower(randomText(6)))},
	)
	wantStatus(t, err, http.StatusForbidden)
	_, err = c.DeleteBucket(ctx, &s3.DeleteBucketInput{Bucket: aws.String(outside)})
	wantStatus(t, err, http.StatusForbidden)
}

func (tg *target) TestStaticKeyScoped(t *testing.T) {
	tg.needAuth(t)
	if tg.scoped.key == "" {
		t.Skip("the target has no scoped key (S3_PARITY_SCOPED_KEY)")
	}
	scopedChecks(t, tg, tg.client(t, tg.scoped, clientOpts{}))
}

func (tg *target) TestBadKeys(t *testing.T) {
	tg.needAuth(t)
	name := tg.newBucket(t, "badkeys")
	for _, c := range []creds{
		{key: "AKIA" + randomText(16), secret: randomText(40)},
		{key: tg.admin.key, secret: tg.admin.secret + "x"},
	} {
		_, err := tg.client(t, c, clientOpts{}).ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: aws.String(name)})
		wantStatus(t, err, http.StatusForbidden)
	}
}

func (tg *target) TestSessionScoped(t *testing.T) {
	tg.needAuth(t)
	sess := tg.session(t, grantPolicy(), time.Now().Add(-time.Minute))
	scopedChecks(t, tg, tg.client(t, sess, clientOpts{}))
}

func (tg *target) TestSessionTampered(t *testing.T) {
	tg.needAuth(t)
	tg.ensureBucket(t, readBucket)
	sess := tg.session(t, grantPolicy(), time.Now().Add(-time.Minute))
	// The genuine token reads; the same token with an allow-everything
	// session policy is refused even where the genuine one may go.
	must(tg.client(t, sess, clientOpts{}).ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: aws.String(readBucket)}))(t)
	forged := sess
	forged.token = tamper(t, sess.token)
	_, err := tg.client(t, forged, clientOpts{}).ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: aws.String(readBucket)})
	wantStatus(t, err, http.StatusForbidden)
	// A token signed with another key is refused.
	other := *tg
	other.sessionKey = randomBytes(32)
	stranger := other.session(t, grantPolicy(), time.Now().Add(-time.Minute))
	_, err = tg.client(t, stranger, clientOpts{}).
		ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: aws.String(readBucket)})
	wantStatus(t, err, http.StatusForbidden)
	// The session's key and secret without its token are nobody.
	_, err = tg.client(t, creds{key: sess.key, secret: sess.secret}, clientOpts{}).ListObjectsV2(ctx,
		&s3.ListObjectsV2Input{Bucket: aws.String(readBucket)})
	wantStatus(t, err, http.StatusForbidden)
}

func (tg *target) TestSessionExpired(t *testing.T) {
	tg.needAuth(t)
	tg.ensureBucket(t, readBucket)
	sess := tg.session(t, grantPolicy(), time.Now().Add(-2*sessionLife))
	_, err := tg.client(t, sess, clientOpts{}).ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: aws.String(readBucket)})
	wantStatus(t, err, http.StatusForbidden)
}

func (tg *target) TestAnonymous(t *testing.T) {
	tg.needAuth(t)
	name := tg.newBucket(t, "anon")
	put(t, tg.adminClient(t), name, "k", "v")
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/"},
		{http.MethodGet, "/" + name},
		{http.MethodGet, "/" + name + "/k"},
		{http.MethodHead, "/" + name + "/k"},
		{http.MethodPut, "/" + name + "/anon.txt"},
		{http.MethodDelete, "/" + name + "/k"},
		{http.MethodPut, "/parity-anon-" + strings.ToLower(randomText(6))},
	} {
		var body []byte
		if tc.method == http.MethodPut {
			body = []byte("anonymous")
		}
		if code, resp := tg.fetch(t, tc.method, tg.endpoint+tc.path, nil, body); code != http.StatusForbidden {
			t.Fatalf("anonymous %s %s = %d %s, want 403", tc.method, tc.path, code, resp)
		}
	}
	if got := getText(t, tg.adminClient(t), name, "k"); got != "v" {
		t.Fatalf("after anonymous requests, k = %q", got)
	}
}

func (tg *target) TestUnsignedPayload(t *testing.T) {
	name := tg.newBucket(t, "unsigned")
	for _, useTLS := range []bool{false, true} {
		c := tg.client(
			t,
			tg.admin,
			clientOpts{tls: useTLS},
			s3.WithAPIOptions(v4.SwapComputePayloadSHA256ForUnsignedPayloadMiddleware),
		)
		key := fmt.Sprintf("unsigned-tls-%v.bin", useTLS)
		data := randomBytes(64 << 10)
		must(
			c.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String(name), Key: aws.String(key), Body: bytes.NewReader(data)}),
		)(
			t,
		)
		got, _ := get(t, c, &s3.GetObjectInput{Bucket: aws.String(name), Key: aws.String(key)})
		sameBytes(t, "an UNSIGNED-PAYLOAD upload", got, data)
	}
}

// streamingPut uploads data as STREAMING-AWS4-HMAC-SHA256-PAYLOAD: aws-chunked,
// each chunk signed after the request's seed signature, as the Java SDK and
// many other clients send. The SDK's own signers make every signature; with
// tamper, the second chunk's is changed.
func (tg *target) streamingPut(
	t *testing.T,
	c creds,
	bucket, key string,
	data []byte,
	chunk int,
	tamper bool,
) (int, string) {
	t.Helper()
	req := must(http.NewRequestWithContext(ctx, http.MethodPut, tg.endpoint+"/"+bucket+"/"+key, nil))(t)
	req.Header.Set("Content-Encoding", "aws-chunked")
	req.Header.Set("X-Amz-Decoded-Content-Length", fmt.Sprint(len(data)))
	req.Header.Set("X-Amz-Content-Sha256", "STREAMING-AWS4-HMAC-SHA256-PAYLOAD")
	req.Header.Set("Content-Type", "application/octet-stream")
	if c.token != "" {
		req.Header.Set("X-Amz-Security-Token", c.token)
	}
	ac := aws.Credentials{AccessKeyID: c.key, SecretAccessKey: c.secret, SessionToken: c.token}
	now := time.Now().UTC()
	if err := v4.NewSigner().
		SignHTTP(ctx, ac, req, "STREAMING-AWS4-HMAC-SHA256-PAYLOAD", "s3", tg.region, now); err != nil {
		t.Fatal(err)
	}
	auth := req.Header.Get("Authorization")
	i := strings.Index(auth, "Signature=")
	seed := must(hex.DecodeString(auth[i+len("Signature="):]))(t)
	signer := v4.NewStreamSigner(ac, "s3", tg.region, seed)
	var body bytes.Buffer
	n := 0
	for off := 0; ; off = min(off+chunk, len(data)) {
		end := min(off+chunk, len(data))
		piece := data[off:end]
		sig := must(signer.GetSignature(ctx, nil, piece, now))(t)
		text := hex.EncodeToString(sig)
		if tamper && n == 1 {
			text = strings.Repeat("0", len(text))
		}
		fmt.Fprintf(&body, "%x;chunk-signature=%s\r\n", len(piece), text)
		body.Write(piece)
		body.WriteString("\r\n")
		n++
		if len(piece) == 0 {
			break
		}
	}
	req.Body = io.NopCloser(bytes.NewReader(body.Bytes()))
	req.ContentLength = int64(body.Len())
	resp, err := tg.httpClient(false).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	out := must(io.ReadAll(resp.Body))(t)
	return resp.StatusCode, string(out)
}

func (tg *target) TestStreamingSigned(t *testing.T) {
	name := tg.newBucket(t, "streaming")
	data := randomBytes(150 << 10)
	if code, body := tg.streamingPut(t, tg.admin, name, "chunked.bin", data, 64<<10, false); code != http.StatusOK {
		t.Fatalf("a chunk-signed PUT = %d %s", code, body)
	}
	got, out := get(t, tg.adminClient(t), &s3.GetObjectInput{Bucket: aws.String(name), Key: aws.String("chunked.bin")})
	sameBytes(t, "a chunk-signed upload", got, data)
	if aws.ToString(out.ContentEncoding) != "" {
		t.Fatalf("aws-chunked was kept as the object's Content-Encoding: %q", aws.ToString(out.ContentEncoding))
	}
	if !tg.auth {
		return
	}
	if !tg.oracleQuirk(t, "a forged chunk signature is 500 InternalError there, not 403") {
		code, body := tg.streamingPut(t, tg.admin, name, "tampered.bin", data, 64<<10, true)
		if code != http.StatusForbidden {
			t.Fatalf("a PUT with a forged chunk signature = %d %s, want 403", code, body)
		}
		_, err := tg.adminClient(t).
			HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String(name), Key: aws.String("tampered.bin")})
		wantStatus(t, err, http.StatusNotFound)
	}
	// A session signs chunks too.
	if sess := tg.sessionOrNil(t); sess != nil {
		tg.ensureBucket(t, writeBucket)
		if code, body := tg.streamingPut(
			t,
			*sess,
			writeBucket,
			"streaming-session.bin",
			data,
			64<<10,
			false,
		); code != http.StatusOK {
			t.Fatalf("a session's chunk-signed PUT = %d %s", code, body)
		}
		_, _ = tg.adminClient(t).
			DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: aws.String(writeBucket), Key: aws.String("streaming-session.bin")})
	}
}

// sessionOrNil is a session with the grants, or nil without a session key.
func (tg *target) sessionOrNil(t *testing.T) *creds {
	t.Helper()
	if tg.sessionKey == nil {
		return nil
	}
	s := tg.session(t, grantPolicy(), time.Now().Add(-time.Minute))
	return &s
}

func (tg *target) TestChecksumTrailers(t *testing.T) {
	name := tg.newBucket(t, "trailers")
	// Over HTTPS the SDK streams uploads aws-chunked with the checksum as a
	// trailer (STREAMING-UNSIGNED-PAYLOAD-TRAILER), and validates downloads
	// against the checksum S3 answers.
	c := tg.client(t, tg.admin, clientOpts{tls: true})
	for _, alg := range []types.ChecksumAlgorithm{"", types.ChecksumAlgorithmCrc32, types.ChecksumAlgorithmCrc64nvme, types.ChecksumAlgorithmCrc32c, types.ChecksumAlgorithmSha256} {
		key := "trailer-" + strings.ToLower(string(alg)) + ".bin"
		data := randomBytes(200 << 10)
		var captured http.Header
		must(c.PutObject(ctx, &s3.PutObjectInput{
			Bucket: aws.String(name), Key: aws.String(key), Body: bytes.NewReader(data), ChecksumAlgorithm: alg,
		}, func(o *s3.Options) { o.HTTPClient = capture(o.HTTPClient, &captured) }))(t)
		if !strings.Contains(captured.Get("Content-Encoding"), "aws-chunked") || captured.Get("X-Amz-Trailer") == "" {
			t.Fatalf("%s: the SDK sent no trailer (Content-Encoding %q, X-Amz-Trailer %q)", key,
				captured.Get("Content-Encoding"), captured.Get("X-Amz-Trailer"))
		}
		got, out := get(
			t,
			c,
			&s3.GetObjectInput{Bucket: aws.String(name), Key: aws.String(key), ChecksumMode: types.ChecksumModeEnabled},
		)
		sameBytes(t, key, got, data)
		if alg == types.ChecksumAlgorithmCrc64nvme && aws.ToString(out.ChecksumCRC64NVME) == "" {
			t.Fatalf("%s: GetObject answered no CRC64NVME", key)
		}
	}
}

func (tg *target) TestChecksumHeaders(t *testing.T) {
	name := tg.newBucket(t, "checksums")
	c := tg.adminClient(t)
	for _, alg := range []types.ChecksumAlgorithm{types.ChecksumAlgorithmCrc32, types.ChecksumAlgorithmCrc64nvme} {
		key := "header-" + strings.ToLower(string(alg)) + ".bin"
		data := randomBytes(32 << 10)
		must(c.PutObject(ctx, &s3.PutObjectInput{
			Bucket: aws.String(name), Key: aws.String(key), Body: bytes.NewReader(data), ChecksumAlgorithm: alg,
		}))(t)
		got, _ := get(
			t,
			c,
			&s3.GetObjectInput{Bucket: aws.String(name), Key: aws.String(key), ChecksumMode: types.ChecksumModeEnabled},
		)
		sameBytes(t, key, got, data)
	}
	// A checksum that does not match the body is refused, and nothing is stored.
	_, err := c.PutObject(ctx, &s3.PutObjectInput{
		Bucket: aws.String(name), Key: aws.String("bad-crc32.bin"), Body: strings.NewReader("checksummed"),
		ChecksumCRC32: aws.String("AAAAAA=="),
	})
	wantStatus(t, err, http.StatusBadRequest)
	_, err = c.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String(name), Key: aws.String("bad-crc32.bin")})
	wantStatus(t, err, http.StatusNotFound)
	_, err = c.PutObject(ctx, &s3.PutObjectInput{
		Bucket: aws.String(name), Key: aws.String("bad-md5.bin"), Body: strings.NewReader("checksummed"),
		ContentMD5: aws.String("AAAAAAAAAAAAAAAAAAAAAA=="),
	})
	wantStatus(t, err, http.StatusBadRequest)
}

// capture wraps an SDK HTTP client to keep the last request's headers.
func capture(next s3.HTTPClient, into *http.Header) s3.HTTPClient {
	return httpClientFunc(func(r *http.Request) (*http.Response, error) {
		*into = r.Header.Clone()
		return next.Do(r)
	})
}

type httpClientFunc func(*http.Request) (*http.Response, error)

func (f httpClientFunc) Do(r *http.Request) (*http.Response, error) { return f(r) }
