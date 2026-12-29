// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package events emulates Amazon EventBridge (the CloudWatch Events API):
// event buses, with a "default" bus in every region; rules that match events
// with event patterns (internal/eventpattern); targets, with Input,
// InputPath and InputTransformer; and PutEvents, which delivers each event
// to the targets of every enabled rule it matches. Delivery is in-process
// and synchronous, through a Deliver function the gateway supplies, so an
// SQS queue or SNS topic has the event by the time PutEvents returns.
// Scheduled rules are stored but not fired.
package events

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/localcloud-io/localcloud-aws/internal/awsproto"
	"github.com/localcloud-io/localcloud-aws/internal/eventpattern"
)

const (
	defaultBus  = "default"
	stateOn     = "ENABLED"
	stateOff    = "DISABLED"
	maxTargets  = 5
	maxEntries  = 10
	codeInvalid = "ValidationException"
	codeMissing = "ResourceNotFoundException"
	codeArgs    = "InvalidArgument"
	keyARN      = "Arn"
	keyFailed   = "FailedEntryCount"
)

// Deliver hands an event to a target: the target's ARN, the body the
// target's input settings produced, and its SQS or SNS FIFO message group.
type Deliver func(targetARN, body, messageGroupID, dedupID string) error

// Service is the EventBridge emulator.
type Service struct {
	awsproto.JSONService
	deliver Deliver
	buses   map[string]*bus // by region + "/" + name
	tags    map[string][]Tag
	mu      sync.Mutex
}

type bus struct {
	created     time.Time
	rules       map[string]*rule
	name        string
	arn         string
	region      string
	description string
}

type rule struct {
	pattern     *eventpattern.Pattern
	targets     map[string]Target
	name        string
	arn         string
	bus         string
	patternDoc  string
	schedule    string
	state       string
	description string
	roleARN     string
}

// Target is a rule's target, in the API's shape; members localaws does not
// act on (retry policies, dead-letter queues, ECS and Batch parameters) are
// kept and returned as they were sent.
type Target struct {
	InputTransformer *InputTransformer          `json:"InputTransformer,omitempty"`
	SqsParameters    *SqsParameters             `json:"SqsParameters,omitempty"`
	Extra            map[string]json.RawMessage `json:"-"`
	ID               string                     `json:"Id"`
	Arn              string                     `json:"Arn"`
	RoleArn          string                     `json:"RoleArn,omitempty"`
	Input            string                     `json:"Input,omitempty"`
	InputPath        string                     `json:"InputPath,omitempty"`
}

// InputTransformer rewrites an event with a template.
type InputTransformer struct {
	InputPathsMap map[string]string `json:"InputPathsMap,omitempty"`
	InputTemplate string            `json:"InputTemplate"`
}

// targetKeys are the members Target models; the rest go to Extra.
var targetKeys = map[string]bool{
	"Id": true, keyARN: true, "RoleArn": true, "Input": true, "InputPath": true,
	"InputTransformer": true, "SqsParameters": true,
}

// UnmarshalJSON keeps the members Target does not model.
func (t *Target) UnmarshalJSON(b []byte) error {
	type plain Target
	var p plain
	if err := json.Unmarshal(b, &p); err != nil {
		return err
	}
	var all map[string]json.RawMessage
	if err := json.Unmarshal(b, &all); err != nil {
		return err
	}
	for k, v := range all {
		if !targetKeys[k] {
			if p.Extra == nil {
				p.Extra = map[string]json.RawMessage{}
			}
			p.Extra[k] = v
		}
	}
	*t = Target(p)
	return nil
}

// MarshalJSON returns the kept members beside the modeled ones.
func (t Target) MarshalJSON() ([]byte, error) {
	type plain Target
	b, err := json.Marshal(plain(t))
	if err != nil || len(t.Extra) == 0 {
		return b, err
	}
	var all map[string]json.RawMessage
	if err := json.Unmarshal(b, &all); err != nil {
		return nil, err
	}
	for k, v := range t.Extra {
		all[k] = v
	}
	return json.Marshal(all)
}

// Tag is a resource tag.
type Tag struct {
	Key   string `json:"Key"`
	Value string `json:"Value"`
}

// New returns an EventBridge emulator that delivers through deliver.
func New(deliver Deliver) *Service {
	s := &Service{deliver: deliver, buses: map[string]*bus{}, tags: map[string][]Tag{}}
	s.JSONService = awsproto.JSONService{
		Ops: map[string]awsproto.JSONOp{
			"CreateEventBus":        s.createEventBus,
			"DeleteEventBus":        s.deleteEventBus,
			"DescribeEventBus":      s.describeEventBus,
			"ListEventBuses":        s.listEventBuses,
			"PutRule":               s.putRule,
			"DescribeRule":          s.describeRule,
			"ListRules":             s.listRules,
			"DeleteRule":            s.deleteRule,
			"EnableRule":            s.enableRule,
			"DisableRule":           s.disableRule,
			"PutTargets":            s.putTargets,
			"RemoveTargets":         s.removeTargets,
			"ListTargetsByRule":     s.listTargetsByRule,
			"ListRuleNamesByTarget": s.listRuleNamesByTarget,
			"PutEvents":             s.putEvents,
			"TestEventPattern":      s.testEventPattern,
			"TagResource":           s.tagResource,
			"UntagResource":         s.untagResource,
			"ListTagsForResource":   s.listTagsForResource,
		},
	}
	return s
}

func invalid(format string, a ...any) error {
	return awsproto.Errorf(http.StatusBadRequest, codeInvalid, format, a...)
}

func notFound(format string, a ...any) error {
	return awsproto.Errorf(http.StatusBadRequest, codeMissing, format, a...)
}

// busName accepts a bus's name or ARN; empty is the default bus.
func busName(nameOrARN string) string {
	if nameOrARN == "" {
		return defaultBus
	}
	if i := strings.LastIndex(nameOrARN, ":event-bus/"); i >= 0 {
		return nameOrARN[i+len(":event-bus/"):]
	}
	return nameOrARN
}

// busFor is a region's bus, making the default bus on first use. It is
// called with s.mu held.
func (s *Service) busFor(region, nameOrARN string) (*bus, error) {
	name := busName(nameOrARN)
	if b, ok := s.buses[region+"/"+name]; ok {
		return b, nil
	}
	if name == defaultBus {
		b := &bus{
			name: defaultBus, region: region, created: time.Now(), rules: map[string]*rule{},
			arn: awsproto.ARN("events", region, "event-bus/"+defaultBus),
		}
		s.buses[region+"/"+name] = b
		return b, nil
	}
	return nil, notFound("Event bus %s does not exist.", name)
}

func (s *Service) ruleFor(region, busRef, name string) (*rule, error) {
	b, err := s.busFor(region, busRef)
	if err != nil {
		return nil, err
	}
	ru, ok := b.rules[name]
	if !ok {
		return nil, notFound("Rule %s does not exist on EventBus %s.", name, b.name)
	}
	return ru, nil
}

func epoch(t time.Time) float64 { return float64(t.UnixMilli()) / 1000 }

func (b *bus) view() map[string]any {
	v := map[string]any{
		"Name":             b.name,
		keyARN:             b.arn,
		"CreationTime":     epoch(b.created),
		"LastModifiedTime": epoch(b.created),
	}
	if b.description != "" {
		v["Description"] = b.description
	}
	return v
}

func (s *Service) createEventBus(r *http.Request, body []byte) (any, error) {
	var in struct {
		Name, Description, EventSourceName string
		Tags                               []Tag
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	if in.Name == "" || len(in.Name) > 256 || strings.ContainsAny(in.Name, "/ ") {
		return nil, invalid("1 validation error detected: Value '%s' at 'name' failed to satisfy constraint", in.Name)
	}
	region := awsproto.Region(r)
	s.mu.Lock()
	defer s.mu.Unlock()
	if in.Name == defaultBus {
		return nil, awsproto.Errorf(
			http.StatusBadRequest,
			"ResourceAlreadyExistsException",
			"Event bus default already exists.",
		)
	}
	if _, ok := s.buses[region+"/"+in.Name]; ok {
		return nil, awsproto.Errorf(
			http.StatusBadRequest,
			"ResourceAlreadyExistsException",
			"Event bus %s already exists.",
			in.Name,
		)
	}
	b := &bus{
		name: in.Name, region: region, description: in.Description, created: time.Now(), rules: map[string]*rule{},
		arn: awsproto.ARN("events", region, "event-bus/"+in.Name),
	}
	s.buses[region+"/"+in.Name] = b
	if len(in.Tags) > 0 {
		s.tags[b.arn] = in.Tags
	}
	return map[string]any{"EventBusArn": b.arn}, nil
}

func (s *Service) deleteEventBus(r *http.Request, body []byte) (any, error) {
	var in struct{ Name string }
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	name := busName(in.Name)
	if name == defaultBus {
		return nil, invalid("Cannot delete event bus default.")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	key := awsproto.Region(r) + "/" + name
	if b, ok := s.buses[key]; ok {
		delete(s.tags, b.arn)
		for _, ru := range b.rules {
			delete(s.tags, ru.arn)
		}
		delete(s.buses, key)
	}
	return map[string]any{}, nil
}

func (s *Service) describeEventBus(r *http.Request, body []byte) (any, error) {
	var in struct{ Name string }
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	b, err := s.busFor(awsproto.Region(r), in.Name)
	if err != nil {
		return nil, err
	}
	return b.view(), nil
}

func (s *Service) listEventBuses(r *http.Request, body []byte) (any, error) {
	var in struct {
		NamePrefix, NextToken string
		Limit                 int
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	region := awsproto.Region(r)
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.busFor(region, defaultBus); err != nil {
		return nil, err
	}
	var names []string
	for _, b := range s.buses {
		if b.region == region && strings.HasPrefix(b.name, in.NamePrefix) {
			names = append(names, b.name)
		}
	}
	sort.Strings(names)
	page, next, err := paginate(names, in.NextToken, in.Limit)
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(page))
	for _, n := range page {
		out = append(out, s.buses[region+"/"+n].view())
	}
	return withToken(map[string]any{"EventBuses": out}, next), nil
}

// paginate pages a sorted list with an offset token.
func paginate(items []string, token string, limit int) ([]string, string, error) {
	start := 0
	if token != "" {
		n, err := strconv.Atoi(token)
		if err != nil || n < 0 || n > len(items) {
			return nil, "", invalid("The NextToken is not valid.")
		}
		start = n
	}
	if limit <= 0 || limit > 100 {
		limit = 100
	}
	end := min(start+limit, len(items))
	next := ""
	if end < len(items) {
		next = strconv.Itoa(end)
	}
	return items[start:end], next, nil
}

func withToken(out map[string]any, next string) map[string]any {
	if next != "" {
		out["NextToken"] = next
	}
	return out
}

func (ru *rule) view() map[string]any {
	v := map[string]any{"Name": ru.name, keyARN: ru.arn, "State": ru.state, "EventBusName": ru.bus}
	for k, val := range map[string]string{
		"EventPattern": ru.patternDoc, "ScheduleExpression": ru.schedule,
		"Description": ru.description, "RoleArn": ru.roleARN,
	} {
		if val != "" {
			v[k] = val
		}
	}
	return v
}

func (s *Service) putRule(r *http.Request, body []byte) (any, error) {
	var in struct {
		Name, EventBusName, EventPattern, ScheduleExpression, State, Description, RoleArn string
		Tags                                                                              []Tag
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	pattern, state, err := checkRule(in.Name, in.EventPattern, in.ScheduleExpression, in.State)
	if err != nil {
		return nil, err
	}
	in.State = state
	region := awsproto.Region(r)
	s.mu.Lock()
	defer s.mu.Unlock()
	b, err := s.busFor(region, in.EventBusName)
	if err != nil {
		return nil, err
	}
	if in.ScheduleExpression != "" && b.name != defaultBus {
		return nil, invalid("ScheduleExpression is supported only on the default event bus.")
	}
	resource := "rule/" + in.Name
	if b.name != defaultBus {
		resource = "rule/" + b.name + "/" + in.Name
	}
	ru, ok := b.rules[in.Name]
	if !ok {
		ru = &rule{name: in.Name, bus: b.name, arn: awsproto.ARN("events", region, resource), targets: map[string]Target{}}
		b.rules[in.Name] = ru
	}
	ru.pattern, ru.patternDoc, ru.schedule = pattern, in.EventPattern, in.ScheduleExpression
	ru.state, ru.description, ru.roleARN = in.State, in.Description, in.RoleArn
	if len(in.Tags) > 0 {
		s.tags[ru.arn] = mergeTags(s.tags[ru.arn], in.Tags)
	}
	return map[string]any{"RuleArn": ru.arn}, nil
}

// checkRule validates PutRule's input: the parsed pattern, if any, and the
// state, ENABLED when unset.
func checkRule(name, pattern, schedule, state string) (*eventpattern.Pattern, string, error) {
	if name == "" || len(name) > 64 {
		return nil, "", invalid("1 validation error detected: Value '%s' at 'name' failed to satisfy constraint", name)
	}
	if pattern == "" && schedule == "" {
		return nil, "", invalid("Parameter(s) EventPattern or ScheduleExpression must be specified.")
	}
	if schedule != "" && !strings.HasPrefix(schedule, "rate(") && !strings.HasPrefix(schedule, "cron(") {
		return nil, "", invalid("Parameter ScheduleExpression is not valid.")
	}
	switch state {
	case "":
		state = stateOn
	case stateOn, stateOff:
	default:
		return nil, "", invalid("1 validation error detected: Value '%s' at 'state' failed to satisfy constraint", state)
	}
	if pattern == "" {
		return nil, state, nil
	}
	p, err := eventpattern.Parse(pattern)
	if err != nil {
		return nil, "", awsproto.Errorf(http.StatusBadRequest, "InvalidEventPatternException", "%s", err.Error())
	}
	return p, state, nil
}

type ruleRef struct {
	Name, EventBusName string
}

func (s *Service) describeRule(r *http.Request, body []byte) (any, error) {
	var in ruleRef
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	ru, err := s.ruleFor(awsproto.Region(r), in.EventBusName, in.Name)
	if err != nil {
		return nil, err
	}
	return ru.view(), nil
}

func (s *Service) listRules(r *http.Request, body []byte) (any, error) {
	var in struct {
		NamePrefix, EventBusName, NextToken string
		Limit                               int
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	b, err := s.busFor(awsproto.Region(r), in.EventBusName)
	if err != nil {
		return nil, err
	}
	var names []string
	for n := range b.rules {
		if strings.HasPrefix(n, in.NamePrefix) {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	page, next, err := paginate(names, in.NextToken, in.Limit)
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(page))
	for _, n := range page {
		out = append(out, b.rules[n].view())
	}
	return withToken(map[string]any{"Rules": out}, next), nil
}

func (s *Service) deleteRule(r *http.Request, body []byte) (any, error) {
	var in struct {
		Name, EventBusName string
		Force              bool
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	b, err := s.busFor(awsproto.Region(r), in.EventBusName)
	if err != nil {
		return nil, err
	}
	ru, ok := b.rules[in.Name]
	if !ok {
		return map[string]any{}, nil
	}
	if len(ru.targets) > 0 {
		return nil, invalid("Rule can't be deleted since it has targets.")
	}
	delete(s.tags, ru.arn)
	delete(b.rules, in.Name)
	return map[string]any{}, nil
}

func (s *Service) setState(r *http.Request, body []byte, state string) (any, error) {
	var in ruleRef
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	ru, err := s.ruleFor(awsproto.Region(r), in.EventBusName, in.Name)
	if err != nil {
		return nil, err
	}
	ru.state = state
	return map[string]any{}, nil
}

func (s *Service) enableRule(r *http.Request, body []byte) (any, error) {
	return s.setState(r, body, stateOn)
}

func (s *Service) disableRule(r *http.Request, body []byte) (any, error) {
	return s.setState(r, body, stateOff)
}

type failedEntry struct {
	TargetID     string `json:"TargetId"`
	ErrorCode    string `json:"ErrorCode"`
	ErrorMessage string `json:"ErrorMessage"`
}

func (s *Service) putTargets(r *http.Request, body []byte) (any, error) {
	var in struct {
		Rule, EventBusName string
		Targets            []Target
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	if len(in.Targets) == 0 {
		return nil, invalid(
			"1 validation error detected: Value '[]' at 'targets' failed to satisfy constraint: Member must have length greater than or equal to 1",
		)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	ru, err := s.ruleFor(awsproto.Region(r), in.EventBusName, in.Rule)
	if err != nil {
		return nil, err
	}
	added := 0
	for _, t := range in.Targets {
		if _, ok := ru.targets[t.ID]; !ok {
			added++
		}
	}
	if len(ru.targets)+added > maxTargets {
		return nil, awsproto.Errorf(http.StatusBadRequest, "LimitExceededException",
			"The requested resource exceeds the maximum number allowed.")
	}
	failed := []failedEntry{}
	for _, t := range in.Targets {
		switch {
		case t.ID == "" || len(t.ID) > 64:
			failed = append(failed, failedEntry{t.ID, codeInvalid, "Target Id is not valid."})
		case !strings.HasPrefix(t.Arn, "arn:"):
			failed = append(failed, failedEntry{t.ID, codeInvalid, "Parameter " + t.Arn + " is not valid."})
		case countSet(t.Input != "", t.InputPath != "", t.InputTransformer != nil) > 1:
			failed = append(
				failed,
				failedEntry{t.ID, codeInvalid, "Only one of Input, InputPath, or InputTransformer must be provided."},
			)
		default:
			ru.targets[t.ID] = t
		}
	}
	return map[string]any{keyFailed: len(failed), "FailedEntries": failed}, nil
}

func countSet(bs ...bool) int {
	n := 0
	for _, b := range bs {
		if b {
			n++
		}
	}
	return n
}

func (s *Service) removeTargets(r *http.Request, body []byte) (any, error) {
	var in struct {
		Rule, EventBusName string
		IDs                []string `json:"Ids"`
		Force              bool
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	ru, err := s.ruleFor(awsproto.Region(r), in.EventBusName, in.Rule)
	if err != nil {
		return nil, err
	}
	for _, id := range in.IDs {
		delete(ru.targets, id)
	}
	return map[string]any{keyFailed: 0, "FailedEntries": []failedEntry{}}, nil
}

func (s *Service) listTargetsByRule(r *http.Request, body []byte) (any, error) {
	var in struct {
		Rule, EventBusName, NextToken string
		Limit                         int
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	ru, err := s.ruleFor(awsproto.Region(r), in.EventBusName, in.Rule)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(ru.targets))
	for id := range ru.targets {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	page, next, err := paginate(ids, in.NextToken, in.Limit)
	if err != nil {
		return nil, err
	}
	out := make([]Target, 0, len(page))
	for _, id := range page {
		out = append(out, ru.targets[id])
	}
	return withToken(map[string]any{"Targets": out}, next), nil
}

func (s *Service) listRuleNamesByTarget(r *http.Request, body []byte) (any, error) {
	var in struct {
		TargetArn, EventBusName, NextToken string
		Limit                              int
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	b, err := s.busFor(awsproto.Region(r), in.EventBusName)
	if err != nil {
		return nil, err
	}
	var names []string
	for n, ru := range b.rules {
		for _, t := range ru.targets {
			if t.Arn == in.TargetArn {
				names = append(names, n)
				break
			}
		}
	}
	sort.Strings(names)
	page, next, err := paginate(names, in.NextToken, in.Limit)
	if err != nil {
		return nil, err
	}
	return withToken(map[string]any{"RuleNames": page}, next), nil
}

// entry is one PutEvents request entry.
type entry struct {
	Time                                     *float64
	Source, DetailType, Detail, EventBusName string
	Resources                                []string
}

// envelope is the event as rules and targets see it.
type envelope struct {
	Version    string          `json:"version"`
	ID         string          `json:"id"`
	DetailType string          `json:"detail-type"`
	Source     string          `json:"source"`
	Account    string          `json:"account"`
	Time       string          `json:"time"`
	Region     string          `json:"region"`
	Resources  []string        `json:"resources"`
	Detail     json.RawMessage `json:"detail"`
}

// delivery is one event bound for one target, made under the lock and
// delivered after it.
type delivery struct {
	at     time.Time
	target Target
	rule   string
	id     string
	event  []byte
}

func (s *Service) putEvents(r *http.Request, body []byte) (any, error) {
	var in struct{ Entries []entry }
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	if len(in.Entries) == 0 || len(in.Entries) > maxEntries {
		return nil, invalid(
			"1 validation error detected: Value at 'entries' failed to satisfy constraint: Member must have length less than or equal to 10",
		)
	}
	region := awsproto.Region(r)
	now := time.Now()
	results := make([]map[string]any, 0, len(in.Entries))
	failed := 0
	var out []delivery
	s.mu.Lock()
	for _, e := range in.Entries {
		ev, code, msg := buildEvent(e, region, now)
		if code != "" {
			failed++
			results = append(results, map[string]any{"ErrorCode": code, "ErrorMessage": msg})
			continue
		}
		b, err := s.busFor(region, e.EventBusName)
		if err != nil {
			failed++
			results = append(results, map[string]any{"ErrorCode": codeMissing, "ErrorMessage": err.Error()})
			continue
		}
		out = append(out, b.route(ev, now)...)
		results = append(results, map[string]any{"EventId": ev.ID})
	}
	s.mu.Unlock()
	for _, d := range out {
		s.send(d)
	}
	return map[string]any{keyFailed: failed, "Entries": results}, nil
}

// route is an event's deliveries: one for each target of each enabled
// rule on the bus whose pattern it matches. It is called with s.mu held.
func (b *bus) route(ev envelope, now time.Time) []delivery {
	raw, err := json.Marshal(ev)
	if err != nil {
		return nil
	}
	var out []delivery
	for _, ru := range b.rules {
		if ru.state != stateOn || ru.pattern == nil {
			continue
		}
		if ok, err := ru.pattern.Match(raw); err != nil || !ok {
			continue
		}
		for _, t := range ru.targets {
			out = append(out, delivery{target: t, rule: ru.name, event: raw, id: ev.ID, at: now})
		}
	}
	return out
}

// buildEvent checks an entry and makes its event, or says why it failed.
func buildEvent(e entry, region string, now time.Time) (envelope, string, string) {
	switch {
	case e.Source == "":
		return envelope{}, codeArgs, "Parameter Source is not valid. Reason: Source is a required argument."
	case e.DetailType == "":
		return envelope{}, codeArgs, "Parameter DetailType is not valid. Reason: DetailType is a required argument."
	case e.Detail == "":
		return envelope{}, codeArgs, "Parameter Detail is not valid. Reason: Detail is a required argument."
	}
	var detail map[string]any
	if json.Unmarshal([]byte(e.Detail), &detail) != nil {
		return envelope{}, "MalformedDetail", "Detail is malformed."
	}
	at := now
	if e.Time != nil {
		at = time.UnixMilli(int64(*e.Time * 1000))
	}
	resources := e.Resources
	if resources == nil {
		resources = []string{}
	}
	return envelope{
		Version: "0", ID: awsproto.NewID(), DetailType: e.DetailType, Source: e.Source,
		Account: awsproto.AccountID, Time: at.UTC().Format("2006-01-02T15:04:05Z"), Region: region,
		Resources: resources, Detail: json.RawMessage(e.Detail),
	}, "", ""
}

func (s *Service) send(d delivery) {
	body, err := transform(d)
	if err != nil {
		slog.Warn("events: input transformation failed", "rule", d.rule, "target", d.target.ID, "error", err)
		return
	}
	group := ""
	if d.target.SqsParameters != nil {
		group = d.target.SqsParameters.MessageGroupID
	}
	if s.deliver == nil {
		return
	}
	if err := s.deliver(d.target.Arn, body, group, d.id); err != nil {
		slog.Warn("events: delivery failed", "rule", d.rule, "target", d.target.ID, "arn", d.target.Arn, "error", err)
	}
}

func (s *Service) testEventPattern(_ *http.Request, body []byte) (any, error) {
	var in struct{ EventPattern, Event string }
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	p, err := eventpattern.Parse(in.EventPattern)
	if err != nil {
		return nil, awsproto.Errorf(http.StatusBadRequest, "InvalidEventPatternException", "%s", err.Error())
	}
	var ev map[string]any
	if json.Unmarshal([]byte(in.Event), &ev) != nil {
		return nil, invalid("Parameter Event is not valid.")
	}
	for _, k := range []string{"id", "account", "source", "time", "region", "detail-type"} {
		if _, ok := ev[k]; !ok {
			return nil, invalid("Parameter Event is not valid. Reason: Provided Event is missing required field %s.", k)
		}
	}
	ok, err := p.Match([]byte(in.Event))
	if err != nil {
		return nil, invalid("Parameter Event is not valid.")
	}
	return map[string]any{"Result": ok}, nil
}

func mergeTags(have, add []Tag) []Tag {
	for _, t := range add {
		replaced := false
		for i := range have {
			if have[i].Key == t.Key {
				have[i].Value, replaced = t.Value, true
			}
		}
		if !replaced {
			have = append(have, t)
		}
	}
	return have
}

// resourceExists says whether an ARN is a bus or rule this service holds.
// It is called with s.mu held.
func (s *Service) resourceExists(arn string) bool {
	for _, b := range s.buses {
		if b.arn == arn {
			return true
		}
		for _, ru := range b.rules {
			if ru.arn == arn {
				return true
			}
		}
	}
	return false
}

func (s *Service) tagResource(_ *http.Request, body []byte) (any, error) {
	var in struct {
		ResourceARN string
		Tags        []Tag
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.resourceExists(in.ResourceARN) {
		return nil, notFound("Resource %s does not exist.", in.ResourceARN)
	}
	s.tags[in.ResourceARN] = mergeTags(s.tags[in.ResourceARN], in.Tags)
	return map[string]any{}, nil
}

func (s *Service) untagResource(_ *http.Request, body []byte) (any, error) {
	var in struct {
		ResourceARN string
		TagKeys     []string
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.resourceExists(in.ResourceARN) {
		return nil, notFound("Resource %s does not exist.", in.ResourceARN)
	}
	kept := s.tags[in.ResourceARN][:0]
	for _, t := range s.tags[in.ResourceARN] {
		drop := false
		for _, k := range in.TagKeys {
			drop = drop || t.Key == k
		}
		if !drop {
			kept = append(kept, t)
		}
	}
	s.tags[in.ResourceARN] = kept
	return map[string]any{}, nil
}

func (s *Service) listTagsForResource(_ *http.Request, body []byte) (any, error) {
	var in struct{ ResourceARN string }
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.resourceExists(in.ResourceARN) {
		return nil, notFound("Resource %s does not exist.", in.ResourceARN)
	}
	tags := s.tags[in.ResourceARN]
	if tags == nil {
		tags = []Tag{}
	}
	return map[string]any{"Tags": tags}, nil
}

// SqsParameters are an SQS FIFO target's message group.
type SqsParameters struct {
	MessageGroupID string `json:"MessageGroupId"`
}
