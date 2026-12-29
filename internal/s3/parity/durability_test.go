// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package parity

import (
	"bytes"
	"slices"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
)

var durabilityCases = []namedCase{
	{name: "SurvivesRestart", run: (*target).TestSurvivesRestart},
}

// TestSurvivesRestart writes every kind of state, restarts the target on
// the same data, and reads it all back: objects with their metadata and
// tags, versions and delete markers, an upload in progress, and bucket
// configuration.
func (tg *target) TestSurvivesRestart(t *testing.T) {
	if tg.restart == nil {
		t.Skip("the target cannot be restarted (S3_PARITY_RESTART)")
	}
	c := tg.adminClient(t)
	plain := tg.newBucket(t, "durable")
	versioned := tg.newBucket(t, "durablever")

	big := randomBytes(3 << 20)
	must(c.PutObject(ctx, &s3.PutObjectInput{
		Bucket: aws.String(plain), Key: aws.String("dir/meta.txt"), Body: strings.NewReader("with metadata"),
		ContentType: aws.String("text/plain"), Metadata: map[string]string{"keep": "me"}, Tagging: aws.String("k=v"),
	}))(t)
	must(
		c.PutObject(
			ctx,
			&s3.PutObjectInput{Bucket: aws.String(plain), Key: aws.String("big.bin"), Body: bytes.NewReader(big)},
		),
	)(
		t,
	)
	put(t, c, plain, "deleted.txt", "gone")
	must(c.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: aws.String(plain), Key: aws.String("deleted.txt")}))(t)

	setVersioning(t, c, versioned, types.BucketVersioningStatusEnabled)
	v1 := aws.ToString(put(t, c, versioned, "v.txt", "first").VersionId)
	v2 := aws.ToString(put(t, c, versioned, "v.txt", "second").VersionId)
	put(t, c, versioned, "m.txt", "marked")
	marker := aws.ToString(
		must(
			c.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: aws.String(versioned), Key: aws.String("m.txt")}),
		)(
			t,
		).VersionId,
	)

	up := must(c.CreateMultipartUpload(ctx, &s3.CreateMultipartUploadInput{
		Bucket: aws.String(plain), Key: aws.String("pending.bin"), Metadata: map[string]string{"from": "before"},
	}))(t)
	p1 := randomBytes(5 << 20)
	part1 := uploadPart(t, c, plain, "pending.bin", aws.ToString(up.UploadId), 1, p1)

	must(c.PutBucketTagging(ctx, &s3.PutBucketTaggingInput{Bucket: aws.String(plain), Tagging: &types.Tagging{
		TagSet: []types.Tag{{Key: aws.String("bucket"), Value: aws.String("tagged")}},
	}}))(t)

	tg.restart(t)
	c = tg.adminClient(t)

	data, out := get(t, c, &s3.GetObjectInput{Bucket: aws.String(plain), Key: aws.String("dir/meta.txt")})
	if string(data) != "with metadata" || aws.ToString(out.ContentType) != "text/plain" || out.Metadata["keep"] != "me" ||
		aws.ToInt32(out.TagCount) != 1 {
		t.Fatalf(
			"after restart: %q %s %v tags %d",
			data,
			aws.ToString(out.ContentType),
			out.Metadata,
			aws.ToInt32(out.TagCount),
		)
	}
	got, _ := get(t, c, &s3.GetObjectInput{Bucket: aws.String(plain), Key: aws.String("big.bin")})
	sameBytes(t, "big.bin after restart", got, big)
	if _, err := c.HeadObject(
		ctx,
		&s3.HeadObjectInput{Bucket: aws.String(plain), Key: aws.String("deleted.txt")},
	); err == nil {
		t.Fatal("a deleted object came back after restart")
	}

	vstatus := must(c.GetBucketVersioning(ctx, &s3.GetBucketVersioningInput{Bucket: aws.String(versioned)}))(t)
	if vstatus.Status != types.BucketVersioningStatusEnabled {
		t.Fatalf("versioning after restart = %q", vstatus.Status)
	}
	if got := getText(t, c, versioned, "v.txt"); got != "second" {
		t.Fatalf("current version after restart = %q", got)
	}
	d1, _ := get(
		t,
		c,
		&s3.GetObjectInput{Bucket: aws.String(versioned), Key: aws.String("v.txt"), VersionId: aws.String(v1)},
	)
	if string(d1) != "first" {
		t.Fatalf("version %s after restart = %q", v1, d1)
	}
	vs := must(c.ListObjectVersions(ctx, &s3.ListObjectVersionsInput{Bucket: aws.String(versioned)}))(t)
	ids := make([]string, 0, len(vs.Versions))
	for _, v := range vs.Versions {
		ids = append(ids, aws.ToString(v.VersionId))
	}
	if !slices.Contains(ids, v1) || !slices.Contains(ids, v2) || len(vs.DeleteMarkers) != 1 ||
		aws.ToString(vs.DeleteMarkers[0].VersionId) != marker {
		t.Fatalf("versions after restart = %s", describeVersions(vs))
	}

	tags := must(c.GetBucketTagging(ctx, &s3.GetBucketTaggingInput{Bucket: aws.String(plain)}))(t)
	if tagMap(tags.TagSet)["bucket"] != "tagged" {
		t.Fatalf("bucket tags after restart = %v", tagMap(tags.TagSet))
	}

	// The upload goes on where it was left.
	parts := must(
		c.ListParts(
			ctx,
			&s3.ListPartsInput{Bucket: aws.String(plain), Key: aws.String("pending.bin"), UploadId: up.UploadId},
		),
	)(
		t,
	)
	if len(parts.Parts) != 1 || aws.ToString(parts.Parts[0].ETag) != aws.ToString(part1.ETag) {
		t.Fatalf("parts after restart: %v", parts.Parts)
	}
	p2 := []byte("after the restart")
	part2 := uploadPart(t, c, plain, "pending.bin", aws.ToString(up.UploadId), 2, p2)
	must(c.CompleteMultipartUpload(ctx, &s3.CompleteMultipartUploadInput{
		Bucket: aws.String(plain), Key: aws.String("pending.bin"), UploadId: up.UploadId,
		MultipartUpload: &types.CompletedMultipartUpload{Parts: []types.CompletedPart{part1, part2}},
	}))(t)
	whole, out := get(t, c, &s3.GetObjectInput{Bucket: aws.String(plain), Key: aws.String("pending.bin")})
	sameBytes(t, "an upload completed after restart", whole, slices.Concat(p1, p2))
	if out.Metadata["from"] != "before" {
		t.Fatalf("the upload's metadata after restart = %v", out.Metadata)
	}
}
