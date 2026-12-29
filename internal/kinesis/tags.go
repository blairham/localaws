// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package kinesis

import (
	"net/http"
	"sort"

	"github.com/localcloud-io/localcloud-aws/internal/awsproto"
)

// tagStream sets tags on a stream. It is called with s.mu held.
func tagStream(st *stream, tags map[string]string) error {
	added := 0
	for k := range tags {
		if _, ok := st.tags[k]; !ok {
			added++
		}
	}
	if len(st.tags)+added > maxTags {
		return awsproto.Errorf(http.StatusBadRequest, codeLimit,
			"Failed to add tags to stream %s under account %s because a given stream cannot have more than %d tags.",
			st.name, awsproto.AccountID, maxTags)
	}
	for k, v := range tags {
		st.tags[k] = v
	}
	return nil
}

func sortedTags(st *stream) []map[string]string {
	keys := make([]string, 0, len(st.tags))
	for k := range st.tags {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]map[string]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, map[string]string{"Key": k, "Value": st.tags[k]})
	}
	return out
}

func (s *Service) addTags(r *http.Request, body []byte) (any, error) {
	var in struct {
		Tags map[string]string `json:"Tags"`
		ref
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
	return nil, tagStream(st, in.Tags)
}

func (s *Service) removeTags(r *http.Request, body []byte) (any, error) {
	var in struct {
		ref
		TagKeys []string `json:"TagKeys"`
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
	for _, k := range in.TagKeys {
		delete(st.tags, k)
	}
	return struct{}{}, nil
}

func (s *Service) listTagsForStream(r *http.Request, body []byte) (any, error) {
	var in struct {
		ref
		ExclusiveStartTagKey string `json:"ExclusiveStartTagKey"`
		Limit                int    `json:"Limit"`
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	if in.Limit <= 0 || in.Limit > maxTags {
		in.Limit = maxTags
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := s.streamFor(r, in.ref)
	if err != nil {
		return nil, err
	}
	all := sortedTags(st)
	start := 0
	if in.ExclusiveStartTagKey != "" {
		start = sort.Search(len(all), func(i int) bool { return all[i]["Key"] > in.ExclusiveStartTagKey })
	}
	end := min(start+in.Limit, len(all))
	return map[string]any{"Tags": all[start:end], "HasMoreTags": end < len(all)}, nil
}

func (s *Service) tagResource(r *http.Request, body []byte) (any, error) {
	var in struct {
		Tags        map[string]string `json:"Tags"`
		ResourceARN string            `json:"ResourceARN"`
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := s.streamFor(r, ref{StreamARN: in.ResourceARN})
	if err != nil {
		return nil, err
	}
	return nil, tagStream(st, in.Tags)
}

func (s *Service) untagResource(r *http.Request, body []byte) (any, error) {
	var in struct {
		ResourceARN string   `json:"ResourceARN"`
		TagKeys     []string `json:"TagKeys"`
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := s.streamFor(r, ref{StreamARN: in.ResourceARN})
	if err != nil {
		return nil, err
	}
	for _, k := range in.TagKeys {
		delete(st.tags, k)
	}
	return struct{}{}, nil
}

func (s *Service) listTagsForResource(r *http.Request, body []byte) (any, error) {
	var in struct {
		ResourceARN string `json:"ResourceARN"`
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := s.streamFor(r, ref{StreamARN: in.ResourceARN})
	if err != nil {
		return nil, err
	}
	return map[string]any{"Tags": sortedTags(st)}, nil
}
