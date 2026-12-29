// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package parity

import (
	"bytes"
	"crypto/md5" //nolint:gosec // S3's multipart ETag is an MD5 of MD5s
	"encoding/hex"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
)

var multipartCases = []namedCase{
	{name: "Complete", run: (*target).TestMultipartComplete},
	{name: "PartTooSmall", run: (*target).TestMultipartTooSmall},
	{name: "Abort", run: (*target).TestMultipartAbort},
	{name: "ListPartsPaged", run: (*target).TestMultipartListPaged},
}

const mib = 1 << 20

func uploadPart(t *testing.T, c *s3.Client, bucket, key, id string, n int32, data []byte) types.CompletedPart {
	t.Helper()
	out := must(c.UploadPart(ctx, &s3.UploadPartInput{
		Bucket: aws.String(bucket), Key: aws.String(key), UploadId: aws.String(id), PartNumber: aws.Int32(n),
		Body: bytes.NewReader(data),
	}))(t)
	return types.CompletedPart{ETag: out.ETag, PartNumber: aws.Int32(n)}
}

// multipartETag is S3's ETag for parts: the MD5 of their MD5s, and -N.
func multipartETag(parts ...[]byte) string {
	var sums []byte
	for _, p := range parts {
		s := md5.Sum(p) //nolint:gosec // see the import
		sums = append(sums, s[:]...)
	}
	s := md5.Sum(sums) //nolint:gosec // see the import
	return fmt.Sprintf(`"%s-%d"`, hex.EncodeToString(s[:]), len(parts))
}

func (tg *target) TestMultipartComplete(t *testing.T) {
	c := tg.adminClient(t)
	name := tg.newBucket(t, "mpu")
	b, k := aws.String(name), aws.String("big.bin")
	source := randomBytes(6 * mib)
	must(c.PutObject(ctx, &s3.PutObjectInput{Bucket: b, Key: aws.String("source.bin"), Body: bytes.NewReader(source)}))(t)

	up := must(c.CreateMultipartUpload(ctx, &s3.CreateMultipartUploadInput{
		Bucket: b, Key: k, ContentType: aws.String("application/x-parity"), Metadata: map[string]string{"kind": "multipart"},
	}))(t)
	id := aws.ToString(up.UploadId)
	if id == "" {
		t.Fatal("CreateMultipartUpload returned no upload id")
	}
	// The upload is listed.
	ups := must(c.ListMultipartUploads(ctx, &s3.ListMultipartUploadsInput{Bucket: b}))(t)
	if !slices.ContainsFunc(ups.Uploads, func(u types.MultipartUpload) bool {
		return aws.ToString(u.UploadId) == id && aws.ToString(u.Key) == "big.bin"
	}) {
		t.Fatalf("ListMultipartUploads does not list %s", id)
	}

	p1 := randomBytes(5 * mib)
	part1 := uploadPart(t, c, name, "big.bin", id, 1, p1)
	// Part 2 is copied: 5 MiB of the source, from offset 1 MiB.
	cp := must(c.UploadPartCopy(ctx, &s3.UploadPartCopyInput{
		Bucket: b, Key: k, UploadId: up.UploadId, PartNumber: aws.Int32(2),
		CopySource: aws.String(name + "/source.bin"), CopySourceRange: aws.String(fmt.Sprintf("bytes=%d-%d", mib, 6*mib-1)),
	}))(t)
	p2 := source[mib : 6*mib]
	part2 := types.CompletedPart{ETag: cp.CopyPartResult.ETag, PartNumber: aws.Int32(2)}
	// The last part may be small.
	p3 := []byte("the end")
	part3 := uploadPart(t, c, name, "big.bin", id, 3, p3)

	parts := must(c.ListParts(ctx, &s3.ListPartsInput{Bucket: b, Key: k, UploadId: up.UploadId}))(t)
	if len(parts.Parts) != 3 {
		t.Fatalf("ListParts: %d parts", len(parts.Parts))
	}
	for i, want := range [][]byte{p1, p2, p3} {
		got := parts.Parts[i]
		if aws.ToInt32(got.PartNumber) != int32(i+1) || aws.ToInt64(got.Size) != int64(len(want)) {
			t.Fatalf("part %d: number %d size %d", i+1, aws.ToInt32(got.PartNumber), aws.ToInt64(got.Size))
		}
	}
	if aws.ToString(parts.Parts[1].ETag) != aws.ToString(part2.ETag) {
		t.Fatalf("copied part's ETag %s, listed %s", aws.ToString(part2.ETag), aws.ToString(parts.Parts[1].ETag))
	}

	done := must(c.CompleteMultipartUpload(ctx, &s3.CompleteMultipartUploadInput{
		Bucket: b, Key: k, UploadId: up.UploadId,
		MultipartUpload: &types.CompletedMultipartUpload{Parts: []types.CompletedPart{part1, part2, part3}},
	}))(t)
	if want := multipartETag(p1, p2, p3); aws.ToString(done.ETag) != want {
		t.Fatalf("multipart ETag = %s, want %s", aws.ToString(done.ETag), want)
	}
	data, out := get(t, c, &s3.GetObjectInput{Bucket: b, Key: k})
	sameBytes(t, "the completed object", data, slices.Concat(p1, p2, p3))
	if aws.ToString(out.ETag) != aws.ToString(done.ETag) || out.Metadata["kind"] != "multipart" ||
		aws.ToString(out.ContentType) != "application/x-parity" {
		t.Fatalf(
			"completed object: etag %s metadata %v type %s",
			aws.ToString(out.ETag),
			out.Metadata,
			aws.ToString(out.ContentType),
		)
	}
	// A range across the part boundary.
	rng, _ := get(
		t,
		c,
		&s3.GetObjectInput{Bucket: b, Key: k, Range: aws.String(fmt.Sprintf("bytes=%d-%d", 5*mib-2, 5*mib+1))},
	)
	sameBytes(t, "a range across parts", rng, slices.Concat(p1[5*mib-2:], p2[:2]))
	// GET by part number.
	pn, out := get(t, c, &s3.GetObjectInput{Bucket: b, Key: k, PartNumber: aws.Int32(3)})
	sameBytes(t, "part 3 by number", pn, p3)
	if aws.ToInt32(out.PartsCount) != 3 {
		t.Fatalf("x-amz-mp-parts-count = %d", aws.ToInt32(out.PartsCount))
	}
	// The upload is gone.
	ups = must(c.ListMultipartUploads(ctx, &s3.ListMultipartUploadsInput{Bucket: b}))(t)
	if slices.ContainsFunc(ups.Uploads, func(u types.MultipartUpload) bool { return aws.ToString(u.UploadId) == id }) {
		t.Fatal("a completed upload is still listed")
	}
	_, err := c.ListParts(ctx, &s3.ListPartsInput{Bucket: b, Key: k, UploadId: up.UploadId})
	wantStatus(t, err, http.StatusNotFound)
	wantCode(t, err, "NoSuchUpload")
}

func (tg *target) TestMultipartTooSmall(t *testing.T) {
	c := tg.adminClient(t)
	name := tg.newBucket(t, "mpusmall")
	b, k := aws.String(name), aws.String("small.bin")
	up := must(c.CreateMultipartUpload(ctx, &s3.CreateMultipartUploadInput{Bucket: b, Key: k}))(t)
	id := aws.ToString(up.UploadId)
	part1 := uploadPart(t, c, name, "small.bin", id, 1, []byte(strings.Repeat("a", 1024)))
	part2 := uploadPart(t, c, name, "small.bin", id, 2, []byte("b"))
	_, err := c.CompleteMultipartUpload(ctx, &s3.CompleteMultipartUploadInput{
		Bucket: b, Key: k, UploadId: up.UploadId,
		MultipartUpload: &types.CompletedMultipartUpload{Parts: []types.CompletedPart{part1, part2}},
	})
	wantStatus(t, err, http.StatusBadRequest)
	wantCode(t, err, "EntityTooSmall")
	// A part with the wrong ETag is refused too.
	_, err = c.CompleteMultipartUpload(ctx, &s3.CompleteMultipartUploadInput{
		Bucket: b, Key: k, UploadId: up.UploadId,
		MultipartUpload: &types.CompletedMultipartUpload{Parts: []types.CompletedPart{
			{ETag: aws.String(`"00000000000000000000000000000000"`), PartNumber: aws.Int32(1)},
		}},
	})
	wantStatus(t, err, http.StatusBadRequest)
	wantCode(t, err, "InvalidPart")
	// A single small part is a whole object.
	done := must(c.CompleteMultipartUpload(ctx, &s3.CompleteMultipartUploadInput{
		Bucket: b, Key: k, UploadId: up.UploadId,
		MultipartUpload: &types.CompletedMultipartUpload{Parts: []types.CompletedPart{part1}},
	}))(t)
	if !strings.HasSuffix(aws.ToString(done.ETag), `-1"`) {
		t.Fatalf("one-part ETag = %s", aws.ToString(done.ETag))
	}
}

func (tg *target) TestMultipartAbort(t *testing.T) {
	c := tg.adminClient(t)
	name := tg.newBucket(t, "mpuabort")
	b, k := aws.String(name), aws.String("aborted.bin")
	up := must(c.CreateMultipartUpload(ctx, &s3.CreateMultipartUploadInput{Bucket: b, Key: k}))(t)
	uploadPart(t, c, name, "aborted.bin", aws.ToString(up.UploadId), 1, []byte("doomed"))
	must(c.AbortMultipartUpload(ctx, &s3.AbortMultipartUploadInput{Bucket: b, Key: k, UploadId: up.UploadId}))(t)
	_, err := c.ListParts(ctx, &s3.ListPartsInput{Bucket: b, Key: k, UploadId: up.UploadId})
	wantStatus(t, err, http.StatusNotFound)
	_, err = c.UploadPart(ctx, &s3.UploadPartInput{
		Bucket: b, Key: k, UploadId: up.UploadId, PartNumber: aws.Int32(2), Body: strings.NewReader("late"),
	})
	wantStatus(t, err, http.StatusNotFound)
	ups := must(c.ListMultipartUploads(ctx, &s3.ListMultipartUploadsInput{Bucket: b}))(t)
	if len(ups.Uploads) != 0 {
		t.Fatalf("%d uploads listed after abort", len(ups.Uploads))
	}
	_, err = c.HeadObject(ctx, &s3.HeadObjectInput{Bucket: b, Key: k})
	wantStatus(t, err, http.StatusNotFound)
}

func (tg *target) TestMultipartListPaged(t *testing.T) {
	c := tg.adminClient(t)
	name := tg.newBucket(t, "mpupaged")
	b, k := aws.String(name), aws.String("paged.bin")
	up := must(c.CreateMultipartUpload(ctx, &s3.CreateMultipartUploadInput{Bucket: b, Key: k}))(t)
	for n := int32(1); n <= 5; n++ {
		uploadPart(t, c, name, "paged.bin", aws.ToString(up.UploadId), n, []byte{byte(n)})
	}
	var numbers []int32
	p := s3.NewListPartsPaginator(c, &s3.ListPartsInput{Bucket: b, Key: k, UploadId: up.UploadId, MaxParts: aws.Int32(2)})
	for p.HasMorePages() {
		page := must(p.NextPage(ctx))(t)
		for _, pt := range page.Parts {
			numbers = append(numbers, aws.ToInt32(pt.PartNumber))
		}
	}
	if !slices.Equal(numbers, []int32{1, 2, 3, 4, 5}) {
		t.Fatalf("paged parts: %v", numbers)
	}
	// A second upload of another key, and both are listed, by key.
	up2 := must(c.CreateMultipartUpload(ctx, &s3.CreateMultipartUploadInput{Bucket: b, Key: aws.String("another.bin")}))(t)
	ups := must(c.ListMultipartUploads(ctx, &s3.ListMultipartUploadsInput{Bucket: b}))(t)
	if len(ups.Uploads) != 2 || aws.ToString(ups.Uploads[0].Key) != "another.bin" ||
		aws.ToString(ups.Uploads[1].Key) != "paged.bin" {
		t.Fatalf("uploads listed: %v", ups.Uploads)
	}
	ups = must(c.ListMultipartUploads(ctx, &s3.ListMultipartUploadsInput{Bucket: b, Prefix: aws.String("pag")}))(t)
	if len(ups.Uploads) != 1 || aws.ToString(ups.Uploads[0].UploadId) != aws.ToString(up.UploadId) {
		t.Fatalf("uploads under prefix pag: %v", ups.Uploads)
	}
	_ = up2
}
