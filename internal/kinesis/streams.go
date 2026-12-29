// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package kinesis

import (
	"net/http"
	"slices"

	"github.com/localcloud-io/localcloud-aws/internal/awsproto"
)

type modeDetails struct {
	StreamMode string `json:"StreamMode"`
}

func (s *Service) createStream(r *http.Request, body []byte) (any, error) {
	var in struct {
		StreamModeDetails *modeDetails      `json:"StreamModeDetails"`
		Tags              map[string]string `json:"Tags"`
		ShardCount        *int              `json:"ShardCount"`
		StreamName        string            `json:"StreamName"`
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	if !streamName.MatchString(in.StreamName) {
		return nil, validation("1 validation error detected: Value '%s' at 'streamName' failed to satisfy constraint: "+
			"Member must satisfy regular expression pattern: [a-zA-Z0-9_.-]+", in.StreamName)
	}
	mode, count, err := shardPlan(in.StreamModeDetails, in.ShardCount)
	if err != nil {
		return nil, err
	}
	if len(in.Tags) > maxTags {
		return nil, argument("A stream can have at most %d tags.", maxTags)
	}
	region := awsproto.Region(r)
	s.mu.Lock()
	defer s.mu.Unlock()
	key := region + "/" + in.StreamName
	if _, ok := s.streams[key]; ok {
		return nil, awsproto.Errorf(http.StatusBadRequest, codeInUse,
			"Stream %s under account %s already exists.", in.StreamName, awsproto.AccountID)
	}
	st := &stream{
		created:    s.now(),
		tags:       map[string]string{},
		name:       in.StreamName,
		arn:        awsproto.ARN("kinesis", region, "stream/"+in.StreamName),
		region:     region,
		mode:       mode,
		encryption: encryptionNone,
		retention:  minRetention,
	}
	for k, v := range in.Tags {
		st.tags[k] = v
	}
	st.shards = newShards(count, st.nextSeq())
	s.streams[key] = st
	return struct{}{}, nil
}

// shardPlan is a new stream's mode and shard count: ON_DEMAND streams start
// with four shards; PROVISIONED ones need a count.
func shardPlan(details *modeDetails, count *int) (string, int, error) {
	mode := modeProvisioned
	if details != nil && details.StreamMode != "" {
		mode = details.StreamMode
	}
	switch mode {
	case modeOnDemand:
		if count != nil {
			return "", 0, argument("ShardCount is not supported for an ON_DEMAND stream.")
		}
		return mode, onDemandShards, nil
	case modeProvisioned:
	default:
		return "", 0, validation("1 validation error detected: Value '%s' at 'streamModeDetails.streamMode' "+
			"failed to satisfy constraint: Member must satisfy enum value set: [PROVISIONED, ON_DEMAND]", mode)
	}
	if count == nil || *count < 1 {
		return "", 0, argument("ShardCount must be at least 1 for a PROVISIONED stream.")
	}
	if *count > maxShards {
		return "", 0, awsproto.Errorf(http.StatusBadRequest, codeLimit,
			"This request would exceed the shard limit for the account %s in %s. Current shard count: 0. Limit: %d.",
			awsproto.AccountID, "this region", maxShards)
	}
	return mode, *count, nil
}

func (s *Service) deleteStream(r *http.Request, body []byte) (any, error) {
	var in ref
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := s.streamFor(r, in)
	if err != nil {
		return nil, err
	}
	delete(s.streams, st.region+"/"+st.name)
	return struct{}{}, nil
}

func (s *Service) describeStream(r *http.Request, body []byte) (any, error) {
	var in struct {
		ref
		ExclusiveStartShardID string `json:"ExclusiveStartShardId"`
		Limit                 int    `json:"Limit"`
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
	if in.Limit <= 0 || in.Limit > 10000 {
		in.Limit = 100
	}
	start := 0
	if in.ExclusiveStartShardID != "" {
		start = st.shardIndex(in.ExclusiveStartShardID) + 1
	}
	end := min(start+in.Limit, len(st.shards))
	shards := make([]map[string]any, 0, end-start)
	for _, sh := range st.shards[start:end] {
		shards = append(shards, sh.describe())
	}
	desc := st.summary()
	delete(desc, "OpenShardCount")
	delete(desc, "ConsumerCount")
	desc["Shards"] = shards
	desc["HasMoreShards"] = end < len(st.shards)
	return map[string]any{"StreamDescription": desc}, nil
}

func (s *Service) describeStreamSummary(r *http.Request, body []byte) (any, error) {
	var in ref
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := s.streamFor(r, in)
	if err != nil {
		return nil, err
	}
	return map[string]any{"StreamDescriptionSummary": st.summary()}, nil
}

// summary is the stream's DescribeStreamSummary shape.
func (st *stream) summary() map[string]any {
	out := map[string]any{
		keyStreamName:             st.name,
		keyStreamARN:              st.arn,
		"StreamStatus":            statusActive,
		"StreamModeDetails":       modeDetails{StreamMode: st.mode},
		"RetentionPeriodHours":    st.retention,
		"StreamCreationTimestamp": epoch(st.created),
		"EnhancedMonitoring":      []map[string]any{{"ShardLevelMetrics": st.metricList()}},
		keyEncryption:             st.encryption,
		"OpenShardCount":          len(st.shards),
		"ConsumerCount":           0,
	}
	if st.keyID != "" {
		out["KeyId"] = st.keyID
	}
	return out
}

func (st *stream) metricList() []string {
	if st.metrics == nil {
		return []string{}
	}
	return st.metrics
}

func (s *Service) listStreams(r *http.Request, body []byte) (any, error) {
	var in struct {
		ExclusiveStartStreamName string `json:"ExclusiveStartStreamName"`
		NextToken                string `json:"NextToken"`
		Limit                    int    `json:"Limit"`
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	if in.Limit <= 0 || in.Limit > 10000 {
		in.Limit = 100
	}
	region := awsproto.Region(r)
	s.mu.Lock()
	defer s.mu.Unlock()
	names := s.sortedNames(region)
	after := in.ExclusiveStartStreamName
	if in.NextToken != "" {
		t, err := decodeToken(in.NextToken)
		if err != nil {
			return nil, err
		}
		after = t
	}
	start := 0
	if after != "" {
		start = len(names)
		if i := slices.IndexFunc(names, func(n string) bool { return n > after }); i >= 0 {
			start = i
		}
	}
	end := min(start+in.Limit, len(names))
	page := names[start:end]
	summaries := make([]map[string]any, 0, len(page))
	for _, n := range page {
		st := s.streams[region+"/"+n]
		summaries = append(summaries, map[string]any{
			keyStreamName:             st.name,
			keyStreamARN:              st.arn,
			"StreamStatus":            statusActive,
			"StreamModeDetails":       modeDetails{StreamMode: st.mode},
			"StreamCreationTimestamp": epoch(st.created),
		})
	}
	out := map[string]any{"StreamNames": page, "StreamSummaries": summaries, "HasMoreStreams": end < len(names)}
	if end < len(names) {
		out["NextToken"] = encodeToken(page[len(page)-1])
	}
	return out, nil
}

func (s *Service) describeLimits(r *http.Request, _ []byte) (any, error) {
	region := awsproto.Region(r)
	s.mu.Lock()
	defer s.mu.Unlock()
	shards, onDemand := 0, 0
	for _, st := range s.streams {
		if st.region != region {
			continue
		}
		shards += len(st.shards)
		if st.mode == modeOnDemand {
			onDemand++
		}
	}
	return map[string]any{
		"ShardLimit":               maxShards,
		"OpenShardCount":           shards,
		"OnDemandStreamCount":      onDemand,
		"OnDemandStreamCountLimit": 50,
	}, nil
}

func (s *Service) increaseRetention(r *http.Request, body []byte) (any, error) {
	return s.setRetention(r, body, true)
}

func (s *Service) decreaseRetention(r *http.Request, body []byte) (any, error) {
	return s.setRetention(r, body, false)
}

func (s *Service) setRetention(r *http.Request, body []byte, increase bool) (any, error) {
	var in struct {
		ref
		RetentionPeriodHours int `json:"RetentionPeriodHours"`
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
	h := in.RetentionPeriodHours
	switch {
	case h < minRetention || h > maxRetention:
		return nil, argument("Minimum allowed retention period is %d hours. Maximum allowed retention period is %d hours. "+
			"Requested retention period (%d hours) is outside these bounds.", minRetention, maxRetention, h)
	case increase && h < st.retention:
		return nil, argument("Requested retention period (%d hours) for stream %s can not be shorter than existing "+
			"retention period (%d hours). Use DecreaseRetentionPeriod API.", h, st.name, st.retention)
	case !increase && h > st.retention:
		return nil, argument("Requested retention period (%d hours) for stream %s can not be longer than existing "+
			"retention period (%d hours). Use IncreaseRetentionPeriod API.", h, st.name, st.retention)
	}
	st.retention = h
	return struct{}{}, nil
}

func (s *Service) updateStreamMode(r *http.Request, body []byte) (any, error) {
	var in struct {
		StreamModeDetails *modeDetails `json:"StreamModeDetails"`
		StreamARN         string       `json:"StreamARN"`
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	if in.StreamModeDetails == nil ||
		(in.StreamModeDetails.StreamMode != modeOnDemand && in.StreamModeDetails.StreamMode != modeProvisioned) {
		return nil, validation("StreamModeDetails.StreamMode must be PROVISIONED or ON_DEMAND.")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := s.streamFor(r, ref{StreamARN: in.StreamARN})
	if err != nil {
		return nil, err
	}
	st.mode = in.StreamModeDetails.StreamMode
	return struct{}{}, nil
}

func (s *Service) startEncryption(r *http.Request, body []byte) (any, error) {
	return s.setEncryption(r, body, true)
}

func (s *Service) stopEncryption(r *http.Request, body []byte) (any, error) {
	return s.setEncryption(r, body, false)
}

func (s *Service) setEncryption(r *http.Request, body []byte, on bool) (any, error) {
	var in struct {
		ref
		EncryptionType string `json:"EncryptionType"`
		KeyID          string `json:"KeyId"`
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	if in.EncryptionType != encryptionKMS {
		return nil, validation("1 validation error detected: Value '%s' at 'encryptionType' failed to satisfy "+
			"constraint: Member must satisfy enum value set: [KMS]", in.EncryptionType)
	}
	if in.KeyID == "" {
		return nil, validation("KeyId must be specified.")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := s.streamFor(r, in.ref)
	if err != nil {
		return nil, err
	}
	if on {
		st.encryption, st.keyID = encryptionKMS, in.KeyID
	} else {
		st.encryption, st.keyID = encryptionNone, ""
	}
	return struct{}{}, nil
}

// shardMetrics are the shard-level metrics enhanced monitoring can enable.
var shardMetrics = []string{
	"IncomingBytes", "IncomingRecords", "OutgoingBytes", "OutgoingRecords",
	"WriteProvisionedThroughputExceeded", "ReadProvisionedThroughputExceeded",
	"IteratorAgeMilliseconds",
}

func (s *Service) enableMonitoring(r *http.Request, body []byte) (any, error) {
	return s.setMonitoring(r, body, true)
}

func (s *Service) disableMonitoring(r *http.Request, body []byte) (any, error) {
	return s.setMonitoring(r, body, false)
}

func (s *Service) setMonitoring(r *http.Request, body []byte, enable bool) (any, error) {
	var in struct {
		ref
		ShardLevelMetrics []string `json:"ShardLevelMetrics"`
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	want := map[string]bool{}
	for _, m := range in.ShardLevelMetrics {
		if m == "ALL" {
			for _, a := range shardMetrics {
				want[a] = true
			}
			continue
		}
		if !slices.Contains(shardMetrics, m) {
			return nil, validation(
				"1 validation error detected: Value '[%s]' at 'shardLevelMetrics' failed to satisfy constraint",
				m,
			)
		}
		want[m] = true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := s.streamFor(r, in.ref)
	if err != nil {
		return nil, err
	}
	current := slices.Clone(st.metricList())
	var next []string
	for _, m := range shardMetrics {
		on := slices.Contains(current, m)
		if (enable && (on || want[m])) || (!enable && on && !want[m]) {
			next = append(next, m)
		}
	}
	st.metrics = next
	return map[string]any{
		keyStreamName:              st.name,
		keyStreamARN:               st.arn,
		"CurrentShardLevelMetrics": current,
		"DesiredShardLevelMetrics": st.metricList(),
	}, nil
}
