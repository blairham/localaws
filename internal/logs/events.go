// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package logs

import (
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/localcloud-io/localcloud-aws/internal/awsproto"
)

const (
	maxBatch      = 10000
	maxBatchBytes = 1 << 20
	eventOverhead = 26 // bytes PutLogEvents counts per event on top of its message
	maxBatchSpan  = 24 * time.Hour
	maxAge        = 14 * 24 * time.Hour
	maxFuture     = 2 * time.Hour
	maxEvents     = 10000
	digits        = "0123456789"
	eventIDLen    = 56
)

func sequenceToken(seq int) string { return fmt.Sprintf("%056d", seq) }

func (s *Service) eventOps(ops map[string]awsproto.JSONOp) {
	ops["PutLogEvents"] = s.putLogEvents
	ops["GetLogEvents"] = s.getLogEvents
	ops["FilterLogEvents"] = s.filterLogEvents
}

type inputEvent struct {
	Message   string
	Timestamp int64
}

func (s *Service) putLogEvents(r *http.Request, body []byte) (any, error) {
	var in struct {
		LogGroupName, LogStreamName string
		LogEvents                   []inputEvent
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	g, st, err := s.stream(r, in.LogGroupName, in.LogStreamName)
	if err != nil {
		return nil, err
	}
	if err := checkBatch(in.LogEvents); err != nil {
		return nil, err
	}
	batch := append([]inputEvent(nil), in.LogEvents...)
	sort.SliceStable(batch, func(i, j int) bool { return batch[i].Timestamp < batch[j].Timestamp })

	// Events too old (past 14 days, or past the group's retention) or too
	// far in the future are refused by index, as CloudWatch Logs does, and
	// the rest are kept.
	now := time.Now()
	oldest := now.Add(-maxAge)
	if g.retention > 0 {
		oldest = later(oldest, now.AddDate(0, 0, -g.retention))
	}
	tooOld, tooNew := 0, len(batch)
	for tooOld < len(batch) && batch[tooOld].Timestamp < oldest.UnixMilli() {
		tooOld++
	}
	for tooNew > tooOld && batch[tooNew-1].Timestamp > now.Add(maxFuture).UnixMilli() {
		tooNew--
	}
	ingestion := millis(now)
	for _, e := range batch[tooOld:tooNew] {
		st.events = append(st.events, event{
			timestamp: e.Timestamp, ingestion: ingestion, message: e.Message,
			id: awsproto.RandomString(eventIDLen, digits),
		})
	}
	sort.SliceStable(st.events, func(i, j int) bool { return st.events[i].timestamp < st.events[j].timestamp })
	st.lastIngestion = ingestion
	st.seq++

	out := map[string]any{"nextSequenceToken": sequenceToken(st.seq)}
	rejected := map[string]any{}
	if tooOld > 0 {
		rejected["tooOldLogEventEndIndex"] = tooOld
	}
	if tooNew < len(batch) {
		rejected["tooNewLogEventStartIndex"] = tooNew
	}
	if len(rejected) > 0 {
		out["rejectedLogEventsInfo"] = rejected
	}
	return out, nil
}

func later(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

func checkBatch(events []inputEvent) error {
	if len(events) == 0 || len(events) > maxBatch {
		return invalid("logEvents must hold between 1 and %d events, not %d", maxBatch, len(events))
	}
	size := 0
	lo, hi := events[0].Timestamp, events[0].Timestamp
	for i, e := range events {
		if e.Message == "" {
			return invalid("logEvents[%d].message must not be empty", i)
		}
		size += len(e.Message) + eventOverhead
		lo, hi = min(lo, e.Timestamp), max(hi, e.Timestamp)
	}
	if size > maxBatchBytes {
		return invalid("The batch of log events is %d bytes; the most is %d", size, maxBatchBytes)
	}
	if time.Duration(hi-lo)*time.Millisecond > maxBatchSpan {
		return invalid("The log events in a batch must not span more than 24 hours.")
	}
	return nil
}

// window keeps the events in [start, end): a zero bound is open.
func window(events []event, start, end int64) []event {
	var out []event
	for _, e := range events {
		if (start == 0 || e.timestamp >= start) && (end == 0 || e.timestamp < end) {
			out = append(out, e)
		}
	}
	return out
}

func checkLimit(limit int) (int, error) {
	if limit == 0 {
		return maxEvents, nil
	}
	if limit < 1 || limit > maxEvents {
		return 0, invalid("limit must be between 1 and %d, not %d", maxEvents, limit)
	}
	return limit, nil
}

// getLogEvents reads a stream. Its tokens are "f/N" (read forward from
// position N) and "b/N" (read backward, ending before position N); at the
// end of the stream the forward token it returns is the one it was given,
// which is how the SDK's paginator knows to stop.
func (s *Service) getLogEvents(r *http.Request, body []byte) (any, error) {
	var in struct {
		LogGroupName       string
		LogGroupIdentifier string
		LogStreamName      string
		NextToken          string
		StartTime          int64
		EndTime            int64
		Limit              int
		StartFromHead      bool
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	_, st, err := s.stream(r, firstOf(in.LogGroupIdentifier, in.LogGroupName), in.LogStreamName)
	if err != nil {
		return nil, err
	}
	limit, err := checkLimit(in.Limit)
	if err != nil {
		return nil, err
	}
	events := window(st.events, in.StartTime, in.EndTime)
	from, to, err := span(in.NextToken, in.StartFromHead, limit, len(events))
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, to-from)
	for _, e := range events[from:to] {
		out = append(out, map[string]any{"timestamp": e.timestamp, "message": e.message, "ingestionTime": e.ingestion})
	}
	return map[string]any{
		"events":            out,
		"nextForwardToken":  "f/" + strconv.Itoa(to),
		"nextBackwardToken": "b/" + strconv.Itoa(from),
	}, nil
}

// span is the slice [from, to) of n events that a GetLogEvents token asks
// for.
func span(token string, fromHead bool, limit, n int) (int, int, error) {
	if token == "" {
		if fromHead {
			return 0, min(limit, n), nil
		}
		return max(n-limit, 0), n, nil
	}
	dir, pos, ok := strings.Cut(token, "/")
	at, err := strconv.Atoi(pos)
	if !ok || err != nil || at < 0 || (dir != "f" && dir != "b") {
		return 0, 0, invalid("The specified nextToken is invalid.")
	}
	at = min(at, n)
	if dir == "f" {
		return at, min(at+limit, n), nil
	}
	return max(at-limit, 0), at, nil
}

type filteredEvent struct {
	stream string
	event
}

func (s *Service) filterLogEvents(r *http.Request, body []byte) (any, error) {
	var in struct {
		LogGroupName        string
		LogGroupIdentifier  string
		LogStreamNamePrefix string
		FilterPattern       string
		NextToken           string
		LogStreamNames      []string
		StartTime           int64
		EndTime             int64
		Limit               int
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	g, err := s.group(r, firstOf(in.LogGroupIdentifier, in.LogGroupName))
	if err != nil {
		return nil, err
	}
	if len(in.LogStreamNames) > 0 && in.LogStreamNamePrefix != "" {
		return nil, invalid("logStreamNames and logStreamNamePrefix are mutually exclusive.")
	}
	limit, err := checkLimit(in.Limit)
	if err != nil {
		return nil, err
	}
	match, err := compile(in.FilterPattern)
	if err != nil {
		return nil, err
	}
	matched := g.matching(in.LogStreamNames, in.LogStreamNamePrefix, in.StartTime, in.EndTime, match)
	from := 0
	if in.NextToken != "" {
		from, err = strconv.Atoi(strings.TrimPrefix(in.NextToken, "n/"))
		if err != nil || from < 0 || from > len(matched) {
			return nil, invalid("The specified nextToken is invalid.")
		}
	}
	to := min(from+limit, len(matched))
	out := make([]map[string]any, 0, to-from)
	for _, e := range matched[from:to] {
		out = append(out, map[string]any{
			"logStreamName": e.stream, "timestamp": e.timestamp, "message": e.message,
			"ingestionTime": e.ingestion, "eventId": e.id,
		})
	}
	resp := map[string]any{"events": out}
	if to < len(matched) {
		resp[fieldNextToken] = "n/" + strconv.Itoa(to)
	}
	return resp, nil
}

// matching gathers the events of the chosen streams that fall in the time
// window and match, interleaved by timestamp.
func (g *group) matching(names []string, prefix string, start, end int64, match matcher) []filteredEvent {
	var out []filteredEvent
	for _, st := range g.streams {
		if len(names) > 0 && !slices.Contains(names, st.name) || !strings.HasPrefix(st.name, prefix) {
			continue
		}
		for _, e := range window(st.events, start, end) {
			if match(e.message) {
				out = append(out, filteredEvent{event: e, stream: st.name})
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].timestamp != out[j].timestamp {
			return out[i].timestamp < out[j].timestamp
		}
		return out[i].stream < out[j].stream
	})
	return out
}
