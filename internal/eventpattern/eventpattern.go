// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package eventpattern is EventBridge's event pattern language: a JSON
// object mirroring the event's shape whose leaves are arrays of the values a
// field may have. A value is a string, a number, a boolean or null to match
// exactly, or a filter: prefix, suffix, equals-ignore-case, wildcard,
// anything-but, numeric, exists and cidr. "$or" holds alternative patterns.
// Every field in a pattern must match; a field matches when any of its
// values does, and an event field that is an array matches when any of its
// elements does.
package eventpattern

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/netip"
	"strings"
)

// Pattern is a parsed, validated event pattern.
type Pattern struct {
	fields map[string]field
	or     []*Pattern
}

// field is one key of a pattern: a nested pattern or a list of values.
type field struct {
	nested *Pattern
	values []matcher
}

// matcher matches one event value; present is false when the field is
// absent, in which case only exists:false matches.
type matcher func(v any, present bool) bool

// Error is an invalid pattern, worded as EventBridge's
// InvalidEventPatternException is.
type Error struct{ Reason string }

func (e *Error) Error() string { return "Event pattern is not valid. Reason: " + e.Reason }

func invalid(format string, a ...any) error { return &Error{Reason: fmt.Sprintf(format, a...)} }

// Parse validates a pattern document.
func Parse(doc string) (*Pattern, error) {
	dec := json.NewDecoder(strings.NewReader(doc))
	dec.UseNumber()
	var root any
	if err := dec.Decode(&root); err != nil {
		return nil, invalid("Filter is not valid JSON: %v", err)
	}
	if dec.More() {
		return nil, invalid("Filter is not valid JSON: trailing data")
	}
	obj, ok := root.(map[string]any)
	if !ok {
		return nil, invalid("Filter is not an object")
	}
	if len(obj) == 0 {
		return nil, invalid("Empty objects are not allowed")
	}
	return parseObject(obj, "")
}

// The filter names a value's object may use.
const (
	opPrefix     = "prefix"
	opSuffix     = "suffix"
	opIgnoreCase = "equals-ignore-case"
	opWildcard   = "wildcard"
	opExists     = "exists"
	opNumeric    = "numeric"
	opAnythingBt = "anything-but"
	opCIDR       = "cidr"
)

func parseObject(obj map[string]any, path string) (*Pattern, error) {
	p := &Pattern{fields: map[string]field{}}
	for key, v := range obj {
		at := join(path, key)
		if key == "$or" {
			alts, err := parseOr(v, path, at)
			if err != nil {
				return nil, err
			}
			p.or = alts
			continue
		}
		f, err := parseField(v, at)
		if err != nil {
			return nil, err
		}
		p.fields[key] = f
	}
	return p, nil
}

func parseOr(v any, path, at string) ([]*Pattern, error) {
	alts, ok := v.([]any)
	if !ok || len(alts) < 2 {
		return nil, invalid("Value of $or must be an array of at least two patterns at %s", at)
	}
	out := make([]*Pattern, 0, len(alts))
	for _, alt := range alts {
		o, ok := alt.(map[string]any)
		if !ok || len(o) == 0 {
			return nil, invalid("Each $or alternative must be a non-empty object at %s", at)
		}
		sub, err := parseObject(o, path)
		if err != nil {
			return nil, err
		}
		out = append(out, sub)
	}
	return out, nil
}

func parseField(v any, at string) (field, error) {
	switch v := v.(type) {
	case map[string]any:
		if len(v) == 0 {
			return field{}, invalid("Empty objects are not allowed at %s", at)
		}
		sub, err := parseObject(v, at)
		return field{nested: sub}, err
	case []any:
		if len(v) == 0 {
			return field{}, invalid("Empty arrays are not allowed at %s", at)
		}
		ms := make([]matcher, 0, len(v))
		for _, e := range v {
			m, err := parseValue(e, at)
			if err != nil {
				return field{}, err
			}
			ms = append(ms, m)
		}
		return field{values: ms}, nil
	}
	return field{}, invalid(
		"Match value must be String, number, true, false, or null at %s; it must be inside an array",
		at,
	)
}

func join(path, key string) string {
	if path == "" {
		return key
	}
	return path + "." + key
}

// parseValue is one entry of a field's array.
func parseValue(e any, at string) (matcher, error) {
	switch e := e.(type) {
	case string, bool, nil:
		return func(v any, present bool) bool { return present && equal(v, e) }, nil
	case json.Number:
		n, err := e.Float64()
		if err != nil {
			return nil, invalid("Invalid number %s at %s", e, at)
		}
		return func(v any, present bool) bool { return present && numberEq(v, n) }, nil
	case map[string]any:
		if len(e) != 1 {
			return nil, invalid("Only one key allowed in a match expression at %s", at)
		}
		for op, arg := range e {
			return parseFilter(op, arg, at)
		}
	}
	return nil, invalid("Match value must be String, number, true, false, or null at %s", at)
}

func parseFilter(op string, arg any, at string) (matcher, error) {
	switch op {
	case opPrefix, opSuffix:
		return parseAffix(op, arg, at)
	case opIgnoreCase:
		return stringFilter(op, arg, at, strings.EqualFold)
	case opWildcard:
		if pat, ok := arg.(string); ok && strings.Contains(pat, "**") {
			return nil, invalid("Consecutive wildcard characters at pos %d at %s", strings.Index(pat, "**")+1, at)
		}
		return stringFilter(op, arg, at, func(s, pat string) bool { return wildcard(pat, s) })
	case opExists:
		return parseExists(arg, at)
	case opNumeric:
		return parseNumeric(arg, at)
	case opAnythingBt:
		return parseAnythingBut(arg, at)
	case opCIDR:
		return parseCIDR(arg, at)
	}
	return nil, invalid("Unrecognized match type %s at %s", op, at)
}

// stringFilter matches string event values with test(value, arg).
func stringFilter(op string, arg any, at string, test func(s, arg string) bool) (matcher, error) {
	want, ok := arg.(string)
	if !ok {
		return nil, invalid("%s match pattern must be a string at %s", op, at)
	}
	return func(v any, present bool) bool {
		s, ok := v.(string)
		return present && ok && test(s, want)
	}, nil
}

func parseAffix(op string, arg any, at string) (matcher, error) {
	test, err := affixTest(op, arg, at)
	if err != nil {
		return nil, err
	}
	return func(v any, present bool) bool {
		s, ok := v.(string)
		return present && ok && test(s)
	}, nil
}

// affixTest is a prefix or suffix test, case-sensitive or, with
// {"equals-ignore-case": s}, not.
func affixTest(op string, arg any, at string) (func(string) bool, error) {
	has := strings.HasPrefix
	if op == opSuffix {
		has = strings.HasSuffix
	}
	switch a := arg.(type) {
	case string:
		return func(s string) bool { return has(s, a) }, nil
	case map[string]any:
		if want, ok := a[opIgnoreCase].(string); ok && len(a) == 1 {
			lw := strings.ToLower(want)
			return func(s string) bool { return has(strings.ToLower(s), lw) }, nil
		}
	}
	return nil, invalid("%s match pattern must be a string at %s", op, at)
}

func parseExists(arg any, at string) (matcher, error) {
	want, ok := arg.(bool)
	if !ok {
		return nil, invalid("exists match pattern must be either true or false at %s", at)
	}
	return func(v any, present bool) bool {
		_, obj := v.(map[string]any)
		return (present && !obj) == want
	}, nil
}

func parseCIDR(arg any, at string) (matcher, error) {
	s, ok := arg.(string)
	if !ok {
		return nil, invalid("cidr match pattern must be a string at %s", at)
	}
	prefix, err := netip.ParsePrefix(s)
	if err != nil {
		return nil, invalid("Malformed CIDR, one '/' required at %s", at)
	}
	prefix = prefix.Masked()
	return func(v any, present bool) bool {
		s, ok := v.(string)
		if !present || !ok {
			return false
		}
		addr, err := netip.ParseAddr(s)
		return err == nil && prefix.Contains(addr)
	}, nil
}

// comparison is one operator and bound of a numeric filter.
type comparison struct {
	op string
	n  float64
}

func (c comparison) holds(f float64) bool {
	switch c.op {
	case "=":
		return f == c.n
	case "<":
		return f < c.n
	case "<=":
		return f <= c.n
	case ">":
		return f > c.n
	}
	return f >= c.n
}

func parseNumeric(arg any, at string) (matcher, error) {
	cmps, err := parseComparisons(arg, at)
	if err != nil {
		return nil, err
	}
	return func(v any, present bool) bool {
		f, ok := number(v)
		if !present || !ok {
			return false
		}
		for _, c := range cmps {
			if !c.holds(f) {
				return false
			}
		}
		return true
	}, nil
}

func parseComparisons(arg any, at string) ([]comparison, error) {
	ops, ok := arg.([]any)
	if !ok || len(ops) == 0 || len(ops)%2 != 0 || len(ops) > 4 {
		return nil, invalid("Value of numeric must be an array of one or two comparisons at %s", at)
	}
	cmps := make([]comparison, 0, len(ops)/2)
	for i := 0; i < len(ops); i += 2 {
		c, err := parseComparison(ops[i], ops[i+1], at)
		if err != nil {
			return nil, err
		}
		cmps = append(cmps, c)
	}
	if len(cmps) == 2 && (cmps[0].op == "=" || cmps[1].op == "=" ||
		strings.HasPrefix(cmps[0].op, "<") == strings.HasPrefix(cmps[1].op, "<")) {
		return nil, invalid("Bad numeric range: one lower and one upper bound required at %s", at)
	}
	return cmps, nil
}

func parseComparison(opv, numv any, at string) (comparison, error) {
	op, ok := opv.(string)
	switch {
	case !ok:
		return comparison{}, invalid("Value of numeric must start with an operator at %s", at)
	case op != "=" && op != "<" && op != "<=" && op != ">" && op != ">=":
		return comparison{}, invalid("Unrecognized numeric range operator: %s at %s", op, at)
	}
	num, ok := numv.(json.Number)
	if !ok {
		return comparison{}, invalid("Value of %s must be numeric at %s", op, at)
	}
	n, err := num.Float64()
	if err != nil {
		return comparison{}, invalid("Invalid number %s at %s", num, at)
	}
	return comparison{op, n}, nil
}

func parseAnythingBut(arg any, at string) (matcher, error) {
	var excluded matcher
	var err error
	switch a := arg.(type) {
	case string, bool, nil, json.Number:
		excluded, err = parseValue(a, at)
	case []any:
		excluded, err = anythingButList(a, at)
	case map[string]any:
		excluded, err = anythingButFilter(a, at)
	default:
		err = invalid("Value of anything-but must be an array or single string/number value at %s", at)
	}
	if err != nil {
		return nil, err
	}
	// anything-but never matches an absent field.
	return func(v any, present bool) bool { return present && !excluded(v, true) }, nil
}

func anythingButList(a []any, at string) (matcher, error) {
	if len(a) == 0 {
		return nil, invalid("Empty arrays are not allowed in anything-but at %s", at)
	}
	ms := make([]matcher, 0, len(a))
	for _, e := range a {
		switch e.(type) {
		case string, json.Number:
		default:
			return nil, invalid("Inside anything-but list, values must be strings or numbers at %s", at)
		}
		m, err := parseValue(e, at)
		if err != nil {
			return nil, err
		}
		ms = append(ms, m)
	}
	return func(v any, present bool) bool {
		for _, m := range ms {
			if m(v, present) {
				return true
			}
		}
		return false
	}, nil
}

func anythingButFilter(a map[string]any, at string) (matcher, error) {
	if len(a) != 1 {
		return nil, invalid("Only one key allowed in anything-but at %s", at)
	}
	for op, inner := range a {
		switch op {
		case opPrefix, opSuffix, opIgnoreCase, opWildcard:
			return parseFilter(op, inner, at)
		}
		return nil, invalid("Unsupported anything-but pattern: %s at %s", op, at)
	}
	return nil, invalid("Only one key allowed in anything-but at %s", at)
}

// Match reports whether a JSON event matches p.
func (p *Pattern) Match(event []byte) (bool, error) {
	dec := json.NewDecoder(strings.NewReader(string(event)))
	dec.UseNumber()
	var doc map[string]any
	if err := dec.Decode(&doc); err != nil {
		return false, errors.New("event is not a JSON object")
	}
	return p.match(doc), nil
}

func (p *Pattern) match(doc map[string]any) bool {
	for key, f := range p.fields {
		v, present := doc[key]
		if f.nested != nil {
			sub, ok := v.(map[string]any)
			if !ok {
				// A nested pattern can still match through exists:false.
				sub = map[string]any{}
			}
			if !f.nested.match(sub) {
				return false
			}
			continue
		}
		if !matchValues(f.values, v, present) {
			return false
		}
	}
	if len(p.or) == 0 {
		return true
	}
	for _, alt := range p.or {
		if alt.match(doc) {
			return true
		}
	}
	return false
}

func matchValues(ms []matcher, v any, present bool) bool {
	candidates := []any{v}
	if arr, ok := v.([]any); ok {
		candidates = arr
		if len(arr) == 0 {
			// An empty array is present but has no value to match.
			candidates = nil
		}
	}
	for _, m := range ms {
		if len(candidates) == 0 && m(nil, false) {
			return true
		}
		for _, c := range candidates {
			if m(c, present) {
				return true
			}
		}
	}
	return false
}

// equal compares an event value with a pattern's string, boolean or null.
func equal(v, want any) bool {
	switch w := want.(type) {
	case string:
		s, ok := v.(string)
		return ok && s == w
	case bool:
		b, ok := v.(bool)
		return ok && b == w
	case nil:
		return v == nil
	}
	return false
}

func number(v any) (float64, bool) {
	n, ok := v.(json.Number)
	if !ok {
		return 0, false
	}
	f, err := n.Float64()
	return f, err == nil && !math.IsInf(f, 0)
}

func numberEq(v any, want float64) bool {
	f, ok := number(v)
	return ok && f == want
}

// wildcard matches s against pat, where * is any run of characters and \*
// is a literal star.
func wildcard(pat, s string) bool {
	var parts []string
	var cur strings.Builder
	for i := 0; i < len(pat); i++ {
		switch {
		case pat[i] == '\\' && i+1 < len(pat):
			i++
			cur.WriteByte(pat[i])
		case pat[i] == '*':
			parts = append(parts, cur.String())
			cur.Reset()
		default:
			cur.WriteByte(pat[i])
		}
	}
	parts = append(parts, cur.String())
	if len(parts) == 1 {
		return s == parts[0]
	}
	if !strings.HasPrefix(s, parts[0]) {
		return false
	}
	s = s[len(parts[0]):]
	last := parts[len(parts)-1]
	for _, mid := range parts[1 : len(parts)-1] {
		i := strings.Index(s, mid)
		if i < 0 {
			return false
		}
		s = s[i+len(mid):]
	}
	return strings.HasSuffix(s, last)
}
