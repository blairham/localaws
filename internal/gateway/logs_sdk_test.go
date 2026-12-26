// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package gateway_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	cwl "github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs"
	cwltypes "github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs/types"
)

func logEvents(start time.Time, messages ...string) []cwltypes.InputLogEvent {
	out := make([]cwltypes.InputLogEvent, 0, len(messages))
	for i, m := range messages {
		out = append(out, cwltypes.InputLogEvent{
			Timestamp: aws.Int64(start.Add(time.Duration(i) * time.Second).UnixMilli()), Message: aws.String(m),
		})
	}
	return out
}

func messages[T any](events []T, msg func(T) *string) []string {
	out := make([]string, 0, len(events))
	for _, e := range events {
		out = append(out, *msg(e))
	}
	return out
}

func TestLogsGroupsAndStreams(t *testing.T) {
	cfg, _ := setup(t)
	c := cwl.NewFromConfig(cfg)

	for _, name := range []string{"/app/api", "/app/worker", "/infra/vpc"} {
		must(c.CreateLogGroup(ctx, &cwl.CreateLogGroupInput{
			LogGroupName: aws.String(name), Tags: map[string]string{"team": "core"},
		}))(t)
	}
	_, err := c.CreateLogGroup(ctx, &cwl.CreateLogGroupInput{LogGroupName: aws.String("/app/api")})
	wantCode(t, err, "ResourceAlreadyExistsException")
	_, err = c.CreateLogGroup(ctx, &cwl.CreateLogGroupInput{LogGroupName: aws.String("bad name")})
	wantCode(t, err, "InvalidParameterException")

	gs := must(c.DescribeLogGroups(ctx, &cwl.DescribeLogGroupsInput{LogGroupNamePrefix: aws.String("/app/")}))(t).LogGroups
	if len(gs) != 2 || *gs[0].LogGroupName != "/app/api" ||
		*gs[0].Arn != "arn:aws:logs:us-east-1:000000000000:log-group:/app/api:*" ||
		*gs[0].LogGroupArn != "arn:aws:logs:us-east-1:000000000000:log-group:/app/api" ||
		gs[0].LogGroupClass != cwltypes.LogGroupClassStandard {
		t.Fatalf("groups = %+v", gs)
	}
	gs = must(c.DescribeLogGroups(ctx, &cwl.DescribeLogGroupsInput{LogGroupNamePattern: aws.String("WORK")}))(t).LogGroups
	if len(gs) != 1 || *gs[0].LogGroupName != "/app/worker" {
		t.Fatalf("pattern match = %+v", gs)
	}
	n := 0
	for p := cwl.NewDescribeLogGroupsPaginator(c, &cwl.DescribeLogGroupsInput{Limit: aws.Int32(1)}); p.HasMorePages(); {
		n += len(must(p.NextPage(ctx))(t).LogGroups)
	}
	if n != 3 {
		t.Fatalf("paginated %d groups, want 3", n)
	}

	// Retention and tags.
	must(
		c.PutRetentionPolicy(
			ctx,
			&cwl.PutRetentionPolicyInput{LogGroupName: aws.String("/app/api"), RetentionInDays: aws.Int32(30)},
		),
	)(
		t,
	)
	_, err = c.PutRetentionPolicy(
		ctx,
		&cwl.PutRetentionPolicyInput{LogGroupName: aws.String("/app/api"), RetentionInDays: aws.Int32(31)},
	)
	wantCode(t, err, "InvalidParameterException")
	g := must(c.DescribeLogGroups(ctx, &cwl.DescribeLogGroupsInput{LogGroupNamePrefix: aws.String("/app/api")}))(t).LogGroups[0]
	if *g.RetentionInDays != 30 {
		t.Fatalf("retention = %d", *g.RetentionInDays)
	}
	must(c.TagResource(ctx, &cwl.TagResourceInput{ResourceArn: g.LogGroupArn, Tags: map[string]string{"env": "dev"}}))(t)
	must(c.UntagResource(ctx, &cwl.UntagResourceInput{ResourceArn: g.LogGroupArn, TagKeys: []string{"team"}}))(t)
	tags := must(c.ListTagsForResource(ctx, &cwl.ListTagsForResourceInput{ResourceArn: g.LogGroupArn}))(t).Tags
	if len(tags) != 1 || tags["env"] != "dev" {
		t.Fatalf("tags = %v", tags)
	}

	// Streams, ordered by name or by last event.
	group := aws.String("/app/api")
	for _, s := range []string{"b", "a", "c"} {
		must(c.CreateLogStream(ctx, &cwl.CreateLogStreamInput{LogGroupName: group, LogStreamName: aws.String(s)}))(t)
	}
	_, err = c.CreateLogStream(ctx, &cwl.CreateLogStreamInput{LogGroupName: group, LogStreamName: aws.String("a")})
	wantCode(t, err, "ResourceAlreadyExistsException")
	_, err = c.CreateLogStream(
		ctx,
		&cwl.CreateLogStreamInput{LogGroupName: aws.String("/nope"), LogStreamName: aws.String("a")},
	)
	wantCode(t, err, "ResourceNotFoundException")
	now := time.Now().Add(-time.Minute)
	must(
		c.PutLogEvents(
			ctx,
			&cwl.PutLogEventsInput{LogGroupName: group, LogStreamName: aws.String("c"), LogEvents: logEvents(now, "x")},
		),
	)(
		t,
	)
	must(
		c.PutLogEvents(
			ctx,
			&cwl.PutLogEventsInput{
				LogGroupName:  group,
				LogStreamName: aws.String("a"),
				LogEvents:     logEvents(now.Add(time.Second), "y"),
			},
		),
	)(
		t,
	)
	streams := must(c.DescribeLogStreams(ctx, &cwl.DescribeLogStreamsInput{
		LogGroupName: group, OrderBy: cwltypes.OrderByLastEventTime, Descending: aws.Bool(true),
	}))(t).LogStreams
	if got := messages(
		streams,
		func(s cwltypes.LogStream) *string { return s.LogStreamName },
	); !slices.Equal(
		got,
		[]string{"a", "c", "b"},
	) {
		t.Fatalf("streams by last event, descending = %v", got)
	}
	if streams[0].LastEventTimestamp == nil || streams[0].FirstEventTimestamp == nil {
		t.Fatalf("stream a = %+v", streams[0])
	}
	_, err = c.DescribeLogStreams(ctx, &cwl.DescribeLogStreamsInput{
		LogGroupName: group, OrderBy: cwltypes.OrderByLastEventTime, LogStreamNamePrefix: aws.String("a"),
	})
	wantCode(t, err, "InvalidParameterException")

	must(c.DeleteLogStream(ctx, &cwl.DeleteLogStreamInput{LogGroupName: group, LogStreamName: aws.String("b")}))(t)
	must(c.DeleteLogGroup(ctx, &cwl.DeleteLogGroupInput{LogGroupName: aws.String("/infra/vpc")}))(t)
	_, err = c.DeleteLogGroup(ctx, &cwl.DeleteLogGroupInput{LogGroupName: aws.String("/infra/vpc")})
	wantCode(t, err, "ResourceNotFoundException")

	// Groups are regional.
	west := cfg.Copy()
	west.Region = "us-west-2"
	if gs := must(
		cwl.NewFromConfig(west).DescribeLogGroups(ctx, &cwl.DescribeLogGroupsInput{}),
	)(
		t,
	).LogGroups; len(
		gs,
	) != 0 {
		t.Fatalf("us-west-2 groups = %+v", gs)
	}
}

func TestLogsEvents(t *testing.T) {
	cfg, _ := setup(t)
	c := cwl.NewFromConfig(cfg)
	group, stream := aws.String("/app"), aws.String("main")
	must(c.CreateLogGroup(ctx, &cwl.CreateLogGroupInput{LogGroupName: group}))(t)
	must(c.CreateLogStream(ctx, &cwl.CreateLogStreamInput{LogGroupName: group, LogStreamName: stream}))(t)

	// A batch out of order is stored in order; too old and too new events
	// are refused by index.
	start := time.Now().Add(-time.Hour)
	batch := logEvents(start, "m0", "m1", "m2", "m3", "m4")
	batch[0], batch[4] = batch[4], batch[0]
	old := time.Now().Add(-15 * 24 * time.Hour).UnixMilli()
	_, err := c.PutLogEvents(
		ctx,
		&cwl.PutLogEventsInput{LogGroupName: group, LogStreamName: stream, LogEvents: append(batch,
			cwltypes.InputLogEvent{Timestamp: aws.Int64(old), Message: aws.String("ancient")})},
	)
	wantCode(t, err, "InvalidParameterException") // a batch may not span more than 24 hours
	put := must(
		c.PutLogEvents(ctx, &cwl.PutLogEventsInput{LogGroupName: group, LogStreamName: stream, LogEvents: append(
			batch,
			cwltypes.InputLogEvent{
				Timestamp: aws.Int64(time.Now().Add(3 * time.Hour).UnixMilli()),
				Message:   aws.String("future"),
			},
		)}),
	)(
		t,
	)
	if put.RejectedLogEventsInfo == nil || *put.RejectedLogEventsInfo.TooNewLogEventStartIndex != 5 {
		t.Fatalf("rejected = %+v", put.RejectedLogEventsInfo)
	}

	// GetLogEvents reads the tail by default and the head on request.
	tail := must(
		c.GetLogEvents(ctx, &cwl.GetLogEventsInput{LogGroupName: group, LogStreamName: stream, Limit: aws.Int32(2)}),
	)(
		t,
	)
	if got := messages(
		tail.Events,
		func(e cwltypes.OutputLogEvent) *string { return e.Message },
	); !slices.Equal(
		got,
		[]string{"m3", "m4"},
	) {
		t.Fatalf("tail = %v", got)
	}
	back := must(
		c.GetLogEvents(
			ctx,
			&cwl.GetLogEventsInput{
				LogGroupName:  group,
				LogStreamName: stream,
				Limit:         aws.Int32(2),
				NextToken:     tail.NextBackwardToken,
			},
		),
	)(
		t,
	)
	if got := messages(
		back.Events,
		func(e cwltypes.OutputLogEvent) *string { return e.Message },
	); !slices.Equal(
		got,
		[]string{"m1", "m2"},
	) {
		t.Fatalf("page before the tail = %v", got)
	}
	var all []string
	p := cwl.NewGetLogEventsPaginator(c, &cwl.GetLogEventsInput{
		LogGroupName: group, LogStreamName: stream, StartFromHead: aws.Bool(true), Limit: aws.Int32(2),
	}, func(o *cwl.GetLogEventsPaginatorOptions) { o.StopOnDuplicateToken = true })
	for pages := 0; p.HasMorePages(); pages++ {
		if pages > 10 {
			t.Fatal("GetLogEvents paginator does not stop")
		}
		all = append(
			all,
			messages(must(p.NextPage(ctx))(t).Events, func(e cwltypes.OutputLogEvent) *string { return e.Message })...,
		)
	}
	if !slices.Equal(all, []string{"m0", "m1", "m2", "m3", "m4"}) {
		t.Fatalf("all events from the head = %v", all)
	}
	window := must(c.GetLogEvents(ctx, &cwl.GetLogEventsInput{
		LogGroupName: group, LogStreamName: stream, StartFromHead: aws.Bool(true),
		StartTime: aws.Int64(start.Add(time.Second).UnixMilli()), EndTime: aws.Int64(start.Add(3 * time.Second).UnixMilli()),
	}))(t)
	if got := messages(
		window.Events,
		func(e cwltypes.OutputLogEvent) *string { return e.Message },
	); !slices.Equal(
		got,
		[]string{"m1", "m2"},
	) {
		t.Fatalf("events in [1s, 3s) = %v", got)
	}

	// FilterLogEvents interleaves streams and applies the pattern.
	must(c.CreateLogStream(ctx, &cwl.CreateLogStreamInput{LogGroupName: group, LogStreamName: aws.String("json")}))(t)
	must(
		c.PutLogEvents(
			ctx,
			&cwl.PutLogEventsInput{
				LogGroupName:  group,
				LogStreamName: aws.String("json"),
				LogEvents: logEvents(start.Add(1500*time.Millisecond),
					`{"level":"error","latency":250,"user":{"id":"u-1"}}`,
					`{"level":"info","latency":20,"user":{"id":"u-2"}}`,
					`ERROR plain text`,
				),
			},
		),
	)(
		t,
	)
	filter := func(pattern string, opts ...func(*cwl.FilterLogEventsInput)) []string {
		t.Helper()
		in := &cwl.FilterLogEventsInput{LogGroupName: group, FilterPattern: aws.String(pattern)}
		for _, o := range opts {
			o(in)
		}
		var out []string
		for p := cwl.NewFilterLogEventsPaginator(c, in); p.HasMorePages(); {
			out = append(
				out,
				messages(must(p.NextPage(ctx))(t).Events, func(e cwltypes.FilteredLogEvent) *string { return e.Message })...,
			)
		}
		return out
	}
	if got := filter(""); len(got) != 8 || got[0] != "m0" || got[1] != "m1" || !strings.Contains(got[2], `"error"`) {
		t.Fatalf("all events interleaved = %v", got)
	}
	if got := filter("", func(in *cwl.FilterLogEventsInput) { in.Limit = aws.Int32(3) }); len(got) != 8 {
		t.Fatalf("paginated filter returned %d events, want 8", len(got))
	}
	if got := filter("ERROR"); !slices.Equal(got, []string{"ERROR plain text"}) {
		t.Fatalf("ERROR = %v", got)
	}
	if got := filter(`{ $.level = "error" && $.latency > 100 }`); len(got) != 1 || !strings.Contains(got[0], "u-1") {
		t.Fatalf("JSON pattern = %v", got)
	}
	if got := filter(
		`{ $.user.id = "u-*" }`,
		func(in *cwl.FilterLogEventsInput) { in.LogStreamNames = []string{"json"} },
	); len(
		got,
	) != 2 {
		t.Fatalf("wildcard on a nested field = %v", got)
	}
	if got := filter(
		"?m1 ?m3",
		func(in *cwl.FilterLogEventsInput) { in.LogStreamNamePrefix = aws.String("ma") },
	); !slices.Equal(
		got,
		[]string{"m1", "m3"},
	) {
		t.Fatalf("alternatives = %v", got)
	}
	_, err = c.FilterLogEvents(
		ctx,
		&cwl.FilterLogEventsInput{LogGroupName: group, FilterPattern: aws.String("[ip, user]")},
	)
	wantCode(t, err, "InvalidParameterException")
}

func TestLogsFilters(t *testing.T) {
	cfg, _ := setup(t)
	c := cwl.NewFromConfig(cfg)
	group := aws.String("/app")
	must(c.CreateLogGroup(ctx, &cwl.CreateLogGroupInput{LogGroupName: group}))(t)

	must(c.PutMetricFilter(ctx, &cwl.PutMetricFilterInput{
		LogGroupName: group, FilterName: aws.String("errors"), FilterPattern: aws.String("ERROR"),
		MetricTransformations: []cwltypes.MetricTransformation{{
			MetricName: aws.String("Errors"), MetricNamespace: aws.String("App"), MetricValue: aws.String("1"),
		}},
	}))(t)
	mf := must(c.DescribeMetricFilters(ctx, &cwl.DescribeMetricFiltersInput{
		MetricName: aws.String("Errors"), MetricNamespace: aws.String("App"),
	}))(t).MetricFilters
	if len(mf) != 1 || *mf[0].FilterName != "errors" || *mf[0].LogGroupName != "/app" ||
		*mf[0].MetricTransformations[0].MetricValue != "1" {
		t.Fatalf("metric filters = %+v", mf)
	}
	if g := must(c.DescribeLogGroups(ctx, &cwl.DescribeLogGroupsInput{}))(t).LogGroups[0]; *g.MetricFilterCount != 1 {
		t.Fatalf("metricFilterCount = %d", *g.MetricFilterCount)
	}
	must(c.DeleteMetricFilter(ctx, &cwl.DeleteMetricFilterInput{LogGroupName: group, FilterName: aws.String("errors")}))(t)
	_, err := c.DeleteMetricFilter(
		ctx,
		&cwl.DeleteMetricFilterInput{LogGroupName: group, FilterName: aws.String("errors")},
	)
	wantCode(t, err, "ResourceNotFoundException")

	tm := must(c.TestMetricFilter(ctx, &cwl.TestMetricFilterInput{
		FilterPattern:    aws.String(`{ $.status >= 500 }`),
		LogEventMessages: []string{`{"status":200}`, `{"status":503}`, `not json`, `{"status":500}`},
	}))(t).Matches
	if len(tm) != 2 || tm[0].EventNumber != 2 || *tm[1].EventMessage != `{"status":500}` {
		t.Fatalf("TestMetricFilter matches = %+v", tm)
	}

	for i := range 2 {
		must(c.PutSubscriptionFilter(ctx, &cwl.PutSubscriptionFilterInput{
			LogGroupName: group, FilterName: aws.String(fmt.Sprintf("sub-%d", i)), FilterPattern: aws.String(""),
			DestinationArn: aws.String("arn:aws:lambda:us-east-1:000000000000:function:ship"),
		}))(t)
	}
	_, err = c.PutSubscriptionFilter(ctx, &cwl.PutSubscriptionFilterInput{
		LogGroupName: group, FilterName: aws.String("sub-2"), FilterPattern: aws.String(""),
		DestinationArn: aws.String("arn:aws:lambda:us-east-1:000000000000:function:ship"),
	})
	wantCode(t, err, "LimitExceededException")
	subs := must(
		c.DescribeSubscriptionFilters(ctx, &cwl.DescribeSubscriptionFiltersInput{LogGroupName: group}),
	)(
		t,
	).SubscriptionFilters
	if len(subs) != 2 || subs[0].Distribution != cwltypes.DistributionByLogStream {
		t.Fatalf("subscription filters = %+v", subs)
	}
	must(
		c.DeleteSubscriptionFilter(
			ctx,
			&cwl.DeleteSubscriptionFilterInput{LogGroupName: group, FilterName: aws.String("sub-0")},
		),
	)(
		t,
	)
	if subs := must(
		c.DescribeSubscriptionFilters(ctx, &cwl.DescribeSubscriptionFiltersInput{LogGroupName: group}),
	)(
		t,
	).SubscriptionFilters; len(
		subs,
	) != 1 {
		t.Fatalf("after delete, subscription filters = %+v", subs)
	}
}
