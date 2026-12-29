// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package sns emulates Amazon SNS over its query protocol: topics (standard and
// FIFO), subscriptions with filter policies and raw delivery, and publishing to
// SQS queues (in this process) and HTTP/HTTPS endpoints.
package sns

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/localcloud-io/localcloud-aws/internal/awsproto"
	"github.com/localcloud-io/localcloud-aws/internal/sqs"
)

// Service is the SNS emulator.
type Service struct {
	awsproto.QueryService
	sqs    *sqs.Service
	client *http.Client
	mu     sync.Mutex
	topics map[string]*topic        // by ARN
	subs   map[string]*subscription // by ARN
}

type topic struct {
	arn        string
	attributes map[string]string
	tags       map[string]string
}

type subscription struct {
	arn        string
	topicARN   string
	protocol   string
	endpoint   string
	attributes map[string]string
}

// New returns an SNS emulator that delivers to queues in q.
func New(q *sqs.Service) *Service {
	s := &Service{
		sqs:    q,
		client: &http.Client{Timeout: 10 * time.Second},
		topics: map[string]*topic{},
		subs:   map[string]*subscription{},
	}
	s.QueryService = awsproto.QueryService{
		XMLNS: "http://sns.amazonaws.com/doc/2010-03-31/",
		Ops: map[string]awsproto.QueryOp{
			"CreateTopic":               s.createTopic,
			"DeleteTopic":               s.deleteTopic,
			"ListTopics":                s.listTopics,
			"GetTopicAttributes":        s.getTopicAttributes,
			"SetTopicAttributes":        s.setTopicAttributes,
			"Subscribe":                 s.subscribe,
			"Unsubscribe":               s.unsubscribe,
			"ConfirmSubscription":       s.confirmSubscription,
			"ListSubscriptions":         s.listSubscriptions,
			"ListSubscriptionsByTopic":  s.listSubscriptions,
			"GetSubscriptionAttributes": s.getSubscriptionAttributes,
			"SetSubscriptionAttributes": s.setSubscriptionAttributes,
			"Publish":                   s.publish,
			"PublishBatch":              s.publishBatch,
			"TagResource":               s.tagResource,
			"UntagResource":             s.untagResource,
			"ListTagsForResource":       s.listTagsForResource,
		},
	}
	return s
}

func notFound(what string) error {
	return awsproto.Errorf(http.StatusNotFound, "NotFound", "%s does not exist", what)
}

func invalidParam(format string, args ...any) error {
	return awsproto.Errorf(http.StatusBadRequest, "InvalidParameter", format, args...)
}

type entry struct {
	Key   string `xml:"key"`
	Value string `xml:"value"`
}

type attributeMap struct {
	Entries []entry `xml:"entry"`
}

func toAttributeMap(m map[string]string) attributeMap {
	var out attributeMap
	for k, v := range m {
		out.Entries = append(out.Entries, entry{k, v})
	}
	sort.Slice(out.Entries, func(i, j int) bool { return out.Entries[i].Key < out.Entries[j].Key })
	return out
}

// mapParam reads Prefix.entry.N.key / .value pairs.
func mapParam(r *http.Request, prefix string) map[string]string {
	out := map[string]string{}
	for _, e := range awsproto.IndexedParams(r.Form, prefix+".entry") {
		out[e["key"]] = e["value"]
	}
	return out
}

// ---- topics ----

func (s *Service) createTopic(r *http.Request) (any, error) {
	name := r.Form.Get("Name")
	if name == "" {
		return nil, invalidParam("Invalid parameter: Topic Name")
	}
	attrs := mapParam(r, "Attributes")
	if strings.HasSuffix(name, ".fifo") != (attrs["FifoTopic"] == "true") {
		return nil, invalidParam(
			"Invalid parameter: Fifo Topic names must end with .fifo and must be made up of only uppercase and lowercase ASCII letters, numbers, underscores, and hyphens, and must be between 1 and 256 characters long.",
		)
	}
	arn := awsproto.ARN("sns", awsproto.Region(r), name)
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.topics[arn]; !ok {
		t := &topic{arn: arn, attributes: map[string]string{"DisplayName": ""}, tags: map[string]string{}}
		for k, v := range attrs {
			t.attributes[k] = v
		}
		for _, tag := range awsproto.IndexedParams(r.Form, "Tags.member") {
			t.tags[tag["Key"]] = tag["Value"]
		}
		s.topics[arn] = t
	}
	return struct {
		TopicArn string `xml:"TopicArn"`
	}{arn}, nil
}

func (s *Service) deleteTopic(r *http.Request) (any, error) {
	arn := r.Form.Get("TopicArn")
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.topics, arn)
	for k, sub := range s.subs {
		if sub.topicARN == arn {
			delete(s.subs, k)
		}
	}
	return nil, nil
}

func (s *Service) listTopics(r *http.Request) (any, error) {
	type member struct {
		TopicArn string `xml:"TopicArn"`
	}
	region := awsproto.Region(r)
	var out struct {
		Topics []member `xml:"Topics>member"`
	}
	s.mu.Lock()
	for arn := range s.topics {
		if strings.Contains(arn, ":"+region+":") {
			out.Topics = append(out.Topics, member{arn})
		}
	}
	s.mu.Unlock()
	sort.Slice(out.Topics, func(i, j int) bool { return out.Topics[i].TopicArn < out.Topics[j].TopicArn })
	return out, nil
}

func (s *Service) getTopicAttributes(r *http.Request) (any, error) {
	arn := r.Form.Get("TopicArn")
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.topics[arn]
	if !ok {
		return nil, notFound("Topic")
	}
	confirmed := 0
	for _, sub := range s.subs {
		if sub.topicARN == arn {
			confirmed++
		}
	}
	attrs := map[string]string{
		"TopicArn":                arn,
		"Owner":                   awsproto.AccountID,
		"SubscriptionsConfirmed":  strconv.Itoa(confirmed),
		"SubscriptionsPending":    "0",
		"SubscriptionsDeleted":    "0",
		"EffectiveDeliveryPolicy": `{"http":{"defaultHealthyRetryPolicy":{"minDelayTarget":20,"maxDelayTarget":20,"numRetries":3,"numMaxDelayRetries":0,"numNoDelayRetries":0,"numMinDelayRetries":0,"backoffFunction":"linear"},"disableSubscriptionOverrides":false}}`,
		"Policy":                  `{"Version":"2008-10-17","Id":"__default_policy_ID","Statement":[{"Sid":"__default_statement_ID","Effect":"Allow","Principal":{"AWS":"*"},"Action":["SNS:Publish","SNS:Subscribe","SNS:GetTopicAttributes"],"Resource":"` + arn + `","Condition":{"StringEquals":{"AWS:SourceOwner":"` + awsproto.AccountID + `"}}}]}`,
	}
	for k, v := range t.attributes {
		attrs[k] = v
	}
	return struct {
		Attributes attributeMap `xml:"Attributes"`
	}{toAttributeMap(attrs)}, nil
}

func (s *Service) setTopicAttributes(r *http.Request) (any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.topics[r.Form.Get("TopicArn")]
	if !ok {
		return nil, notFound("Topic")
	}
	t.attributes[r.Form.Get("AttributeName")] = r.Form.Get("AttributeValue")
	return nil, nil
}

// ---- subscriptions ----

func (s *Service) subscribe(r *http.Request) (any, error) {
	topicARN, protocol, endpoint := r.Form.Get("TopicArn"), r.Form.Get("Protocol"), r.Form.Get("Endpoint")
	switch protocol {
	case "sqs", "http", "https", "lambda", "email", "email-json", "sms", "application", "firehose":
	default:
		return nil, invalidParam("Invalid parameter: Amazon SNS does not support this protocol string: %s", protocol)
	}
	attrs := mapParam(r, "Attributes")
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.topics[topicARN]; !ok {
		return nil, notFound("Topic")
	}
	for _, sub := range s.subs {
		if sub.topicARN == topicARN && sub.protocol == protocol && sub.endpoint == endpoint {
			return struct {
				SubscriptionArn string `xml:"SubscriptionArn"`
			}{sub.arn}, nil
		}
	}
	sub := &subscription{
		arn:        topicARN + ":" + awsproto.NewID(),
		topicARN:   topicARN,
		protocol:   protocol,
		endpoint:   endpoint,
		attributes: map[string]string{},
	}
	for k, v := range attrs {
		sub.attributes[k] = v
	}
	s.subs[sub.arn] = sub
	return struct {
		SubscriptionArn string `xml:"SubscriptionArn"`
	}{sub.arn}, nil
}

func (s *Service) unsubscribe(r *http.Request) (any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.subs, r.Form.Get("SubscriptionArn"))
	return nil, nil
}

func (s *Service) confirmSubscription(r *http.Request) (any, error) {
	// Subscriptions are confirmed when they are made; answer with the topic's first.
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, sub := range s.subs {
		if sub.topicARN == r.Form.Get("TopicArn") {
			return struct {
				SubscriptionArn string `xml:"SubscriptionArn"`
			}{sub.arn}, nil
		}
	}
	return nil, notFound("Subscription")
}

func (s *Service) listSubscriptions(r *http.Request) (any, error) {
	type member struct {
		SubscriptionArn string `xml:"SubscriptionArn"`
		Owner           string `xml:"Owner"`
		Protocol        string `xml:"Protocol"`
		Endpoint        string `xml:"Endpoint"`
		TopicArn        string `xml:"TopicArn"`
	}
	topicARN := r.Form.Get("TopicArn")
	var out struct {
		Subscriptions []member `xml:"Subscriptions>member"`
	}
	s.mu.Lock()
	if topicARN != "" {
		if _, ok := s.topics[topicARN]; !ok {
			s.mu.Unlock()
			return nil, notFound("Topic")
		}
	}
	for _, sub := range s.subs {
		if topicARN == "" || sub.topicARN == topicARN {
			out.Subscriptions = append(
				out.Subscriptions,
				member{sub.arn, awsproto.AccountID, sub.protocol, sub.endpoint, sub.topicARN},
			)
		}
	}
	s.mu.Unlock()
	sort.Slice(out.Subscriptions, func(i, j int) bool {
		return out.Subscriptions[i].SubscriptionArn < out.Subscriptions[j].SubscriptionArn
	})
	return out, nil
}

func (s *Service) getSubscriptionAttributes(r *http.Request) (any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sub, ok := s.subs[r.Form.Get("SubscriptionArn")]
	if !ok {
		return nil, notFound("Subscription")
	}
	attrs := map[string]string{
		"SubscriptionArn":              sub.arn,
		"TopicArn":                     sub.topicARN,
		"Protocol":                     sub.protocol,
		"Endpoint":                     sub.endpoint,
		"Owner":                        awsproto.AccountID,
		"PendingConfirmation":          "false",
		"ConfirmationWasAuthenticated": "true",
		"RawMessageDelivery":           "false",
	}
	for k, v := range sub.attributes {
		attrs[k] = v
	}
	return struct {
		Attributes attributeMap `xml:"Attributes"`
	}{toAttributeMap(attrs)}, nil
}

func (s *Service) setSubscriptionAttributes(r *http.Request) (any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sub, ok := s.subs[r.Form.Get("SubscriptionArn")]
	if !ok {
		return nil, notFound("Subscription")
	}
	name, value := r.Form.Get("AttributeName"), r.Form.Get("AttributeValue")
	if name == "FilterPolicy" && value != "" && !json.Valid([]byte(value)) {
		return nil, invalidParam("Invalid parameter: FilterPolicy: failed to parse JSON.")
	}
	sub.attributes[name] = value
	return nil, nil
}

// ---- tags ----

func (s *Service) tagResource(r *http.Request) (any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.topics[r.Form.Get("ResourceArn")]
	if !ok {
		return nil, awsproto.Errorf(http.StatusNotFound, "ResourceNotFound", "Resource does not exist")
	}
	for _, tag := range awsproto.IndexedParams(r.Form, "Tags.member") {
		t.tags[tag["Key"]] = tag["Value"]
	}
	return struct{}{}, nil
}

func (s *Service) untagResource(r *http.Request) (any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.topics[r.Form.Get("ResourceArn")]
	if !ok {
		return nil, awsproto.Errorf(http.StatusNotFound, "ResourceNotFound", "Resource does not exist")
	}
	for k, v := range r.Form {
		if strings.HasPrefix(k, "TagKeys.member.") && len(v) > 0 {
			delete(t.tags, v[0])
		}
	}
	return struct{}{}, nil
}

func (s *Service) listTagsForResource(r *http.Request) (any, error) {
	type tag struct {
		Key   string `xml:"Key"`
		Value string `xml:"Value"`
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.topics[r.Form.Get("ResourceArn")]
	if !ok {
		return nil, awsproto.Errorf(http.StatusNotFound, "ResourceNotFound", "Resource does not exist")
	}
	var out struct {
		Tags []tag `xml:"Tags>member"`
	}
	for k, v := range t.tags {
		out.Tags = append(out.Tags, tag{k, v})
	}
	sort.Slice(out.Tags, func(i, j int) bool { return out.Tags[i].Key < out.Tags[j].Key })
	return out, nil
}

// ---- publishing ----

type attribute struct {
	Type  string `json:"Type"`
	Value string `json:"Value"`
}

type publishInput struct {
	topicARN, message, subject, structure, groupID, dedupID string
	attributes                                              map[string]attribute
}

func messageAttributes(params map[string][]string, prefix string) map[string]attribute {
	out := map[string]attribute{}
	for _, e := range awsproto.IndexedParams(params, prefix) {
		v := e["Value.StringValue"]
		if b, ok := e["Value.BinaryValue"]; ok {
			v = b
		}
		out[e["Name"]] = attribute{Type: e["Value.DataType"], Value: v}
	}
	return out
}

func (s *Service) publish(r *http.Request) (any, error) {
	arn := r.Form.Get("TopicArn")
	if arn == "" {
		arn = r.Form.Get("TargetArn")
	}
	if r.Form.Get("PhoneNumber") != "" {
		return struct {
			MessageId string `xml:"MessageId"`
		}{awsproto.NewID()}, nil
	}
	in := publishInput{
		topicARN:   arn,
		message:    r.Form.Get("Message"),
		subject:    r.Form.Get("Subject"),
		structure:  r.Form.Get("MessageStructure"),
		groupID:    r.Form.Get("MessageGroupId"),
		dedupID:    r.Form.Get("MessageDeduplicationId"),
		attributes: messageAttributes(r.Form, "MessageAttributes.entry"),
	}
	id, seq, err := s.deliver(in)
	if err != nil {
		return nil, err
	}
	return struct {
		MessageID      string `xml:"MessageId"`
		SequenceNumber string `xml:"SequenceNumber,omitempty"`
	}{id, seq}, nil
}

func (s *Service) publishBatch(r *http.Request) (any, error) {
	type ok struct {
		ID             string `xml:"Id"`
		MessageID      string `xml:"MessageId"`
		SequenceNumber string `xml:"SequenceNumber,omitempty"`
	}
	type failed struct {
		ID          string `xml:"Id"`
		Code        string `xml:"Code"`
		Message     string `xml:"Message"`
		SenderFault bool   `xml:"SenderFault"`
	}
	var out struct {
		Successful []ok     `xml:"Successful>member"`
		Failed     []failed `xml:"Failed>member"`
	}
	arn := r.Form.Get("TopicArn")
	for _, e := range awsproto.IndexedParams(r.Form, "PublishBatchRequestEntries.member") {
		attrs := map[string][]string{}
		prefix := "MessageAttributes.entry."
		for k, v := range e {
			if strings.HasPrefix(k, prefix) {
				attrs[k] = []string{v}
			}
		}
		in := publishInput{
			topicARN: arn, message: e["Message"], subject: e["Subject"], structure: e["MessageStructure"],
			groupID: e["MessageGroupId"], dedupID: e["MessageDeduplicationId"],
			attributes: messageAttributes(attrs, "MessageAttributes.entry"),
		}
		id, seq, err := s.deliver(in)
		if err != nil {
			if e, ok := err.(*awsproto.Error); ok && e.Code == "NotFound" {
				return nil, err
			}
			out.Failed = append(out.Failed, failed{e["Id"], "InvalidParameter", err.Error(), true})
			continue
		}
		out.Successful = append(out.Successful, ok{e["Id"], id, seq})
	}
	return out, nil
}

// deliver fans a message out to the topic's subscriptions.
func (s *Service) deliver(in publishInput) (string, string, error) {
	s.mu.Lock()
	t, ok := s.topics[in.topicARN]
	if !ok {
		s.mu.Unlock()
		return "", "", notFound("Topic")
	}
	fifo := t.attributes["FifoTopic"] == "true"
	contentDedup := t.attributes["ContentBasedDeduplication"] == "true"
	var subs []subscription
	for _, sub := range s.subs {
		if sub.topicARN == in.topicARN {
			c := *sub
			c.attributes = map[string]string{}
			for k, v := range sub.attributes {
				c.attributes[k] = v
			}
			subs = append(subs, c)
		}
	}
	s.mu.Unlock()

	if in.message == "" {
		return "", "", invalidParam("Invalid parameter: Empty message")
	}
	var perProtocol map[string]string
	if in.structure == "json" {
		if err := json.Unmarshal([]byte(in.message), &perProtocol); err != nil || perProtocol["default"] == "" {
			return "", "", invalidParam("Invalid parameter: Message Structure - No default entry in JSON message body")
		}
	}
	seq := ""
	if fifo {
		if in.groupID == "" {
			return "", "", invalidParam("Invalid parameter: The MessageGroupId parameter is required for FIFO topics")
		}
		if in.dedupID == "" && !contentDedup {
			return "", "", invalidParam(
				"Invalid parameter: The topic should either have ContentBasedDeduplication enabled or MessageDeduplicationId provided explicitly",
			)
		}
		seq = strconv.FormatInt(time.Now().UnixNano(), 10)
	}
	id := awsproto.NewID()
	for _, sub := range subs {
		msg := in.message
		if perProtocol != nil {
			msg = perProtocol["default"]
			if m, ok := perProtocol[sub.protocol]; ok {
				msg = m
			}
		}
		if !matchesFilter(sub.attributes["FilterPolicy"], sub.attributes["FilterPolicyScope"], in.attributes, msg) {
			continue
		}
		raw := sub.attributes["RawMessageDelivery"] == "true"
		body := msg
		if !raw {
			body = envelope(id, in, msg, sub.arn)
		}
		switch sub.protocol {
		case "sqs":
			var attrs map[string]sqs.MessageAttribute
			if raw && len(in.attributes) > 0 {
				attrs = map[string]sqs.MessageAttribute{}
				for k, a := range in.attributes {
					v := a.Value
					if a.Type == "Binary" {
						b, _ := base64.StdEncoding.DecodeString(v)
						attrs[k] = sqs.MessageAttribute{DataType: a.Type, BinaryValue: b}
					} else {
						attrs[k] = sqs.MessageAttribute{DataType: a.Type, StringValue: &v}
					}
				}
			}
			dedup := in.dedupID
			if dedup == "" && fifo {
				dedup = id
			}
			if err := s.sqs.Deliver(sub.endpoint, body, attrs, in.groupID, dedup); err != nil {
				slog.Warn("sns: delivery to queue failed", "subscription", sub.arn, "queue", sub.endpoint, "error", err)
			}
		case "http", "https":
			go s.post(sub, id, body, raw)
		}
	}
	return id, seq, nil
}

func envelope(id string, in publishInput, msg, subARN string) string {
	type env struct {
		Type              string               `json:"Type"`
		MessageID         string               `json:"MessageId"`
		TopicArn          string               `json:"TopicArn"`
		Subject           string               `json:"Subject,omitempty"`
		Message           string               `json:"Message"`
		Timestamp         string               `json:"Timestamp"`
		SignatureVersion  string               `json:"SignatureVersion"`
		Signature         string               `json:"Signature"`
		SigningCertURL    string               `json:"SigningCertURL"`
		UnsubscribeURL    string               `json:"UnsubscribeURL"`
		MessageAttributes map[string]attribute `json:"MessageAttributes,omitempty"`
	}
	b, _ := json.Marshal(env{
		Type: "Notification", MessageID: id, TopicArn: in.topicARN, Subject: in.subject, Message: msg,
		Timestamp: time.Now().UTC().Format("2006-01-02T15:04:05.000Z"), SignatureVersion: "1",
		Signature:         "EXAMPLE",
		SigningCertURL:    "http://localhost:4566/_localaws/sns/SimpleNotificationService.pem",
		UnsubscribeURL:    "http://localhost:4566/?Action=Unsubscribe&SubscriptionArn=" + subARN,
		MessageAttributes: in.attributes,
	})
	return string(b)
}

func (s *Service) post(sub subscription, id, body string, raw bool) {
	req, err := http.NewRequest(http.MethodPost, sub.endpoint, bytes.NewBufferString(body))
	if err != nil {
		slog.Warn("sns: bad endpoint", "subscription", sub.arn, "error", err)
		return
	}
	req.Header.Set("Content-Type", "text/plain; charset=UTF-8")
	req.Header.Set("X-Amz-Sns-Message-Type", "Notification")
	req.Header.Set("X-Amz-Sns-Message-Id", id)
	req.Header.Set("X-Amz-Sns-Topic-Arn", sub.topicARN)
	req.Header.Set("X-Amz-Sns-Subscription-Arn", sub.arn)
	if raw {
		req.Header.Set("X-Amz-Sns-Rawdelivery", "true")
	}
	resp, err := s.client.Do(req)
	if err != nil {
		slog.Warn("sns: delivery to endpoint failed", "subscription", sub.arn, "endpoint", sub.endpoint, "error", err)
		return
	}
	_ = resp.Body.Close()
}

// ---- filter policies ----

// matchesFilter applies a subscription filter policy to a message's attributes
// (or, with scope MessageBody, to its JSON body). Every key must match one of its
// conditions: exact strings or numbers, prefix, suffix, anything-but, exists, and numeric ranges.
func matchesFilter(policy, scope string, attrs map[string]attribute, body string) bool {
	if policy == "" {
		return true
	}
	var p map[string]any
	if json.Unmarshal([]byte(policy), &p) != nil {
		return true
	}
	if scope == "MessageBody" {
		var doc map[string]any
		if json.Unmarshal([]byte(body), &doc) != nil {
			return false
		}
		return matchDoc(p, doc)
	}
	for key, cond := range p {
		a, present := attrs[key]
		var values []any
		if present {
			if a.Type == "String.Array" {
				_ = json.Unmarshal([]byte(a.Value), &values)
			} else if strings.HasPrefix(a.Type, "Number") {
				f, _ := strconv.ParseFloat(a.Value, 64)
				values = []any{f}
			} else {
				values = []any{a.Value}
			}
		}
		if !matchConditions(cond, present, values) {
			return false
		}
	}
	return true
}

func matchDoc(policy, doc map[string]any) bool {
	for key, cond := range policy {
		v, present := doc[key]
		if nested, ok := cond.(map[string]any); ok {
			sub, _ := v.(map[string]any)
			if !matchDoc(nested, sub) {
				return false
			}
			continue
		}
		values := []any{v}
		if arr, ok := v.([]any); ok {
			values = arr
		}
		if !matchConditions(cond, present, values) {
			return false
		}
	}
	return true
}

func matchConditions(cond any, present bool, values []any) bool {
	conds, ok := cond.([]any)
	if !ok {
		conds = []any{cond}
	}
	for _, c := range conds {
		for _, v := range append(values, nil)[:max(len(values), 1)] {
			if matchOne(c, present, v) {
				return true
			}
		}
	}
	return false
}

func matchOne(c any, present bool, v any) bool {
	switch c := c.(type) {
	case string:
		return present && v == c
	case float64:
		return present && v == c
	case bool:
		return present && v == c
	case nil:
		return present && v == nil
	case map[string]any:
		for op, arg := range c {
			switch op {
			case "exists":
				return present == (arg == true)
			case "prefix":
				sv, ok := v.(string)
				return present && ok && strings.HasPrefix(sv, toString(arg))
			case "suffix":
				sv, ok := v.(string)
				return present && ok && strings.HasSuffix(sv, toString(arg))
			case "equals-ignore-case":
				sv, ok := v.(string)
				return present && ok && strings.EqualFold(sv, toString(arg))
			case "anything-but":
				if !present {
					return false
				}
				switch a := arg.(type) {
				case []any:
					for _, x := range a {
						if x == v {
							return false
						}
					}
					return true
				case map[string]any:
					if pre, ok := a["prefix"]; ok {
						sv, _ := v.(string)
						return !strings.HasPrefix(sv, toString(pre))
					}
					return true
				default:
					return a != v
				}
			case "numeric":
				f, ok := v.(float64)
				if !present || !ok {
					return false
				}
				ops, _ := arg.([]any)
				for i := 0; i+1 < len(ops); i += 2 {
					opName, _ := ops[i].(string)
					n, _ := ops[i+1].(float64)
					switch opName {
					case "=":
						if f != n {
							return false
						}
					case "<":
						if f >= n {
							return false
						}
					case "<=":
						if f > n {
							return false
						}
					case ">":
						if f <= n {
							return false
						}
					case ">=":
						if f < n {
							return false
						}
					}
				}
				return true
			}
		}
	}
	return false
}

func toString(v any) string {
	s, _ := v.(string)
	return s
}

// Publish sends a message to a topic's subscriptions, as Publish does, for
// services that deliver to SNS in-process (EventBridge targets). groupID and
// dedupID are the FIFO message group and deduplication ID.
func (s *Service) Publish(topicARN, message, groupID, dedupID string) error {
	_, _, err := s.deliver(publishInput{topicARN: topicARN, message: message, groupID: groupID, dedupID: dedupID})
	return err
}
