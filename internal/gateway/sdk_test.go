// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package gateway_test

// These tests drive localaws with the real AWS SDK for Go, so a wire-format
// mistake (an XML element, a JSON member, a checksum the SDK verifies) fails here.

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	ddbtypes "github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
	smtypes "github.com/aws/aws-sdk-go-v2/service/secretsmanager/types"
	"github.com/aws/aws-sdk-go-v2/service/sns"
	snstypes "github.com/aws/aws-sdk-go-v2/service/sns/types"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
	sqstypes "github.com/aws/aws-sdk-go-v2/service/sqs/types"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
	ssmtypes "github.com/aws/aws-sdk-go-v2/service/ssm/types"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/aws/smithy-go"
	"github.com/aws/smithy-go/logging"

	"github.com/localcloud-io/localcloud-aws/internal/gateway"
)

func setup(t *testing.T) (aws.Config, string) {
	t.Helper()
	return setupGateway(t, gateway.New(nil, "test", slog.New(slog.DiscardHandler)))
}

// setupGateway is setup for a gateway the test holds.
func setupGateway(t *testing.T, gw http.Handler) (aws.Config, string) {
	t.Helper()
	if c, ok := gw.(io.Closer); ok {
		t.Cleanup(func() { _ = c.Close() }) // stops Lambda's function runtimes
	}
	srv := httptest.NewServer(gw)
	t.Cleanup(srv.Close)
	cfg, err := config.LoadDefaultConfig(context.Background(),
		config.WithRegion("us-east-1"),
		config.WithCredentialsProvider(credentials.NewStaticCredentialsProvider("test", "test", "")),
		config.WithBaseEndpoint(srv.URL),
		// Any SDK warning (an unverifiable checksum, say) is a localaws bug.
		config.WithLogger(logging.LoggerFunc(func(c logging.Classification, format string, v ...any) {
			if c == logging.Warn {
				t.Errorf("SDK warning: "+format, v...)
			}
		})),
	)
	if err != nil {
		t.Fatal(err)
	}
	return cfg, srv.URL
}

// must(call)(t) fails the test if call returned an error, and returns its value.
func must[T any](v T, err error) func(*testing.T) T {
	return func(t *testing.T) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
}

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

var ctx = context.Background()

func TestSTS(t *testing.T) {
	cfg, _ := setup(t)
	c := sts.NewFromConfig(cfg)
	id := must(c.GetCallerIdentity(ctx, &sts.GetCallerIdentityInput{}))(t)
	if *id.Account != "000000000000" || *id.Arn != "arn:aws:iam::000000000000:root" {
		t.Fatalf("identity = %s %s", *id.Account, *id.Arn)
	}
	role := must(
		c.AssumeRole(
			ctx,
			&sts.AssumeRoleInput{RoleArn: aws.String("arn:aws:iam::000000000000:role/app"), RoleSessionName: aws.String("s1")},
		),
	)(
		t,
	)
	creds := role.Credentials
	assumed := cfg.Copy()
	assumed.Credentials = credentials.NewStaticCredentialsProvider(
		*creds.AccessKeyId,
		*creds.SecretAccessKey,
		*creds.SessionToken,
	)
	id = must(sts.NewFromConfig(assumed).GetCallerIdentity(ctx, &sts.GetCallerIdentityInput{}))(t)
	if *id.Arn != "arn:aws:sts::000000000000:assumed-role/app/s1" {
		t.Fatalf("assumed identity = %s", *id.Arn)
	}
}

func TestS3(t *testing.T) {
	cfg, url := setup(t)
	c := s3.NewFromConfig(cfg, func(o *s3.Options) { o.UsePathStyle = true })
	b := aws.String("bucket-one")
	must(c.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: b}))(t)
	_, err := c.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: b})
	wantCode(t, err, "BucketAlreadyOwnedByYou")

	must(
		c.PutObject(
			ctx,
			&s3.PutObjectInput{
				Bucket:      b,
				Key:         aws.String("dir/a.txt"),
				Body:        strings.NewReader("hello world"),
				ContentType: aws.String("text/plain"),
				Metadata:    map[string]string{"owner": "me"},
			},
		),
	)(
		t,
	)
	for _, k := range []string{"dir/b.txt", "dir/sub/c.txt", "top.txt", "key with spaces+plus.txt"} {
		must(c.PutObject(ctx, &s3.PutObjectInput{Bucket: b, Key: aws.String(k), Body: strings.NewReader(k)}))(t)
	}

	got := must(c.GetObject(ctx, &s3.GetObjectInput{Bucket: b, Key: aws.String("dir/a.txt")}))(t)
	body, _ := io.ReadAll(got.Body)
	if string(body) != "hello world" || *got.ContentType != "text/plain" || got.Metadata["owner"] != "me" {
		t.Fatalf("get = %q %s %v", body, *got.ContentType, got.Metadata)
	}
	rng := must(
		c.GetObject(ctx, &s3.GetObjectInput{Bucket: b, Key: aws.String("dir/a.txt"), Range: aws.String("bytes=6-")}),
	)(
		t,
	)
	body, _ = io.ReadAll(rng.Body)
	if string(body) != "world" {
		t.Fatalf("range = %q", body)
	}
	head := must(c.HeadObject(ctx, &s3.HeadObjectInput{Bucket: b, Key: aws.String("top.txt")}))(t)
	if *head.ContentLength != int64(len("top.txt")) {
		t.Fatalf("head length = %d", *head.ContentLength)
	}
	_, err = c.GetObject(ctx, &s3.GetObjectInput{Bucket: b, Key: aws.String("missing")})
	var nsk *s3types.NoSuchKey
	if !errors.As(err, &nsk) {
		t.Fatalf("want NoSuchKey, got %v", err)
	}
	_, err = c.HeadObject(ctx, &s3.HeadObjectInput{Bucket: b, Key: aws.String("missing")})
	var nf *s3types.NotFound
	if !errors.As(err, &nf) {
		t.Fatalf("want NotFound, got %v", err)
	}

	list := must(
		c.ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: b, Prefix: aws.String("dir/"), Delimiter: aws.String("/")}),
	)(
		t,
	)
	if len(list.Contents) != 2 || len(list.CommonPrefixes) != 1 || *list.CommonPrefixes[0].Prefix != "dir/sub/" {
		t.Fatalf("list = %d objects, prefixes %v", len(list.Contents), list.CommonPrefixes)
	}
	var keys []string
	p := s3.NewListObjectsV2Paginator(c, &s3.ListObjectsV2Input{Bucket: b, MaxKeys: aws.Int32(2)})
	for p.HasMorePages() {
		page := must(p.NextPage(ctx))(t)
		for _, o := range page.Contents {
			keys = append(keys, *o.Key)
		}
	}
	if len(keys) != 5 || !sort.StringsAreSorted(keys) {
		t.Fatalf("paginated keys = %v", keys)
	}
	v1 := must(c.ListObjects(ctx, &s3.ListObjectsInput{Bucket: b, Delimiter: aws.String("/")}))(t)
	if len(v1.Contents) != 2 || len(v1.CommonPrefixes) != 1 {
		t.Fatalf("v1 list = %d objects, %d prefixes", len(v1.Contents), len(v1.CommonPrefixes))
	}

	must(
		c.CopyObject(
			ctx,
			&s3.CopyObjectInput{Bucket: b, Key: aws.String("copy.txt"), CopySource: aws.String("bucket-one/dir/a.txt")},
		),
	)(
		t,
	)
	got = must(c.GetObject(ctx, &s3.GetObjectInput{Bucket: b, Key: aws.String("copy.txt")}))(t)
	body, _ = io.ReadAll(got.Body)
	if string(body) != "hello world" {
		t.Fatalf("copy = %q", body)
	}

	// Multipart: two parts of at least 5 MiB, as AWS requires of every part but the last.
	part1, part2 := make([]byte, 5<<20), make([]byte, 1<<20)
	_, _ = rand.Read(part1)
	_, _ = rand.Read(part2)
	up := must(c.CreateMultipartUpload(ctx, &s3.CreateMultipartUploadInput{Bucket: b, Key: aws.String("big.bin")}))(t)
	var parts []s3types.CompletedPart
	for i, data := range [][]byte{part1, part2} {
		res := must(
			c.UploadPart(
				ctx,
				&s3.UploadPartInput{
					Bucket:     b,
					Key:        aws.String("big.bin"),
					UploadId:   up.UploadId,
					PartNumber: aws.Int32(int32(i + 1)),
					Body:       bytes.NewReader(data),
				},
			),
		)(
			t,
		)
		parts = append(parts, s3types.CompletedPart{ETag: res.ETag, PartNumber: aws.Int32(int32(i + 1))})
	}
	done := must(
		c.CompleteMultipartUpload(
			ctx,
			&s3.CompleteMultipartUploadInput{
				Bucket:          b,
				Key:             aws.String("big.bin"),
				UploadId:        up.UploadId,
				MultipartUpload: &s3types.CompletedMultipartUpload{Parts: parts},
			},
		),
	)(
		t,
	)
	if !strings.HasSuffix(*done.ETag, `-2"`) {
		t.Fatalf("multipart etag = %s", *done.ETag)
	}
	got = must(c.GetObject(ctx, &s3.GetObjectInput{Bucket: b, Key: aws.String("big.bin")}))(t)
	body, _ = io.ReadAll(got.Body)
	if !bytes.Equal(body, append(part1, part2...)) {
		t.Fatal("multipart object differs from its parts")
	}

	// A presigned URL works without the SDK.
	pre := must(s3.NewPresignClient(c).PresignGetObject(ctx, &s3.GetObjectInput{Bucket: b, Key: aws.String("top.txt")}))(t)
	if !strings.HasPrefix(pre.URL, url) {
		t.Fatalf("presigned URL %s is not on %s", pre.URL, url)
	}
	resp := must(http.Get(pre.URL))(t)
	body, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if string(body) != "top.txt" {
		t.Fatalf("presigned get = %d %q", resp.StatusCode, body)
	}

	must(
		c.PutBucketPolicy(
			ctx,
			&s3.PutBucketPolicyInput{Bucket: b, Policy: aws.String(`{"Version":"2012-10-17","Statement":[]}`)},
		),
	)(
		t,
	)
	pol := must(c.GetBucketPolicy(ctx, &s3.GetBucketPolicyInput{Bucket: b}))(t)
	if !strings.Contains(*pol.Policy, "2012-10-17") {
		t.Fatalf("policy = %s", *pol.Policy)
	}
	_, err = c.GetBucketCors(ctx, &s3.GetBucketCorsInput{Bucket: b})
	wantCode(t, err, "NoSuchCORSConfiguration")

	_, err = c.DeleteBucket(ctx, &s3.DeleteBucketInput{Bucket: b})
	wantCode(t, err, "BucketNotEmpty")
	all := must(c.ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: b}))(t)
	var ids []s3types.ObjectIdentifier
	for _, o := range all.Contents {
		ids = append(ids, s3types.ObjectIdentifier{Key: o.Key})
	}
	del := must(c.DeleteObjects(ctx, &s3.DeleteObjectsInput{Bucket: b, Delete: &s3types.Delete{Objects: ids}}))(t)
	if len(del.Deleted) != len(ids) {
		t.Fatalf("deleted %d of %d", len(del.Deleted), len(ids))
	}
	must(c.DeleteBucket(ctx, &s3.DeleteBucketInput{Bucket: b}))(t)
	buckets := must(c.ListBuckets(ctx, &s3.ListBucketsInput{}))(t)
	if len(buckets.Buckets) != 0 {
		t.Fatalf("buckets left: %d", len(buckets.Buckets))
	}
}

func TestSQS(t *testing.T) {
	cfg, _ := setup(t)
	c := sqs.NewFromConfig(cfg)
	q := must(c.CreateQueue(ctx, &sqs.CreateQueueInput{QueueName: aws.String("jobs")}))(t).QueueUrl
	same := must(c.GetQueueUrl(ctx, &sqs.GetQueueUrlInput{QueueName: aws.String("jobs")}))(t).QueueUrl
	if *q != *same {
		t.Fatalf("queue URLs differ: %s %s", *q, *same)
	}
	_, err := c.GetQueueUrl(ctx, &sqs.GetQueueUrlInput{QueueName: aws.String("nope")})
	var qdne *sqstypes.QueueDoesNotExist
	if !errors.As(err, &qdne) {
		t.Fatalf("want QueueDoesNotExist, got %v", err)
	}

	// The SDK verifies MD5OfMessageBody and MD5OfMessageAttributes on send and receive.
	must(
		c.SendMessage(
			ctx,
			&sqs.SendMessageInput{
				QueueUrl:    q,
				MessageBody: aws.String("hello"),
				MessageAttributes: map[string]sqstypes.MessageAttributeValue{
					"kind": {DataType: aws.String("String"), StringValue: aws.String("greeting")},
					"n":    {DataType: aws.String("Number"), StringValue: aws.String("42")},
					"raw":  {DataType: aws.String("Binary"), BinaryValue: []byte{1, 2, 3}},
				},
			},
		),
	)(
		t,
	)
	recv := must(
		c.ReceiveMessage(
			ctx,
			&sqs.ReceiveMessageInput{
				QueueUrl:                    q,
				MessageAttributeNames:       []string{"All"},
				MessageSystemAttributeNames: []sqstypes.MessageSystemAttributeName{"All"},
				VisibilityTimeout:           1,
			},
		),
	)(
		t,
	)
	if len(recv.Messages) != 1 || *recv.Messages[0].Body != "hello" ||
		*recv.Messages[0].MessageAttributes["kind"].StringValue != "greeting" {
		t.Fatalf("receive = %+v", recv.Messages)
	}
	if recv.Messages[0].Attributes["ApproximateReceiveCount"] != "1" {
		t.Fatalf("attributes = %v", recv.Messages[0].Attributes)
	}
	// In flight: invisible until the visibility timeout passes.
	if r := must(c.ReceiveMessage(ctx, &sqs.ReceiveMessageInput{QueueUrl: q}))(t); len(r.Messages) != 0 {
		t.Fatal("in-flight message was received again")
	}
	time.Sleep(1100 * time.Millisecond)
	again := must(c.ReceiveMessage(ctx, &sqs.ReceiveMessageInput{QueueUrl: q}))(t)
	if len(again.Messages) != 1 {
		t.Fatal("message did not become visible after its visibility timeout")
	}
	must(c.DeleteMessage(ctx, &sqs.DeleteMessageInput{QueueUrl: q, ReceiptHandle: again.Messages[0].ReceiptHandle}))(t)

	// Long polling returns as soon as a message arrives.
	go func() {
		time.Sleep(200 * time.Millisecond)
		_, _ = c.SendMessage(ctx, &sqs.SendMessageInput{QueueUrl: q, MessageBody: aws.String("late")})
	}()
	start := time.Now()
	lp := must(c.ReceiveMessage(ctx, &sqs.ReceiveMessageInput{QueueUrl: q, WaitTimeSeconds: 5}))(t)
	if len(lp.Messages) != 1 || time.Since(start) > 3*time.Second {
		t.Fatalf("long poll got %d messages after %s", len(lp.Messages), time.Since(start))
	}

	// Batches.
	var entries []sqstypes.SendMessageBatchRequestEntry
	for i := range 5 {
		entries = append(
			entries,
			sqstypes.SendMessageBatchRequestEntry{Id: aws.String(strconv.Itoa(i)), MessageBody: aws.String(fmt.Sprint("m", i))},
		)
	}
	sb := must(c.SendMessageBatch(ctx, &sqs.SendMessageBatchInput{QueueUrl: q, Entries: entries}))(t)
	if len(sb.Successful) != 5 {
		t.Fatalf("batch send: %d ok, %v failed", len(sb.Successful), sb.Failed)
	}
	attrs := must(
		c.GetQueueAttributes(
			ctx,
			&sqs.GetQueueAttributesInput{QueueUrl: q, AttributeNames: []sqstypes.QueueAttributeName{"All"}},
		),
	)(
		t,
	)
	if attrs.Attributes["ApproximateNumberOfMessages"] != "5" ||
		attrs.Attributes["QueueArn"] != "arn:aws:sqs:us-east-1:000000000000:jobs" {
		t.Fatalf("attributes = %v", attrs.Attributes)
	}
	must(c.PurgeQueue(ctx, &sqs.PurgeQueueInput{QueueUrl: q}))(t)

	// Dead-letter redrive after maxReceiveCount receives.
	dlq := must(c.CreateQueue(ctx, &sqs.CreateQueueInput{QueueName: aws.String("jobs-dlq")}))(t).QueueUrl
	src := must(c.CreateQueue(ctx, &sqs.CreateQueueInput{QueueName: aws.String("jobs-src"), Attributes: map[string]string{
		"RedrivePolicy":     `{"deadLetterTargetArn":"arn:aws:sqs:us-east-1:000000000000:jobs-dlq","maxReceiveCount":"1"}`,
		"VisibilityTimeout": "0", // the SDK omits a zero VisibilityTimeout on ReceiveMessage
	}}))(t).QueueUrl
	must(c.SendMessage(ctx, &sqs.SendMessageInput{QueueUrl: src, MessageBody: aws.String("poison")}))(t)
	must(c.ReceiveMessage(ctx, &sqs.ReceiveMessageInput{QueueUrl: src}))(t)
	if r := must(c.ReceiveMessage(ctx, &sqs.ReceiveMessageInput{QueueUrl: src}))(t); len(r.Messages) != 0 {
		t.Fatal("message past maxReceiveCount was redelivered")
	}
	if r := must(
		c.ReceiveMessage(ctx, &sqs.ReceiveMessageInput{QueueUrl: dlq}),
	)(
		t,
	); len(r.Messages) != 1 ||
		*r.Messages[0].Body != "poison" {
		t.Fatal("message did not reach the dead-letter queue")
	}

	// FIFO: order within a group, and deduplication.
	fifo := must(
		c.CreateQueue(
			ctx,
			&sqs.CreateQueueInput{
				QueueName:  aws.String("orders.fifo"),
				Attributes: map[string]string{"FifoQueue": "true", "ContentBasedDeduplication": "true"},
			},
		),
	)(
		t,
	).QueueUrl
	for _, body := range []string{"1", "2", "2", "3"} {
		must(
			c.SendMessage(
				ctx,
				&sqs.SendMessageInput{QueueUrl: fifo, MessageBody: aws.String(body), MessageGroupId: aws.String("g")},
			),
		)(
			t,
		)
	}
	var order []string
	for {
		r := must(c.ReceiveMessage(ctx, &sqs.ReceiveMessageInput{QueueUrl: fifo, MaxNumberOfMessages: 10}))(t)
		if len(r.Messages) == 0 {
			break
		}
		for _, m := range r.Messages {
			order = append(order, *m.Body)
			must(c.DeleteMessage(ctx, &sqs.DeleteMessageInput{QueueUrl: fifo, ReceiptHandle: m.ReceiptHandle}))(t)
		}
	}
	if strings.Join(order, ",") != "1,2,3" {
		t.Fatalf("FIFO order = %v", order)
	}

	list := must(c.ListQueues(ctx, &sqs.ListQueuesInput{QueueNamePrefix: aws.String("jobs")}))(t)
	if len(list.QueueUrls) != 3 {
		t.Fatalf("queues = %v", list.QueueUrls)
	}
	must(c.DeleteQueue(ctx, &sqs.DeleteQueueInput{QueueUrl: q}))(t)
}

func TestSNS(t *testing.T) {
	cfg, _ := setup(t)
	n, q := sns.NewFromConfig(cfg), sqs.NewFromConfig(cfg)
	topic := must(n.CreateTopic(ctx, &sns.CreateTopicInput{Name: aws.String("events")}))(t).TopicArn
	all := must(q.CreateQueue(ctx, &sqs.CreateQueueInput{QueueName: aws.String("all")}))(t).QueueUrl
	raw := must(q.CreateQueue(ctx, &sqs.CreateQueueInput{QueueName: aws.String("raw-orders")}))(t).QueueUrl
	must(
		n.Subscribe(
			ctx,
			&sns.SubscribeInput{
				TopicArn: topic,
				Protocol: aws.String("sqs"),
				Endpoint: aws.String("arn:aws:sqs:us-east-1:000000000000:all"),
			},
		),
	)(
		t,
	)
	must(
		n.Subscribe(
			ctx,
			&sns.SubscribeInput{
				TopicArn: topic,
				Protocol: aws.String("sqs"),
				Endpoint: aws.String("arn:aws:sqs:us-east-1:000000000000:raw-orders"),
				Attributes: map[string]string{
					"RawMessageDelivery": "true",
					"FilterPolicy":       `{"type":["order"]}`,
				},
			},
		),
	)(
		t,
	)

	var mu sync.Mutex
	var posted []string
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		posted = append(posted, r.Header.Get("X-Amz-Sns-Message-Type")+" "+string(b))
		mu.Unlock()
	}))
	defer hook.Close()
	must(
		n.Subscribe(ctx, &sns.SubscribeInput{TopicArn: topic, Protocol: aws.String("http"), Endpoint: aws.String(hook.URL)}),
	)(
		t,
	)

	attr := func(v string) map[string]snstypes.MessageAttributeValue {
		return map[string]snstypes.MessageAttributeValue{"type": {DataType: aws.String("String"), StringValue: aws.String(v)}}
	}
	must(
		n.Publish(
			ctx,
			&sns.PublishInput{
				TopicArn:          topic,
				Message:           aws.String("an order"),
				Subject:           aws.String("s"),
				MessageAttributes: attr("order"),
			},
		),
	)(
		t,
	)
	must(
		n.Publish(
			ctx,
			&sns.PublishInput{TopicArn: topic, Message: aws.String("a refund"), MessageAttributes: attr("refund")},
		),
	)(
		t,
	)

	got := must(q.ReceiveMessage(ctx, &sqs.ReceiveMessageInput{QueueUrl: all, MaxNumberOfMessages: 10}))(t)
	if len(got.Messages) != 2 {
		t.Fatalf("unfiltered subscription got %d messages", len(got.Messages))
	}
	var env struct{ Type, Message, TopicArn, Subject string }
	if err := json.Unmarshal(
		[]byte(*got.Messages[0].Body),
		&env,
	); err != nil || env.Type != "Notification" ||
		env.TopicArn != *topic {
		t.Fatalf("envelope = %s (%v)", *got.Messages[0].Body, err)
	}
	got = must(
		q.ReceiveMessage(
			ctx,
			&sqs.ReceiveMessageInput{QueueUrl: raw, MaxNumberOfMessages: 10, MessageAttributeNames: []string{"All"}},
		),
	)(
		t,
	)
	if len(got.Messages) != 1 || *got.Messages[0].Body != "an order" ||
		*got.Messages[0].MessageAttributes["type"].StringValue != "order" {
		t.Fatalf("filtered raw subscription got %+v", got.Messages)
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		count := len(posted)
		mu.Unlock()
		if count == 2 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	mu.Lock()
	if len(posted) != 2 || !strings.HasPrefix(posted[0], "Notification ") {
		t.Fatalf("http endpoint got %v", posted)
	}
	mu.Unlock()

	subs := must(n.ListSubscriptionsByTopic(ctx, &sns.ListSubscriptionsByTopicInput{TopicArn: topic}))(t)
	if len(subs.Subscriptions) != 3 {
		t.Fatalf("subscriptions = %d", len(subs.Subscriptions))
	}
	attrs := must(n.GetTopicAttributes(ctx, &sns.GetTopicAttributesInput{TopicArn: topic}))(t)
	if attrs.Attributes["SubscriptionsConfirmed"] != "3" {
		t.Fatalf("topic attributes = %v", attrs.Attributes)
	}
	_, err := n.Publish(
		ctx,
		&sns.PublishInput{TopicArn: aws.String("arn:aws:sns:us-east-1:000000000000:nope"), Message: aws.String("x")},
	)
	var nf *snstypes.NotFoundException
	if !errors.As(err, &nf) {
		t.Fatalf("want NotFound, got %v", err)
	}
	must(n.DeleteTopic(ctx, &sns.DeleteTopicInput{TopicArn: topic}))(t)
	if l := must(n.ListTopics(ctx, &sns.ListTopicsInput{}))(t); len(l.Topics) != 0 {
		t.Fatalf("topics left: %d", len(l.Topics))
	}
}

func s(v string) ddbtypes.AttributeValue { return &ddbtypes.AttributeValueMemberS{Value: v} }

// numOf is a number attribute's value, or "" for anything else.
func numOf(v ddbtypes.AttributeValue) string {
	if n, ok := v.(*ddbtypes.AttributeValueMemberN); ok {
		return n.Value
	}
	return ""
}

func num(v string) ddbtypes.AttributeValue { return &ddbtypes.AttributeValueMemberN{Value: v} }

func TestDynamoDB(t *testing.T) {
	cfg, _ := setup(t)
	c := dynamodb.NewFromConfig(cfg)
	tbl := aws.String("orders")
	must(c.CreateTable(ctx, &dynamodb.CreateTableInput{
		TableName:   tbl,
		BillingMode: ddbtypes.BillingModePayPerRequest,
		AttributeDefinitions: []ddbtypes.AttributeDefinition{
			{AttributeName: aws.String("pk"), AttributeType: ddbtypes.ScalarAttributeTypeS},
			{AttributeName: aws.String("sk"), AttributeType: ddbtypes.ScalarAttributeTypeN},
			{AttributeName: aws.String("status"), AttributeType: ddbtypes.ScalarAttributeTypeS},
		},
		KeySchema: []ddbtypes.KeySchemaElement{
			{AttributeName: aws.String("pk"), KeyType: ddbtypes.KeyTypeHash},
			{AttributeName: aws.String("sk"), KeyType: ddbtypes.KeyTypeRange},
		},
		GlobalSecondaryIndexes: []ddbtypes.GlobalSecondaryIndex{{
			IndexName:  aws.String("by-status"),
			KeySchema:  []ddbtypes.KeySchemaElement{{AttributeName: aws.String("status"), KeyType: ddbtypes.KeyTypeHash}},
			Projection: &ddbtypes.Projection{ProjectionType: ddbtypes.ProjectionTypeAll},
		}},
	}))(t)
	if err := dynamodb.NewTableExistsWaiter(c).
		Wait(ctx, &dynamodb.DescribeTableInput{TableName: tbl}, time.Second); err != nil {
		t.Fatal(err)
	}
	_, err := c.CreateTable(
		ctx,
		&dynamodb.CreateTableInput{
			TableName: tbl,
			AttributeDefinitions: []ddbtypes.AttributeDefinition{
				{AttributeName: aws.String("pk"), AttributeType: ddbtypes.ScalarAttributeTypeS},
			},
			KeySchema: []ddbtypes.KeySchemaElement{{AttributeName: aws.String("pk"), KeyType: ddbtypes.KeyTypeHash}},
		},
	)
	var inUse *ddbtypes.ResourceInUseException
	if !errors.As(err, &inUse) {
		t.Fatalf("want ResourceInUseException, got %v", err)
	}

	for i := 1; i <= 5; i++ {
		status := "open"
		if i%2 == 0 {
			status = "shipped"
		}
		must(c.PutItem(ctx, &dynamodb.PutItemInput{TableName: tbl, Item: map[string]ddbtypes.AttributeValue{
			"pk": s("cust#1"), "sk": num(strconv.Itoa(i * 10)), "status": s(status), "total": num(fmt.Sprintf("%d.50", i)),
		}}))(t)
	}
	must(
		c.PutItem(
			ctx,
			&dynamodb.PutItemInput{
				TableName: tbl,
				Item:      map[string]ddbtypes.AttributeValue{"pk": s("cust#2"), "sk": num("1"), "status": s("open")},
			},
		),
	)(
		t,
	)

	key := map[string]ddbtypes.AttributeValue{"pk": s("cust#1"), "sk": num("10")}
	get := must(
		c.GetItem(
			ctx,
			&dynamodb.GetItemInput{
				TableName:                tbl,
				Key:                      key,
				ProjectionExpression:     aws.String("#s, total"),
				ExpressionAttributeNames: map[string]string{"#s": "status"},
			},
		),
	)(
		t,
	)
	if len(get.Item) != 2 || numOf(get.Item["total"]) != "1.5" {
		t.Fatalf("get = %v", get.Item)
	}

	_, err = c.PutItem(
		ctx,
		&dynamodb.PutItemInput{TableName: tbl, Item: key, ConditionExpression: aws.String("attribute_not_exists(pk)")},
	)
	var ccf *ddbtypes.ConditionalCheckFailedException
	if !errors.As(err, &ccf) {
		t.Fatalf("want ConditionalCheckFailedException, got %v", err)
	}

	_, err = c.UpdateItem(ctx, &dynamodb.UpdateItemInput{
		TableName: tbl,
		Key:       key,
		UpdateExpression: aws.String(
			"SET total = total + :inc, tags = list_append(if_not_exists(tags, :empty), :tag), info.created = :now REMOVE #s ADD views :one",
		),
		ConditionExpression:      aws.String("#s = :open AND total BETWEEN :lo AND :hi"),
		ExpressionAttributeNames: map[string]string{"#s": "status"},
		ExpressionAttributeValues: map[string]ddbtypes.AttributeValue{
			":inc":   num("1"),
			":empty": &ddbtypes.AttributeValueMemberL{Value: []ddbtypes.AttributeValue{}},
			":tag":   &ddbtypes.AttributeValueMemberL{Value: []ddbtypes.AttributeValue{s("rush")}},
			":now":   s("today"),
			":one":   num("1"),
			":open":  s("open"),
			":lo":    num("0"),
			":hi":    num("100"),
		},
		ReturnValues: ddbtypes.ReturnValueAllNew,
	})
	wantCode(t, err, "ValidationException") // info does not exist, so info.created has no parent
	upd := must(c.UpdateItem(ctx, &dynamodb.UpdateItemInput{
		TableName: tbl,
		Key:       key,
		UpdateExpression: aws.String(
			"SET total = total + :inc, tags = list_append(if_not_exists(tags, :empty), :tag), info = :info REMOVE #s ADD views :one",
		),
		ConditionExpression:      aws.String("#s = :open AND total BETWEEN :lo AND :hi"),
		ExpressionAttributeNames: map[string]string{"#s": "status"},
		ExpressionAttributeValues: map[string]ddbtypes.AttributeValue{
			":inc":   num("1"),
			":empty": &ddbtypes.AttributeValueMemberL{Value: []ddbtypes.AttributeValue{}},
			":tag":   &ddbtypes.AttributeValueMemberL{Value: []ddbtypes.AttributeValue{s("rush")}},
			":info":  &ddbtypes.AttributeValueMemberM{Value: map[string]ddbtypes.AttributeValue{"created": s("today")}},
			":one":   num("1"),
			":open":  s("open"),
			":lo":    num("0"),
			":hi":    num("100"),
		},
		ReturnValues: ddbtypes.ReturnValueAllNew,
	}))(t)
	a := upd.Attributes
	tags, _ := a["tags"].(*ddbtypes.AttributeValueMemberL)
	if numOf(a["total"]) != "2.5" || numOf(a["views"]) != "1" || a["status"] != nil || tags == nil ||
		len(tags.Value) != 1 {
		t.Fatalf("updated item = %v", a)
	}

	q := must(c.Query(ctx, &dynamodb.QueryInput{
		TableName: tbl, KeyConditionExpression: aws.String("pk = :p AND sk >= :min"),
		ExpressionAttributeValues: map[string]ddbtypes.AttributeValue{":p": s("cust#1"), ":min": num("20")},
		ScanIndexForward:          aws.Bool(false),
	}))(t)
	if q.Count != 4 || numOf(q.Items[0]["sk"]) != "50" {
		t.Fatalf("query = %d items, first %v", q.Count, q.Items[0]["sk"])
	}

	var seen []string
	qp := dynamodb.NewQueryPaginator(
		c,
		&dynamodb.QueryInput{
			TableName:                 tbl,
			KeyConditionExpression:    aws.String("pk = :p"),
			ExpressionAttributeValues: map[string]ddbtypes.AttributeValue{":p": s("cust#1")},
			Limit:                     aws.Int32(2),
		},
	)
	pages := 0
	for qp.HasMorePages() {
		page := must(qp.NextPage(ctx))(t)
		pages++
		for _, it := range page.Items {
			seen = append(seen, numOf(it["sk"]))
		}
	}
	if strings.Join(seen, ",") != "10,20,30,40,50" || pages != 3 {
		t.Fatalf("paginated query = %v in %d pages", seen, pages)
	}

	gsi := must(
		c.Query(
			ctx,
			&dynamodb.QueryInput{
				TableName:                 tbl,
				IndexName:                 aws.String("by-status"),
				KeyConditionExpression:    aws.String("#s = :s"),
				ExpressionAttributeNames:  map[string]string{"#s": "status"},
				ExpressionAttributeValues: map[string]ddbtypes.AttributeValue{":s": s("shipped")},
			},
		),
	)(
		t,
	)
	if gsi.Count != 2 {
		t.Fatalf("GSI query = %d", gsi.Count)
	}

	scan := must(
		c.Scan(
			ctx,
			&dynamodb.ScanInput{
				TableName:                 tbl,
				FilterExpression:          aws.String("total > :t OR attribute_exists(views)"),
				ExpressionAttributeValues: map[string]ddbtypes.AttributeValue{":t": num("4")},
			},
		),
	)(
		t,
	)
	if scan.Count != 3 || scan.ScannedCount != 6 {
		t.Fatalf("scan = %d of %d", scan.Count, scan.ScannedCount)
	}

	must(c.BatchWriteItem(ctx, &dynamodb.BatchWriteItemInput{RequestItems: map[string][]ddbtypes.WriteRequest{
		"orders": {
			{PutRequest: &ddbtypes.PutRequest{Item: map[string]ddbtypes.AttributeValue{"pk": s("cust#3"), "sk": num("1")}}},
			{DeleteRequest: &ddbtypes.DeleteRequest{Key: map[string]ddbtypes.AttributeValue{"pk": s("cust#2"), "sk": num("1")}}},
		},
	}}))(t)
	bg := must(c.BatchGetItem(ctx, &dynamodb.BatchGetItemInput{RequestItems: map[string]ddbtypes.KeysAndAttributes{
		"orders": {
			Keys: []map[string]ddbtypes.AttributeValue{{"pk": s("cust#3"), "sk": num("1")}, {"pk": s("cust#2"), "sk": num("1")}},
		},
	}}))(t)
	if len(bg.Responses["orders"]) != 1 {
		t.Fatalf("batch get = %v", bg.Responses)
	}

	_, err = c.TransactWriteItems(ctx, &dynamodb.TransactWriteItemsInput{TransactItems: []ddbtypes.TransactWriteItem{
		{Put: &ddbtypes.Put{TableName: tbl, Item: map[string]ddbtypes.AttributeValue{"pk": s("cust#4"), "sk": num("1")}}},
		{
			ConditionCheck: &ddbtypes.ConditionCheck{
				TableName:           tbl,
				Key:                 map[string]ddbtypes.AttributeValue{"pk": s("cust#3"), "sk": num("1")},
				ConditionExpression: aws.String("attribute_exists(nope)"),
			},
		},
	}})
	var tce *ddbtypes.TransactionCanceledException
	if !errors.As(err, &tce) || len(tce.CancellationReasons) != 2 ||
		*tce.CancellationReasons[1].Code != "ConditionalCheckFailed" {
		t.Fatalf("want TransactionCanceledException with reasons, got %v", err)
	}
	if g := must(
		c.GetItem(
			ctx,
			&dynamodb.GetItemInput{TableName: tbl, Key: map[string]ddbtypes.AttributeValue{"pk": s("cust#4"), "sk": num("1")}},
		),
	)(
		t,
	); g.Item != nil {
		t.Fatal("a cancelled transaction wrote an item")
	}
	must(c.TransactWriteItems(ctx, &dynamodb.TransactWriteItemsInput{TransactItems: []ddbtypes.TransactWriteItem{
		{Put: &ddbtypes.Put{TableName: tbl, Item: map[string]ddbtypes.AttributeValue{"pk": s("cust#4"), "sk": num("1")}}},
		{
			Update: &ddbtypes.Update{
				TableName:                 tbl,
				Key:                       map[string]ddbtypes.AttributeValue{"pk": s("cust#3"), "sk": num("1")},
				UpdateExpression:          aws.String("SET n = :n"),
				ExpressionAttributeValues: map[string]ddbtypes.AttributeValue{":n": num("7")},
			},
		},
	}}))(t)
	tg := must(c.TransactGetItems(ctx, &dynamodb.TransactGetItemsInput{TransactItems: []ddbtypes.TransactGetItem{
		{Get: &ddbtypes.Get{TableName: tbl, Key: map[string]ddbtypes.AttributeValue{"pk": s("cust#4"), "sk": num("1")}}},
		{Get: &ddbtypes.Get{TableName: tbl, Key: map[string]ddbtypes.AttributeValue{"pk": s("cust#3"), "sk": num("1")}}},
	}}))(t)
	if numOf(tg.Responses[1].Item["n"]) != "7" {
		t.Fatalf("transact get = %v", tg.Responses)
	}

	// TTL: an expired item is gone.
	must(
		c.UpdateTimeToLive(
			ctx,
			&dynamodb.UpdateTimeToLiveInput{
				TableName: tbl,
				TimeToLiveSpecification: &ddbtypes.TimeToLiveSpecification{
					AttributeName: aws.String("expires"),
					Enabled:       aws.Bool(true),
				},
			},
		),
	)(
		t,
	)
	must(
		c.PutItem(
			ctx,
			&dynamodb.PutItemInput{
				TableName: tbl,
				Item: map[string]ddbtypes.AttributeValue{
					"pk":      s("tmp"),
					"sk":      num("1"),
					"expires": num(strconv.FormatInt(time.Now().Add(-time.Minute).Unix(), 10)),
				},
			},
		),
	)(
		t,
	)
	if g := must(
		c.GetItem(
			ctx,
			&dynamodb.GetItemInput{TableName: tbl, Key: map[string]ddbtypes.AttributeValue{"pk": s("tmp"), "sk": num("1")}},
		),
	)(
		t,
	); g.Item != nil {
		t.Fatal("expired item was returned")
	}

	_, err = c.GetItem(ctx, &dynamodb.GetItemInput{TableName: aws.String("nope"), Key: key})
	var rnf *ddbtypes.ResourceNotFoundException
	if !errors.As(err, &rnf) {
		t.Fatalf("want ResourceNotFoundException, got %v", err)
	}
	tables := must(c.ListTables(ctx, &dynamodb.ListTablesInput{}))(t)
	if len(tables.TableNames) != 1 {
		t.Fatalf("tables = %v", tables.TableNames)
	}
	must(c.DeleteTable(ctx, &dynamodb.DeleteTableInput{TableName: tbl}))(t)
}

func TestSecretsManager(t *testing.T) {
	cfg, _ := setup(t)
	c := secretsmanager.NewFromConfig(cfg)
	created := must(
		c.CreateSecret(
			ctx,
			&secretsmanager.CreateSecretInput{
				Name:         aws.String("db/password"),
				SecretString: aws.String("one"),
				Tags:         []smtypes.Tag{{Key: aws.String("env"), Value: aws.String("dev")}},
			},
		),
	)(
		t,
	)
	_, err := c.CreateSecret(
		ctx,
		&secretsmanager.CreateSecretInput{Name: aws.String("db/password"), SecretString: aws.String("x")},
	)
	var exists *smtypes.ResourceExistsException
	if !errors.As(err, &exists) {
		t.Fatalf("want ResourceExistsException, got %v", err)
	}
	must(
		c.PutSecretValue(
			ctx,
			&secretsmanager.PutSecretValueInput{SecretId: aws.String("db/password"), SecretString: aws.String("two")},
		),
	)(
		t,
	)
	cur := must(c.GetSecretValue(ctx, &secretsmanager.GetSecretValueInput{SecretId: created.ARN}))(t)
	prev := must(
		c.GetSecretValue(
			ctx,
			&secretsmanager.GetSecretValueInput{SecretId: aws.String("db/password"), VersionStage: aws.String("AWSPREVIOUS")},
		),
	)(
		t,
	)
	if *cur.SecretString != "two" || *prev.SecretString != "one" {
		t.Fatalf("current %q, previous %q", *cur.SecretString, *prev.SecretString)
	}
	must(
		c.CreateSecret(ctx, &secretsmanager.CreateSecretInput{Name: aws.String("blob"), SecretBinary: []byte{0, 1, 2}}),
	)(
		t,
	)
	bin := must(c.GetSecretValue(ctx, &secretsmanager.GetSecretValueInput{SecretId: aws.String("blob")}))(t)
	if !bytes.Equal(bin.SecretBinary, []byte{0, 1, 2}) {
		t.Fatalf("binary = %v", bin.SecretBinary)
	}
	desc := must(c.DescribeSecret(ctx, &secretsmanager.DescribeSecretInput{SecretId: aws.String("db/password")}))(t)
	if len(desc.VersionIdsToStages) != 2 || len(desc.Tags) != 1 {
		t.Fatalf("describe = %d versions, %d tags", len(desc.VersionIdsToStages), len(desc.Tags))
	}
	list := must(
		c.ListSecrets(
			ctx,
			&secretsmanager.ListSecretsInput{
				Filters: []smtypes.Filter{{Key: smtypes.FilterNameStringTypeName, Values: []string{"db/"}}},
			},
		),
	)(
		t,
	)
	if len(list.SecretList) != 1 {
		t.Fatalf("filtered list = %d", len(list.SecretList))
	}
	must(c.DeleteSecret(ctx, &secretsmanager.DeleteSecretInput{SecretId: aws.String("db/password")}))(t)
	_, err = c.GetSecretValue(ctx, &secretsmanager.GetSecretValueInput{SecretId: aws.String("db/password")})
	wantCode(t, err, "InvalidRequestException")
	must(c.RestoreSecret(ctx, &secretsmanager.RestoreSecretInput{SecretId: aws.String("db/password")}))(t)
	must(c.GetSecretValue(ctx, &secretsmanager.GetSecretValueInput{SecretId: aws.String("db/password")}))(t)
	must(
		c.DeleteSecret(
			ctx,
			&secretsmanager.DeleteSecretInput{SecretId: aws.String("db/password"), ForceDeleteWithoutRecovery: aws.Bool(true)},
		),
	)(
		t,
	)
	_, err = c.DescribeSecret(ctx, &secretsmanager.DescribeSecretInput{SecretId: aws.String("db/password")})
	var rnf *smtypes.ResourceNotFoundException
	if !errors.As(err, &rnf) {
		t.Fatalf("want ResourceNotFoundException, got %v", err)
	}
}

func TestSSM(t *testing.T) {
	cfg, _ := setup(t)
	c := ssm.NewFromConfig(cfg)
	put := func(name, value string, overwrite bool) {
		t.Helper()
		must(
			c.PutParameter(
				ctx,
				&ssm.PutParameterInput{
					Name:      aws.String(name),
					Value:     aws.String(value),
					Type:      ssmtypes.ParameterTypeString,
					Overwrite: aws.Bool(overwrite),
				},
			),
		)(
			t,
		)
	}
	put("/app/db/host", "localhost", false)
	put("/app/db/port", "5432", false)
	put("/app/name", "demo", false)
	put("/other/x", "y", false)
	_, err := c.PutParameter(
		ctx,
		&ssm.PutParameterInput{Name: aws.String("/app/name"), Value: aws.String("again"), Type: ssmtypes.ParameterTypeString},
	)
	var exists *ssmtypes.ParameterAlreadyExists
	if !errors.As(err, &exists) {
		t.Fatalf("want ParameterAlreadyExists, got %v", err)
	}
	put("/app/name", "demo2", true)
	p := must(c.GetParameter(ctx, &ssm.GetParameterInput{Name: aws.String("/app/name")}))(t)
	if *p.Parameter.Value != "demo2" || p.Parameter.Version != 2 {
		t.Fatalf("parameter = %s v%d", *p.Parameter.Value, p.Parameter.Version)
	}
	old := must(c.GetParameter(ctx, &ssm.GetParameterInput{Name: aws.String("/app/name:1")}))(t)
	if *old.Parameter.Value != "demo" {
		t.Fatalf("version 1 = %s", *old.Parameter.Value)
	}
	must(
		c.PutParameter(
			ctx,
			&ssm.PutParameterInput{
				Name:  aws.String("/app/secret"),
				Value: aws.String("hunter2"),
				Type:  ssmtypes.ParameterTypeSecureString,
			},
		),
	)(
		t,
	)

	// A SecureString is ciphertext unless the caller asks for plaintext, as
	// on AWS: code that forgets WithDecryption must not pass here.
	secret := aws.String("/app/secret")
	sealed := *must(c.GetParameter(ctx, &ssm.GetParameterInput{Name: secret}))(t).Parameter.Value
	again := *must(c.GetParameter(ctx, &ssm.GetParameterInput{Name: secret}))(t).Parameter.Value
	if sealed == "hunter2" || sealed != again || len(sealed) < 24 {
		t.Fatalf("SecureString without WithDecryption = %q, then %q; want the same ciphertext", sealed, again)
	}
	hist := must(c.GetParameterHistory(ctx, &ssm.GetParameterHistoryInput{Name: secret}))(t).Parameters
	if *hist[0].Value != sealed {
		t.Fatalf("history without WithDecryption = %q, want %q", *hist[0].Value, sealed)
	}
	plain := must(c.GetParameter(ctx, &ssm.GetParameterInput{Name: secret, WithDecryption: aws.Bool(true)}))(t)
	if *plain.Parameter.Value != "hunter2" {
		t.Fatalf("SecureString with WithDecryption = %q", *plain.Parameter.Value)
	}
	both := must(
		c.GetParameters(ctx, &ssm.GetParametersInput{Names: []string{"/app/secret"}, WithDecryption: aws.Bool(true)}),
	)(
		t,
	)
	if *both.Parameters[0].Value != "hunter2" {
		t.Fatalf("GetParameters with WithDecryption = %q", *both.Parameters[0].Value)
	}

	shallow := must(c.GetParametersByPath(ctx, &ssm.GetParametersByPathInput{Path: aws.String("/app")}))(t)
	deep := must(
		c.GetParametersByPath(
			ctx,
			&ssm.GetParametersByPathInput{Path: aws.String("/app/"), Recursive: aws.Bool(true), WithDecryption: aws.Bool(true)},
		),
	)(
		t,
	)
	if len(shallow.Parameters) != 2 || len(deep.Parameters) != 4 {
		t.Fatalf("by path: %d shallow, %d deep", len(shallow.Parameters), len(deep.Parameters))
	}
	var names []string
	pg := ssm.NewGetParametersByPathPaginator(
		c,
		&ssm.GetParametersByPathInput{Path: aws.String("/"), Recursive: aws.Bool(true), MaxResults: aws.Int32(2)},
	)
	for pg.HasMorePages() {
		for _, p := range must(pg.NextPage(ctx))(t).Parameters {
			names = append(names, *p.Name)
		}
	}
	if len(names) != 5 {
		t.Fatalf("paginated = %v", names)
	}
	many := must(c.GetParameters(ctx, &ssm.GetParametersInput{Names: []string{"/app/db/host", "/nope"}}))(t)
	if len(many.Parameters) != 1 || len(many.InvalidParameters) != 1 {
		t.Fatalf("get parameters = %d found, %v invalid", len(many.Parameters), many.InvalidParameters)
	}
	must(c.DeleteParameter(ctx, &ssm.DeleteParameterInput{Name: aws.String("/app/name")}))(t)
	_, err = c.GetParameter(ctx, &ssm.GetParameterInput{Name: aws.String("/app/name")})
	var pnf *ssmtypes.ParameterNotFound
	if !errors.As(err, &pnf) {
		t.Fatalf("want ParameterNotFound, got %v", err)
	}
	desc := must(
		c.DescribeParameters(
			ctx,
			&ssm.DescribeParametersInput{
				ParameterFilters: []ssmtypes.ParameterStringFilter{
					{Key: aws.String("Name"), Option: aws.String("BeginsWith"), Values: []string{"/app/db"}},
				},
			},
		),
	)(
		t,
	)
	if len(desc.Parameters) != 2 {
		t.Fatalf("describe = %d", len(desc.Parameters))
	}
}

func TestHealthAndReset(t *testing.T) {
	cfg, url := setup(t)
	c := sqs.NewFromConfig(cfg)
	must(c.CreateQueue(ctx, &sqs.CreateQueueInput{QueueName: aws.String("q")}))(t)
	resp := must(http.Get(url + "/_localaws/health"))(t)
	var h gateway.Health
	_ = json.NewDecoder(resp.Body).Decode(&h)
	_ = resp.Body.Close()
	if h.Services["sqs"] != "running" || len(h.Services) != len(gateway.Services) {
		t.Fatalf("health = %+v", h)
	}
	resp = must(http.Post(url+"/_localaws/reset", "", nil))(t)
	_ = resp.Body.Close()
	if l := must(c.ListQueues(ctx, &sqs.ListQueuesInput{}))(t); len(l.QueueUrls) != 0 {
		t.Fatalf("queues after reset: %v", l.QueueUrls)
	}
}
