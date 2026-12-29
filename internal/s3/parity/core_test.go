// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package parity

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
)

var coreCases = []namedCase{
	{name: "Buckets", run: (*target).TestBuckets},
	{name: "Objects", run: (*target).TestObjects},
	{name: "Ranges", run: (*target).TestRanges},
	{name: "ConditionalReads", run: (*target).TestConditionalReads},
	{name: "ConditionalWrites", run: (*target).TestConditionalWrites},
	{name: "CopyObject", run: (*target).TestCopyObject},
	{name: "DeleteObjects", run: (*target).TestDeleteObjects},
	{name: "ListObjectsV2", run: (*target).TestListObjectsV2},
	{name: "Tagging", run: (*target).TestTagging},
	{name: "PathStyle", run: (*target).TestPathStyle},
	{name: "VirtualHost", run: (*target).TestVirtualHost},
	{name: "SSEHeaderAccepted", run: (*target).TestSSEHeader},
}

func (tg *target) TestBuckets(t *testing.T) {
	c := tg.adminClient(t)
	name := "parity-bucket-" + strings.ToLower(randomText(8))
	b := aws.String(name)
	must(c.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: b}))(t)
	t.Cleanup(func() { tg.dropBucket(t, name) })
	_, err := c.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: b})
	wantStatus(t, err, http.StatusConflict)
	must(c.HeadBucket(ctx, &s3.HeadBucketInput{Bucket: b}))(t)
	list := must(c.ListBuckets(ctx, &s3.ListBucketsInput{}))(t)
	if !slices.ContainsFunc(list.Buckets, func(x types.Bucket) bool { return aws.ToString(x.Name) == name }) {
		t.Fatalf("ListBuckets does not list %s", name)
	}
	_, err = c.HeadBucket(ctx, &s3.HeadBucketInput{Bucket: aws.String(name + "-missing")})
	wantStatus(t, err, http.StatusNotFound)

	put(t, c, name, "k", "v")
	_, err = c.DeleteBucket(ctx, &s3.DeleteBucketInput{Bucket: b})
	wantStatus(t, err, http.StatusConflict)
	wantCode(t, err, "BucketNotEmpty")
	must(c.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: b, Key: aws.String("k")}))(t)
	must(c.DeleteBucket(ctx, &s3.DeleteBucketInput{Bucket: b}))(t)
	_, err = c.HeadBucket(ctx, &s3.HeadBucketInput{Bucket: b})
	wantStatus(t, err, http.StatusNotFound)
}

func (tg *target) TestObjects(t *testing.T) {
	c := tg.adminClient(t)
	name := tg.newBucket(t, "objects")
	b := aws.String(name)
	in := &s3.PutObjectInput{
		Bucket: b, Key: aws.String("dir/hello.txt"), Body: strings.NewReader("hello world"),
		ContentType: aws.String("text/plain"), CacheControl: aws.String("max-age=60"),
		ContentDisposition: aws.String(`attachment; filename="hello.txt"`),
		Metadata:           map[string]string{"owner": "parity", "case": "objects"},
	}
	out := must(c.PutObject(ctx, in))(t)
	if out.ETag == nil || *out.ETag != `"5eb63bbbe01eeed093cb22bb8f5acdc3"` {
		t.Fatalf("PutObject ETag = %v, want the MD5 of the body", aws.ToString(out.ETag))
	}
	data, got := get(t, c, &s3.GetObjectInput{Bucket: b, Key: in.Key})
	if string(data) != "hello world" || aws.ToString(got.ContentType) != "text/plain" ||
		aws.ToString(got.CacheControl) != "max-age=60" || aws.ToString(got.ContentDisposition) != *in.ContentDisposition ||
		got.Metadata["owner"] != "parity" || got.Metadata["case"] != "objects" {
		t.Fatalf("GetObject = %q %s %s %s %v", data, aws.ToString(got.ContentType), aws.ToString(got.CacheControl),
			aws.ToString(got.ContentDisposition), got.Metadata)
	}
	head := must(c.HeadObject(ctx, &s3.HeadObjectInput{Bucket: b, Key: in.Key}))(t)
	if aws.ToInt64(head.ContentLength) != 11 || aws.ToString(head.ETag) != aws.ToString(out.ETag) ||
		head.Metadata["owner"] != "parity" {
		t.Fatalf("HeadObject = %d %s %v", aws.ToInt64(head.ContentLength), aws.ToString(head.ETag), head.Metadata)
	}
	// Keys with characters that need escaping.
	for _, k := range []string{"a b+c.txt", "unicode/ключ.txt", "x=y&z?.txt", "deep/a/b/c/d.txt"} {
		put(t, c, name, k, k)
		if got := getText(t, c, name, k); got != k {
			t.Fatalf("key %q round-tripped %q", k, got)
		}
	}
	// An empty object.
	put(t, c, name, "empty", "")
	if got := getText(t, c, name, "empty"); got != "" {
		t.Fatalf("empty object = %q", got)
	}
	must(c.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: b, Key: in.Key}))(t)
	_, err := c.GetObject(ctx, &s3.GetObjectInput{Bucket: b, Key: in.Key})
	var nsk *types.NoSuchKey
	if !errors.As(err, &nsk) {
		t.Fatalf("GetObject after delete: want NoSuchKey, got %v", err)
	}
	_, err = c.HeadObject(ctx, &s3.HeadObjectInput{Bucket: b, Key: in.Key})
	wantStatus(t, err, http.StatusNotFound)
	// Deleting what is not there succeeds.
	must(c.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: b, Key: aws.String("never-was")}))(t)
	_, err = c.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String(name + "-missing"), Key: aws.String("k")})
	wantStatus(t, err, http.StatusNotFound)
}

func (tg *target) TestRanges(t *testing.T) {
	c := tg.adminClient(t)
	name := tg.newBucket(t, "ranges")
	put(t, c, name, "r", "0123456789")
	for _, tc := range []struct{ rng, want, contentRange string }{
		{"bytes=0-4", "01234", "bytes 0-4/10"},
		{"bytes=6-", "6789", "bytes 6-9/10"},
		{"bytes=-3", "789", "bytes 7-9/10"},
		{"bytes=8-100", "89", "bytes 8-9/10"},
	} {
		data, out := get(t, c, &s3.GetObjectInput{Bucket: aws.String(name), Key: aws.String("r"), Range: aws.String(tc.rng)})
		if string(data) != tc.want || aws.ToString(out.ContentRange) != tc.contentRange {
			t.Fatalf("Range %s = %q (%s), want %q (%s)", tc.rng, data, aws.ToString(out.ContentRange), tc.want, tc.contentRange)
		}
	}
	_, err := c.GetObject(
		ctx,
		&s3.GetObjectInput{Bucket: aws.String(name), Key: aws.String("r"), Range: aws.String("bytes=20-30")},
	)
	wantStatus(t, err, http.StatusRequestedRangeNotSatisfiable)
}

func (tg *target) TestConditionalReads(t *testing.T) {
	c := tg.adminClient(t)
	name := tg.newBucket(t, "condread")
	etag := aws.ToString(put(t, c, name, "k", "conditional").ETag)
	b, k := aws.String(name), aws.String("k")
	past, future := time.Now().Add(-24*time.Hour), time.Now().Add(24*time.Hour)

	get(t, c, &s3.GetObjectInput{Bucket: b, Key: k, IfMatch: aws.String(etag)})
	_, err := c.GetObject(ctx, &s3.GetObjectInput{Bucket: b, Key: k, IfMatch: aws.String(`"0000"`)})
	wantStatus(t, err, http.StatusPreconditionFailed)
	_, err = c.GetObject(ctx, &s3.GetObjectInput{Bucket: b, Key: k, IfNoneMatch: aws.String(etag)})
	wantStatus(t, err, http.StatusNotModified)
	get(t, c, &s3.GetObjectInput{Bucket: b, Key: k, IfNoneMatch: aws.String(`"0000"`)})
	_, err = c.GetObject(ctx, &s3.GetObjectInput{Bucket: b, Key: k, IfModifiedSince: aws.Time(future)})
	wantStatus(t, err, http.StatusNotModified)
	get(t, c, &s3.GetObjectInput{Bucket: b, Key: k, IfModifiedSince: aws.Time(past)})
	_, err = c.GetObject(ctx, &s3.GetObjectInput{Bucket: b, Key: k, IfUnmodifiedSince: aws.Time(past)})
	wantStatus(t, err, http.StatusPreconditionFailed)
	get(t, c, &s3.GetObjectInput{Bucket: b, Key: k, IfUnmodifiedSince: aws.Time(future)})
	_, err = c.HeadObject(ctx, &s3.HeadObjectInput{Bucket: b, Key: k, IfNoneMatch: aws.String(etag)})
	wantStatus(t, err, http.StatusNotModified)
	_, err = c.HeadObject(ctx, &s3.HeadObjectInput{Bucket: b, Key: k, IfMatch: aws.String(`"0000"`)})
	wantStatus(t, err, http.StatusPreconditionFailed)
}

func (tg *target) TestConditionalWrites(t *testing.T) {
	c := tg.adminClient(t)
	name := tg.newBucket(t, "condwrite")
	b, k := aws.String(name), aws.String("once")
	must(
		c.PutObject(
			ctx,
			&s3.PutObjectInput{Bucket: b, Key: k, Body: strings.NewReader("first"), IfNoneMatch: aws.String("*")},
		),
	)(
		t,
	)
	_, err := c.PutObject(
		ctx,
		&s3.PutObjectInput{Bucket: b, Key: k, Body: strings.NewReader("second"), IfNoneMatch: aws.String("*")},
	)
	wantStatus(t, err, http.StatusPreconditionFailed)
	if got := getText(t, c, name, "once"); got != "first" {
		t.Fatalf("If-None-Match: * let an overwrite through: %q", got)
	}
}

func (tg *target) TestCopyObject(t *testing.T) {
	c := tg.adminClient(t)
	name := tg.newBucket(t, "copy")
	other := tg.newBucket(t, "copydst")
	b := aws.String(name)
	must(c.PutObject(ctx, &s3.PutObjectInput{
		Bucket: b, Key: aws.String("src.txt"), Body: strings.NewReader("copy me"),
		ContentType: aws.String("text/plain"), Metadata: map[string]string{"origin": "src"},
	}))(t)

	// COPY (the default) keeps the source's metadata.
	cp := must(c.CopyObject(ctx, &s3.CopyObjectInput{
		Bucket: b, Key: aws.String("kept.txt"), CopySource: aws.String(name + "/src.txt"),
	}))(t)
	if cp.CopyObjectResult == nil || cp.CopyObjectResult.ETag == nil {
		t.Fatal("CopyObject returned no ETag")
	}
	data, got := get(t, c, &s3.GetObjectInput{Bucket: b, Key: aws.String("kept.txt")})
	if string(data) != "copy me" || got.Metadata["origin"] != "src" || aws.ToString(got.ContentType) != "text/plain" {
		t.Fatalf("COPY = %q %v %s", data, got.Metadata, aws.ToString(got.ContentType))
	}
	// REPLACE takes the request's.
	must(c.CopyObject(ctx, &s3.CopyObjectInput{
		Bucket: b, Key: aws.String("replaced.txt"), CopySource: aws.String(name + "/src.txt"),
		MetadataDirective: types.MetadataDirectiveReplace, ContentType: aws.String("application/json"),
		Metadata: map[string]string{"origin": "replaced"},
	}))(t)
	data, got = get(t, c, &s3.GetObjectInput{Bucket: b, Key: aws.String("replaced.txt")})
	if string(data) != "copy me" || got.Metadata["origin"] != "replaced" ||
		aws.ToString(got.ContentType) != "application/json" {
		t.Fatalf("REPLACE = %q %v %s", data, got.Metadata, aws.ToString(got.ContentType))
	}
	// Across buckets, with a key that needs escaping.
	put(t, c, name, "with space+plus.txt", "escaped")
	must(c.CopyObject(ctx, &s3.CopyObjectInput{
		Bucket: aws.String(other), Key: aws.String("dst.txt"), CopySource: aws.String(name + "/with%20space%2Bplus.txt"),
	}))(t)
	if got := getText(t, c, other, "dst.txt"); got != "escaped" {
		t.Fatalf("cross-bucket copy = %q", got)
	}
	// In place, REPLACE updates the metadata.
	must(c.CopyObject(ctx, &s3.CopyObjectInput{
		Bucket: b, Key: aws.String("src.txt"), CopySource: aws.String(name + "/src.txt"),
		MetadataDirective: types.MetadataDirectiveReplace, Metadata: map[string]string{"origin": "self"},
	}))(t)
	head := must(c.HeadObject(ctx, &s3.HeadObjectInput{Bucket: b, Key: aws.String("src.txt")}))(t)
	if head.Metadata["origin"] != "self" {
		t.Fatalf("in-place REPLACE left %v", head.Metadata)
	}
	_, err := c.CopyObject(
		ctx,
		&s3.CopyObjectInput{Bucket: b, Key: aws.String("x"), CopySource: aws.String(name + "/missing")},
	)
	wantStatus(t, err, http.StatusNotFound)
}

func (tg *target) TestDeleteObjects(t *testing.T) {
	c := tg.adminClient(t)
	name := tg.newBucket(t, "delobjs")
	ids := make([]types.ObjectIdentifier, 0, 6)
	for i := range 5 {
		k := fmt.Sprintf("d/%d.txt", i)
		put(t, c, name, k, k)
		ids = append(ids, types.ObjectIdentifier{Key: aws.String(k)})
	}
	ids = append(ids, types.ObjectIdentifier{Key: aws.String("d/never-was.txt")})
	out := must(
		c.DeleteObjects(ctx, &s3.DeleteObjectsInput{Bucket: aws.String(name), Delete: &types.Delete{Objects: ids}}),
	)(
		t,
	)
	if len(out.Deleted) != 6 || len(out.Errors) != 0 {
		t.Fatalf("DeleteObjects deleted %d, failed %d", len(out.Deleted), len(out.Errors))
	}
	list := must(c.ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: aws.String(name)}))(t)
	if len(list.Contents) != 0 {
		t.Fatalf("%d objects left", len(list.Contents))
	}
	// Quiet reports nothing on success.
	put(t, c, name, "q", "q")
	out = must(c.DeleteObjects(ctx, &s3.DeleteObjectsInput{Bucket: aws.String(name), Delete: &types.Delete{
		Objects: []types.ObjectIdentifier{{Key: aws.String("q")}}, Quiet: aws.Bool(true),
	}}))(t)
	if len(out.Deleted) != 0 || len(out.Errors) != 0 {
		t.Fatalf("quiet DeleteObjects reported %d deleted, %d errors", len(out.Deleted), len(out.Errors))
	}
}

func (tg *target) TestListObjectsV2(t *testing.T) {
	c := tg.adminClient(t)
	name := tg.newBucket(t, "list")
	b := aws.String(name)
	keys := []string{"a.txt", "b/1.txt", "b/2.txt", "b/c/3.txt", "c.txt", "d/4.txt", "e.txt"}
	for _, k := range keys {
		put(t, c, name, k, k)
	}
	// Pagination: every key once, in order, two at a time.
	var seen []string
	pages := 0
	p := s3.NewListObjectsV2Paginator(c, &s3.ListObjectsV2Input{Bucket: b, MaxKeys: aws.Int32(2)})
	for p.HasMorePages() {
		page := must(p.NextPage(ctx))(t)
		pages++
		for _, o := range page.Contents {
			seen = append(seen, aws.ToString(o.Key))
			if aws.ToInt64(o.Size) != int64(len(aws.ToString(o.Key))) || o.ETag == nil || o.LastModified == nil {
				t.Fatalf("listing entry %s: size %d etag %v", aws.ToString(o.Key), aws.ToInt64(o.Size), o.ETag)
			}
		}
	}
	if !slices.Equal(seen, keys) || pages != 4 {
		t.Fatalf("paginated %d pages: %v", pages, seen)
	}
	// Prefix.
	out := must(c.ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: b, Prefix: aws.String("b/")}))(t)
	if len(out.Contents) != 3 || aws.ToInt32(out.KeyCount) != 3 {
		t.Fatalf("prefix b/: %d objects, KeyCount %d", len(out.Contents), aws.ToInt32(out.KeyCount))
	}
	// Delimiter at the top and under a prefix.
	out = must(c.ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: b, Delimiter: aws.String("/")}))(t)
	top := make([]string, 0, len(out.Contents))
	prefixes := make([]string, 0, len(out.CommonPrefixes))
	for _, o := range out.Contents {
		top = append(top, aws.ToString(o.Key))
	}
	for _, cp := range out.CommonPrefixes {
		prefixes = append(prefixes, aws.ToString(cp.Prefix))
	}
	if !slices.Equal(top, []string{"a.txt", "c.txt", "e.txt"}) || !slices.Equal(prefixes, []string{"b/", "d/"}) {
		t.Fatalf("delimiter /: objects %v, prefixes %v", top, prefixes)
	}
	out = must(
		c.ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: b, Prefix: aws.String("b/"), Delimiter: aws.String("/")}),
	)(
		t,
	)
	if len(out.Contents) != 2 || len(out.CommonPrefixes) != 1 || aws.ToString(out.CommonPrefixes[0].Prefix) != "b/c/" {
		t.Fatalf("prefix b/ delimiter /: %d objects, prefixes %v", len(out.Contents), out.CommonPrefixes)
	}
	// Paginating over common prefixes counts each prefix once.
	seen = nil
	p = s3.NewListObjectsV2Paginator(
		c,
		&s3.ListObjectsV2Input{Bucket: b, Delimiter: aws.String("/"), MaxKeys: aws.Int32(1)},
	)
	for p.HasMorePages() {
		page := must(p.NextPage(ctx))(t)
		for _, o := range page.Contents {
			seen = append(seen, aws.ToString(o.Key))
		}
		for _, cp := range page.CommonPrefixes {
			seen = append(seen, aws.ToString(cp.Prefix))
		}
	}
	if !slices.Equal(seen, []string{"a.txt", "b/", "c.txt", "d/", "e.txt"}) {
		t.Fatalf("paginated with delimiter: %v", seen)
	}
	// StartAfter.
	out = must(c.ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: b, StartAfter: aws.String("c.txt")}))(t)
	if len(out.Contents) != 2 || aws.ToString(out.Contents[0].Key) != "d/4.txt" {
		t.Fatalf("start-after c.txt: %v", out.Contents)
	}
	// ListObjects (v1) still answers.
	v1 := must(c.ListObjects(ctx, &s3.ListObjectsInput{Bucket: b, Delimiter: aws.String("/")}))(t)
	if len(v1.Contents) != 3 || len(v1.CommonPrefixes) != 2 {
		t.Fatalf("ListObjects: %d objects, %d prefixes", len(v1.Contents), len(v1.CommonPrefixes))
	}
}

func (tg *target) TestTagging(t *testing.T) {
	c := tg.adminClient(t)
	name := tg.newBucket(t, "tagging")
	b := aws.String(name)
	must(c.PutObject(ctx, &s3.PutObjectInput{
		Bucket: b, Key: aws.String("t"), Body: strings.NewReader("tagged"), Tagging: aws.String("env=test&team=parity"),
	}))(t)
	tags := must(c.GetObjectTagging(ctx, &s3.GetObjectTaggingInput{Bucket: b, Key: aws.String("t")}))(t)
	if got := tagMap(tags.TagSet); got["env"] != "test" || got["team"] != "parity" || len(got) != 2 {
		t.Fatalf("tags from PutObject = %v", got)
	}
	must(c.PutObjectTagging(ctx, &s3.PutObjectTaggingInput{Bucket: b, Key: aws.String("t"), Tagging: &types.Tagging{
		TagSet: []types.Tag{{Key: aws.String("stage"), Value: aws.String("two")}},
	}}))(t)
	tags = must(c.GetObjectTagging(ctx, &s3.GetObjectTaggingInput{Bucket: b, Key: aws.String("t")}))(t)
	if got := tagMap(tags.TagSet); got["stage"] != "two" || len(got) != 1 {
		t.Fatalf("tags after PutObjectTagging = %v", got)
	}
	_, out := get(t, c, &s3.GetObjectInput{Bucket: b, Key: aws.String("t")})
	if aws.ToInt32(out.TagCount) != 1 {
		t.Fatalf("x-amz-tagging-count = %d", aws.ToInt32(out.TagCount))
	}
	must(c.DeleteObjectTagging(ctx, &s3.DeleteObjectTaggingInput{Bucket: b, Key: aws.String("t")}))(t)
	tags = must(c.GetObjectTagging(ctx, &s3.GetObjectTaggingInput{Bucket: b, Key: aws.String("t")}))(t)
	if len(tags.TagSet) != 0 {
		t.Fatalf("tags after DeleteObjectTagging = %v", tagMap(tags.TagSet))
	}
}

func tagMap(ts []types.Tag) map[string]string {
	m := map[string]string{}
	for _, t := range ts {
		m[aws.ToString(t.Key)] = aws.ToString(t.Value)
	}
	return m
}

func (tg *target) TestPathStyle(t *testing.T)   { tg.addressing(t, false) }
func (tg *target) TestVirtualHost(t *testing.T) { tg.addressing(t, true) }

// addressing drives one addressing style, and reads with the other.
func (tg *target) addressing(t *testing.T, virtualHost bool) {
	t.Helper()
	name := tg.newBucket(t, "addr")
	c := tg.client(t, tg.admin, clientOpts{virtualHost: virtualHost})
	put(t, c, name, "dir/k.txt", "addressed")
	if got := getText(t, c, name, "dir/k.txt"); got != "addressed" {
		t.Fatalf("got %q", got)
	}
	list := must(c.ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: aws.String(name)}))(t)
	if len(list.Contents) != 1 {
		t.Fatalf("listed %d objects", len(list.Contents))
	}
	must(c.HeadBucket(ctx, &s3.HeadBucketInput{Bucket: aws.String(name)}))(t)
	must(c.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: aws.String(name), Key: aws.String("dir/k.txt")}))(t)
	// What one style wrote the other reads.
	other := tg.client(t, tg.admin, clientOpts{virtualHost: !virtualHost})
	put(t, c, name, "x", "cross")
	if got := getText(t, other, name, "x"); got != "cross" {
		t.Fatalf("other addressing style got %q", got)
	}
}

func (tg *target) TestSSEHeader(t *testing.T) {
	tg.oracleSkip(t, "an SSE PUT is 500 InternalError there: kind-aws configures it no encryption key")
	c := tg.adminClient(t)
	name := tg.newBucket(t, "sse")
	b := aws.String(name)
	must(c.PutObject(ctx, &s3.PutObjectInput{
		Bucket:               b,
		Key:                  aws.String("aes"),
		Body:                 strings.NewReader("aes256"),
		ServerSideEncryption: types.ServerSideEncryptionAes256,
	}))(t)
	if got := getText(t, c, name, "aes"); got != "aes256" {
		t.Fatalf("SSE-S3 object = %q", got)
	}
	// SSE-KMS is accepted and changes nothing: there is no KMS behind it.
	must(c.PutObject(ctx, &s3.PutObjectInput{
		Bucket: b, Key: aws.String("kms"), Body: strings.NewReader("kms"),
		ServerSideEncryption: types.ServerSideEncryptionAwsKms, SSEKMSKeyId: aws.String("alias/parity"),
	}))(t)
	if got := getText(t, c, name, "kms"); got != "kms" {
		t.Fatalf("SSE-KMS object = %q", got)
	}
}
