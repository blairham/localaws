// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package parity

import (
	"net/http"
	"slices"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
)

var versioningCases = []namedCase{
	{name: "EnableAndVersions", run: (*target).TestVersioning},
	{name: "DeleteMarkers", run: (*target).TestDeleteMarkers},
	{name: "Suspend", run: (*target).TestVersioningSuspend},
	{name: "ListObjectVersionsPaged", run: (*target).TestListVersionsPaged},
}

func setVersioning(t *testing.T, c *s3.Client, bucket string, status types.BucketVersioningStatus) {
	t.Helper()
	must(c.PutBucketVersioning(ctx, &s3.PutBucketVersioningInput{
		Bucket: aws.String(bucket), VersioningConfiguration: &types.VersioningConfiguration{Status: status},
	}))(t)
	got := must(c.GetBucketVersioning(ctx, &s3.GetBucketVersioningInput{Bucket: aws.String(bucket)}))(t)
	if got.Status != status {
		t.Fatalf("versioning status = %q, want %q", got.Status, status)
	}
}

func (tg *target) TestVersioning(t *testing.T) {
	c := tg.adminClient(t)
	name := tg.newBucket(t, "versions")
	b, k := aws.String(name), aws.String("doc.txt")
	got := must(c.GetBucketVersioning(ctx, &s3.GetBucketVersioningInput{Bucket: b}))(t)
	if got.Status != "" {
		t.Fatalf("a new bucket's versioning is %q", got.Status)
	}
	setVersioning(t, c, name, types.BucketVersioningStatusEnabled)

	v1 := aws.ToString(put(t, c, name, "doc.txt", "one").VersionId)
	v2 := aws.ToString(put(t, c, name, "doc.txt", "two").VersionId)
	if v1 == "" || v2 == "" || v1 == v2 || v1 == "null" {
		t.Fatalf("version ids %q and %q", v1, v2)
	}
	if got := getText(t, c, name, "doc.txt"); got != "two" {
		t.Fatalf("current version = %q", got)
	}
	data, out := get(t, c, &s3.GetObjectInput{Bucket: b, Key: k, VersionId: aws.String(v1)})
	if string(data) != "one" || aws.ToString(out.VersionId) != v1 {
		t.Fatalf("version %s = %q (version %s)", v1, data, aws.ToString(out.VersionId))
	}
	head := must(c.HeadObject(ctx, &s3.HeadObjectInput{Bucket: b, Key: k, VersionId: aws.String(v1)}))(t)
	if aws.ToInt64(head.ContentLength) != 3 || aws.ToString(head.VersionId) != v1 {
		t.Fatalf(
			"HeadObject version %s: %d bytes, version %s",
			v1,
			aws.ToInt64(head.ContentLength),
			aws.ToString(head.VersionId),
		)
	}

	vs := must(c.ListObjectVersions(ctx, &s3.ListObjectVersionsInput{Bucket: b}))(t)
	if len(vs.Versions) != 2 || aws.ToString(vs.Versions[0].VersionId) != v2 || !aws.ToBool(vs.Versions[0].IsLatest) ||
		aws.ToString(vs.Versions[1].VersionId) != v1 || aws.ToBool(vs.Versions[1].IsLatest) {
		t.Fatalf("ListObjectVersions = %s", describeVersions(vs))
	}

	// Deleting a version by id removes it for good; the other becomes current.
	del := must(c.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: b, Key: k, VersionId: aws.String(v2)}))(t)
	if aws.ToString(del.VersionId) != v2 {
		t.Fatalf("DeleteObject ?versionId answered version %q", aws.ToString(del.VersionId))
	}
	if got := getText(t, c, name, "doc.txt"); got != "one" {
		t.Fatalf("after deleting %s, current = %q", v2, got)
	}
	_, err := c.GetObject(ctx, &s3.GetObjectInput{Bucket: b, Key: k, VersionId: aws.String(v2)})
	wantStatus(t, err, http.StatusNotFound)
	// Copying a version.
	must(c.CopyObject(ctx, &s3.CopyObjectInput{
		Bucket: b, Key: aws.String("copy.txt"), CopySource: aws.String(name + "/doc.txt?versionId=" + v1),
	}))(t)
	if got := getText(t, c, name, "copy.txt"); got != "one" {
		t.Fatalf("copy of version %s = %q", v1, got)
	}
}

func describeVersions(vs *s3.ListObjectVersionsOutput) string {
	s := ""
	for _, v := range vs.Versions {
		s += " V(" + aws.ToString(
			v.Key,
		) + "," + aws.ToString(
			v.VersionId,
		) + ",latest=" + boolText(
			aws.ToBool(v.IsLatest),
		) + ")"
	}
	for _, m := range vs.DeleteMarkers {
		s += " DM(" + aws.ToString(
			m.Key,
		) + "," + aws.ToString(
			m.VersionId,
		) + ",latest=" + boolText(
			aws.ToBool(m.IsLatest),
		) + ")"
	}
	return s
}

func boolText(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

func (tg *target) TestDeleteMarkers(t *testing.T) {
	c := tg.adminClient(t)
	name := tg.newBucket(t, "markers")
	b, k := aws.String(name), aws.String("gone.txt")
	setVersioning(t, c, name, types.BucketVersioningStatusEnabled)
	v1 := aws.ToString(put(t, c, name, "gone.txt", "still here").VersionId)
	put(t, c, name, "kept.txt", "kept")

	del := must(c.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: b, Key: k}))(t)
	marker := aws.ToString(del.VersionId)
	if !aws.ToBool(del.DeleteMarker) || marker == "" || marker == v1 {
		t.Fatalf("DeleteObject in a versioned bucket: marker %v, version %q", aws.ToBool(del.DeleteMarker), marker)
	}
	_, err := c.GetObject(ctx, &s3.GetObjectInput{Bucket: b, Key: k})
	wantStatus(t, err, http.StatusNotFound)
	_, err = c.HeadObject(ctx, &s3.HeadObjectInput{Bucket: b, Key: k})
	wantStatus(t, err, http.StatusNotFound)
	// The old version is still there by id.
	data, _ := get(t, c, &s3.GetObjectInput{Bucket: b, Key: k, VersionId: aws.String(v1)})
	if string(data) != "still here" {
		t.Fatalf("version under a delete marker = %q", data)
	}
	// A listing hides the key; the version listing shows the marker.
	list := must(c.ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: b}))(t)
	if len(list.Contents) != 1 || aws.ToString(list.Contents[0].Key) != "kept.txt" {
		t.Fatalf("ListObjectsV2 under a delete marker: %v", list.Contents)
	}
	vs := must(c.ListObjectVersions(ctx, &s3.ListObjectVersionsInput{Bucket: b, Prefix: aws.String("gone")}))(t)
	if len(vs.DeleteMarkers) != 1 || aws.ToString(vs.DeleteMarkers[0].VersionId) != marker ||
		!aws.ToBool(vs.DeleteMarkers[0].IsLatest) ||
		len(vs.Versions) != 1 ||
		aws.ToBool(vs.Versions[0].IsLatest) {
		t.Fatalf("ListObjectVersions with a marker = %s", describeVersions(vs))
	}
	// Deleting the marker brings the object back.
	del = must(c.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: b, Key: k, VersionId: aws.String(marker)}))(t)
	if !aws.ToBool(del.DeleteMarker) {
		t.Fatal("deleting a delete marker by id did not say it was one")
	}
	if got := getText(t, c, name, "gone.txt"); got != "still here" {
		t.Fatalf("after removing the marker, got %q", got)
	}
	// DeleteObjects makes markers too, and removes versions by id.
	out := must(
		c.DeleteObjects(ctx, &s3.DeleteObjectsInput{Bucket: b, Delete: &types.Delete{Objects: []types.ObjectIdentifier{
			{Key: aws.String("kept.txt")}, {Key: k, VersionId: aws.String(v1)},
		}}}),
	)(
		t,
	)
	if len(out.Deleted) != 2 || len(out.Errors) != 0 {
		t.Fatalf("DeleteObjects: %d deleted, %d errors", len(out.Deleted), len(out.Errors))
	}
	for _, d := range out.Deleted {
		switch aws.ToString(d.Key) {
		case "kept.txt":
			if !aws.ToBool(d.DeleteMarker) || aws.ToString(d.DeleteMarkerVersionId) == "" {
				t.Fatalf("DeleteObjects without a version made no marker: %+v", d)
			}
		case "gone.txt":
			if aws.ToString(d.VersionId) != v1 {
				t.Fatalf("DeleteObjects by version answered %q", aws.ToString(d.VersionId))
			}
		}
	}
	_, err = c.GetObject(ctx, &s3.GetObjectInput{Bucket: b, Key: k, VersionId: aws.String(v1)})
	wantStatus(t, err, http.StatusNotFound)
}

func (tg *target) TestVersioningSuspend(t *testing.T) {
	c := tg.adminClient(t)
	name := tg.newBucket(t, "suspend")
	b, k := aws.String(name), aws.String("s.txt")
	setVersioning(t, c, name, types.BucketVersioningStatusEnabled)
	v1 := aws.ToString(put(t, c, name, "s.txt", "versioned").VersionId)
	setVersioning(t, c, name, types.BucketVersioningStatusSuspended)
	put(t, c, name, "s.txt", "null one")
	put(t, c, name, "s.txt", "null two") // replaces the null version
	if got := getText(t, c, name, "s.txt"); got != "null two" {
		t.Fatalf("current = %q", got)
	}
	// Two versions, the null one latest. AWS lists it first (newest first);
	// SeaweedFS lists it last, so the order is not compared here.
	vs := must(c.ListObjectVersions(ctx, &s3.ListObjectVersionsInput{Bucket: b}))(t)
	ids := make([]string, 0, len(vs.Versions))
	latest := ""
	for _, v := range vs.Versions {
		ids = append(ids, aws.ToString(v.VersionId))
		if aws.ToBool(v.IsLatest) {
			latest = aws.ToString(v.VersionId)
		}
	}
	slices.Sort(ids)
	if want := []string{v1, "null"}; !slices.Equal(ids, slices.Sorted(slices.Values(want))) || latest != "null" {
		t.Fatalf("versions after suspending = %v (latest %q), want %s and null, null latest", ids, latest, v1)
	}
	data, _ := get(t, c, &s3.GetObjectInput{Bucket: b, Key: k, VersionId: aws.String(v1)})
	if string(data) != "versioned" {
		t.Fatalf("the version from before the suspension = %q", data)
	}
	data, _ = get(t, c, &s3.GetObjectInput{Bucket: b, Key: k, VersionId: aws.String("null")})
	if string(data) != "null two" {
		t.Fatalf("the null version = %q", data)
	}
}

func (tg *target) TestListVersionsPaged(t *testing.T) {
	c := tg.adminClient(t)
	name := tg.newBucket(t, "verpaged")
	setVersioning(t, c, name, types.BucketVersioningStatusEnabled)
	want := map[string]bool{}
	for _, k := range []string{"a", "b", "c"} {
		for range 3 {
			want[k+"/"+aws.ToString(put(t, c, name, k, k).VersionId)] = true
		}
	}
	got := map[string]bool{}
	var order []string
	p := s3.NewListObjectVersionsPaginator(c, &s3.ListObjectVersionsInput{Bucket: aws.String(name), MaxKeys: aws.Int32(2)})
	for p.HasMorePages() {
		page := must(p.NextPage(ctx))(t)
		for _, v := range page.Versions {
			id := aws.ToString(v.Key) + "/" + aws.ToString(v.VersionId)
			if got[id] {
				t.Fatalf("version %s listed twice", id)
			}
			got[id] = true
			order = append(order, aws.ToString(v.Key))
		}
	}
	if len(got) != len(want) {
		t.Fatalf("paged versions: %d of %d", len(got), len(want))
	}
	for id := range want {
		if !got[id] {
			t.Fatalf("version %s never listed", id)
		}
	}
	if !slices.IsSorted(order) {
		t.Fatalf("versions not listed by key: %v", order)
	}
}
