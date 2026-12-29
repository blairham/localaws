// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package kinesis

import (
	"encoding/json"
	"errors"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/localcloud-io/localcloud-aws/internal/awsproto"
)

// call runs an operation the way the gateway would, at the clock's time.
func call(t *testing.T, s *Service, op string, in any) (map[string]any, error) {
	t.Helper()
	body, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	out, err := s.Ops[op](httptest.NewRequest("POST", "/", nil), body)
	if err != nil || out == nil {
		return nil, err
	}
	b, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m, nil
}

func code(err error) string {
	var e *awsproto.Error
	if errors.As(err, &e) {
		return e.Code
	}
	return ""
}

func ok(t *testing.T, s *Service, op string, in any) map[string]any {
	t.Helper()
	m, err := call(t, s, op, in)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestRetentionAndExpiry(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	s := New()
	s.now = func() time.Time { return now }
	ok(t, s, "CreateStream", map[string]any{"StreamName": "s", "ShardCount": 1})
	put := func(data string) {
		ok(t, s, "PutRecord", map[string]any{"StreamName": "s", "PartitionKey": "k", "Data": []byte(data)})
	}
	read := func() int {
		it := ok(t, s, "GetShardIterator", map[string]any{
			"StreamName": "s", "ShardId": "shardId-000000000000", "ShardIteratorType": "TRIM_HORIZON",
		})["ShardIterator"]
		out := ok(t, s, "GetRecords", map[string]any{"ShardIterator": it})
		recs, _ := out["Records"].([]any)
		return len(recs)
	}

	put("old")
	now = now.Add(23 * time.Hour)
	put("new")
	if n := read(); n != 2 {
		t.Fatalf("within retention read %d, want 2", n)
	}
	// 25 hours on, the first record is past the default 24-hour retention.
	now = now.Add(2 * time.Hour)
	if n := read(); n != 1 {
		t.Fatalf("after the first record expired read %d, want 1", n)
	}

	// An iterator is good for five minutes.
	it := ok(t, s, "GetShardIterator", map[string]any{
		"StreamName": "s", "ShardId": "shardId-000000000000", "ShardIteratorType": "LATEST",
	})["ShardIterator"]
	now = now.Add(4 * time.Minute)
	next := ok(t, s, "GetRecords", map[string]any{"ShardIterator": it})["NextShardIterator"]
	now = now.Add(6 * time.Minute)
	if _, err := call(t, s, "GetRecords", map[string]any{"ShardIterator": it}); code(err) != "ExpiredIteratorException" {
		t.Fatalf("a 10-minute-old iterator: %v", err)
	}
	if _, err := call(t, s, "GetRecords", map[string]any{"ShardIterator": next}); code(err) != "ExpiredIteratorException" {
		t.Fatalf("a 6-minute-old next iterator: %v", err)
	}
}
