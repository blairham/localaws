// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package logs

import (
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/localcloud-io/localcloud-aws/internal/awsproto"
)

// Metric and subscription filters are stored and listed, with their
// patterns checked, but they publish no metrics and deliver nothing.

type transformation struct {
	MetricName      string            `json:"metricName"`
	MetricNamespace string            `json:"metricNamespace"`
	MetricValue     string            `json:"metricValue"`
	DefaultValue    *float64          `json:"defaultValue,omitempty"`
	Dimensions      map[string]string `json:"dimensions,omitempty"`
	Unit            string            `json:"unit,omitempty"`
}

type metricFilter struct {
	FilterName            string           `json:"filterName"`
	FilterPattern         string           `json:"filterPattern"`
	LogGroupName          string           `json:"logGroupName"`
	MetricTransformations []transformation `json:"metricTransformations"`
	CreationTime          int64            `json:"creationTime"`
}

type subscription struct {
	FilterName     string `json:"filterName"`
	LogGroupName   string `json:"logGroupName"`
	FilterPattern  string `json:"filterPattern"`
	DestinationArn string `json:"destinationArn"`
	RoleArn        string `json:"roleArn,omitempty"`
	Distribution   string `json:"distribution"`
	CreationTime   int64  `json:"creationTime"`
}

func (s *Service) filterOps(ops map[string]awsproto.JSONOp) {
	ops["PutMetricFilter"] = s.putMetricFilter
	ops["DescribeMetricFilters"] = s.describeMetricFilters
	ops["DeleteMetricFilter"] = s.deleteMetricFilter
	ops["TestMetricFilter"] = s.testMetricFilter
	ops["PutSubscriptionFilter"] = s.putSubscriptionFilter
	ops["DescribeSubscriptionFilters"] = s.describeSubscriptionFilters
	ops["DeleteSubscriptionFilter"] = s.deleteSubscriptionFilter
}

func checkFilterName(name string) error {
	if name == "" || len(name) > maxNameLen || strings.ContainsAny(name, ":*") {
		return invalid("filterName %q must be 1 to %d characters and contain no ':' or '*'", name, maxNameLen)
	}
	return nil
}

func (s *Service) putMetricFilter(r *http.Request, body []byte) (any, error) {
	var in struct {
		LogGroupName, FilterName, FilterPattern string
		MetricTransformations                   []transformation
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	g, err := s.group(r, in.LogGroupName)
	if err != nil {
		return nil, err
	}
	if err := checkFilterName(in.FilterName); err != nil {
		return nil, err
	}
	if _, err := compile(in.FilterPattern); err != nil {
		return nil, err
	}
	if len(in.MetricTransformations) != 1 {
		return nil, invalid("metricTransformations must hold exactly one transformation")
	}
	t := in.MetricTransformations[0]
	if t.MetricName == "" || t.MetricNamespace == "" || t.MetricValue == "" {
		return nil, invalid("A metric transformation needs metricName, metricNamespace and metricValue")
	}
	created := millis(time.Now())
	if old, ok := g.metricFilters[in.FilterName]; ok {
		created = old.CreationTime
	}
	g.metricFilters[in.FilterName] = &metricFilter{
		FilterName: in.FilterName, FilterPattern: in.FilterPattern, MetricTransformations: in.MetricTransformations,
		CreationTime: created, LogGroupName: g.name,
	}
	return none, nil
}

func (s *Service) describeMetricFilters(r *http.Request, body []byte) (any, error) {
	var in struct {
		LogGroupName, FilterNamePrefix, MetricName, MetricNamespace, NextToken string
		Limit                                                                  int
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	if in.FilterNamePrefix != "" && in.LogGroupName == "" {
		return nil, invalid("filterNamePrefix needs logGroupName")
	}
	if (in.MetricName == "") != (in.MetricNamespace == "") {
		return nil, invalid("metricName and metricNamespace must be given together")
	}
	groups := s.regionGroups(awsproto.Region(r))
	if in.LogGroupName != "" {
		g, err := s.group(r, in.LogGroupName)
		if err != nil {
			return nil, err
		}
		groups = []*group{g}
	}
	var found []*metricFilter
	for _, g := range groups {
		for _, f := range g.metricFilters {
			if strings.HasPrefix(f.FilterName, in.FilterNamePrefix) && f.measures(in.MetricName, in.MetricNamespace) {
				found = append(found, f)
			}
		}
	}
	sort.Slice(found, func(i, j int) bool { return filterKey(found[i]) < filterKey(found[j]) })
	found, next, err := page(found, filterKey, in.NextToken, in.Limit, maxDescribe)
	if err != nil {
		return nil, err
	}
	return map[string]any{"metricFilters": nonNil(found), fieldNextToken: omitEmpty(next)}, nil
}

func filterKey(f *metricFilter) string { return f.LogGroupName + ":" + f.FilterName }

func (f *metricFilter) measures(name, namespace string) bool {
	if name == "" {
		return true
	}
	for _, t := range f.MetricTransformations {
		if t.MetricName == name && t.MetricNamespace == namespace {
			return true
		}
	}
	return false
}

// nonNil keeps an empty list a JSON [] rather than null.
func nonNil[T any](items []T) []T {
	if items == nil {
		return []T{}
	}
	return items
}

func (s *Service) deleteMetricFilter(r *http.Request, body []byte) (any, error) {
	var in struct{ LogGroupName, FilterName string }
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	g, err := s.group(r, in.LogGroupName)
	if err != nil {
		return nil, err
	}
	if _, ok := g.metricFilters[in.FilterName]; !ok {
		return nil, notFound("The specified metric filter does not exist.")
	}
	delete(g.metricFilters, in.FilterName)
	return none, nil
}

// testMetricFilter runs a pattern over sample messages: the cheapest way to
// check a pattern before relying on it.
func (s *Service) testMetricFilter(_ *http.Request, body []byte) (any, error) {
	var in struct {
		FilterPattern    string
		LogEventMessages []string
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	if len(in.LogEventMessages) == 0 || len(in.LogEventMessages) > 50 {
		return nil, invalid("logEventMessages must hold between 1 and 50 messages")
	}
	match, err := compile(in.FilterPattern)
	if err != nil {
		return nil, err
	}
	matches := []map[string]any{}
	for i, msg := range in.LogEventMessages {
		if match(msg) {
			matches = append(matches, map[string]any{
				"eventNumber": i + 1, "eventMessage": msg, "extractedValues": map[string]string{},
			})
		}
	}
	return map[string]any{"matches": matches}, nil
}

func (s *Service) putSubscriptionFilter(r *http.Request, body []byte) (any, error) {
	var in struct {
		LogGroupName, FilterName, FilterPattern, DestinationArn, RoleArn, Distribution string
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	g, err := s.group(r, in.LogGroupName)
	if err != nil {
		return nil, err
	}
	if err := checkFilterName(in.FilterName); err != nil {
		return nil, err
	}
	if _, err := compile(in.FilterPattern); err != nil {
		return nil, err
	}
	if !strings.HasPrefix(in.DestinationArn, "arn:") {
		return nil, invalid("destinationArn %q is not an ARN", in.DestinationArn)
	}
	switch in.Distribution {
	case "":
		in.Distribution = "ByLogStream"
	case "ByLogStream", "Random":
	default:
		return nil, invalid("distribution must be ByLogStream or Random, not %s", in.Distribution)
	}
	old, replacing := g.subscriptions[in.FilterName]
	if !replacing && len(g.subscriptions) >= maxSubscription {
		return nil, awsproto.Errorf(http.StatusBadRequest, "LimitExceededException",
			"Resource limit exceeded: a log group has at most %d subscription filters.", maxSubscription)
	}
	created := millis(time.Now())
	if replacing {
		created = old.CreationTime
	}
	g.subscriptions[in.FilterName] = &subscription{
		FilterName: in.FilterName, LogGroupName: g.name, FilterPattern: in.FilterPattern,
		DestinationArn: in.DestinationArn, RoleArn: in.RoleArn, Distribution: in.Distribution, CreationTime: created,
	}
	return none, nil
}

func (s *Service) describeSubscriptionFilters(r *http.Request, body []byte) (any, error) {
	var in struct {
		LogGroupName, FilterNamePrefix, NextToken string
		Limit                                     int
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	g, err := s.group(r, in.LogGroupName)
	if err != nil {
		return nil, err
	}
	var found []*subscription
	for _, f := range g.subscriptions {
		if strings.HasPrefix(f.FilterName, in.FilterNamePrefix) {
			found = append(found, f)
		}
	}
	sort.Slice(found, func(i, j int) bool { return found[i].FilterName < found[j].FilterName })
	name := func(f *subscription) string { return f.FilterName }
	found, next, err := page(found, name, in.NextToken, in.Limit, maxDescribe)
	if err != nil {
		return nil, err
	}
	return map[string]any{"subscriptionFilters": nonNil(found), fieldNextToken: omitEmpty(next)}, nil
}

func (s *Service) deleteSubscriptionFilter(r *http.Request, body []byte) (any, error) {
	var in struct{ LogGroupName, FilterName string }
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	g, err := s.group(r, in.LogGroupName)
	if err != nil {
		return nil, err
	}
	if _, ok := g.subscriptions[in.FilterName]; !ok {
		return nil, notFound("The specified subscription filter does not exist.")
	}
	delete(g.subscriptions, in.FilterName)
	return none, nil
}
