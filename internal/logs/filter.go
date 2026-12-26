// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package logs

import (
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

// matcher reports whether a log event's message matches a filter pattern.
type matcher func(message string) bool

// compile parses a CloudWatch Logs filter pattern. It understands term
// patterns (every term or "quoted phrase" must appear, -term must not, and
// of the ?term alternatives at least one must; %regex% is a term matched as
// a regular expression) and JSON patterns ({ $.a.b = "x*" && $.n >= 3 },
// with ||, parentheses, IS TRUE/FALSE/NULL and NOT EXISTS). Space-delimited
// patterns ([ip, user, ...]) are refused rather than matched wrongly.
func compile(pattern string) (matcher, error) {
	p := strings.TrimSpace(pattern)
	switch {
	case p == "":
		return func(string) bool { return true }, nil
	case strings.HasPrefix(p, "{"):
		return compileJSON(p)
	case strings.HasPrefix(p, "["):
		return nil, invalid("localaws does not support space-delimited filter patterns: %s", pattern)
	}
	return compileTerms(p)
}

// ---- term patterns ----

type termSet struct {
	required, excluded, optional []func(string) bool
}

func compileTerms(p string) (matcher, error) {
	tokens, err := splitTerms(p)
	if err != nil {
		return nil, err
	}
	var set termSet
	for _, t := range tokens {
		list := &set.required
		switch {
		case strings.HasPrefix(t, "?"):
			list, t = &set.optional, t[1:]
		case strings.HasPrefix(t, "-") && len(t) > 1:
			list, t = &set.excluded, t[1:]
		}
		m, err := termMatcher(t)
		if err != nil {
			return nil, err
		}
		*list = append(*list, m)
	}
	return set.match, nil
}

func (set termSet) match(msg string) bool {
	for _, m := range set.required {
		if !m(msg) {
			return false
		}
	}
	for _, m := range set.excluded {
		if m(msg) {
			return false
		}
	}
	if len(set.optional) == 0 {
		return true
	}
	for _, m := range set.optional {
		if m(msg) {
			return true
		}
	}
	return false
}

func termMatcher(t string) (func(string) bool, error) {
	if len(t) >= 2 && strings.HasPrefix(t, "%") && strings.HasSuffix(t, "%") {
		re, err := regexp.Compile(t[1 : len(t)-1])
		if err != nil {
			return nil, invalid("Invalid regular expression in filter pattern: %v", err)
		}
		return re.MatchString, nil
	}
	return func(msg string) bool { return strings.Contains(msg, t) }, nil
}

// splitTerms splits on spaces, keeping "quoted phrases" (quotes removed,
// any ?/- prefix kept) and %regexes% whole.
func splitTerms(p string) ([]string, error) {
	var out []string
	for i := 0; i < len(p); {
		if p[i] == ' ' || p[i] == '\t' {
			i++
			continue
		}
		prefix := ""
		if p[i] == '?' || p[i] == '-' {
			prefix = p[i : i+1]
			i++
		}
		end, tok, err := nextTerm(p, i)
		if err != nil {
			return nil, err
		}
		out = append(out, prefix+tok)
		i = end
	}
	return out, nil
}

func nextTerm(p string, i int) (int, string, error) {
	if i >= len(p) {
		return i, "", nil
	}
	if p[i] == '"' || p[i] == '%' {
		closing := strings.IndexByte(p[i+1:], p[i])
		if closing < 0 {
			return 0, "", invalid("Unterminated %c in filter pattern", p[i])
		}
		end := i + 1 + closing + 1
		if p[i] == '"' {
			return end, p[i+1 : end-1], nil
		}
		return end, p[i:end], nil
	}
	end := i
	for end < len(p) && p[end] != ' ' && p[end] != '\t' {
		end++
	}
	return end, p[i:end], nil
}

// ---- JSON patterns ----

type jsonParser struct {
	toks []string
	pos  int
}

func compileJSON(p string) (matcher, error) {
	if !strings.HasSuffix(p, "}") {
		return nil, invalid("A JSON filter pattern must end with '}'")
	}
	toks, err := lexJSON(p[1 : len(p)-1])
	if err != nil {
		return nil, err
	}
	jp := &jsonParser{toks: toks}
	expr, err := jp.or()
	if err != nil {
		return nil, err
	}
	if jp.pos != len(jp.toks) {
		return nil, invalid("Unexpected %q in filter pattern", jp.toks[jp.pos])
	}
	return func(msg string) bool {
		var doc any
		if json.Unmarshal([]byte(msg), &doc) != nil {
			return false
		}
		return expr(doc)
	}, nil
}

type jsonExpr func(doc any) bool

func (jp *jsonParser) peek() string {
	if jp.pos < len(jp.toks) {
		return jp.toks[jp.pos]
	}
	return ""
}

func (jp *jsonParser) next() string {
	t := jp.peek()
	jp.pos++
	return t
}

func (jp *jsonParser) or() (jsonExpr, error) {
	left, err := jp.and()
	for err == nil && jp.peek() == "||" {
		jp.pos++
		var right jsonExpr
		right, err = jp.and()
		l, r := left, right
		left = func(d any) bool { return l(d) || r(d) }
	}
	return left, err
}

func (jp *jsonParser) and() (jsonExpr, error) {
	left, err := jp.primary()
	for err == nil && jp.peek() == "&&" {
		jp.pos++
		var right jsonExpr
		right, err = jp.primary()
		l, r := left, right
		left = func(d any) bool { return l(d) && r(d) }
	}
	return left, err
}

func (jp *jsonParser) primary() (jsonExpr, error) {
	if jp.peek() == "(" {
		jp.pos++
		e, err := jp.or()
		if err != nil {
			return nil, err
		}
		if jp.next() != ")" {
			return nil, invalid("Missing ')' in filter pattern")
		}
		return e, nil
	}
	return jp.comparison()
}

func (jp *jsonParser) comparison() (jsonExpr, error) {
	sel := jp.next()
	if !strings.HasPrefix(sel, "$") {
		return nil, invalid("Expected a $ selector in filter pattern, found %q", sel)
	}
	steps, err := parseSelector(sel)
	if err != nil {
		return nil, err
	}
	op := jp.next()
	if op == "IS" || op == "NOT" {
		return jp.keyword(op, steps)
	}
	value := jp.next()
	if value == "" {
		return nil, invalid("Missing value after %s %s in filter pattern", sel, op)
	}
	cmp, err := comparator(op, value)
	if err != nil {
		return nil, err
	}
	return func(d any) bool {
		v, ok := lookup(d, steps)
		return ok && cmp(v)
	}, nil
}

func (jp *jsonParser) keyword(op string, steps []any) (jsonExpr, error) {
	word := jp.next()
	switch op + " " + word {
	case "IS TRUE", "IS FALSE":
		want := word == "TRUE"
		return func(d any) bool {
			v, ok := lookup(d, steps)
			b, isBool := v.(bool)
			return ok && isBool && b == want
		}, nil
	case "IS NULL":
		return func(d any) bool {
			v, ok := lookup(d, steps)
			return ok && v == nil
		}, nil
	case "NOT EXISTS":
		return func(d any) bool {
			_, ok := lookup(d, steps)
			return !ok
		}, nil
	}
	return nil, invalid("Unknown condition %s %s in filter pattern", op, word)
}

// comparator builds the test for "selector op value".
func comparator(op, value string) (func(any) bool, error) {
	quoted := strings.HasPrefix(value, `"`)
	text := strings.Trim(value, `"`)
	num, numErr := strconv.ParseFloat(text, 64)
	isNum := !quoted && numErr == nil
	switch op {
	case "=", "!=":
		glob := wildcard(text)
		eq := func(v any) bool {
			if f, ok := v.(float64); ok && isNum {
				return f == num
			}
			s, ok := scalarString(v)
			if !ok {
				return false
			}
			return glob.MatchString(s)
		}
		if op == "!=" {
			return func(v any) bool { return !eq(v) }, nil
		}
		return eq, nil
	case "<", "<=", ">", ">=":
		if !isNum {
			return nil, invalid("%s needs a number, not %s", op, value)
		}
		return func(v any) bool {
			f, ok := v.(float64)
			return ok && numeric(op, f, num)
		}, nil
	}
	return nil, invalid("Unknown operator %q in filter pattern", op)
}

// wildcard matches a whole string where * stands for any run of characters,
// the only wildcard filter patterns have.
func wildcard(text string) *regexp.Regexp {
	return regexp.MustCompile("^" + strings.ReplaceAll(regexp.QuoteMeta(text), `\*`, ".*") + "$")
}

func numeric(op string, a, b float64) bool {
	switch op {
	case "<":
		return a < b
	case "<=":
		return a <= b
	case ">":
		return a > b
	}
	return a >= b
}

func scalarString(v any) (string, bool) {
	switch x := v.(type) {
	case string:
		return x, true
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64), true
	case bool:
		return strconv.FormatBool(x), true
	}
	return "", false
}

// parseSelector turns $.a.b[2].c into the steps "a", "b", 2, "c".
func parseSelector(sel string) ([]any, error) {
	var steps []any
	rest := strings.TrimPrefix(sel, "$")
	for rest != "" {
		switch rest[0] {
		case '.':
			end := strings.IndexAny(rest[1:], ".[")
			if end < 0 {
				end = len(rest) - 1
			}
			steps = append(steps, rest[1:1+end])
			rest = rest[1+end:]
		case '[':
			end := strings.IndexByte(rest, ']')
			n, err := strconv.Atoi(rest[1:max(end, 1)])
			if end < 0 || err != nil {
				return nil, invalid("Invalid selector %s in filter pattern", sel)
			}
			steps = append(steps, n)
			rest = rest[end+1:]
		default:
			return nil, invalid("Invalid selector %s in filter pattern", sel)
		}
	}
	return steps, nil
}

func lookup(doc any, steps []any) (any, bool) {
	cur := doc
	for _, step := range steps {
		switch s := step.(type) {
		case string:
			m, ok := cur.(map[string]any)
			if !ok {
				return nil, false
			}
			if cur, ok = m[s]; !ok {
				return nil, false
			}
		case int:
			a, ok := cur.([]any)
			if !ok || s < 0 || s >= len(a) {
				return nil, false
			}
			cur = a[s]
		}
	}
	return cur, true
}

// lexJSON splits the inside of a JSON pattern into selectors, operators,
// values, parentheses, && and ||.
func lexJSON(s string) ([]string, error) {
	var toks []string
	for i := 0; i < len(s); {
		c := s[i]
		switch {
		case unicode.IsSpace(rune(c)):
			i++
		case c == '(' || c == ')':
			toks = append(toks, string(c))
			i++
		case c == '"':
			end := strings.IndexByte(s[i+1:], '"')
			if end < 0 {
				return nil, invalid("Unterminated string in filter pattern")
			}
			toks = append(toks, s[i:i+end+2])
			i += end + 2
		case strings.ContainsRune("=!<>&|", rune(c)):
			end := i
			for end < len(s) && strings.ContainsRune("=!<>&|", rune(s[end])) {
				end++
			}
			toks = append(toks, s[i:end])
			i = end
		default:
			end := i
			for end < len(s) && !unicode.IsSpace(rune(s[end])) && !strings.ContainsRune("()=!<>&|\"", rune(s[end])) {
				end++
			}
			toks = append(toks, s[i:end])
			i = end
		}
	}
	return toks, nil
}
