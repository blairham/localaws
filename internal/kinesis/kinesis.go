// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package kinesis emulates Amazon Kinesis Data Streams over the AWS JSON
// 1.1 protocol: streams of provisioned or on-demand shards, each owning an
// equal slice of the 128-bit hash key space; PutRecord and PutRecords,
// which route a record by the MD5 of its partition key (or its explicit
// hash key); shard iterators of every type; GetRecords; retention, which
// drops records older than the stream's retention period; encryption
// settings; enhanced monitoring settings; and tags.
//
// A stream is ACTIVE as soon as it is created. Resharding
// (UpdateShardCount, SplitShard, MergeShards), enhanced fan-out consumers
// and SubscribeToShard are not served yet, nor is the CBOR encoding the
// AWS SDK for Java uses by default (set aws.cborEnabled=false there).
package kinesis

import (
	"net/http"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/localcloud-io/localcloud-aws/internal/awsproto"
)

const (
	statusActive     = "ACTIVE"
	modeProvisioned  = "PROVISIONED"
	modeOnDemand     = "ON_DEMAND"
	encryptionNone   = "NONE"
	encryptionKMS    = "KMS"
	onDemandShards   = 4
	maxShards        = 500
	minRetention     = 24
	maxRetention     = 8760
	maxTags          = 50
	codeArgument     = "InvalidArgumentException"
	codeMissing      = "ResourceNotFoundException"
	codeInUse        = "ResourceInUseException"
	codeLimit        = "LimitExceededException"
	codeValidation   = "ValidationException"
	iteratorLifetime = 5 * time.Minute
	keyShardID       = "ShardId"
	keyEncryption    = "EncryptionType"
	keyStreamName    = "StreamName"
	keyStreamARN     = "StreamARN"
	keySeq           = "SequenceNumber"
)

var streamName = regexp.MustCompile(`^[a-zA-Z0-9_.-]{1,128}$`)

// Service is the Kinesis Data Streams emulator.
type Service struct {
	awsproto.JSONService
	streams map[string]*stream // by region + "/" + name
	now     func() time.Time
	mu      sync.Mutex
}

type stream struct {
	created    time.Time
	tags       map[string]string
	name       string
	arn        string
	region     string
	mode       string
	encryption string
	keyID      string
	shards     []*shard
	metrics    []string
	retention  int
	seq        uint64
}

// New returns an empty Kinesis service.
func New() *Service {
	s := &Service{streams: map[string]*stream{}, now: time.Now}
	s.Ops = map[string]awsproto.JSONOp{
		"CreateStream":                  s.createStream,
		"DeleteStream":                  s.deleteStream,
		"DescribeStream":                s.describeStream,
		"DescribeStreamSummary":         s.describeStreamSummary,
		"ListStreams":                   s.listStreams,
		"ListShards":                    s.listShards,
		"DescribeLimits":                s.describeLimits,
		"IncreaseStreamRetentionPeriod": s.increaseRetention,
		"DecreaseStreamRetentionPeriod": s.decreaseRetention,
		"UpdateStreamMode":              s.updateStreamMode,
		"StartStreamEncryption":         s.startEncryption,
		"StopStreamEncryption":          s.stopEncryption,
		"EnableEnhancedMonitoring":      s.enableMonitoring,
		"DisableEnhancedMonitoring":     s.disableMonitoring,
		"PutRecord":                     s.putRecord,
		"PutRecords":                    s.putRecords,
		"GetShardIterator":              s.getShardIterator,
		"GetRecords":                    s.getRecords,
		"AddTagsToStream":               s.addTags,
		"RemoveTagsFromStream":          s.removeTags,
		"ListTagsForStream":             s.listTagsForStream,
		"TagResource":                   s.tagResource,
		"UntagResource":                 s.untagResource,
		"ListTagsForResource":           s.listTagsForResource,
	}
	return s
}

func argument(format string, args ...any) error {
	return awsproto.Errorf(http.StatusBadRequest, codeArgument, format, args...)
}

func validation(format string, args ...any) error {
	return awsproto.Errorf(http.StatusBadRequest, codeValidation, format, args...)
}

func notFound(name string) error {
	return awsproto.Errorf(
		http.StatusBadRequest,
		codeMissing,
		"Stream %s under account %s not found.",
		name,
		awsproto.AccountID,
	)
}

func epoch(t time.Time) float64 { return float64(t.UnixMilli()) / 1000 }

// ref names a stream by its name or its ARN, as most operations accept.
type ref struct {
	StreamName string `json:"StreamName"`
	StreamARN  string `json:"StreamARN"`
}

// streamFor finds the stream a request names. It is called with s.mu held.
func (s *Service) streamFor(r *http.Request, in ref) (*stream, error) {
	region, name := awsproto.Region(r), in.StreamName
	if in.StreamARN != "" {
		reg, n, ok := parseARN(in.StreamARN)
		if !ok {
			return nil, argument("StreamARN %s is not valid.", in.StreamARN)
		}
		if name != "" && name != n {
			return nil, argument("StreamName %s does not match StreamARN %s.", name, in.StreamARN)
		}
		region, name = reg, n
	}
	if name == "" {
		return nil, validation("Either StreamName or StreamARN should be provided.")
	}
	st, ok := s.streams[region+"/"+name]
	if !ok {
		return nil, notFound(name)
	}
	return st, nil
}

// parseARN splits arn:aws:kinesis:<region>:<account>:stream/<name>.
func parseARN(arn string) (region, name string, ok bool) {
	parts := strings.SplitN(arn, ":", 6)
	if len(parts) != 6 || parts[0] != "arn" || parts[2] != "kinesis" {
		return "", "", false
	}
	n, found := strings.CutPrefix(parts[5], "stream/")
	if !found || n == "" {
		return "", "", false
	}
	return parts[3], n, true
}

// sortedNames is the names of the streams in a region, in order.
func (s *Service) sortedNames(region string) []string {
	var names []string
	for _, st := range s.streams {
		if st.region == region {
			names = append(names, st.name)
		}
	}
	sort.Strings(names)
	return names
}
