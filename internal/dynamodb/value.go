// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package dynamodb

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math/big"
	"sort"
	"strings"
)

// AV is a DynamoDB attribute value: exactly one of its fields is set.
type AV struct {
	S    *string
	N    *string
	B    []byte
	BOOL *bool
	NULL *bool
	M    map[string]*AV
	L    []*AV
	SS   []string
	NS   []string
	BS   [][]byte
}

// Item is a DynamoDB item.
type Item map[string]*AV

// MarshalJSON writes the one field that is set, including empty lists and maps.
func (v *AV) MarshalJSON() ([]byte, error) {
	switch {
	case v.S != nil:
		return json.Marshal(map[string]string{"S": *v.S})
	case v.N != nil:
		return json.Marshal(map[string]string{"N": *v.N})
	case v.B != nil:
		return json.Marshal(map[string][]byte{"B": v.B})
	case v.BOOL != nil:
		return json.Marshal(map[string]bool{"BOOL": *v.BOOL})
	case v.NULL != nil:
		return json.Marshal(map[string]bool{"NULL": true})
	case v.M != nil:
		return json.Marshal(map[string]map[string]*AV{"M": v.M})
	case v.L != nil:
		return json.Marshal(map[string][]*AV{"L": v.L})
	case v.SS != nil:
		return json.Marshal(map[string][]string{"SS": v.SS})
	case v.NS != nil:
		return json.Marshal(map[string][]string{"NS": v.NS})
	case v.BS != nil:
		return json.Marshal(map[string][][]byte{"BS": v.BS})
	}
	return []byte("{}"), nil
}

// UnmarshalJSON reads one attribute value, keeping empty lists and maps non-nil.
func (v *AV) UnmarshalJSON(b []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	if len(raw) != 1 {
		return apiErrorf(
			"Supplied AttributeValue has more than one datatypes set, must contain exactly one of the supported datatypes",
		)
	}
	for k, val := range raw {
		var err error
		switch k {
		case "S":
			err = json.Unmarshal(val, &v.S)
		case "N":
			v.N = new(string)
			if err = json.Unmarshal(val, v.N); err == nil {
				var ok bool
				if *v.N, ok = normNumber(*v.N); !ok {
					return apiErrorf("A value provided cannot be converted into a number")
				}
			}
		case "B":
			err = json.Unmarshal(val, &v.B)
			if v.B == nil {
				v.B = []byte{}
			}
		case "BOOL":
			err = json.Unmarshal(val, &v.BOOL)
		case "NULL":
			err = json.Unmarshal(val, &v.NULL)
		case "M":
			v.M = map[string]*AV{}
			err = json.Unmarshal(val, &v.M)
		case "L":
			v.L = []*AV{}
			err = json.Unmarshal(val, &v.L)
		case "SS":
			v.SS = []string{}
			err = json.Unmarshal(val, &v.SS)
		case "NS":
			v.NS = []string{}
			if err = json.Unmarshal(val, &v.NS); err == nil {
				for i, n := range v.NS {
					var ok bool
					if v.NS[i], ok = normNumber(n); !ok {
						return apiErrorf("A value provided cannot be converted into a number")
					}
				}
			}
		case "BS":
			v.BS = [][]byte{}
			err = json.Unmarshal(val, &v.BS)
		default:
			return apiErrorf("Supplied AttributeValue is empty, must contain exactly one of the supported datatypes")
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// Type is the value's type descriptor: S, N, B, BOOL, NULL, M, L, SS, NS or BS.
func (v *AV) Type() string {
	switch {
	case v == nil:
		return ""
	case v.S != nil:
		return "S"
	case v.N != nil:
		return "N"
	case v.B != nil:
		return "B"
	case v.BOOL != nil:
		return "BOOL"
	case v.NULL != nil:
		return "NULL"
	case v.M != nil:
		return "M"
	case v.L != nil:
		return "L"
	case v.SS != nil:
		return "SS"
	case v.NS != nil:
		return "NS"
	case v.BS != nil:
		return "BS"
	}
	return ""
}

func strAV(s string) *AV { return &AV{S: &s} }
func numAV(s string) *AV { return &AV{N: &s} }

// clone deep-copies a value.
func (v *AV) clone() *AV {
	if v == nil {
		return nil
	}
	c := *v
	if v.M != nil {
		c.M = make(map[string]*AV, len(v.M))
		for k, x := range v.M {
			c.M[k] = x.clone()
		}
	}
	if v.L != nil {
		c.L = make([]*AV, len(v.L))
		for i, x := range v.L {
			c.L[i] = x.clone()
		}
	}
	if v.SS != nil {
		c.SS = append([]string{}, v.SS...)
	}
	if v.NS != nil {
		c.NS = append([]string{}, v.NS...)
	}
	return &c
}

func (it Item) clone() Item {
	if it == nil {
		return nil
	}
	c := make(Item, len(it))
	for k, v := range it {
		c[k] = v.clone()
	}
	return c
}

// size approximates an item's stored size, as DynamoDB counts it.
func (v *AV) size() int {
	switch {
	case v.S != nil:
		return len(*v.S)
	case v.N != nil:
		return len(*v.N)/2 + 1
	case v.B != nil:
		return len(v.B)
	case v.M != nil:
		n := 3
		for k, x := range v.M {
			n += len(k) + x.size() + 1
		}
		return n
	case v.L != nil:
		n := 3
		for _, x := range v.L {
			n += x.size() + 1
		}
		return n
	case v.SS != nil:
		n := 0
		for _, s := range v.SS {
			n += len(s)
		}
		return n
	case v.NS != nil:
		n := 0
		for _, s := range v.NS {
			n += len(s)/2 + 1
		}
		return n
	case v.BS != nil:
		n := 0
		for _, b := range v.BS {
			n += len(b)
		}
		return n
	}
	return 1
}

func (it Item) size() int {
	n := 0
	for k, v := range it {
		n += len(k) + v.size()
	}
	return n
}

// ---- numbers ----

func parseNum(s string) (*big.Rat, bool) {
	r, ok := new(big.Rat).SetString(strings.TrimSpace(s))
	return r, ok
}

// normNumber canonicalizes a number string as DynamoDB does: "1.50" -> "1.5", "01" -> "1".
func normNumber(s string) (string, bool) {
	r, ok := parseNum(s)
	if !ok {
		return "", false
	}
	return formatRat(r), true
}

func formatRat(r *big.Rat) string {
	if r.IsInt() {
		return r.Num().String()
	}
	s := r.FloatString(38)
	s = strings.TrimRight(s, "0")
	return strings.TrimSuffix(s, ".")
}

// ---- comparison ----

// equal reports deep equality, sets compared as sets.
func equal(a, b *AV) bool {
	if a == nil || b == nil || a.Type() != b.Type() {
		return false
	}
	switch a.Type() {
	case "S":
		return *a.S == *b.S
	case "N":
		return compareNum(*a.N, *b.N) == 0
	case "B":
		return bytes.Equal(a.B, b.B)
	case "BOOL":
		return *a.BOOL == *b.BOOL
	case "NULL":
		return true
	case "M":
		if len(a.M) != len(b.M) {
			return false
		}
		for k, x := range a.M {
			if !equal(x, b.M[k]) {
				return false
			}
		}
		return true
	case "L":
		if len(a.L) != len(b.L) {
			return false
		}
		for i := range a.L {
			if !equal(a.L[i], b.L[i]) {
				return false
			}
		}
		return true
	case "SS", "NS":
		x, y := setStrings(a), setStrings(b)
		if len(x) != len(y) {
			return false
		}
		sort.Strings(x)
		sort.Strings(y)
		for i := range x {
			if x[i] != y[i] {
				return false
			}
		}
		return true
	case "BS":
		if len(a.BS) != len(b.BS) {
			return false
		}
		for _, x := range a.BS {
			found := false
			for _, y := range b.BS {
				found = found || bytes.Equal(x, y)
			}
			if !found {
				return false
			}
		}
		return true
	}
	return false
}

func setStrings(v *AV) []string {
	if v.SS != nil {
		return append([]string{}, v.SS...)
	}
	return append([]string{}, v.NS...)
}

func compareNum(a, b string) int {
	x, _ := parseNum(a)
	y, _ := parseNum(b)
	if x == nil || y == nil {
		return strings.Compare(a, b)
	}
	return x.Cmp(y)
}

// compare orders two scalar values of the same type (S, N or B); ok is false otherwise.
func compare(a, b *AV) (int, bool) {
	if a == nil || b == nil || a.Type() != b.Type() {
		return 0, false
	}
	switch a.Type() {
	case "S":
		return strings.Compare(*a.S, *b.S), true
	case "N":
		return compareNum(*a.N, *b.N), true
	case "B":
		return bytes.Compare(a.B, b.B), true
	}
	return 0, false
}

// keyString encodes a key attribute for use in a map key.
func keyString(v *AV) string {
	switch v.Type() {
	case "S":
		return "S:" + *v.S
	case "N":
		return "N:" + *v.N
	case "B":
		return "B:" + base64.StdEncoding.EncodeToString(v.B)
	}
	return ""
}

// apiError is a message DynamoDB returns to clients word for word (as a
// ValidationException's message), so it keeps DynamoDB's capitalization.
type apiError struct{ msg string }

func (e *apiError) Error() string { return e.msg }

func apiErrorf(format string, args ...any) error {
	return &apiError{msg: fmt.Sprintf(format, args...)}
}
