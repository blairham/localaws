// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package events

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// transform is the body a target receives: its constant Input, the part
// of the event its InputPath selects, its InputTransformer's template
// filled from the event, or else the whole event.
func transform(d delivery) (string, error) {
	t := d.target
	switch {
	case t.Input != "":
		return t.Input, nil
	case t.InputPath != "":
		v, err := selectPath(d.event, t.InputPath)
		if err != nil {
			return "", err
		}
		b, err := json.Marshal(v)
		return string(b), err
	case t.InputTransformer != nil:
		return fill(d, t.InputTransformer)
	}
	return string(d.event), nil
}

// selectPath evaluates the JSONPath subset EventBridge's paths use: $,
// then .name or [index] steps. A missing step selects nothing (null).
func selectPath(event []byte, path string) (any, error) {
	var v any
	if err := json.Unmarshal(event, &v); err != nil {
		return nil, err
	}
	rest, ok := strings.CutPrefix(path, "$")
	if !ok {
		return nil, fmt.Errorf("path %q does not start with $", path)
	}
	for rest != "" {
		var err error
		v, rest, err = step(v, rest)
		if err != nil {
			return nil, fmt.Errorf("path %q: %w", path, err)
		}
	}
	return v, nil
}

// step applies a path's first .name or [index] step to v.
func step(v any, rest string) (any, string, error) {
	switch rest[0] {
	case '.':
		rest = rest[1:]
		end := strings.IndexAny(rest, ".[")
		if end < 0 {
			end = len(rest)
		}
		return member(v, rest[:end]), rest[end:], nil
	case '[':
		end := strings.IndexByte(rest, ']')
		if end < 0 {
			return nil, "", errors.New("unclosed [")
		}
		key := strings.Trim(rest[1:end], `'"`)
		if i, err := strconv.Atoi(key); err == nil {
			return element(v, i), rest[end+1:], nil
		}
		return member(v, key), rest[end+1:], nil
	}
	return nil, "", errors.New("a step must start with . or [")
}

func member(v any, key string) any {
	if obj, ok := v.(map[string]any); ok {
		return obj[key]
	}
	return nil
}

func element(v any, i int) any {
	if arr, ok := v.([]any); ok && i >= 0 && i < len(arr) {
		return arr[i]
	}
	return nil
}

var placeholder = regexp.MustCompile(`<([A-Za-z0-9_.\-]+)>`)

// fill substitutes a template's <name> placeholders. A string value goes
// in as its text, so a template quotes it ("<state>") to make JSON, as
// EventBridge's do; any other value goes in as JSON.
func fill(d delivery, it *InputTransformer) (string, error) {
	values := map[string]string{
		"aws.events.rule-name":            d.rule,
		"aws.events.event.ingestion-time": d.at.UTC().Format("2006-01-02T15:04:05Z"),
		"aws.events.event.json":           string(d.event),
		"aws.events.event":                string(d.event),
	}
	for name, path := range it.InputPathsMap {
		v, err := selectPath(d.event, path)
		if err != nil {
			return "", fmt.Errorf("InputPathsMap %s: %w", name, err)
		}
		if s, ok := v.(string); ok {
			values[name] = s
			continue
		}
		b, err := json.Marshal(v)
		if err != nil {
			return "", err
		}
		values[name] = string(b)
	}
	return placeholder.ReplaceAllStringFunc(it.InputTemplate, func(m string) string {
		if v, ok := values[m[1:len(m)-1]]; ok {
			return v
		}
		return m
	}), nil
}
