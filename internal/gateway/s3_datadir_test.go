// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package gateway_test

import (
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/localcloud-io/localcloud-aws/internal/gateway"
	s3svc "github.com/localcloud-io/localcloud-aws/internal/s3"
)

// With a data directory, S3's objects outlive the gateway, and a reset
// deletes them for good: the next gateway on the directory finds nothing.
func TestS3DataDirOutlivesTheGatewayUntilReset(t *testing.T) {
	dir := t.TempDir()
	open := func() *gateway.Gateway {
		gw, err := gateway.Open([]string{"s3"}, "test", slog.New(slog.DiscardHandler),
			gateway.WithS3(s3svc.Options{DataDir: dir}))
		if err != nil {
			t.Fatal(err)
		}
		return gw
	}
	first := open()
	cfg, _ := setupGateway(t, first)
	c := s3.NewFromConfig(cfg, func(o *s3.Options) { o.UsePathStyle = true })
	must(c.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String("kept")}))(t)
	must(
		c.PutObject(
			ctx,
			&s3.PutObjectInput{Bucket: aws.String("kept"), Key: aws.String("k"), Body: strings.NewReader("durable")},
		),
	)(
		t,
	)
	_ = first.Close()

	second := open()
	cfg, _ = setupGateway(t, second)
	c = s3.NewFromConfig(cfg, func(o *s3.Options) { o.UsePathStyle = true })
	out := must(c.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String("kept"), Key: aws.String("k")}))(t)
	body, _ := io.ReadAll(out.Body)
	if string(body) != "durable" {
		t.Fatalf("a new gateway on the directory read %q", body)
	}
	if err := second.ResetServices("s3"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.HeadBucket(ctx, &s3.HeadBucketInput{Bucket: aws.String("kept")}); err == nil {
		t.Fatal("the bucket survived a reset")
	}
	_ = second.Close()

	cfg, _ = setupGateway(t, open())
	c = s3.NewFromConfig(cfg, func(o *s3.Options) { o.UsePathStyle = true })
	if _, err := c.HeadBucket(ctx, &s3.HeadBucketInput{Bucket: aws.String("kept")}); err == nil {
		t.Fatal("a reset bucket came back with the next gateway")
	}
}
