// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package logs emulates Amazon CloudWatch Logs: log groups and streams,
// PutLogEvents, GetLogEvents with the forward and backward tokens the SDK's
// paginator follows, FilterLogEvents with filter patterns (terms, phrases,
// ?-alternatives, exclusions, %regex% and JSON comparisons), retention,
// tags, and metric and subscription filters, which are stored but drive
// nothing.
package logs

import (
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/localcloud-io/localcloud-aws/internal/awsproto"
)

const fieldNextToken = "nextToken"

const (
	maxDescribe     = 50
	maxNameLen      = 512
	defaultClass    = "STANDARD"
	maxSubscription = 2
)

// retentionDays are the values PutRetentionPolicy accepts.
var retentionDays = []int{
	1, 3, 5, 7, 14, 30, 60, 90, 120, 150, 180, 365, 400, 545, 731, 1096, 1827, 2192, 2557, 2922, 3288, 3653,
}

var groupName = regexp.MustCompile(`^[.\-_/#A-Za-z0-9]+$`)

// Service is the CloudWatch Logs emulator.
type Service struct {
	awsproto.JSONService
	groups map[string]*group
	mu     sync.Mutex
}

type group struct {
	created       time.Time
	tags          map[string]string
	streams       map[string]*stream
	metricFilters map[string]*metricFilter
	subscriptions map[string]*subscription
	name          string
	region        string
	kmsKeyID      string
	class         string
	retention     int
}

type stream struct {
	name          string
	created       time.Time
	events        []event // ordered by timestamp, then arrival
	lastIngestion int64
	seq           int
}

type event struct {
	message   string
	id        string
	timestamp int64
	ingestion int64
}

// New returns a CloudWatch Logs emulator.
func New() *Service {
	s := &Service{groups: map[string]*group{}}
	ops := map[string]awsproto.JSONOp{
		"CreateLogGroup":        s.createLogGroup,
		"DeleteLogGroup":        s.deleteLogGroup,
		"DescribeLogGroups":     s.describeLogGroups,
		"PutRetentionPolicy":    s.putRetentionPolicy,
		"DeleteRetentionPolicy": s.deleteRetentionPolicy,
		"AssociateKmsKey":       s.associateKmsKey,
		"DisassociateKmsKey":    s.disassociateKmsKey,
		"CreateLogStream":       s.createLogStream,
		"DeleteLogStream":       s.deleteLogStream,
		"DescribeLogStreams":    s.describeLogStreams,
		"TagResource":           s.tagResource,
		"UntagResource":         s.untagResource,
		"ListTagsForResource":   s.listTagsForResource,
		"TagLogGroup":           s.tagLogGroup,
		"UntagLogGroup":         s.untagLogGroup,
		"ListTagsLogGroup":      s.listTagsLogGroup,
	}
	s.eventOps(ops)
	s.filterOps(ops)
	for name, op := range ops {
		ops[name] = s.locked(op)
	}
	s.JSONService = awsproto.JSONService{Ops: ops}
	return s
}

func (s *Service) locked(op awsproto.JSONOp) awsproto.JSONOp {
	return func(r *http.Request, body []byte) (any, error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		return op(r, body)
	}
}

// none is the result of an operation whose response has no members.
var none any

func millis(t time.Time) int64 { return t.UnixMilli() }

func invalid(format string, args ...any) error {
	return awsproto.Errorf(http.StatusBadRequest, "InvalidParameterException", format, args...)
}

func notFound(format string, args ...any) error {
	return awsproto.Errorf(http.StatusBadRequest, "ResourceNotFoundException", format, args...)
}

func exists(format string, args ...any) error {
	return awsproto.Errorf(http.StatusBadRequest, "ResourceAlreadyExistsException", format, args...)
}

func (g *group) arn() string {
	return awsproto.ARN("logs", g.region, "log-group:"+g.name)
}

func (g *group) storedBytes() int64 {
	var n int64
	for _, st := range g.streams {
		n += st.storedBytes()
	}
	return n
}

func (st *stream) storedBytes() int64 {
	var n int64
	for _, e := range st.events {
		n += int64(len(e.message))
	}
	return n
}

// groupNameOf takes a log group name or ARN (with or without a trailing
// ":*") and returns the name.
func groupNameOf(identifier string) string {
	if !strings.HasPrefix(identifier, "arn:") {
		return identifier
	}
	_, name, ok := strings.Cut(identifier, ":log-group:")
	if !ok {
		return identifier
	}
	return strings.TrimSuffix(name, ":*")
}

func (s *Service) group(r *http.Request, name string) (*group, error) {
	if name == "" {
		return nil, invalid("logGroupName must not be empty")
	}
	g, ok := s.groups[awsproto.Region(r)+"/"+groupNameOf(name)]
	if !ok {
		return nil, notFound("The specified log group does not exist.")
	}
	return g, nil
}

func (s *Service) stream(r *http.Request, groupName, name string) (*group, *stream, error) {
	g, err := s.group(r, groupName)
	if err != nil {
		return nil, nil, err
	}
	st, ok := g.streams[name]
	if !ok {
		return nil, nil, notFound("The specified log stream does not exist.")
	}
	return g, st, nil
}

func checkGroupName(name string) error {
	if name == "" || len(name) > maxNameLen || !groupName.MatchString(name) {
		return invalid("Log group name %q must be 1 to %d characters of letters, digits, '_', '-', '/', '.' and '#'",
			name, maxNameLen)
	}
	return nil
}

func checkStreamName(name string) error {
	if name == "" || len(name) > maxNameLen || strings.ContainsAny(name, ":*") {
		return invalid("Log stream name %q must be 1 to %d characters and contain no ':' or '*'", name, maxNameLen)
	}
	return nil
}

// page returns the items from the one named by token on, at most limit of
// them, and the token of the next page. Tokens are item names.
func page[T any](items []T, nameOf func(T) string, token string, limit, maxLimit int) ([]T, string, error) {
	if limit == 0 {
		limit = maxLimit
	}
	if limit < 1 || limit > maxLimit {
		return nil, "", invalid("limit must be between 1 and %d, not %d", maxLimit, limit)
	}
	start := 0
	if token != "" {
		start = slices.IndexFunc(items, func(t T) bool { return nameOf(t) == token })
		if start < 0 {
			return nil, "", invalid("The specified nextToken is invalid.")
		}
	}
	end := min(start+limit, len(items))
	next := ""
	if end < len(items) {
		next = nameOf(items[end])
	}
	return items[start:end], next, nil
}

// ---- log groups ----

func (s *Service) createLogGroup(r *http.Request, body []byte) (any, error) {
	var in struct {
		LogGroupName  string
		KmsKeyID      string `json:"kmsKeyId"`
		Tags          map[string]string
		LogGroupClass string
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	if err := checkGroupName(in.LogGroupName); err != nil {
		return nil, err
	}
	key := awsproto.Region(r) + "/" + in.LogGroupName
	if _, ok := s.groups[key]; ok {
		return nil, exists("The specified log group already exists")
	}
	class := in.LogGroupClass
	switch class {
	case "":
		class = defaultClass
	case defaultClass, "INFREQUENT_ACCESS":
	default:
		return nil, invalid("logGroupClass must be STANDARD or INFREQUENT_ACCESS, not %s", class)
	}
	g := &group{
		name: in.LogGroupName, region: awsproto.Region(r), created: time.Now(), kmsKeyID: in.KmsKeyID,
		class: class, tags: map[string]string{}, streams: map[string]*stream{},
		metricFilters: map[string]*metricFilter{}, subscriptions: map[string]*subscription{},
	}
	for k, v := range in.Tags {
		g.tags[k] = v
	}
	s.groups[key] = g
	return none, nil
}

func (s *Service) deleteLogGroup(r *http.Request, body []byte) (any, error) {
	var in struct{ LogGroupName string }
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	g, err := s.group(r, in.LogGroupName)
	if err != nil {
		return nil, err
	}
	delete(s.groups, g.region+"/"+g.name)
	return none, nil
}

type groupOut struct {
	LogGroupName      string `json:"logGroupName"`
	Arn               string `json:"arn"`
	LogGroupArn       string `json:"logGroupArn"`
	KmsKeyID          string `json:"kmsKeyId,omitempty"`
	LogGroupClass     string `json:"logGroupClass"`
	CreationTime      int64  `json:"creationTime"`
	RetentionInDays   int    `json:"retentionInDays,omitempty"`
	MetricFilterCount int    `json:"metricFilterCount"`
	StoredBytes       int64  `json:"storedBytes"`
}

func (g *group) out() groupOut {
	return groupOut{
		LogGroupName: g.name, CreationTime: millis(g.created), RetentionInDays: g.retention,
		MetricFilterCount: len(g.metricFilters), Arn: g.arn() + ":*", LogGroupArn: g.arn(),
		StoredBytes: g.storedBytes(), KmsKeyID: g.kmsKeyID, LogGroupClass: g.class,
	}
}

func (s *Service) describeLogGroups(r *http.Request, body []byte) (any, error) {
	var in struct {
		LogGroupNamePrefix  string
		LogGroupNamePattern string
		LogGroupClass       string
		NextToken           string
		LogGroupIdentifiers []string
		Limit               int
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	if in.LogGroupNamePrefix != "" && in.LogGroupNamePattern != "" {
		return nil, invalid("LogGroupNamePrefix and LogGroupNamePattern are mutually exclusive.")
	}
	var names []string
	for _, id := range in.LogGroupIdentifiers {
		names = append(names, groupNameOf(id))
	}
	pattern := strings.ToLower(in.LogGroupNamePattern)
	var groups []*group
	for _, g := range s.regionGroups(awsproto.Region(r)) {
		switch {
		case !strings.HasPrefix(g.name, in.LogGroupNamePrefix),
			pattern != "" && !strings.Contains(strings.ToLower(g.name), pattern),
			in.LogGroupClass != "" && g.class != in.LogGroupClass,
			len(names) > 0 && !slices.Contains(names, g.name):
			continue
		}
		groups = append(groups, g)
	}
	groups, next, err := page(groups, func(g *group) string { return g.name }, in.NextToken, in.Limit, maxDescribe)
	if err != nil {
		return nil, err
	}
	out := make([]groupOut, 0, len(groups))
	for _, g := range groups {
		out = append(out, g.out())
	}
	return map[string]any{"logGroups": out, fieldNextToken: omitEmpty(next)}, nil
}

// omitEmpty is nil for "", so a JSON response leaves the member out.
func omitEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func (s *Service) regionGroups(region string) []*group {
	var out []*group
	for _, g := range s.groups {
		if g.region == region {
			out = append(out, g)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].name < out[j].name })
	return out
}

func (s *Service) putRetentionPolicy(r *http.Request, body []byte) (any, error) {
	var in struct {
		LogGroupName    string
		RetentionInDays int
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	g, err := s.group(r, in.LogGroupName)
	if err != nil {
		return nil, err
	}
	if !slices.Contains(retentionDays, in.RetentionInDays) {
		return nil, invalid("retentionInDays %d is not one CloudWatch Logs accepts", in.RetentionInDays)
	}
	g.retention = in.RetentionInDays
	return none, nil
}

func (s *Service) deleteRetentionPolicy(r *http.Request, body []byte) (any, error) {
	var in struct{ LogGroupName string }
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	g, err := s.group(r, in.LogGroupName)
	if err != nil {
		return nil, err
	}
	g.retention = 0
	return none, nil
}

func (s *Service) associateKmsKey(r *http.Request, body []byte) (any, error) {
	var in struct {
		LogGroupName string
		KmsKeyID     string `json:"kmsKeyId"`
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	g, err := s.group(r, in.LogGroupName)
	if err != nil {
		return nil, err
	}
	if in.KmsKeyID == "" {
		return nil, invalid("kmsKeyId must not be empty")
	}
	g.kmsKeyID = in.KmsKeyID
	return none, nil
}

func (s *Service) disassociateKmsKey(r *http.Request, body []byte) (any, error) {
	var in struct{ LogGroupName string }
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	g, err := s.group(r, in.LogGroupName)
	if err != nil {
		return nil, err
	}
	g.kmsKeyID = ""
	return none, nil
}

// ---- log streams ----

func (s *Service) createLogStream(r *http.Request, body []byte) (any, error) {
	var in struct{ LogGroupName, LogStreamName string }
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	g, err := s.group(r, in.LogGroupName)
	if err != nil {
		return nil, err
	}
	if err := checkStreamName(in.LogStreamName); err != nil {
		return nil, err
	}
	if _, ok := g.streams[in.LogStreamName]; ok {
		return nil, exists("The specified log stream already exists")
	}
	g.streams[in.LogStreamName] = &stream{name: in.LogStreamName, created: time.Now()}
	return none, nil
}

func (s *Service) deleteLogStream(r *http.Request, body []byte) (any, error) {
	var in struct{ LogGroupName, LogStreamName string }
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	g, _, err := s.stream(r, in.LogGroupName, in.LogStreamName)
	if err != nil {
		return nil, err
	}
	delete(g.streams, in.LogStreamName)
	return none, nil
}

type streamOut struct {
	LogStreamName       string `json:"logStreamName"`
	UploadSequenceToken string `json:"uploadSequenceToken,omitempty"`
	Arn                 string `json:"arn"`
	CreationTime        int64  `json:"creationTime"`
	FirstEventTimestamp int64  `json:"firstEventTimestamp,omitempty"`
	LastEventTimestamp  int64  `json:"lastEventTimestamp,omitempty"`
	LastIngestionTime   int64  `json:"lastIngestionTime,omitempty"`
	StoredBytes         int64  `json:"storedBytes"`
}

func (g *group) streamOut(st *stream) streamOut {
	o := streamOut{
		LogStreamName: st.name, CreationTime: millis(st.created), LastIngestionTime: st.lastIngestion,
		Arn: g.arn() + ":log-stream:" + st.name,
	}
	if n := len(st.events); n > 0 {
		o.FirstEventTimestamp = st.events[0].timestamp
		o.LastEventTimestamp = st.events[n-1].timestamp
		o.UploadSequenceToken = sequenceToken(st.seq)
	}
	return o
}

func (s *Service) describeLogStreams(r *http.Request, body []byte) (any, error) {
	var in struct {
		LogGroupName        string
		LogGroupIdentifier  string
		LogStreamNamePrefix string
		OrderBy             string
		NextToken           string
		Limit               int
		Descending          bool
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	g, err := s.group(r, firstOf(in.LogGroupIdentifier, in.LogGroupName))
	if err != nil {
		return nil, err
	}
	if in.OrderBy == "LastEventTime" && in.LogStreamNamePrefix != "" {
		return nil, invalid("Cannot order by LastEventTime with a logStreamNamePrefix.")
	}
	var streams []*stream
	for _, st := range g.streams {
		if strings.HasPrefix(st.name, in.LogStreamNamePrefix) {
			streams = append(streams, st)
		}
	}
	err = sortStreams(streams, in.OrderBy, in.Descending)
	if err != nil {
		return nil, err
	}
	streams, next, err := page(streams, func(st *stream) string { return st.name }, in.NextToken, in.Limit, maxDescribe)
	if err != nil {
		return nil, err
	}
	out := make([]streamOut, 0, len(streams))
	for _, st := range streams {
		out = append(out, g.streamOut(st))
	}
	return map[string]any{"logStreams": out, fieldNextToken: omitEmpty(next)}, nil
}

func sortStreams(streams []*stream, orderBy string, descending bool) error {
	var less func(a, b *stream) bool
	switch orderBy {
	case "", "LogStreamName":
		less = func(a, b *stream) bool { return a.name < b.name }
	case "LastEventTime":
		less = func(a, b *stream) bool {
			if la, lb := lastEvent(a), lastEvent(b); la != lb {
				return la < lb
			}
			return a.name < b.name
		}
	default:
		return invalid("orderBy must be LogStreamName or LastEventTime, not %s", orderBy)
	}
	sort.Slice(streams, func(i, j int) bool {
		if descending {
			return less(streams[j], streams[i])
		}
		return less(streams[i], streams[j])
	})
	return nil
}

func lastEvent(st *stream) int64 {
	if len(st.events) == 0 {
		return 0
	}
	return st.events[len(st.events)-1].timestamp
}

func firstOf(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// ---- tags ----

func (s *Service) groupByARN(r *http.Request, arn string) (*group, error) {
	if !strings.HasPrefix(arn, "arn:") || !strings.Contains(arn, ":log-group:") {
		return nil, invalid("resourceArn %q is not a log group ARN", arn)
	}
	return s.group(r, arn)
}

func (s *Service) tagResource(r *http.Request, body []byte) (any, error) {
	var in struct {
		Tags        map[string]string
		ResourceArn string
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	g, err := s.groupByARN(r, in.ResourceArn)
	if err != nil {
		return nil, err
	}
	for k, v := range in.Tags {
		g.tags[k] = v
	}
	return none, nil
}

func (s *Service) untagResource(r *http.Request, body []byte) (any, error) {
	var in struct {
		ResourceArn string
		TagKeys     []string
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	g, err := s.groupByARN(r, in.ResourceArn)
	if err != nil {
		return nil, err
	}
	for _, k := range in.TagKeys {
		delete(g.tags, k)
	}
	return none, nil
}

func (s *Service) listTagsForResource(r *http.Request, body []byte) (any, error) {
	var in struct{ ResourceArn string }
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	g, err := s.groupByARN(r, in.ResourceArn)
	if err != nil {
		return nil, err
	}
	return map[string]any{"tags": g.tags}, nil
}

func (s *Service) tagLogGroup(r *http.Request, body []byte) (any, error) {
	var in struct {
		Tags         map[string]string
		LogGroupName string
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	g, err := s.group(r, in.LogGroupName)
	if err != nil {
		return nil, err
	}
	for k, v := range in.Tags {
		g.tags[k] = v
	}
	return none, nil
}

func (s *Service) untagLogGroup(r *http.Request, body []byte) (any, error) {
	var in struct {
		LogGroupName string
		Tags         []string
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	g, err := s.group(r, in.LogGroupName)
	if err != nil {
		return nil, err
	}
	for _, k := range in.Tags {
		delete(g.tags, k)
	}
	return none, nil
}

func (s *Service) listTagsLogGroup(r *http.Request, body []byte) (any, error) {
	var in struct{ LogGroupName string }
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	g, err := s.group(r, in.LogGroupName)
	if err != nil {
		return nil, err
	}
	return map[string]any{"tags": g.tags}, nil
}
