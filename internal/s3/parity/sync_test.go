// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package parity

import (
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/feature/s3/transfermanager"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

var syncCases = []namedCase{
	{name: "TransferManagerDirectories", run: (*target).TestTransferManager},
	{name: "AWSCLISync", run: (*target).TestAWSCLISync},
}

// writeTree writes a directory of files of many sizes, an empty one among
// them (unless empty is false) and one large enough for a multipart upload,
// and returns their relative paths and contents.
func writeTree(t *testing.T, dir string, empty bool) map[string][]byte {
	t.Helper()
	files := map[string][]byte{}
	for i := range 40 {
		if i == 0 && !empty {
			continue
		}
		rel := filepath.Join(fmt.Sprintf("d%d", i%4), fmt.Sprintf("sub%d", i%3), fmt.Sprintf("f%02d.bin", i))
		files[rel] = randomBytes(i * 997)
	}
	files["top.txt"] = []byte("top level")
	files[filepath.Join("big", "large.bin")] = randomBytes(12 << 20)
	for rel, data := range files {
		path := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return files
}

// readTree reads every file under dir, by relative path.
func readTree(t *testing.T, dir string) map[string][]byte {
	t.Helper()
	out := map[string][]byte{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		out[rel], err = os.ReadFile(path) //nolint:gosec // the test's own temporary tree
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func sameTree(t *testing.T, got, want map[string][]byte) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%d files, want %d", len(got), len(want))
	}
	for rel, data := range want {
		sameBytes(t, rel, got[rel], data)
	}
}

// testTransferManager is an `aws s3 sync` round trip through the SDK's
// transfer manager: a tree up (concurrent, multipart for the large file),
// listed, and down again.
func (tg *target) TestTransferManager(t *testing.T) {
	name := tg.newBucket(t, "tm")
	src, dst := t.TempDir(), t.TempDir()
	// The transfer manager downloads by part (GET ?partNumber=1), which
	// SeaweedFS refuses for an empty object (416 InvalidPartNumber).
	empty := !tg.oracleQuirk(t, "GET ?partNumber=1 of an empty object is 416 InvalidPartNumber there; no empty file")
	files := writeTree(t, src, empty)
	tm := transfermanager.New(tg.adminClient(t), func(o *transfermanager.Options) {
		o.PartSizeBytes = 5 << 20
		o.Concurrency = 8
	})
	up := must(tm.UploadDirectory(ctx, &transfermanager.UploadDirectoryInput{
		Bucket: aws.String(name), Source: aws.String(src), Recursive: aws.Bool(true), KeyPrefix: aws.String("tree"),
	}))(t)
	if up.ObjectsUploaded != int64(len(files)) || up.ObjectsFailed != 0 {
		t.Fatalf("uploaded %d, failed %d, of %d", up.ObjectsUploaded, up.ObjectsFailed, len(files))
	}
	n := 0
	p := s3.NewListObjectsV2Paginator(
		tg.adminClient(t),
		&s3.ListObjectsV2Input{Bucket: aws.String(name), MaxKeys: aws.Int32(7)},
	)
	for p.HasMorePages() {
		n += len(must(p.NextPage(ctx))(t).Contents)
	}
	if n != len(files) {
		t.Fatalf("listed %d objects, want %d", n, len(files))
	}
	down := must(tm.DownloadDirectory(ctx, &transfermanager.DownloadDirectoryInput{
		Bucket: aws.String(name), Destination: aws.String(dst), KeyPrefix: aws.String("tree"),
	}))(t)
	if down.ObjectsDownloaded != int64(len(files)) || down.ObjectsFailed != 0 {
		t.Fatalf("downloaded %d, failed %d, of %d", down.ObjectsDownloaded, down.ObjectsFailed, len(files))
	}
	sameTree(t, readTree(t, dst), files)
}

// testAWSCLISync round-trips a tree with the AWS CLI's own `aws s3 sync`,
// where CI has it (S3_PARITY_AWS_CLI=1). Its config and credentials are the
// test's, never the user's.
func (tg *target) TestAWSCLISync(t *testing.T) {
	if os.Getenv("S3_PARITY_AWS_CLI") != "1" {
		t.Skip("S3_PARITY_AWS_CLI is not 1")
	}
	cli, err := exec.LookPath("aws")
	if err != nil {
		t.Fatal("S3_PARITY_AWS_CLI=1 but there is no aws on PATH")
	}
	name := tg.newBucket(t, "cli")
	src, dst, home := t.TempDir(), t.TempDir(), t.TempDir()
	files := writeTree(t, src, true)
	run := func(args ...string) {
		t.Helper()
		cmd := exec.CommandContext(ctx, cli, append(args, "--endpoint-url", tg.endpoint, "--no-progress")...)
		cmd.Env = []string{
			"HOME=" + home,
			"PATH=" + os.Getenv("PATH"),
			"AWS_CONFIG_FILE=" + filepath.Join(
				home,
				"config",
			),
			"AWS_SHARED_CREDENTIALS_FILE=" + filepath.Join(home, "credentials"),
			"AWS_ACCESS_KEY_ID=" + tg.admin.key,
			"AWS_SECRET_ACCESS_KEY=" + tg.admin.secret,
			"AWS_DEFAULT_REGION=" + tg.region,
			"AWS_EC2_METADATA_DISABLED=true",
			"AWS_PAGER=",
		}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("aws %v: %v\n%s", args, err, out)
		}
	}
	run("s3", "sync", src, "s3://"+name+"/tree")
	run("s3", "sync", "s3://"+name+"/tree", dst)
	sameTree(t, readTree(t, dst), files)
	// A second sync up uploads nothing new and deletes what is gone.
	if err := os.Remove(filepath.Join(src, "top.txt")); err != nil {
		t.Fatal(err)
	}
	run("s3", "sync", "--delete", src, "s3://"+name+"/tree")
	if _, err := tg.adminClient(t).
		HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String(name), Key: aws.String("tree/top.txt")}); err == nil {
		t.Fatal("sync --delete left tree/top.txt")
	}
}
