// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package gateway_test

import (
	"crypto/md5" //nolint:gosec // Kinesis routes by MD5
	"fmt"
	"math/big"
	"slices"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/kinesis"
	ktypes "github.com/aws/aws-sdk-go-v2/service/kinesis/types"
)

// owner is the shard whose hash key range holds a partition key's MD5,
// worked out here independently of localaws.
func owner(t *testing.T, shards []ktypes.Shard, key string) string {
	t.Helper()
	sum := md5.Sum([]byte(key)) //nolint:gosec // as Kinesis does
	h := new(big.Int).SetBytes(sum[:])
	for _, sh := range shards {
		lo, _ := new(big.Int).SetString(aws.ToString(sh.HashKeyRange.StartingHashKey), 10)
		hi, _ := new(big.Int).SetString(aws.ToString(sh.HashKeyRange.EndingHashKey), 10)
		if h.Cmp(lo) >= 0 && h.Cmp(hi) <= 0 {
			return aws.ToString(sh.ShardId)
		}
	}
	t.Fatalf("no shard owns %q", key)
	return ""
}

// readAll reads a shard from an iterator to its end, a record at a time
// when limit is 1.
func readAll(t *testing.T, k *kinesis.Client, it *string, limit int32) []ktypes.Record {
	t.Helper()
	var out []ktypes.Record
	for range 100 {
		page := must(k.GetRecords(ctx, &kinesis.GetRecordsInput{ShardIterator: it, Limit: aws.Int32(limit)}))(t)
		out = append(out, page.Records...)
		it = page.NextShardIterator
		if len(page.Records) == 0 {
			if aws.ToInt64(page.MillisBehindLatest) != 0 {
				t.Errorf("caught up but MillisBehindLatest = %d", aws.ToInt64(page.MillisBehindLatest))
			}
			return out
		}
	}
	t.Fatal("GetRecords never reached the end of the shard")
	return nil
}

func iter(t *testing.T, k *kinesis.Client, shard string, in kinesis.GetShardIteratorInput) *string {
	t.Helper()
	in.StreamName, in.ShardId = aws.String("orders"), aws.String(shard)
	return must(k.GetShardIterator(ctx, &in))(t).ShardIterator
}

func TestKinesis(t *testing.T) {
	cfg, _ := setup(t)
	k := kinesis.NewFromConfig(cfg)
	before := time.Now().Add(-time.Second)

	must(k.CreateStream(ctx, &kinesis.CreateStreamInput{
		StreamName: aws.String("orders"), ShardCount: aws.Int32(3),
		Tags: map[string]string{"team": "shop"},
	}))(t)
	if err := kinesis.NewStreamExistsWaiter(k).Wait(ctx,
		&kinesis.DescribeStreamInput{StreamName: aws.String("orders")}, time.Minute); err != nil {
		t.Fatal(err)
	}
	_, err := k.CreateStream(ctx, &kinesis.CreateStreamInput{StreamName: aws.String("orders"), ShardCount: aws.Int32(1)})
	wantCode(t, err, "ResourceInUseException")

	sum := must(
		k.DescribeStreamSummary(ctx, &kinesis.DescribeStreamSummaryInput{StreamName: aws.String("orders")}),
	)(
		t,
	).StreamDescriptionSummary
	arn := aws.ToString(sum.StreamARN)
	if sum.StreamStatus != ktypes.StreamStatusActive || aws.ToInt32(sum.OpenShardCount) != 3 ||
		arn != "arn:aws:kinesis:us-east-1:000000000000:stream/orders" || aws.ToInt32(sum.RetentionPeriodHours) != 24 ||
		sum.StreamModeDetails.StreamMode != ktypes.StreamModeProvisioned {
		t.Fatalf("summary = %+v", sum)
	}

	// The shards cover the hash key space without gaps, and page.
	first := must(
		k.ListShards(ctx, &kinesis.ListShardsInput{StreamName: aws.String("orders"), MaxResults: aws.Int32(2)}),
	)(
		t,
	)
	rest := must(k.ListShards(ctx, &kinesis.ListShardsInput{NextToken: first.NextToken}))(t)
	shards := append(first.Shards, rest.Shards...)
	if len(first.Shards) != 2 || len(rest.Shards) != 1 || rest.NextToken != nil {
		t.Fatalf("ListShards pages = %d, %d", len(first.Shards), len(rest.Shards))
	}
	next := big.NewInt(0)
	for _, sh := range shards {
		lo, _ := new(big.Int).SetString(aws.ToString(sh.HashKeyRange.StartingHashKey), 10)
		hi, _ := new(big.Int).SetString(aws.ToString(sh.HashKeyRange.EndingHashKey), 10)
		if lo.Cmp(next) != 0 {
			t.Fatalf("shard %s starts at %s, want %s", aws.ToString(sh.ShardId), lo, next)
		}
		next = new(big.Int).Add(hi, big.NewInt(1))
	}
	if next.Cmp(new(big.Int).Lsh(big.NewInt(1), 128)) != 0 {
		t.Fatalf("shards end at %s, want 2^128", next)
	}

	// Records go to the shard owning their key's MD5, in order.
	put := must(k.PutRecord(ctx, &kinesis.PutRecordInput{
		StreamName: aws.String("orders"), PartitionKey: aws.String("customer-0"), Data: []byte("record-0"),
	}))(t)
	if aws.ToString(put.ShardId) != owner(t, shards, "customer-0") {
		t.Errorf("customer-0 went to %s, want %s", aws.ToString(put.ShardId), owner(t, shards, "customer-0"))
	}
	entries := make([]ktypes.PutRecordsRequestEntry, 0, 20)
	for i := 1; i <= 20; i++ {
		entries = append(entries, ktypes.PutRecordsRequestEntry{
			PartitionKey: aws.String(fmt.Sprintf("customer-%d", i%7)), Data: fmt.Appendf(nil, "record-%d", i),
		})
	}
	batch := must(k.PutRecords(ctx, &kinesis.PutRecordsInput{StreamARN: aws.String(arn), Records: entries}))(t)
	if aws.ToInt32(batch.FailedRecordCount) != 0 || len(batch.Records) != 20 {
		t.Fatalf("PutRecords failed %d of %d", aws.ToInt32(batch.FailedRecordCount), len(batch.Records))
	}
	for i, r := range batch.Records {
		if want := owner(t, shards, aws.ToString(entries[i].PartitionKey)); aws.ToString(r.ShardId) != want {
			t.Errorf("record %d went to %s, want %s", i+1, aws.ToString(r.ShardId), want)
		}
	}
	// An explicit hash key overrides the partition key.
	pinned := must(k.PutRecord(ctx, &kinesis.PutRecordInput{
		StreamName: aws.String("orders"), PartitionKey: aws.String("customer-0"), Data: []byte("pinned"),
		ExplicitHashKey: aws.String("0"),
	}))(t)
	if aws.ToString(pinned.ShardId) != "shardId-000000000000" {
		t.Errorf("hash key 0 went to %s", aws.ToString(pinned.ShardId))
	}
	_, err = k.PutRecord(ctx, &kinesis.PutRecordInput{
		StreamName: aws.String("orders"), PartitionKey: aws.String("x"), Data: []byte("x"),
		ExplicitHashKey: aws.String(new(big.Int).Lsh(big.NewInt(1), 128).String()),
	})
	wantCode(t, err, "InvalidArgumentException")

	// Every record comes back from its shard, in sequence order, once.
	seen := map[string]bool{}
	for _, sh := range shards {
		id := aws.ToString(sh.ShardId)
		recs := readAll(
			t,
			k,
			iter(t, k, id, kinesis.GetShardIteratorInput{ShardIteratorType: ktypes.ShardIteratorTypeTrimHorizon}),
			1,
		)
		if !slices.IsSortedFunc(recs, func(a, b ktypes.Record) int {
			return cmpSeq(aws.ToString(a.SequenceNumber), aws.ToString(b.SequenceNumber))
		}) {
			t.Errorf("shard %s is out of order", id)
		}
		for _, r := range recs {
			if want := owner(t, shards, aws.ToString(r.PartitionKey)); want != id && string(r.Data) != "pinned" {
				t.Errorf("%s read from %s, want %s", r.Data, id, want)
			}
			if r.ApproximateArrivalTimestamp == nil || r.ApproximateArrivalTimestamp.Before(before) {
				t.Errorf("%s arrived at %v", r.Data, r.ApproximateArrivalTimestamp)
			}
			seen[string(r.Data)] = true
		}
	}
	if len(seen) != 22 {
		t.Fatalf("read %d distinct records, want 22", len(seen))
	}

	// LATEST sees only what comes after it; AT and AFTER_SEQUENCE_NUMBER
	// start at and after a record; AT_TIMESTAMP from a time.
	id := owner(t, shards, "late")
	latest := iter(t, k, id, kinesis.GetShardIteratorInput{ShardIteratorType: ktypes.ShardIteratorTypeLatest})
	late := must(k.PutRecord(ctx, &kinesis.PutRecordInput{
		StreamName: aws.String("orders"), PartitionKey: aws.String("late"), Data: []byte("late"),
	}))(t)
	if got := readAll(t, k, latest, 100); len(got) != 1 || string(got[0].Data) != "late" {
		t.Errorf("LATEST read %d records", len(got))
	}
	all := readAll(
		t,
		k,
		iter(t, k, id, kinesis.GetShardIteratorInput{ShardIteratorType: ktypes.ShardIteratorTypeTrimHorizon}),
		100,
	)
	at := readAll(t, k, iter(t, k, id, kinesis.GetShardIteratorInput{
		ShardIteratorType: ktypes.ShardIteratorTypeAtSequenceNumber, StartingSequenceNumber: all[1].SequenceNumber,
	}), 100)
	after := readAll(t, k, iter(t, k, id, kinesis.GetShardIteratorInput{
		ShardIteratorType: ktypes.ShardIteratorTypeAfterSequenceNumber, StartingSequenceNumber: all[1].SequenceNumber,
	}), 100)
	if len(at) != len(all)-1 || len(after) != len(all)-2 || string(after[len(after)-1].Data) != "late" {
		t.Errorf("of %d records, AT read %d and AFTER %d", len(all), len(at), len(after))
	}
	if got := readAll(t, k, iter(t, k, id, kinesis.GetShardIteratorInput{
		ShardIteratorType: ktypes.ShardIteratorTypeAtTimestamp, Timestamp: aws.Time(before),
	}), 100); len(got) != len(all) {
		t.Errorf("AT_TIMESTAMP before creation read %d of %d", len(got), len(all))
	}
	if aws.ToString(late.SequenceNumber) != aws.ToString(all[len(all)-1].SequenceNumber) {
		t.Errorf("late = %s, last read %s", aws.ToString(late.SequenceNumber), aws.ToString(all[len(all)-1].SequenceNumber))
	}
	_, err = k.GetRecords(ctx, &kinesis.GetRecordsInput{ShardIterator: aws.String("bogus")})
	wantCode(t, err, "InvalidArgumentException")
	_, err = k.GetShardIterator(ctx, &kinesis.GetShardIteratorInput{
		StreamName: aws.String(
			"orders",
		),
		ShardId:           aws.String("shardId-000000000009"),
		ShardIteratorType: ktypes.ShardIteratorTypeLatest,
	})
	wantCode(t, err, "ResourceNotFoundException")

	// Retention.
	must(k.IncreaseStreamRetentionPeriod(ctx, &kinesis.IncreaseStreamRetentionPeriodInput{
		StreamName: aws.String("orders"), RetentionPeriodHours: aws.Int32(48),
	}))(t)
	_, err = k.DecreaseStreamRetentionPeriod(ctx, &kinesis.DecreaseStreamRetentionPeriodInput{
		StreamName: aws.String("orders"), RetentionPeriodHours: aws.Int32(100),
	})
	wantCode(t, err, "InvalidArgumentException")

	// Encryption, monitoring, tags.
	must(k.StartStreamEncryption(ctx, &kinesis.StartStreamEncryptionInput{
		StreamName: aws.String("orders"), EncryptionType: ktypes.EncryptionTypeKms, KeyId: aws.String("alias/aws/kinesis"),
	}))(t)
	enc := must(k.PutRecord(ctx, &kinesis.PutRecordInput{
		StreamName: aws.String("orders"), PartitionKey: aws.String("k"), Data: []byte("secret"),
	}))(t)
	if enc.EncryptionType != ktypes.EncryptionTypeKms {
		t.Errorf("encrypted put = %s", enc.EncryptionType)
	}
	mon := must(k.EnableEnhancedMonitoring(ctx, &kinesis.EnableEnhancedMonitoringInput{
		StreamName: aws.String("orders"), ShardLevelMetrics: []ktypes.MetricsName{ktypes.MetricsNameAll},
	}))(t)
	if len(mon.CurrentShardLevelMetrics) != 0 || len(mon.DesiredShardLevelMetrics) != 7 {
		t.Errorf("monitoring = %v -> %v", mon.CurrentShardLevelMetrics, mon.DesiredShardLevelMetrics)
	}
	sum = must(
		k.DescribeStreamSummary(ctx, &kinesis.DescribeStreamSummaryInput{StreamARN: aws.String(arn)}),
	)(
		t,
	).StreamDescriptionSummary
	if aws.ToInt32(sum.RetentionPeriodHours) != 48 || sum.EncryptionType != ktypes.EncryptionTypeKms ||
		aws.ToString(sum.KeyId) != "alias/aws/kinesis" || len(sum.EnhancedMonitoring[0].ShardLevelMetrics) != 7 {
		t.Errorf("summary after settings = %+v", sum)
	}
	must(
		k.AddTagsToStream(
			ctx,
			&kinesis.AddTagsToStreamInput{StreamName: aws.String("orders"), Tags: map[string]string{"env": "dev"}},
		),
	)(
		t,
	)
	must(
		k.RemoveTagsFromStream(
			ctx,
			&kinesis.RemoveTagsFromStreamInput{StreamName: aws.String("orders"), TagKeys: []string{"team"}},
		),
	)(
		t,
	)
	must(
		k.TagResource(ctx, &kinesis.TagResourceInput{ResourceARN: aws.String(arn), Tags: map[string]string{"owner": "me"}}),
	)(
		t,
	)
	tags := must(k.ListTagsForResource(ctx, &kinesis.ListTagsForResourceInput{ResourceARN: aws.String(arn)}))(t).Tags
	if len(tags) != 2 || aws.ToString(tags[0].Key) != "env" || aws.ToString(tags[1].Key) != "owner" {
		t.Errorf("tags = %+v", tags)
	}
	if lt := must(
		k.ListTagsForStream(ctx, &kinesis.ListTagsForStreamInput{StreamName: aws.String("orders"), Limit: aws.Int32(1)}),
	)(
		t,
	); len(lt.Tags) != 1 ||
		!aws.ToBool(lt.HasMoreTags) {
		t.Errorf("ListTagsForStream limit 1 = %d, more %v", len(lt.Tags), aws.ToBool(lt.HasMoreTags))
	}

	// On-demand streams start with four shards; listing pages.
	must(k.CreateStream(ctx, &kinesis.CreateStreamInput{
		StreamName: aws.String("clicks"), StreamModeDetails: &ktypes.StreamModeDetails{StreamMode: ktypes.StreamModeOnDemand},
	}))(t)
	if d := must(
		k.DescribeStream(ctx, &kinesis.DescribeStreamInput{StreamName: aws.String("clicks")}),
	)(
		t,
	).StreamDescription; len(
		d.Shards,
	) != 4 ||
		d.StreamModeDetails.StreamMode != ktypes.StreamModeOnDemand {
		t.Errorf("on-demand stream has %d shards", len(d.Shards))
	}
	_, err = k.CreateStream(ctx, &kinesis.CreateStreamInput{
		StreamName: aws.String("bad"), ShardCount: aws.Int32(2),
		StreamModeDetails: &ktypes.StreamModeDetails{StreamMode: ktypes.StreamModeOnDemand},
	})
	wantCode(t, err, "InvalidArgumentException")
	p1 := must(k.ListStreams(ctx, &kinesis.ListStreamsInput{Limit: aws.Int32(1)}))(t)
	p2 := must(k.ListStreams(ctx, &kinesis.ListStreamsInput{NextToken: p1.NextToken}))(t)
	if !slices.Equal(append(p1.StreamNames, p2.StreamNames...), []string{"clicks", "orders"}) ||
		!aws.ToBool(p1.HasMoreStreams) || aws.ToBool(p2.HasMoreStreams) || len(p2.StreamSummaries) != 1 {
		t.Errorf("ListStreams = %v then %v", p1.StreamNames, p2.StreamNames)
	}

	must(k.DeleteStream(ctx, &kinesis.DeleteStreamInput{StreamName: aws.String("orders")}))(t)
	_, err = k.DescribeStreamSummary(ctx, &kinesis.DescribeStreamSummaryInput{StreamName: aws.String("orders")})
	wantCode(t, err, "ResourceNotFoundException")
}

// cmpSeq orders sequence numbers as the numbers they are.
func cmpSeq(a, b string) int {
	x, _ := new(big.Int).SetString(a, 10)
	y, _ := new(big.Int).SetString(b, 10)
	return x.Cmp(y)
}
