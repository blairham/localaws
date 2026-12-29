// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package sqs emulates Amazon SQS over its JSON protocol (what current SDKs and
// the AWS CLI speak): standard and FIFO queues, delays, visibility timeouts,
// long polling, batches, message attributes, and dead-letter redrive.
package sqs

import (
	"bytes"
	"crypto/md5"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/localcloud-io/localcloud-aws/internal/awsproto"
)

const codeMissingParameter = "MissingParameter"

// Service is the SQS emulator.
type Service struct {
	awsproto.JSONService
	mu     sync.Mutex
	queues map[string]*queue // by region + "/" + name
	notify chan struct{}     // closed and replaced whenever a message arrives
}

type queue struct {
	name       string
	region     string
	arn        string
	attributes map[string]string
	tags       map[string]string
	created    time.Time
	modified   time.Time
	messages   []*message
	dedup      map[string]time.Time // FIFO deduplication IDs and when they were seen
	seq        int64
}

type message struct {
	ID               string
	Body             string
	MD5OfBody        string
	Attributes       map[string]MessageAttribute
	MD5OfAttributes  string
	SystemAttributes map[string]MessageAttribute
	sent             time.Time
	visibleAt        time.Time
	receiveCount     int
	firstReceive     time.Time
	receiptHandle    string
	groupID          string
	deduplicationID  string
	sequenceNumber   string
	inflight         bool
}

// MessageAttribute is an SQS message attribute value.
type MessageAttribute struct {
	DataType         string   `json:"DataType"`
	StringValue      *string  `json:"StringValue,omitempty"`
	BinaryValue      []byte   `json:"BinaryValue,omitempty"`
	StringListValues []string `json:"StringListValues,omitempty"`
	BinaryListValues [][]byte `json:"BinaryListValues,omitempty"`
}

var defaultAttributes = map[string]string{
	"VisibilityTimeout":             "30",
	"DelaySeconds":                  "0",
	"MaximumMessageSize":            "262144",
	"MessageRetentionPeriod":        "345600",
	"ReceiveMessageWaitTimeSeconds": "0",
	"SqsManagedSseEnabled":          "true",
}

// New returns an SQS emulator.
func New() *Service {
	s := &Service{queues: map[string]*queue{}, notify: make(chan struct{})}
	s.JSONService = awsproto.JSONService{
		ErrorPrefix: "com.amazonaws.sqs#",
		Ops: map[string]awsproto.JSONOp{
			"CreateQueue":             s.createQueue,
			"GetQueueUrl":             s.getQueueURL,
			"ListQueues":              s.listQueues,
			"DeleteQueue":             s.deleteQueue,
			"GetQueueAttributes":      s.getQueueAttributes,
			"SetQueueAttributes":      s.setQueueAttributes,
			"PurgeQueue":              s.purgeQueue,
			"SendMessage":             s.sendMessage,
			"SendMessageBatch":        s.sendMessageBatch,
			"ReceiveMessage":          s.receiveMessage,
			"DeleteMessage":           s.deleteMessage,
			"DeleteMessageBatch":      s.deleteMessageBatch,
			"ChangeMessageVisibility": s.changeMessageVisibility,
			"TagQueue":                s.tagQueue,
			"UntagQueue":              s.untagQueue,
			"ListQueueTags":           s.listQueueTags,
		},
	}
	return s
}

func errNoQueue() error {
	return &awsproto.Error{
		Status:    http.StatusBadRequest,
		Code:      "QueueDoesNotExist",
		Message:   "The specified queue does not exist.",
		Sender:    true,
		QueryCode: "AWS.SimpleQueueService.NonExistentQueue",
	}
}

func errInvalid(format string, args ...any) error {
	e := awsproto.Errorf(http.StatusBadRequest, "InvalidParameterValue", format, args...)
	e.QueryCode = "InvalidParameterValue"
	return e
}

func queueURL(r *http.Request, q *queue) string {
	host := r.Host
	if host == "" {
		host = "localhost:4566"
	}
	return "http://" + host + "/" + awsproto.AccountID + "/" + q.name
}

// lookup finds a queue by URL (its last path segment is the name) in the request's region.
// It is called with s.mu held.
func (s *Service) lookup(r *http.Request, url string) (*queue, error) {
	name := url[strings.LastIndexByte(url, '/')+1:]
	if q, ok := s.queues[awsproto.Region(r)+"/"+name]; ok {
		return q, nil
	}
	return nil, errNoQueue()
}

// queueByARN finds a queue by ARN. It is called with s.mu held.
func (s *Service) queueByARN(arn string) *queue {
	for _, q := range s.queues {
		if q.arn == arn {
			return q
		}
	}
	return nil
}

func (s *Service) wake() {
	close(s.notify)
	s.notify = make(chan struct{})
}

func (q *queue) isFIFO() bool { return q.attributes["FifoQueue"] == "true" }

func (q *queue) intAttr(name string) int {
	n, _ := strconv.Atoi(q.attributes[name])
	return n
}

// ---- queues ----

func validateAttributes(attrs map[string]string) error {
	for k, v := range attrs {
		switch k {
		case "VisibilityTimeout",
			"DelaySeconds",
			"MaximumMessageSize",
			"MessageRetentionPeriod",
			"ReceiveMessageWaitTimeSeconds",
			"KmsDataKeyReusePeriodSeconds":
			if _, err := strconv.Atoi(v); err != nil {
				return errInvalid("Invalid value for the parameter %s.", k)
			}
		case "RedrivePolicy":
			var rp struct {
				DeadLetterTargetArn string `json:"deadLetterTargetArn"`
			}
			if err := json.Unmarshal([]byte(v), &rp); err != nil || rp.DeadLetterTargetArn == "" {
				return errInvalid("Value %s for parameter RedrivePolicy is invalid.", v)
			}
		}
	}
	return nil
}

func (s *Service) createQueue(r *http.Request, body []byte) (any, error) {
	var in struct {
		QueueName  string
		Attributes map[string]string
		Tags       map[string]string
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	if in.QueueName == "" || len(in.QueueName) > 80 {
		return nil, errInvalid("Queue name must be 1-80 characters")
	}
	fifo := strings.HasSuffix(in.QueueName, ".fifo")
	if (in.Attributes["FifoQueue"] == "true") != fifo {
		return nil, errInvalid(
			"The name of a FIFO queue can only include alphanumeric characters, hyphens, or underscores, must end with .fifo suffix",
		)
	}
	if err := validateAttributes(in.Attributes); err != nil {
		return nil, err
	}
	region := awsproto.Region(r)
	s.mu.Lock()
	defer s.mu.Unlock()
	key := region + "/" + in.QueueName
	if q, ok := s.queues[key]; ok {
		for k, v := range in.Attributes {
			if q.attributes[k] != v {
				return nil, &awsproto.Error{
					Status:    http.StatusBadRequest,
					Code:      "QueueNameExists",
					Message:   "A queue already exists with the same name and a different value for attribute " + k,
					Sender:    true,
					QueryCode: "QueueAlreadyExists",
				}
			}
		}
		return map[string]string{"QueueUrl": queueURL(r, q)}, nil
	}
	now := time.Now()
	q := &queue{
		name:       in.QueueName,
		region:     region,
		arn:        awsproto.ARN("sqs", region, in.QueueName),
		attributes: map[string]string{},
		tags:       map[string]string{},
		created:    now,
		modified:   now,
		dedup:      map[string]time.Time{},
	}
	for k, v := range defaultAttributes {
		q.attributes[k] = v
	}
	if fifo {
		q.attributes["FifoQueue"] = "true"
		q.attributes["ContentBasedDeduplication"] = "false"
		q.attributes["DeduplicationScope"] = "queue"
		q.attributes["FifoThroughputLimit"] = "perQueue"
	}
	for k, v := range in.Attributes {
		q.attributes[k] = v
	}
	for k, v := range in.Tags {
		q.tags[k] = v
	}
	s.queues[key] = q
	return map[string]string{"QueueUrl": queueURL(r, q)}, nil
}

func (s *Service) getQueueURL(r *http.Request, body []byte) (any, error) {
	var in struct{ QueueName string }
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	q, ok := s.queues[awsproto.Region(r)+"/"+in.QueueName]
	if !ok {
		return nil, errNoQueue()
	}
	return map[string]string{"QueueUrl": queueURL(r, q)}, nil
}

func (s *Service) listQueues(r *http.Request, body []byte) (any, error) {
	var in struct {
		QueueNamePrefix string
		MaxResults      int
		NextToken       string
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	region := awsproto.Region(r)
	s.mu.Lock()
	var urls []string
	for _, q := range s.queues {
		if q.region == region && strings.HasPrefix(q.name, in.QueueNamePrefix) {
			urls = append(urls, queueURL(r, q))
		}
	}
	s.mu.Unlock()
	sort.Strings(urls)
	out := map[string]any{}
	if in.NextToken != "" {
		i := sort.SearchStrings(urls, in.NextToken)
		urls = urls[i:]
	}
	if in.MaxResults > 0 && len(urls) > in.MaxResults {
		out["NextToken"] = urls[in.MaxResults]
		urls = urls[:in.MaxResults]
	}
	if len(urls) > 0 {
		out["QueueUrls"] = urls
	}
	return out, nil
}

func (s *Service) deleteQueue(r *http.Request, body []byte) (any, error) {
	var in struct{ QueueUrl string }
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	q, err := s.lookup(r, in.QueueUrl)
	if err != nil {
		return nil, err
	}
	delete(s.queues, q.region+"/"+q.name)
	return nil, nil
}

func (s *Service) getQueueAttributes(r *http.Request, body []byte) (any, error) {
	var in struct {
		QueueUrl       string
		AttributeNames []string
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	q, err := s.lookup(r, in.QueueUrl)
	if err != nil {
		return nil, err
	}
	q.expire(time.Now())
	all := map[string]string{}
	for k, v := range q.attributes {
		all[k] = v
	}
	visible, inflight, delayed := q.counts(time.Now())
	all["ApproximateNumberOfMessages"] = strconv.Itoa(visible)
	all["ApproximateNumberOfMessagesNotVisible"] = strconv.Itoa(inflight)
	all["ApproximateNumberOfMessagesDelayed"] = strconv.Itoa(delayed)
	all["CreatedTimestamp"] = strconv.FormatInt(q.created.Unix(), 10)
	all["LastModifiedTimestamp"] = strconv.FormatInt(q.modified.Unix(), 10)
	all["QueueArn"] = q.arn
	want := map[string]bool{}
	for _, n := range in.AttributeNames {
		want[n] = true
	}
	out := map[string]string{}
	for k, v := range all {
		if want["All"] || want[k] {
			out[k] = v
		}
	}
	if len(out) == 0 {
		return struct{}{}, nil
	}
	return map[string]any{"Attributes": out}, nil
}

func (s *Service) setQueueAttributes(r *http.Request, body []byte) (any, error) {
	var in struct {
		QueueUrl   string
		Attributes map[string]string
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	if err := validateAttributes(in.Attributes); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	q, err := s.lookup(r, in.QueueUrl)
	if err != nil {
		return nil, err
	}
	for k, v := range in.Attributes {
		if v == "" {
			delete(q.attributes, k)
		} else {
			q.attributes[k] = v
		}
	}
	q.modified = time.Now()
	return nil, nil
}

func (s *Service) purgeQueue(r *http.Request, body []byte) (any, error) {
	var in struct{ QueueUrl string }
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	q, err := s.lookup(r, in.QueueUrl)
	if err != nil {
		return nil, err
	}
	q.messages = nil
	return nil, nil
}

func (s *Service) tagQueue(r *http.Request, body []byte) (any, error) {
	var in struct {
		QueueUrl string
		Tags     map[string]string
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	q, err := s.lookup(r, in.QueueUrl)
	if err != nil {
		return nil, err
	}
	for k, v := range in.Tags {
		q.tags[k] = v
	}
	return nil, nil
}

func (s *Service) untagQueue(r *http.Request, body []byte) (any, error) {
	var in struct {
		QueueUrl string
		TagKeys  []string
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	q, err := s.lookup(r, in.QueueUrl)
	if err != nil {
		return nil, err
	}
	for _, k := range in.TagKeys {
		delete(q.tags, k)
	}
	return nil, nil
}

func (s *Service) listQueueTags(r *http.Request, body []byte) (any, error) {
	var in struct{ QueueUrl string }
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	q, err := s.lookup(r, in.QueueUrl)
	if err != nil {
		return nil, err
	}
	if len(q.tags) == 0 {
		return struct{}{}, nil
	}
	return map[string]any{"Tags": q.tags}, nil
}

// ---- messages ----

// counts returns the visible, in-flight and delayed message counts.
func (q *queue) counts(now time.Time) (visible, inflight, delayed int) {
	for _, m := range q.messages {
		switch {
		case m.visibleAt.After(now) && m.inflight:
			inflight++
		case m.visibleAt.After(now):
			delayed++
		default:
			visible++
		}
	}
	return visible, inflight, delayed
}

// expire drops messages older than the retention period, and stale FIFO deduplication IDs.
func (q *queue) expire(now time.Time) {
	retention := time.Duration(q.intAttr("MessageRetentionPeriod")) * time.Second
	kept := q.messages[:0]
	for _, m := range q.messages {
		if now.Sub(m.sent) < retention {
			kept = append(kept, m)
		}
	}
	q.messages = kept
	for id, seen := range q.dedup {
		if now.Sub(seen) > 5*time.Minute {
			delete(q.dedup, id)
		}
	}
}

type sendInput struct {
	Id                      string // batch entries only
	QueueUrl                string
	MessageBody             string
	DelaySeconds            *int
	MessageAttributes       map[string]MessageAttribute
	MessageSystemAttributes map[string]MessageAttribute
	MessageDeduplicationId  string
	MessageGroupId          string
}

type sendOutput struct {
	Id                     string `json:",omitempty"`
	MessageId              string
	MD5OfMessageBody       string
	MD5OfMessageAttributes string `json:",omitempty"`
	SequenceNumber         string `json:",omitempty"`
}

// enqueue adds a message to q. It is called with s.mu held.
func (s *Service) enqueue(q *queue, in sendInput) (sendOutput, error) {
	if in.MessageBody == "" {
		return sendOutput{}, &awsproto.Error{
			Status:    http.StatusBadRequest,
			Code:      codeMissingParameter,
			Message:   "The request must contain the parameter MessageBody.",
			Sender:    true,
			QueryCode: codeMissingParameter,
		}
	}
	if len(in.MessageBody) > q.intAttr("MaximumMessageSize") {
		return sendOutput{}, errInvalid(
			"One or more parameters are invalid. Reason: Message must be shorter than %s bytes.",
			q.attributes["MaximumMessageSize"],
		)
	}
	now := time.Now()
	q.expire(now)
	m := &message{
		ID:               awsproto.NewID(),
		Body:             in.MessageBody,
		MD5OfBody:        md5Hex([]byte(in.MessageBody)),
		Attributes:       in.MessageAttributes,
		SystemAttributes: in.MessageSystemAttributes,
		sent:             now,
	}
	if len(in.MessageAttributes) > 0 {
		m.MD5OfAttributes = attributesMD5(in.MessageAttributes)
	}
	delay := q.intAttr("DelaySeconds")
	if in.DelaySeconds != nil {
		delay = *in.DelaySeconds
	}
	out := sendOutput{Id: in.Id, MessageId: m.ID, MD5OfMessageBody: m.MD5OfBody, MD5OfMessageAttributes: m.MD5OfAttributes}
	if q.isFIFO() {
		if in.MessageGroupId == "" {
			return sendOutput{}, &awsproto.Error{
				Status:    http.StatusBadRequest,
				Code:      codeMissingParameter,
				Message:   "The request must contain the parameter MessageGroupId.",
				Sender:    true,
				QueryCode: codeMissingParameter,
			}
		}
		dedup := in.MessageDeduplicationId
		if dedup == "" {
			if q.attributes["ContentBasedDeduplication"] != "true" {
				return sendOutput{}, errInvalid(
					"The queue should either have ContentBasedDeduplication enabled or MessageDeduplicationId provided explicitly",
				)
			}
			dedup = sha256Hex(in.MessageBody)
		}
		m.groupID, m.deduplicationID = in.MessageGroupId, dedup
		q.seq++
		m.sequenceNumber = fmt.Sprintf("%020d", q.seq)
		out.SequenceNumber = m.sequenceNumber
		if _, dup := q.dedup[dedup]; dup {
			return out, nil // accepted, but not delivered twice
		}
		q.dedup[dedup] = now
		delay = 0 // FIFO queues take only the queue's delay; per-message delays are rejected by AWS
		if d := q.intAttr("DelaySeconds"); d > 0 {
			delay = d
		}
	}
	m.visibleAt = now.Add(time.Duration(delay) * time.Second)
	q.messages = append(q.messages, m)
	s.wake()
	return out, nil
}

func (s *Service) sendMessage(r *http.Request, body []byte) (any, error) {
	var in sendInput
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	q, err := s.lookup(r, in.QueueUrl)
	if err != nil {
		return nil, err
	}
	out, err := s.enqueue(q, in)
	if err != nil {
		return nil, err
	}
	return out, nil
}

type batchError struct {
	Id          string
	Code        string
	Message     string
	SenderFault bool
}

func toBatchError(id string, err error) batchError {
	e, ok := err.(*awsproto.Error)
	if !ok {
		return batchError{Id: id, Code: "InternalError", Message: err.Error()}
	}
	return batchError{Id: id, Code: e.Code, Message: e.Message, SenderFault: e.Sender}
}

func (s *Service) sendMessageBatch(r *http.Request, body []byte) (any, error) {
	var in struct {
		QueueUrl string
		Entries  []sendInput
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	if len(in.Entries) == 0 || len(in.Entries) > 10 {
		return nil, &awsproto.Error{
			Status:    http.StatusBadRequest,
			Code:      "TooManyEntriesInBatchRequest",
			Message:   "Maximum number of entries per request are 10.",
			Sender:    true,
			QueryCode: "AWS.SimpleQueueService.TooManyEntriesInBatchRequest",
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	q, err := s.lookup(r, in.QueueUrl)
	if err != nil {
		return nil, err
	}
	successful, failed := []sendOutput{}, []batchError{}
	for _, e := range in.Entries {
		out, err := s.enqueue(q, e)
		if err != nil {
			failed = append(failed, toBatchError(e.Id, err))
			continue
		}
		successful = append(successful, out)
	}
	return map[string]any{"Successful": successful, "Failed": failed}, nil
}

type receivedMessage struct {
	MessageId              string
	ReceiptHandle          string
	Body                   string
	MD5OfBody              string
	MD5OfMessageAttributes string                      `json:",omitempty"`
	MessageAttributes      map[string]MessageAttribute `json:",omitempty"`
	Attributes             map[string]string           `json:",omitempty"`
}

func (s *Service) receiveMessage(r *http.Request, body []byte) (any, error) {
	var in struct {
		QueueUrl                    string
		MaxNumberOfMessages         int
		VisibilityTimeout           *int
		WaitTimeSeconds             *int
		AttributeNames              []string
		MessageSystemAttributeNames []string
		MessageAttributeNames       []string
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	if in.MaxNumberOfMessages == 0 {
		in.MaxNumberOfMessages = 1
	}
	if in.MaxNumberOfMessages < 1 || in.MaxNumberOfMessages > 10 {
		return nil, errInvalid(
			"Value %d for parameter MaxNumberOfMessages is invalid. Reason: Must be between 1 and 10, if provided.",
			in.MaxNumberOfMessages,
		)
	}
	s.mu.Lock()
	q, err := s.lookup(r, in.QueueUrl)
	if err != nil {
		s.mu.Unlock()
		return nil, err
	}
	wait := q.intAttr("ReceiveMessageWaitTimeSeconds")
	if in.WaitTimeSeconds != nil {
		wait = *in.WaitTimeSeconds
	}
	s.mu.Unlock()

	deadline := time.Now().Add(time.Duration(wait) * time.Second)
	sysAttrs := append(in.AttributeNames, in.MessageSystemAttributeNames...)
	for {
		s.mu.Lock()
		q, err = s.lookup(r, in.QueueUrl)
		if err != nil {
			s.mu.Unlock()
			return nil, err
		}
		got := s.take(q, in.MaxNumberOfMessages, in.VisibilityTimeout, sysAttrs, in.MessageAttributeNames)
		notify := s.notify
		s.mu.Unlock()
		if len(got) > 0 || !time.Now().Before(deadline) {
			if len(got) == 0 {
				return struct{}{}, nil
			}
			return map[string]any{"Messages": got}, nil
		}
		// Wake on a new message, or every 100ms to notice visibility timeouts and delays expiring.
		select {
		case <-notify:
		case <-time.After(min(100*time.Millisecond, time.Until(deadline))):
		case <-r.Context().Done():
			return struct{}{}, nil
		}
	}
}

// take marks up to n visible messages in flight and returns them. It is called with s.mu held.
func (s *Service) take(q *queue, n int, vt *int, sysAttrs, msgAttrs []string) []receivedMessage {
	now := time.Now()
	q.expire(now)
	visibility := q.intAttr("VisibilityTimeout")
	if vt != nil {
		visibility = *vt
	}
	maxReceives, dlq := s.redrive(q)
	busyGroups := map[string]bool{}
	if q.isFIFO() {
		for _, m := range q.messages {
			if m.inflight && m.visibleAt.After(now) {
				busyGroups[m.groupID] = true
			}
		}
	}
	var out []receivedMessage
	kept := q.messages[:0]
	for _, m := range q.messages {
		if len(out) >= n || m.visibleAt.After(now) || busyGroups[m.groupID] {
			kept = append(kept, m)
			continue
		}
		if dlq != nil && maxReceives > 0 && m.receiveCount >= maxReceives {
			m.inflight, m.visibleAt, m.receiveCount = false, now, 0
			dlq.messages = append(dlq.messages, m)
			continue
		}
		m.receiveCount++
		if m.firstReceive.IsZero() {
			m.firstReceive = now
		}
		m.inflight = true
		m.visibleAt = now.Add(time.Duration(visibility) * time.Second)
		m.receiptHandle = awsproto.RandomString(
			8,
			"abcdefghijklmnopqrstuvwxyz",
		) + "-" + m.ID + "-" + strconv.FormatInt(
			now.UnixNano(),
			36,
		)
		kept = append(kept, m)
		out = append(out, m.received(sysAttrs, msgAttrs))
	}
	q.messages = kept
	return out
}

// redrive returns a queue's maxReceiveCount and dead-letter queue, if it has one.
func (s *Service) redrive(q *queue) (int, *queue) {
	raw, ok := q.attributes["RedrivePolicy"]
	if !ok {
		return 0, nil
	}
	var rp struct {
		DeadLetterTargetArn string `json:"deadLetterTargetArn"`
		MaxReceiveCount     any    `json:"maxReceiveCount"`
	}
	if json.Unmarshal([]byte(raw), &rp) != nil {
		return 0, nil
	}
	n, _ := strconv.Atoi(fmt.Sprint(rp.MaxReceiveCount))
	return n, s.queueByARN(rp.DeadLetterTargetArn)
}

func (m *message) received(sysAttrs, msgAttrs []string) receivedMessage {
	rm := receivedMessage{MessageId: m.ID, ReceiptHandle: m.receiptHandle, Body: m.Body, MD5OfBody: m.MD5OfBody}
	if len(sysAttrs) > 0 {
		all := map[string]string{
			"SenderId":                         awsproto.AccountID,
			"SentTimestamp":                    strconv.FormatInt(m.sent.UnixMilli(), 10),
			"ApproximateReceiveCount":          strconv.Itoa(m.receiveCount),
			"ApproximateFirstReceiveTimestamp": strconv.FormatInt(m.firstReceive.UnixMilli(), 10),
		}
		if m.groupID != "" {
			all["MessageGroupId"] = m.groupID
			all["MessageDeduplicationId"] = m.deduplicationID
			all["SequenceNumber"] = m.sequenceNumber
		}
		if tr, ok := m.SystemAttributes["AWSTraceHeader"]; ok && tr.StringValue != nil {
			all["AWSTraceHeader"] = *tr.StringValue
		}
		rm.Attributes = map[string]string{}
		for _, name := range sysAttrs {
			for k, v := range all {
				if name == "All" || name == k {
					rm.Attributes[k] = v
				}
			}
		}
	}
	if len(msgAttrs) > 0 && len(m.Attributes) > 0 {
		sel := map[string]MessageAttribute{}
		for k, v := range m.Attributes {
			for _, want := range msgAttrs {
				if want == "All" || want == ".*" || want == k ||
					(strings.HasSuffix(want, ".*") && strings.HasPrefix(k, strings.TrimSuffix(want, "*"))) {
					sel[k] = v
				}
			}
		}
		if len(sel) > 0 {
			rm.MessageAttributes = sel
			rm.MD5OfMessageAttributes = attributesMD5(sel)
		}
	}
	return rm
}

func (q *queue) byReceipt(handle string) *message {
	for _, m := range q.messages {
		if m.receiptHandle == handle && handle != "" {
			return m
		}
	}
	return nil
}

func (q *queue) remove(handle string) bool {
	for i, m := range q.messages {
		if m.receiptHandle == handle && handle != "" {
			q.messages = append(q.messages[:i], q.messages[i+1:]...)
			return true
		}
	}
	return false
}

func receiptError() error {
	return &awsproto.Error{
		Status:    http.StatusBadRequest,
		Code:      "ReceiptHandleIsInvalid",
		Message:   "The input receipt handle is invalid.",
		Sender:    true,
		QueryCode: "ReceiptHandleIsInvalid",
	}
}

func (s *Service) deleteMessage(r *http.Request, body []byte) (any, error) {
	var in struct{ QueueUrl, ReceiptHandle string }
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	q, err := s.lookup(r, in.QueueUrl)
	if err != nil {
		return nil, err
	}
	if in.ReceiptHandle == "" {
		return nil, receiptError()
	}
	q.remove(in.ReceiptHandle) // deleting an already-deleted message succeeds, as on AWS
	return nil, nil
}

func (s *Service) deleteMessageBatch(r *http.Request, body []byte) (any, error) {
	var in struct {
		QueueUrl string
		Entries  []struct{ Id, ReceiptHandle string }
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	q, err := s.lookup(r, in.QueueUrl)
	if err != nil {
		return nil, err
	}
	type ok struct{ Id string }
	successful, failed := []ok{}, []batchError{}
	for _, e := range in.Entries {
		if e.ReceiptHandle == "" {
			failed = append(failed, toBatchError(e.Id, receiptError()))
			continue
		}
		q.remove(e.ReceiptHandle)
		successful = append(successful, ok{e.Id})
	}
	return map[string]any{"Successful": successful, "Failed": failed}, nil
}

func (s *Service) changeMessageVisibility(r *http.Request, body []byte) (any, error) {
	var in struct {
		QueueUrl, ReceiptHandle string
		VisibilityTimeout       int
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	q, err := s.lookup(r, in.QueueUrl)
	if err != nil {
		return nil, err
	}
	m := q.byReceipt(in.ReceiptHandle)
	if m == nil || !m.inflight {
		return nil, &awsproto.Error{
			Status:    http.StatusBadRequest,
			Code:      "MessageNotInflight",
			Message:   "Message is not in flight.",
			Sender:    true,
			QueryCode: "AWS.SimpleQueueService.MessageNotInflight",
		}
	}
	m.visibleAt = time.Now().Add(time.Duration(in.VisibilityTimeout) * time.Second)
	if in.VisibilityTimeout == 0 {
		m.inflight = false
		s.wake()
	}
	return nil, nil
}

// Deliver puts a message on the queue with this ARN, for other services (SNS).
func (s *Service) Deliver(queueARN, body string, attrs map[string]MessageAttribute, groupID, dedupID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	q := s.queueByARN(queueARN)
	if q == nil {
		return errNoQueue()
	}
	_, err := s.enqueue(
		q,
		sendInput{MessageBody: body, MessageAttributes: attrs, MessageGroupId: groupID, MessageDeduplicationId: dedupID},
	)
	return err
}

// ---- checksums ----

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func md5Hex(b []byte) string {
	sum := md5.Sum(b)
	return hex.EncodeToString(sum[:])
}

// attributesMD5 is the digest SQS returns for message attributes, which SDKs verify:
// for each attribute in name order, length-prefixed name, data type, a transport
// byte (1 string, 2 binary) and length-prefixed value.
func attributesMD5(attrs map[string]MessageAttribute) string {
	names := make([]string, 0, len(attrs))
	for k := range attrs {
		names = append(names, k)
	}
	sort.Strings(names)
	var buf bytes.Buffer
	writeLP := func(b []byte) {
		_ = binary.Write(&buf, binary.BigEndian, uint32(len(b)))
		buf.Write(b)
	}
	for _, name := range names {
		a := attrs[name]
		writeLP([]byte(name))
		writeLP([]byte(a.DataType))
		switch {
		case a.StringValue != nil:
			buf.WriteByte(1)
			writeLP([]byte(*a.StringValue))
		case a.BinaryValue != nil:
			buf.WriteByte(2)
			writeLP(a.BinaryValue)
		case len(a.StringListValues) > 0:
			buf.WriteByte(3)
			for _, v := range a.StringListValues {
				writeLP([]byte(v))
			}
		case len(a.BinaryListValues) > 0:
			buf.WriteByte(4)
			for _, v := range a.BinaryListValues {
				writeLP(v)
			}
		}
	}
	return md5Hex(buf.Bytes())
}
