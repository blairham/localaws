// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package logs

import "testing"

func TestFilterPatterns(t *testing.T) {
	cases := []struct {
		pattern, message string
		want             bool
	}{
		{"", "anything", true},
		{"ERROR", "an ERROR here", true},
		{"ERROR", "an error here", false}, // terms are case-sensitive
		{"ERROR timeout", "ERROR: db timeout", true},
		{"ERROR timeout", "ERROR: db refused", false},
		{`"db timeout"`, "ERROR: db timeout", true},
		{`"db timeout"`, "timeout in db", false},
		{"ERROR -retrying", "ERROR retrying", false},
		{"ERROR -retrying", "ERROR gave up", true},
		{"?ERROR ?WARN", "WARN disk", true},
		{"?ERROR ?WARN", "INFO disk", false},
		{"%[0-9]{3} ms%", "took 250 ms", true},
		{"%[0-9]{3} ms%", "took 25 ms", false},
		{`{ $.level = "error" }`, `{"level":"error"}`, true},
		{`{ $.level = "error" }`, `{"level":"info"}`, false},
		{`{ $.level = "error" }`, `level=error`, false}, // not JSON
		{`{ $.level != "error" }`, `{"level":"info"}`, true},
		{`{ $.level != "error" }`, `{}`, false}, // a missing field matches nothing
		{`{ $.n > 3 }`, `{"n":4}`, true},
		{`{ $.n > 3 }`, `{"n":3}`, false},
		{`{ $.n >= 3 }`, `{"n":3}`, true},
		{`{ $.n < 3 }`, `{"n":"2"}`, false}, // a string is not a number
		{`{ $.n = 3 }`, `{"n":3.0}`, true},
		{`{ $.a.b[1].c = "x*" }`, `{"a":{"b":[{},{"c":"xyz"}]}}`, true},
		{`{ $.p = "/api/*/items" }`, `{"p":"/api/v2/items"}`, true},
		{`{ $.p = "/api/*/items" }`, `{"p":"/api/v2/users"}`, false},
		{`{ $.p = "a[1]" }`, `{"p":"a[1]"}`, true}, // only * is a wildcard
		{`{ $.p = "a[1]" }`, `{"p":"a1"}`, false},
		{`{ $.a = 1 || $.b = 2 }`, `{"b":2}`, true},
		{`{ $.a = 1 && $.b = 2 }`, `{"b":2}`, false},
		{`{ ($.a = 1 || $.b = 2) && $.c = 3 }`, `{"b":2,"c":3}`, true},
		{`{ ($.a = 1 || $.b = 2) && $.c = 3 }`, `{"b":2,"c":4}`, false},
		{`{ $.ok IS TRUE }`, `{"ok":true}`, true},
		{`{ $.ok IS FALSE }`, `{"ok":true}`, false},
		{`{ $.v IS NULL }`, `{"v":null}`, true},
		{`{ $.v NOT EXISTS }`, `{}`, true},
		{`{ $.v NOT EXISTS }`, `{"v":1}`, false},
	}
	for _, c := range cases {
		m, err := compile(c.pattern)
		if err != nil {
			t.Errorf("compile(%q): %v", c.pattern, err)
			continue
		}
		if got := m(c.message); got != c.want {
			t.Errorf("%q matching %q = %v, want %v", c.pattern, c.message, got, c.want)
		}
	}
}

func TestFilterPatternErrors(t *testing.T) {
	for _, p := range []string{
		"[ip, user]", `"unterminated`, "%[%", `{ $.a = 1`, `{ $.a > "x" }`, `{ a = 1 }`, `{ $.a = 1 && }`, `{ ($.a = 1 }`,
	} {
		if _, err := compile(p); err == nil {
			t.Errorf("compile(%q) succeeded, want an error", p)
		}
	}
}
