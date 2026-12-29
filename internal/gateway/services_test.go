// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package gateway_test

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/sns"
	"github.com/aws/aws-sdk-go-v2/service/sqs"

	"github.com/localcloud-io/localcloud-aws/internal/gateway"
)

// setupWith is setup with only the named services enabled.
func setupWith(t *testing.T, services ...string) (aws.Config, string) {
	t.Helper()
	srv := httptest.NewServer(gateway.New(services, "test", slog.New(slog.DiscardHandler)))
	t.Cleanup(srv.Close)
	cfg, err := config.LoadDefaultConfig(ctx,
		config.WithRegion("us-east-1"),
		config.WithCredentialsProvider(credentials.NewStaticCredentialsProvider("test", "test", "")),
		config.WithBaseEndpoint(srv.URL),
	)
	if err != nil {
		t.Fatal(err)
	}
	return cfg, srv.URL
}

// changeServices posts a service change and returns the status and the
// services as the gateway reports them afterwards.
func changeServices(t *testing.T, url, body string) (int, map[string]string) {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url+"/_localaws/services", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close() //nolint:errcheck // test response body
	var out struct{ Services map[string]string }
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, out.Services
}

func queueNames(t *testing.T, c *sqs.Client) int {
	t.Helper()
	return len(must(c.ListQueues(ctx, &sqs.ListQueuesInput{}))(t).QueueUrls)
}

func TestServiceSelection(t *testing.T) {
	cfg, url := setupWith(t, "s3")
	s3c, q, n := s3.NewFromConfig(cfg), sqs.NewFromConfig(cfg), sns.NewFromConfig(cfg)

	// Only S3 runs; SQS is refused.
	must(s3c.ListBuckets(ctx, &s3.ListBucketsInput{}))(t)
	_, err := q.ListQueues(ctx, &sqs.ListQueuesInput{})
	wantCode(t, err, "InternalFailure")

	// A typo changes nothing, not even the names spelled right.
	status, _ := changeServices(t, url, `{"enable":["dynamodb","sqs-typo"]}`)
	var services map[string]string
	if status != http.StatusBadRequest {
		t.Fatalf("enabling an unknown service = %d, want 400", status)
	}
	if _, services = changeServices(t, url, `{}`); services["dynamodb"] != "disabled" {
		t.Fatalf("after a rejected change, dynamodb is %s", services["dynamodb"])
	}

	// SNS and SQS enabled one after the other share one SQS: a topic
	// delivers to the queues SQS clients see.
	if _, services = changeServices(
		t,
		url,
		`{"enable":["sns"]}`,
	); services["sns"] != "running" ||
		services["sqs"] != "disabled" {
		t.Fatalf("services = %v", services)
	}
	topic := must(n.CreateTopic(ctx, &sns.CreateTopicInput{Name: aws.String("events")}))(t).TopicArn
	changeServices(t, url, `{"enable":["sqs"]}`)
	queue := must(q.CreateQueue(ctx, &sqs.CreateQueueInput{QueueName: aws.String("all")}))(t).QueueUrl
	must(n.Subscribe(ctx, &sns.SubscribeInput{
		TopicArn: topic, Protocol: aws.String("sqs"), Endpoint: aws.String("arn:aws:sqs:us-east-1:000000000000:all"),
	}))(t)
	must(n.Publish(ctx, &sns.PublishInput{TopicArn: topic, Message: aws.String("hello")}))(t)
	got := must(q.ReceiveMessage(ctx, &sqs.ReceiveMessageInput{QueueUrl: queue}))(t).Messages
	if len(got) != 1 || !strings.Contains(*got[0].Body, "hello") {
		t.Fatalf("SNS delivery into a separately enabled SQS = %+v", got)
	}

	// Disabling SQS while SNS runs keeps the queues SNS delivers into.
	changeServices(t, url, `{"disable":["sqs"]}`)
	_, err = q.ListQueues(ctx, &sqs.ListQueuesInput{})
	wantCode(t, err, "InternalFailure")
	changeServices(t, url, `{"enable":["sqs"]}`)
	if n := queueNames(t, q); n != 1 {
		t.Fatalf("queues after re-enabling SQS beside SNS = %d, want 1", n)
	}

	// Disabling both discards them; disabling S3 discards its buckets.
	must(s3c.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String("selection-test")}))(t)
	changeServices(t, url, `{"disable":["sqs","sns","s3"]}`)
	if _, services = changeServices(t, url, `{"enable":["sqs","s3"]}`); services["sns"] != "disabled" {
		t.Fatalf("services = %v", services)
	}
	if n := queueNames(t, q); n != 0 {
		t.Fatalf("queues after disabling SQS and SNS = %d, want 0", n)
	}
	if b := must(s3c.ListBuckets(ctx, &s3.ListBucketsInput{}))(t).Buckets; len(b) != 0 {
		t.Fatalf("buckets after disabling S3 = %d, want 0", len(b))
	}

	// Reset keeps the selection.
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, url+"/_localaws/reset", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close() //nolint:errcheck,gosec // test response body
	if _, services = changeServices(t, url, `{}`); services["s3"] != "running" || services["dynamodb"] != "disabled" {
		t.Fatalf("after reset, services = %v", services)
	}

	// Resetting one service empties it and leaves the others.
	must(s3c.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String("kept")}))(t)
	must(q.CreateQueue(ctx, &sqs.CreateQueueInput{QueueName: aws.String("emptied")}))(t)
	if code := resetServices(t, url, `{"services":["sqs"]}`); code != http.StatusOK {
		t.Fatalf("reset of sqs: %d", code)
	}
	if n := queueNames(t, q); n != 0 {
		t.Fatalf("queues after resetting SQS = %d, want 0", n)
	}
	if b := must(s3c.ListBuckets(ctx, &s3.ListBucketsInput{}))(t).Buckets; len(b) != 1 {
		t.Fatalf("buckets after resetting SQS alone = %d, want 1", len(b))
	}
	for _, body := range []string{`{"services":["dynamodb"]}`, `{"services":["nope"]}`, `not json`} {
		if code := resetServices(t, url, body); code != http.StatusBadRequest {
			t.Errorf("reset %s: %d, want 400", body, code)
		}
	}
}

func resetServices(t *testing.T, url, body string) int {
	t.Helper()
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, url+"/_localaws/reset", strings.NewReader(body))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close() //nolint:errcheck,gosec // test response body
	return resp.StatusCode
}
