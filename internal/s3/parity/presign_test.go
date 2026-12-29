// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package parity

import (
	"bytes"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

var presignCases = []namedCase{
	{name: "GetAndPut", run: (*target).TestPresignGetPut},
	{name: "Expired", run: (*target).TestPresignExpired},
	{name: "TamperedSignature", run: (*target).TestPresignTampered},
	{name: "SessionToken", run: (*target).TestPresignSession},
}

// fetch sends a presigned request with plain HTTP, no SDK.
func (tg *target) fetch(t *testing.T, method, rawURL string, signed http.Header, body []byte) (int, []byte) {
	t.Helper()
	req := must(http.NewRequestWithContext(ctx, method, rawURL, bytes.NewReader(body)))(t)
	for k, v := range signed {
		if !strings.EqualFold(k, "Host") {
			req.Header[k] = v
		}
	}
	if body != nil {
		req.ContentLength = int64(len(body))
	}
	resp, err := tg.httpClient(false).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	data := must(io.ReadAll(resp.Body))(t)
	return resp.StatusCode, data
}

func (tg *target) TestPresignGetPut(t *testing.T) {
	c := tg.adminClient(t)
	name := tg.newBucket(t, "presign")
	pc := s3.NewPresignClient(c)
	put := must(pc.PresignPutObject(ctx, &s3.PutObjectInput{Bucket: aws.String(name), Key: aws.String("up.txt")}))(t)
	if code, body := tg.fetch(t, put.Method, put.URL, put.SignedHeader, []byte("presigned put")); code != http.StatusOK {
		t.Fatalf("presigned PUT = %d %s", code, body)
	}
	got := must(pc.PresignGetObject(ctx, &s3.GetObjectInput{Bucket: aws.String(name), Key: aws.String("up.txt")}))(t)
	code, body := tg.fetch(t, got.Method, got.URL, got.SignedHeader, nil)
	if code != http.StatusOK || string(body) != "presigned put" {
		t.Fatalf("presigned GET = %d %q", code, body)
	}
	// Response overrides in the presigned query.
	got = must(pc.PresignGetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String(name), Key: aws.String("up.txt"), ResponseContentType: aws.String("text/x-parity"),
	}))(t)
	req := must(http.NewRequestWithContext(ctx, http.MethodGet, got.URL, nil))(t)
	resp, err := tg.httpClient(false).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/x-parity" {
		t.Fatalf("presigned GET with response-content-type = %d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
}

func (tg *target) TestPresignExpired(t *testing.T) {
	tg.needAuth(t)
	c := tg.adminClient(t)
	name := tg.newBucket(t, "presignexp")
	put(t, c, name, "k", "v")
	pre := must(s3.NewPresignClient(c, s3.WithPresignExpires(time.Second)).PresignGetObject(ctx,
		&s3.GetObjectInput{Bucket: aws.String(name), Key: aws.String("k")}))(t)
	time.Sleep(2500 * time.Millisecond)
	if code, body := tg.fetch(t, pre.Method, pre.URL, pre.SignedHeader, nil); code != http.StatusForbidden {
		t.Fatalf("an expired presigned GET = %d %s, want 403", code, body)
	}
}

func (tg *target) TestPresignTampered(t *testing.T) {
	tg.needAuth(t)
	c := tg.adminClient(t)
	name := tg.newBucket(t, "presigntamper")
	put(t, c, name, "k", "v")
	put(t, c, name, "other", "w")
	pre := must(
		s3.NewPresignClient(c).PresignGetObject(ctx, &s3.GetObjectInput{Bucket: aws.String(name), Key: aws.String("k")}),
	)(
		t,
	)
	u := must(url.Parse(pre.URL))(t)
	q := u.Query()
	sig := q.Get("X-Amz-Signature")
	last := "0"
	if strings.HasSuffix(sig, "0") {
		last = "1"
	}
	q.Set("X-Amz-Signature", sig[:len(sig)-1]+last)
	u.RawQuery = q.Encode()
	if code, body := tg.fetch(t, pre.Method, u.String(), pre.SignedHeader, nil); code != http.StatusForbidden {
		t.Fatalf("a presigned GET with a changed signature = %d %s, want 403", code, body)
	}
	// The signature covers the path: another key with the same query is refused.
	u = must(url.Parse(pre.URL))(t)
	u.Path = strings.TrimSuffix(u.Path, "/k") + "/other"
	if code, body := tg.fetch(t, pre.Method, u.String(), pre.SignedHeader, nil); code != http.StatusForbidden {
		t.Fatalf("a presigned GET moved to another key = %d %s, want 403", code, body)
	}
	// Dropping the signature is anonymous.
	u = must(url.Parse(pre.URL))(t)
	u.RawQuery = ""
	if code, body := tg.fetch(t, pre.Method, u.String(), nil, nil); code != http.StatusForbidden {
		t.Fatalf("an unsigned GET = %d %s, want 403", code, body)
	}
}

func (tg *target) TestPresignSession(t *testing.T) {
	tg.needAuth(t)
	tg.ensureBucket(t, readBucket)
	tg.ensureBucket(t, writeBucket)
	admin := tg.adminClient(t)
	put(t, admin, readBucket, "presign-session.txt", "for a session")
	sess := tg.session(t, grantPolicy(), time.Now().Add(-time.Minute))
	pc := s3.NewPresignClient(tg.client(t, sess, clientOpts{}))
	pre := must(
		pc.PresignGetObject(ctx, &s3.GetObjectInput{Bucket: aws.String(readBucket), Key: aws.String("presign-session.txt")}),
	)(
		t,
	)
	if !strings.Contains(pre.URL, "X-Amz-Security-Token=") {
		t.Fatalf("a session's presigned URL carries no token: %s", pre.URL)
	}
	code, body := tg.fetch(t, pre.Method, pre.URL, pre.SignedHeader, nil)
	if code != http.StatusOK || string(body) != "for a session" {
		t.Fatalf("a session's presigned GET = %d %q", code, body)
	}
	up := must(
		pc.PresignPutObject(ctx, &s3.PutObjectInput{Bucket: aws.String(writeBucket), Key: aws.String("presign-session.txt")}),
	)(
		t,
	)
	if code, body := tg.fetch(t, up.Method, up.URL, up.SignedHeader, []byte("session put")); code != http.StatusOK {
		t.Fatalf("a session's presigned PUT = %d %s", code, body)
	}
	// Its session policy still binds a presigned URL.
	denied := must(
		pc.PresignPutObject(ctx, &s3.PutObjectInput{Bucket: aws.String(readBucket), Key: aws.String("nope.txt")}),
	)(
		t,
	)
	if code, body := tg.fetch(
		t,
		denied.Method,
		denied.URL,
		denied.SignedHeader,
		[]byte("x"),
	); code != http.StatusForbidden {
		t.Fatalf("a session's presigned PUT outside its policy = %d %s, want 403", code, body)
	}
	_, _ = admin.DeleteObject(
		ctx,
		&s3.DeleteObjectInput{Bucket: aws.String(writeBucket), Key: aws.String("presign-session.txt")},
	)
	_, _ = admin.DeleteObject(
		ctx,
		&s3.DeleteObjectInput{Bucket: aws.String(readBucket), Key: aws.String("presign-session.txt")},
	)
}
