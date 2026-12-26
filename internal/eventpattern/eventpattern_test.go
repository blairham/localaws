// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package eventpattern

import (
	"errors"
	"strings"
	"testing"
)

const event = `{
  "version": "0", "id": "1", "detail-type": "Order Placed", "source": "com.shop.orders",
  "account": "000000000000", "time": "2026-12-26T12:00:00Z", "region": "us-east-1",
  "resources": ["arn:aws:s3:::bucket-a", "arn:aws:s3:::bucket-b"],
  "detail": {
    "state": "PLACED", "total": 42.5, "items": 3, "express": true, "coupon": null,
    "customer": {"tier": "gold", "email": "Ann@Example.com"},
    "tags": ["new", "web"], "empty": [], "ip": "10.0.3.7", "file": "reports/2026/q4.csv"
  }
}`

func TestMatch(t *testing.T) {
	for _, c := range []struct {
		name, pattern string
		want          bool
	}{
		{"exact source", `{"source":["com.shop.orders"]}`, true},
		{"other source", `{"source":["com.shop.billing"]}`, false},
		{"one of two", `{"source":["x","com.shop.orders"]}`, true},
		{"nested exact", `{"detail":{"state":["PLACED"]}}`, true},
		{"two fields both match", `{"source":["com.shop.orders"],"detail-type":["Order Placed"]}`, true},
		{"two fields one fails", `{"source":["com.shop.orders"],"detail-type":["Order Shipped"]}`, false},
		{"deep nesting", `{"detail":{"customer":{"tier":["gold"]}}}`, true},
		{"array event field, any element", `{"resources":["arn:aws:s3:::bucket-b"]}`, true},
		{"array event field, no element", `{"resources":["arn:aws:s3:::bucket-c"]}`, false},
		{"number equality", `{"detail":{"items":[3]}}`, true},
		{"number vs decimal form", `{"detail":{"items":[3.0]}}`, true},
		{"number is not its string", `{"detail":{"items":["3"]}}`, false},
		{"boolean", `{"detail":{"express":[true]}}`, true},
		{"boolean mismatch", `{"detail":{"express":[false]}}`, false},
		{"null", `{"detail":{"coupon":[null]}}`, true},
		{"null is not absent", `{"detail":{"missing":[null]}}`, false},
		{"prefix", `{"source":[{"prefix":"com.shop."}]}`, true},
		{"prefix miss", `{"source":[{"prefix":"org."}]}`, false},
		{"prefix ignore case", `{"detail":{"state":[{"prefix":{"equals-ignore-case":"pla"}}]}}`, true},
		{"suffix", `{"detail":{"file":[{"suffix":".csv"}]}}`, true},
		{"suffix miss", `{"detail":{"file":[{"suffix":".json"}]}}`, false},
		{"suffix ignore case", `{"detail":{"file":[{"suffix":{"equals-ignore-case":".CSV"}}]}}`, true},
		{"equals-ignore-case", `{"detail":{"customer":{"email":[{"equals-ignore-case":"ann@example.com"}]}}}`, true},
		{"wildcard", `{"detail":{"file":[{"wildcard":"reports/*/q*.csv"}]}}`, true},
		{"wildcard miss", `{"detail":{"file":[{"wildcard":"reports/*/q1.csv"}]}}`, false},
		{"wildcard escaped star", `{"detail":{"file":[{"wildcard":"reports\\*"}]}}`, false},
		{"anything-but value", `{"detail":{"state":[{"anything-but":"CANCELED"}]}}`, true},
		{"anything-but excluded", `{"detail":{"state":[{"anything-but":"PLACED"}]}}`, false},
		{"anything-but list", `{"detail":{"state":[{"anything-but":["A","PLACED"]}]}}`, false},
		{"anything-but number", `{"detail":{"items":[{"anything-but":[1,2]}]}}`, true},
		{"anything-but prefix", `{"source":[{"anything-but":{"prefix":"com."}}]}`, false},
		{"anything-but suffix", `{"detail":{"file":[{"anything-but":{"suffix":".json"}}]}}`, true},
		{"anything-but never matches absent", `{"detail":{"missing":[{"anything-but":"x"}]}}`, false},
		{"numeric range in", `{"detail":{"total":[{"numeric":[">",40,"<=",50]}]}}`, true},
		{"numeric range out", `{"detail":{"total":[{"numeric":[">",43]}]}}`, false},
		{"numeric equals", `{"detail":{"items":[{"numeric":["=",3]}]}}`, true},
		{"numeric on a string", `{"detail":{"state":[{"numeric":[">",0]}]}}`, false},
		{"exists true", `{"detail":{"state":[{"exists":true}]}}`, true},
		{"exists true absent", `{"detail":{"missing":[{"exists":true}]}}`, false},
		{"exists false absent", `{"detail":{"missing":[{"exists":false}]}}`, true},
		{"exists false present", `{"detail":{"state":[{"exists":false}]}}`, false},
		{"exists false under absent object", `{"nothing":{"here":[{"exists":false}]}}`, true},
		{"exists true is not an object", `{"detail":{"customer":[{"exists":true}]}}`, false},
		{"cidr", `{"detail":{"ip":[{"cidr":"10.0.0.0/16"}]}}`, true},
		{"cidr miss", `{"detail":{"ip":[{"cidr":"10.1.0.0/16"}]}}`, false},
		{"$or first", `{"$or":[{"source":["com.shop.orders"]},{"detail-type":["nope"]}]}`, true},
		{"$or second", `{"$or":[{"source":["nope"]},{"detail":{"items":[3]}}]}`, true},
		{"$or none", `{"$or":[{"source":["nope"]},{"detail-type":["nope"]}]}`, false},
		{"$or with a sibling", `{"source":["nope"],"$or":[{"detail":{"items":[3]}},{"region":["x"]}]}`, false},
		{"array pattern on an array field", `{"detail":{"tags":["web"]}}`, true},
		{"empty array has no value", `{"detail":{"empty":["x"]}}`, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			p, err := Parse(c.pattern)
			if err != nil {
				t.Fatalf("Parse(%s): %v", c.pattern, err)
			}
			got, err := p.Match([]byte(event))
			if err != nil || got != c.want {
				t.Errorf("%s matched %v (%v), want %v", c.pattern, got, err, c.want)
			}
		})
	}
}

func TestParseRejects(t *testing.T) {
	for pattern, want := range map[string]string{
		`not json`:                                 "not valid JSON",
		`["source"]`:                               "not an object",
		`{}`:                                       "Empty objects",
		`{"source":"com.shop"}`:                    "inside an array",
		`{"source":[]}`:                            "Empty arrays",
		`{"detail":{}}`:                            "Empty objects",
		`{"source":[{"prefix":1}]}`:                "prefix match pattern must be a string",
		`{"source":[{"wildcard":"a**b"}]}`:         "Consecutive wildcard",
		`{"source":[{"exists":"yes"}]}`:            "exists match pattern",
		`{"n":[{"numeric":[">"]}]}`:                "numeric must be an array",
		`{"n":[{"numeric":["~",1]}]}`:              "Unrecognized numeric range operator",
		`{"n":[{"numeric":[">",1,">",2]}]}`:        "one lower and one upper",
		`{"n":[{"numeric":[">","1"]}]}`:            "must be numeric",
		`{"s":[{"anything-but":{"exists":true}}]}`: "Unsupported anything-but",
		`{"s":[{"anything-but":[true]}]}`:          "strings or numbers",
		`{"s":[{"cidr":"10.0.0.0"}]}`:              "CIDR",
		`{"s":[{"bogus":1}]}`:                      "Unrecognized match type bogus",
		`{"s":[{"prefix":"a","suffix":"b"}]}`:      "Only one key",
		`{"$or":[{"a":["x"]}]}`:                    "at least two",
		`{"$or":[{"a":["x"]},{}]}`:                 "non-empty object",
		`{"source":["a"]} {"x":1}`:                 "trailing data",
	} {
		_, err := Parse(pattern)
		var pe *Error
		if !errors.As(err, &pe) || !strings.Contains(err.Error(), want) ||
			!strings.HasPrefix(err.Error(), "Event pattern is not valid. Reason: ") {
			t.Errorf("Parse(%s) = %v, want an *Error containing %q", pattern, err, want)
		}
	}
}

func TestWildcard(t *testing.T) {
	for _, c := range []struct {
		pat, s string
		want   bool
	}{
		{"*", "", true},
		{"*", "anything", true},
		{"a*", "abc", true},
		{"*c", "abc", true},
		{"a*c", "ac", true},
		{"a*b*c", "aXbYc", true},
		{"a*b*c", "aXcYb", false},
		{"ab", "ab", true},
		{"ab", "abc", false},
		{`a\*b`, "a*b", true},
		{`a\*b`, "aXb", false},
		{"a*a", "a", false},
	} {
		if got := wildcard(c.pat, c.s); got != c.want {
			t.Errorf("wildcard(%q, %q) = %v, want %v", c.pat, c.s, got, c.want)
		}
	}
}
