// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package gateway_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/eventbridge"
	ebtypes "github.com/aws/aws-sdk-go-v2/service/eventbridge/types"
	"github.com/aws/aws-sdk-go-v2/service/sns"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
)

// receive drains a queue's messages without waiting.
func receive(t *testing.T, q *sqs.Client, url *string) []string {
	t.Helper()
	out := must(q.ReceiveMessage(ctx, &sqs.ReceiveMessageInput{QueueUrl: url, MaxNumberOfMessages: 10}))(t)
	bodies := make([]string, 0, len(out.Messages))
	for _, m := range out.Messages {
		bodies = append(bodies, *m.Body)
	}
	return bodies
}

func queue(t *testing.T, q *sqs.Client, name string) (*string, string) {
	t.Helper()
	url := must(q.CreateQueue(ctx, &sqs.CreateQueueInput{QueueName: aws.String(name)}))(t).QueueUrl
	return url, "arn:aws:sqs:us-east-1:000000000000:" + name
}

func TestEventBridge(t *testing.T) {
	cfg, _ := setup(t)
	eb, q, n := eventbridge.NewFromConfig(cfg), sqs.NewFromConfig(cfg), sns.NewFromConfig(cfg)

	placedURL, placedARN := queue(t, q, "placed")
	bigURL, bigARN := queue(t, q, "big-orders")
	shapedURL, shapedARN := queue(t, q, "shaped")
	viaTopicURL, viaTopicARN := queue(t, q, "via-topic")
	topic := must(n.CreateTopic(ctx, &sns.CreateTopicInput{Name: aws.String("orders")}))(t).TopicArn
	must(n.Subscribe(ctx, &sns.SubscribeInput{
		TopicArn: topic, Protocol: aws.String("sqs"), Endpoint: aws.String(viaTopicARN),
		Attributes: map[string]string{"RawMessageDelivery": "true"},
	}))(t)

	// The default bus exists without being made.
	def := must(eb.DescribeEventBus(ctx, &eventbridge.DescribeEventBusInput{}))(t)
	if aws.ToString(def.Name) != "default" ||
		aws.ToString(def.Arn) != "arn:aws:events:us-east-1:000000000000:event-bus/default" {
		t.Errorf("default bus = %s %s", aws.ToString(def.Name), aws.ToString(def.Arn))
	}

	must(eb.PutRule(ctx, &eventbridge.PutRuleInput{
		Name: aws.String("placed"), EventPattern: aws.String(`{"source":["shop.orders"],"detail-type":["Order Placed"]}`),
	}))(t)
	must(eb.PutRule(ctx, &eventbridge.PutRuleInput{
		Name: aws.String("big"), EventPattern: aws.String(`{"detail":{"total":[{"numeric":[">=",100]}]}}`),
	}))(t)
	put := must(eb.PutTargets(ctx, &eventbridge.PutTargetsInput{Rule: aws.String("placed"), Targets: []ebtypes.Target{
		{Id: aws.String("q"), Arn: aws.String(placedARN)},
		{Id: aws.String("shaped"), Arn: aws.String(shapedARN), InputTransformer: &ebtypes.InputTransformer{
			InputPathsMap: map[string]string{"id": "$.detail.id", "total": "$.detail.total"},
			InputTemplate: aws.String(`{"order":"<id>","total":<total>,"rule":"<aws.events.rule-name>"}`),
		}},
		{Id: aws.String("topic"), Arn: topic, InputPath: aws.String("$.detail")},
	}}))(t)
	if put.FailedEntryCount != 0 {
		t.Fatalf("PutTargets failed entries: %+v", put.FailedEntries)
	}
	must(eb.PutTargets(ctx, &eventbridge.PutTargetsInput{Rule: aws.String("big"), Targets: []ebtypes.Target{
		{Id: aws.String("q"), Arn: aws.String(bigARN), Input: aws.String(`{"alert":"big order"}`)},
	}}))(t)

	out := must(eb.PutEvents(ctx, &eventbridge.PutEventsInput{Entries: []ebtypes.PutEventsRequestEntry{
		{
			Source:     aws.String("shop.orders"),
			DetailType: aws.String("Order Placed"),
			Detail:     aws.String(`{"id":"o-1","total":25}`),
		},
		{
			Source:     aws.String("shop.orders"),
			DetailType: aws.String("Order Placed"),
			Detail:     aws.String(`{"id":"o-2","total":150}`),
		},
		{Source: aws.String("shop.billing"), DetailType: aws.String("Invoice"), Detail: aws.String(`{"total":5}`)},
		{Source: aws.String("shop.orders"), DetailType: aws.String("Order Placed"), Detail: aws.String(`not json`)},
		{DetailType: aws.String("x"), Detail: aws.String(`{}`)},
	}}))(t)
	if out.FailedEntryCount != 2 || aws.ToString(out.Entries[3].ErrorCode) != "MalformedDetail" ||
		aws.ToString(out.Entries[4].ErrorCode) != "InvalidArgument" || aws.ToString(out.Entries[0].EventId) == "" {
		t.Errorf("PutEvents = %d failed, entries %+v", out.FailedEntryCount, out.Entries)
	}

	placed := receive(t, q, placedURL)
	if len(placed) != 2 {
		t.Fatalf("placed queue got %d events, want the 2 placed orders: %v", len(placed), placed)
	}
	var ev struct {
		Source, Account, Region string
		DetailType              string `json:"detail-type"`
		Detail                  struct{ ID string }
		Resources               []string
	}
	if err := json.Unmarshal([]byte(placed[0]), &ev); err != nil {
		t.Fatal(err)
	}
	if ev.Source != "shop.orders" || ev.DetailType != "Order Placed" || ev.Account != "000000000000" ||
		ev.Region != "us-east-1" || ev.Resources == nil || !strings.HasPrefix(ev.Detail.ID, "o-") {
		t.Errorf("event = %s", placed[0])
	}
	if got := receive(t, q, bigURL); len(got) != 1 || got[0] != `{"alert":"big order"}` {
		t.Errorf("big-orders got %v, want the constant Input once (only o-2 is >= 100)", got)
	}
	shaped := strings.Join(receive(t, q, shapedURL), "\n")
	if !strings.Contains(shaped, `{"order":"o-1","total":25,"rule":"placed"}`) ||
		!strings.Contains(shaped, `"order":"o-2"`) {
		t.Errorf("transformed input = %s", shaped)
	}
	viaTopic := strings.Join(receive(t, q, viaTopicURL), "\n")
	if !strings.Contains(viaTopic, `{"id":"o-1","total":25}`) {
		t.Errorf("SNS target with InputPath $.detail delivered %q", viaTopic)
	}

	// A disabled rule delivers nothing.
	must(eb.DisableRule(ctx, &eventbridge.DisableRuleInput{Name: aws.String("big")}))(t)
	must(eb.PutEvents(ctx, &eventbridge.PutEventsInput{Entries: []ebtypes.PutEventsRequestEntry{
		{Source: aws.String("shop.orders"), DetailType: aws.String("Refund"), Detail: aws.String(`{"total":500}`)},
	}}))(t)
	if got := receive(t, q, bigURL); len(got) != 0 {
		t.Errorf("a disabled rule delivered %v", got)
	}
	r := must(eb.DescribeRule(ctx, &eventbridge.DescribeRuleInput{Name: aws.String("big")}))(t)
	if r.State != ebtypes.RuleStateDisabled || !strings.HasSuffix(aws.ToString(r.Arn), ":rule/big") {
		t.Errorf("DescribeRule = %s %s", r.State, aws.ToString(r.Arn))
	}

	// Custom buses keep their own rules.
	busARN := must(eb.CreateEventBus(ctx, &eventbridge.CreateEventBusInput{Name: aws.String("audit")}))(t).EventBusArn
	_, err := eb.CreateEventBus(ctx, &eventbridge.CreateEventBusInput{Name: aws.String("audit")})
	wantCode(t, err, "ResourceAlreadyExistsException")
	auditURL, auditARN := queue(t, q, "audit")
	rule := must(eb.PutRule(ctx, &eventbridge.PutRuleInput{
		Name: aws.String("everything"), EventBusName: busARN, EventPattern: aws.String(`{"source":[{"prefix":""}]}`),
	}))(t)
	if !strings.HasSuffix(aws.ToString(rule.RuleArn), ":rule/audit/everything") {
		t.Errorf("rule on a custom bus = %s", aws.ToString(rule.RuleArn))
	}
	must(eb.PutTargets(ctx, &eventbridge.PutTargetsInput{
		Rule: aws.String("everything"), EventBusName: aws.String("audit"),
		Targets: []ebtypes.Target{{Id: aws.String("q"), Arn: aws.String(auditARN)}},
	}))(t)
	must(eb.PutEvents(ctx, &eventbridge.PutEventsInput{Entries: []ebtypes.PutEventsRequestEntry{
		{
			Source:       aws.String("anything"),
			DetailType:   aws.String("x"),
			Detail:       aws.String(`{}`),
			EventBusName: aws.String("audit"),
		},
	}}))(t)
	if got := receive(t, q, auditURL); len(got) != 1 {
		t.Errorf("audit bus delivered %d events, want 1", len(got))
	}
	if got := receive(t, q, placedURL); len(got) != 0 {
		t.Errorf("an event on the audit bus reached a default-bus rule: %v", got)
	}

	// Errors the SDK matches on.
	_, err = eb.PutRule(
		ctx,
		&eventbridge.PutRuleInput{Name: aws.String("bad"), EventPattern: aws.String(`{"source":"x"}`)},
	)
	wantCode(t, err, "InvalidEventPatternException")
	_, err = eb.DescribeRule(ctx, &eventbridge.DescribeRuleInput{Name: aws.String("nope")})
	wantCode(t, err, "ResourceNotFoundException")
	_, err = eb.DeleteRule(ctx, &eventbridge.DeleteRuleInput{Name: aws.String("placed")})
	wantCode(t, err, "ValidationException")
	_, err = eb.DeleteEventBus(ctx, &eventbridge.DeleteEventBusInput{Name: aws.String("default")})
	wantCode(t, err, "ValidationException")

	targets := must(eb.ListTargetsByRule(ctx, &eventbridge.ListTargetsByRuleInput{Rule: aws.String("placed")}))(t).Targets
	if len(targets) != 3 || targets[1].InputTransformer == nil || aws.ToString(targets[2].InputPath) != "$.detail" {
		t.Errorf("ListTargetsByRule = %+v", targets)
	}
	names := must(
		eb.ListRuleNamesByTarget(ctx, &eventbridge.ListRuleNamesByTargetInput{TargetArn: aws.String(placedARN)}),
	)(
		t,
	).RuleNames
	if strings.Join(names, ",") != "placed" {
		t.Errorf("ListRuleNamesByTarget = %v", names)
	}
	rules := must(eb.ListRules(ctx, &eventbridge.ListRulesInput{Limit: aws.Int32(1)}))(t)
	if len(rules.Rules) != 1 || rules.NextToken == nil {
		t.Errorf("ListRules page = %d rules, token %v", len(rules.Rules), rules.NextToken)
	}
	must(eb.RemoveTargets(ctx, &eventbridge.RemoveTargetsInput{Rule: aws.String("big"), Ids: []string{"q"}}))(t)
	must(eb.DeleteRule(ctx, &eventbridge.DeleteRuleInput{Name: aws.String("big")}))(t)

	must(
		eb.TagResource(
			ctx,
			&eventbridge.TagResourceInput{
				ResourceARN: busARN,
				Tags:        []ebtypes.Tag{{Key: aws.String("team"), Value: aws.String("ops")}},
			},
		),
	)(
		t,
	)
	tags := must(eb.ListTagsForResource(ctx, &eventbridge.ListTagsForResourceInput{ResourceARN: busARN}))(t).Tags
	if len(tags) != 1 || aws.ToString(tags[0].Value) != "ops" {
		t.Errorf("tags = %+v", tags)
	}

	match := must(eb.TestEventPattern(ctx, &eventbridge.TestEventPatternInput{
		EventPattern: aws.String(`{"detail":{"total":[{"numeric":[">",10]}]}}`),
		Event: aws.String(`{"id":"1","account":"000000000000","source":"s","time":"2026-12-26T00:00:00Z",` +
			`"region":"us-east-1","resources":[],"detail-type":"d","detail":{"total":11}}`),
	}))(t)
	if !match.Result {
		t.Error("TestEventPattern did not match")
	}
}
