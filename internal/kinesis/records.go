// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package kinesis

import (
	"crypto/md5" //nolint:gosec // Kinesis routes records by the MD5 of their partition key
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math/big"
	"net/http"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/localcloud-io/localcloud-aws/internal/awsproto"
)

const (
	maxRecordBytes  = 1 << 20
	maxBatchBytes   = 5 << 20
	maxBatchRecords = 500
	maxGetRecords   = 10000
	seqDigits       = 54 // after the "49" prefix: 56 digits, as AWS's are
)

// keySpace is 2^128, the size of the hash key space.
var keySpace = new(big.Int).Lsh(big.NewInt(1), 128)

type shard struct {
	lo, hi   *big.Int
	id       string
	startSeq string
	records  []record
	base     int // the absolute position of records[0]
}

type record struct {
	at   time.Time
	key  string
	seq  string
	data []byte
}

// nextSeq is the stream's next sequence number. Every one is 56 digits, so
// comparing them as strings orders them as numbers.
func (st *stream) nextSeq() string {
	st.seq++
	return fmt.Sprintf("49%0*d", seqDigits, st.seq)
}

// newShards divides the hash key space evenly between n shards.
func newShards(n int, startSeq string) []*shard {
	step := new(big.Int).Div(keySpace, big.NewInt(int64(n)))
	out := make([]*shard, n)
	for i := range n {
		lo := new(big.Int).Mul(step, big.NewInt(int64(i)))
		hi := new(big.Int).Sub(new(big.Int).Add(lo, step), big.NewInt(1))
		if i == n-1 {
			hi = new(big.Int).Sub(keySpace, big.NewInt(1))
		}
		out[i] = &shard{lo: lo, hi: hi, id: fmt.Sprintf("shardId-%012d", i), startSeq: startSeq}
	}
	return out
}

func (sh *shard) describe() map[string]any {
	return map[string]any{
		keyShardID: sh.id,
		"HashKeyRange": map[string]string{
			"StartingHashKey": sh.lo.String(),
			"EndingHashKey":   sh.hi.String(),
		},
		"SequenceNumberRange": map[string]string{"StartingSequenceNumber": sh.startSeq},
	}
}

// end is the absolute position after the shard's last record.
func (sh *shard) end() int { return sh.base + len(sh.records) }

// trim drops the records older than the retention period.
func (sh *shard) trim(now time.Time, hours int) {
	cutoff := now.Add(-time.Duration(hours) * time.Hour)
	n := sort.Search(len(sh.records), func(i int) bool { return !sh.records[i].at.Before(cutoff) })
	if n > 0 {
		sh.records = append([]record(nil), sh.records[n:]...)
		sh.base += n
	}
}

func (st *stream) trim(now time.Time) {
	for _, sh := range st.shards {
		sh.trim(now, st.retention)
	}
}

func (st *stream) shardIndex(id string) int {
	for i, sh := range st.shards {
		if sh.id == id {
			return i
		}
	}
	return -1
}

func (st *stream) shardFor(id string) (*shard, error) {
	if i := st.shardIndex(id); i >= 0 {
		return st.shards[i], nil
	}
	return nil, awsproto.Errorf(http.StatusBadRequest, codeMissing,
		"Shard %s in stream %s under account %s does not exist", id, st.name, awsproto.AccountID)
}

// route is the shard owning a record's hash key: its explicit hash key,
// or the MD5 of its partition key as a 128-bit number.
func (st *stream) route(partitionKey, explicit string) (*shard, error) {
	var h *big.Int
	if explicit != "" {
		v, ok := new(big.Int).SetString(explicit, 10)
		if !ok || v.Sign() < 0 || v.Cmp(keySpace) >= 0 {
			return nil, argument(
				"Invalid ExplicitHashKey. ExplicitHashKey must be in the range: [0, 2^128-1]. Specified value was %s",
				explicit,
			)
		}
		h = v
	} else {
		sum := md5.Sum([]byte(partitionKey)) //nolint:gosec // as Kinesis does
		h = new(big.Int).SetBytes(sum[:])
	}
	for _, sh := range st.shards {
		if h.Cmp(sh.lo) >= 0 && h.Cmp(sh.hi) <= 0 {
			return sh, nil
		}
	}
	return st.shards[len(st.shards)-1], nil
}

type entry struct {
	PartitionKey    string `json:"PartitionKey"`
	ExplicitHashKey string `json:"ExplicitHashKey"`
	Data            []byte `json:"Data"`
}

func (e entry) check() error {
	n := utf8.RuneCountInString(e.PartitionKey)
	if n < 1 || n > 256 {
		return validation("1 validation error detected: Value '%s' at 'partitionKey' failed to satisfy constraint: "+
			"Member must have length between 1 and 256", e.PartitionKey)
	}
	if len(e.Data)+len(e.PartitionKey) > maxRecordBytes {
		return validation("1 validation error detected: Value at 'data' failed to satisfy constraint: " +
			"Member must have length less than or equal to 1048576")
	}
	return nil
}

// put appends a record to its shard. It is called with s.mu held.
func (st *stream) put(e entry, now time.Time) (*shard, string, error) {
	sh, err := st.route(e.PartitionKey, e.ExplicitHashKey)
	if err != nil {
		return nil, "", err
	}
	seq := st.nextSeq()
	sh.records = append(sh.records, record{at: now, data: e.Data, key: e.PartitionKey, seq: seq})
	return sh, seq, nil
}

func (s *Service) putRecord(r *http.Request, body []byte) (any, error) {
	var in struct {
		ref
		SequenceNumberForOrdering string `json:"SequenceNumberForOrdering"`
		entry
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	if err := in.check(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := s.streamFor(r, in.ref)
	if err != nil {
		return nil, err
	}
	now := s.now()
	st.trim(now)
	sh, seq, err := st.put(in.entry, now)
	if err != nil {
		return nil, err
	}
	return map[string]any{keyShardID: sh.id, keySeq: seq, keyEncryption: st.encryption}, nil
}

func (s *Service) putRecords(r *http.Request, body []byte) (any, error) {
	var in struct {
		ref
		Records []entry `json:"Records"`
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	if len(in.Records) < 1 || len(in.Records) > maxBatchRecords {
		return nil, validation("1 validation error detected: Value at 'records' failed to satisfy constraint: "+
			"Member must have length between 1 and %d", maxBatchRecords)
	}
	total := 0
	for _, e := range in.Records {
		if err := e.check(); err != nil {
			return nil, err
		}
		total += len(e.Data) + len(e.PartitionKey)
	}
	if total > maxBatchBytes {
		return nil, argument("Records size exceeds 5 MB limit")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := s.streamFor(r, in.ref)
	if err != nil {
		return nil, err
	}
	now := s.now()
	st.trim(now)
	results := make([]map[string]any, 0, len(in.Records))
	failed := 0
	for _, e := range in.Records {
		sh, seq, err := st.put(e, now)
		if err != nil {
			failed++
			results = append(results, map[string]any{"ErrorCode": codeArgument, "ErrorMessage": err.Error()})
			continue
		}
		results = append(results, map[string]any{keyShardID: sh.id, keySeq: seq})
	}
	return map[string]any{"FailedRecordCount": failed, "Records": results, keyEncryption: st.encryption}, nil
}

// iterator is a shard iterator's content: the shard and the absolute
// position of the next record to read. It travels base64-encoded.
type iterator struct {
	Stream  string `json:"s"`
	Shard   string `json:"h"`
	Pos     int    `json:"p"`
	Created int64  `json:"t"` // unix milliseconds
}

func (it iterator) encode() string {
	b, err := json.Marshal(it)
	if err != nil {
		return ""
	}
	return base64.StdEncoding.EncodeToString(b)
}

func (s *Service) getShardIterator(r *http.Request, body []byte) (any, error) {
	var in struct {
		ref
		Timestamp              *float64 `json:"Timestamp"`
		ShardID                string   `json:"ShardId"`
		ShardIteratorType      string   `json:"ShardIteratorType"`
		StartingSequenceNumber string   `json:"StartingSequenceNumber"`
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := s.streamFor(r, in.ref)
	if err != nil {
		return nil, err
	}
	sh, err := st.shardFor(in.ShardID)
	if err != nil {
		return nil, err
	}
	now := s.now()
	st.trim(now)
	pos, err := startPosition(sh, in.ShardIteratorType, in.StartingSequenceNumber, in.Timestamp)
	if err != nil {
		return nil, err
	}
	it := iterator{Stream: st.arn, Shard: sh.id, Pos: pos, Created: now.UnixMilli()}
	return map[string]any{"ShardIterator": it.encode()}, nil
}

// startPosition is where an iterator of the given type starts reading.
func startPosition(sh *shard, kind, seq string, ts *float64) (int, error) {
	switch kind {
	case "TRIM_HORIZON":
		return sh.base, nil
	case "LATEST":
		return sh.end(), nil
	case "AT_SEQUENCE_NUMBER", "AFTER_SEQUENCE_NUMBER":
		return seqPosition(sh, kind, seq)
	case "AT_TIMESTAMP":
		if ts == nil {
			return 0, argument("The timestampInMillis parameter cannot be null for ShardIteratorType: AT_TIMESTAMP")
		}
		at := time.UnixMilli(int64(*ts * 1000))
		i := sort.Search(len(sh.records), func(i int) bool { return !sh.records[i].at.Before(at) })
		return sh.base + i, nil
	}
	return 0, validation("1 validation error detected: Value '%s' at 'shardIteratorType' failed to satisfy constraint: "+
		"Member must satisfy enum value set: [AFTER_SEQUENCE_NUMBER, AT_SEQUENCE_NUMBER, AT_TIMESTAMP, LATEST, TRIM_HORIZON]", kind)
}

func seqPosition(sh *shard, kind, seq string) (int, error) {
	n, ok := new(big.Int).SetString(seq, 10)
	if !ok || seq == "" || n.Sign() < 0 || len(n.String()) > seqDigits+2 {
		return 0, argument("StartingSequenceNumber %s used in GetShardIterator on shard %s is not valid.", seq, sh.id)
	}
	// Our sequence numbers are all the same width, so normalize the request's.
	want := strings.Repeat("0", seqDigits+2-len(n.String())) + n.String()
	i := sort.Search(len(sh.records), func(i int) bool { return sh.records[i].seq >= want })
	if kind == "AFTER_SEQUENCE_NUMBER" && i < len(sh.records) && sh.records[i].seq == want {
		i++
	}
	if want < sh.startSeq {
		return 0, argument("StartingSequenceNumber %s used in GetShardIterator on shard %s in stream %s is invalid "+
			"because it did not come from this stream.", seq, sh.id, "this stream")
	}
	return sh.base + i, nil
}

func (s *Service) getRecords(_ *http.Request, body []byte) (any, error) {
	var in struct {
		ShardIterator string `json:"ShardIterator"`
		Limit         int    `json:"Limit"`
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	if in.Limit == 0 {
		in.Limit = maxGetRecords
	}
	if in.Limit < 1 || in.Limit > maxGetRecords {
		return nil, validation("1 validation error detected: Value '%d' at 'limit' failed to satisfy constraint: "+
			"Member must have value between 1 and %d", in.Limit, maxGetRecords)
	}
	it, err := decodeIterator(in.ShardIterator)
	if err != nil {
		return nil, err
	}
	now := s.now()
	if now.Sub(time.UnixMilli(it.Created)) > iteratorLifetime {
		return nil, awsproto.Errorf(
			http.StatusBadRequest,
			"ExpiredIteratorException",
			"Iterator expired. The iterator was created at time %s while right now it is %s which is further in the "+
				"future than the tolerated delay of %d milliseconds.",
			time.UnixMilli(it.Created).
				UTC().
				Format(time.RFC1123),
			now.UTC().Format(time.RFC1123),
			iteratorLifetime.Milliseconds(),
		)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	st, sh, err := s.iteratorShard(it)
	if err != nil {
		return nil, err
	}
	st.trim(now)
	return readRecords(sh, it, in.Limit, now), nil
}

func decodeIterator(token string) (iterator, error) {
	var it iterator
	raw, err := base64.StdEncoding.DecodeString(token)
	if err != nil || token == "" || json.Unmarshal(raw, &it) != nil || it.Stream == "" {
		return it, argument("Invalid ShardIterator.")
	}
	return it, nil
}

// iteratorShard finds an iterator's stream and shard. It is called with
// s.mu held.
func (s *Service) iteratorShard(it iterator) (*stream, *shard, error) {
	region, name, ok := parseARN(it.Stream)
	if !ok {
		return nil, nil, argument("Invalid ShardIterator.")
	}
	st, ok := s.streams[region+"/"+name]
	if !ok {
		return nil, nil, notFound(name)
	}
	sh, err := st.shardFor(it.Shard)
	if err != nil {
		return nil, nil, err
	}
	return st, sh, nil
}

// readRecords is GetRecords' result: up to limit records from the
// iterator's position, and the iterator for the position after them.
func readRecords(sh *shard, it iterator, limit int, now time.Time) map[string]any {
	from := max(it.Pos, sh.base) - sh.base
	from = min(from, len(sh.records))
	to := min(from+limit, len(sh.records))
	out := make([]map[string]any, 0, to-from)
	for _, rec := range sh.records[from:to] {
		out = append(out, map[string]any{
			"Data":                        rec.data,
			"PartitionKey":                rec.key,
			keySeq:                        rec.seq,
			"ApproximateArrivalTimestamp": epoch(rec.at),
		})
	}
	behind := int64(0)
	if to < len(sh.records) {
		behind = now.Sub(sh.records[to].at).Milliseconds()
	}
	next := iterator{Stream: it.Stream, Shard: it.Shard, Pos: sh.base + to, Created: now.UnixMilli()}
	return map[string]any{"Records": out, "NextShardIterator": next.encode(), "MillisBehindLatest": behind}
}

type listShardsInput struct {
	ref
	ShardFilter *struct {
		Type    string `json:"Type"`
		ShardID string `json:"ShardId"`
	} `json:"ShardFilter"`
	NextToken             string `json:"NextToken"`
	ExclusiveStartShardID string `json:"ExclusiveStartShardId"`
	MaxResults            int    `json:"MaxResults"`
}

// position is the stream a ListShards call reads and the shard it starts
// after (or at, when at is set), from its token or its filter.
func (in listShardsInput) position() (target ref, after string, at bool, err error) {
	if in.NextToken != "" {
		if in.StreamName != "" || in.StreamARN != "" {
			return ref{}, "", false, argument("NextToken and StreamName cannot be provided together.")
		}
		var t shardToken
		if err := decodeJSONToken(in.NextToken, &t); err != nil {
			return ref{}, "", false, err
		}
		return ref{StreamARN: t.Stream}, t.After, false, nil
	}
	if f := in.ShardFilter; f != nil && (f.Type == "AFTER_SHARD_ID" || f.Type == "AT_SHARD_ID") {
		return in.ref, f.ShardID, f.Type == "AT_SHARD_ID", nil
	}
	return in.ref, in.ExclusiveStartShardID, false, nil
}

func (s *Service) listShards(r *http.Request, body []byte) (any, error) {
	var in listShardsInput
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	target, after, at, err := in.position()
	if err != nil {
		return nil, err
	}
	if in.MaxResults <= 0 || in.MaxResults > 10000 {
		in.MaxResults = 1000
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := s.streamFor(r, target)
	if err != nil {
		return nil, err
	}
	start := 0
	if after != "" {
		start = st.shardIndex(after) + 1
		if at {
			start--
		}
	}
	start = max(start, 0)
	end := min(start+in.MaxResults, len(st.shards))
	shards := make([]map[string]any, 0, end-start)
	for _, sh := range st.shards[start:end] {
		shards = append(shards, sh.describe())
	}
	out := map[string]any{"Shards": shards}
	if end < len(st.shards) {
		out["NextToken"] = encodeJSONToken(shardToken{Stream: st.arn, After: st.shards[end-1].id})
	}
	return out, nil
}

type shardToken struct {
	Stream string `json:"s"`
	After  string `json:"a"`
}

func encodeJSONToken(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	return base64.StdEncoding.EncodeToString(b)
}

func decodeJSONToken(token string, v any) error {
	raw, err := base64.StdEncoding.DecodeString(token)
	if err != nil || json.Unmarshal(raw, v) != nil {
		return argument("NextToken is not valid.")
	}
	return nil
}

func encodeToken(after string) string { return base64.StdEncoding.EncodeToString([]byte(after)) }

func decodeToken(token string) (string, error) {
	raw, err := base64.StdEncoding.DecodeString(token)
	if err != nil {
		return "", argument("NextToken is not valid.")
	}
	return string(raw), nil
}
