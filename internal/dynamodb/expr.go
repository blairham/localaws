// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package dynamodb

import (
	"bytes"
	"fmt"
	"math/big"
	"strconv"
	"strings"
	"unicode"
)

// ---- lexer ----

type tokKind int

const (
	tEOF tokKind = iota
	tIdent
	tName  // #name
	tValue // :value
	tNumber
	tPunct
)

type token struct {
	kind tokKind
	text string
}

func lex(s string) ([]token, error) {
	var toks []token
	for i := 0; i < len(s); {
		c := s[i]
		switch {
		case unicode.IsSpace(rune(c)):
			i++
		case c == '#' || c == ':' || c == '_' || unicode.IsLetter(rune(c)):
			j := i + 1
			for j < len(s) && (s[j] == '_' || unicode.IsLetter(rune(s[j])) || unicode.IsDigit(rune(s[j]))) {
				j++
			}
			kind := tIdent
			if c == '#' {
				kind = tName
			} else if c == ':' {
				kind = tValue
			}
			toks = append(toks, token{kind, s[i:j]})
			i = j
		case unicode.IsDigit(rune(c)):
			j := i
			for j < len(s) && unicode.IsDigit(rune(s[j])) {
				j++
			}
			toks = append(toks, token{tNumber, s[i:j]})
			i = j
		case strings.HasPrefix(s[i:], "<>") || strings.HasPrefix(s[i:], "<=") || strings.HasPrefix(s[i:], ">="):
			toks = append(toks, token{tPunct, s[i : i+2]})
			i += 2
		case strings.ContainsRune("=<>()[].,+-", rune(c)):
			toks = append(toks, token{tPunct, string(c)})
			i++
		default:
			return nil, apiErrorf("Invalid expression: Syntax error; token: %q", string(c))
		}
	}
	return append(toks, token{kind: tEOF}), nil
}

// ---- parser ----

type parser struct {
	toks       []token
	pos        int
	names      map[string]string
	values     map[string]*AV
	usedNames  map[string]bool
	usedValues map[string]bool
}

func newParser(expr string, names map[string]string, values map[string]*AV) (*parser, error) {
	toks, err := lex(expr)
	if err != nil {
		return nil, err
	}
	return &parser{
		toks:       toks,
		names:      names,
		values:     values,
		usedNames:  map[string]bool{},
		usedValues: map[string]bool{},
	}, nil
}

func (p *parser) peek() token { return p.toks[p.pos] }
func (p *parser) next() token {
	t := p.toks[p.pos]
	if t.kind != tEOF {
		p.pos++
	}
	return t
}

func (p *parser) isKeyword(kw string) bool {
	t := p.peek()
	return t.kind == tIdent && strings.EqualFold(t.text, kw)
}

func (p *parser) isPunct(s string) bool {
	t := p.peek()
	return t.kind == tPunct && t.text == s
}

func (p *parser) expectPunct(s string) error {
	if !p.isPunct(s) {
		return p.syntaxError()
	}
	p.next()
	return nil
}

func (p *parser) syntaxError() error {
	t := p.peek()
	if t.kind == tEOF {
		return apiErrorf("Invalid expression: Syntax error; token: \"<EOF>\"")
	}
	return apiErrorf("Invalid expression: Syntax error; token: %q", t.text)
}

func (p *parser) done() error {
	if p.peek().kind != tEOF {
		return p.syntaxError()
	}
	return nil
}

type pathElem struct {
	name  string
	index int
	isIdx bool
}

type path []pathElem

func (pa path) String() string {
	var b strings.Builder
	for i, e := range pa {
		if e.isIdx {
			fmt.Fprintf(&b, "[%d]", e.index)
			continue
		}
		if i > 0 {
			b.WriteByte('.')
		}
		b.WriteString(e.name)
	}
	return b.String()
}

func (p *parser) pathName() (string, error) {
	t := p.next()
	switch t.kind {
	case tIdent:
		return t.text, nil
	case tName:
		n, ok := p.names[t.text]
		if !ok {
			return "", apiErrorf(
				"Invalid expression: An expression attribute name used in the document path is not defined; attribute name: %s",
				t.text,
			)
		}
		p.usedNames[t.text] = true
		return n, nil
	}
	p.pos--
	return "", p.syntaxError()
}

func (p *parser) parsePath() (path, error) {
	name, err := p.pathName()
	if err != nil {
		return nil, err
	}
	pa := path{{name: name}}
	for {
		switch {
		case p.isPunct("."):
			p.next()
			name, err := p.pathName()
			if err != nil {
				return nil, err
			}
			pa = append(pa, pathElem{name: name})
		case p.isPunct("["):
			p.next()
			t := p.next()
			if t.kind != tNumber {
				return nil, p.syntaxError()
			}
			n, _ := strconv.Atoi(t.text)
			if err := p.expectPunct("]"); err != nil {
				return nil, err
			}
			pa = append(pa, pathElem{index: n, isIdx: true})
		default:
			return pa, nil
		}
	}
}

// ---- operands ----

type operand interface {
	eval(it Item) (*AV, error)
}

type (
	pathOperand        struct{ p path }
	valueOperand       struct{ v *AV }
	sizeOperand        struct{ arg operand }
	ifNotExistsOperand struct {
		def operand
		p   path
	}
)

type (
	listAppendOperand struct{ a, b operand }
	arithOperand      struct {
		a  operand
		b  operand
		op string
	}
)

func (o pathOperand) eval(it Item) (*AV, error) { return getPath(it, o.p), nil }
func (o valueOperand) eval(Item) (*AV, error)   { return o.v, nil }

func (o sizeOperand) eval(it Item) (*AV, error) {
	v, err := o.arg.eval(it)
	if err != nil || v == nil {
		return nil, err
	}
	var n int
	switch v.Type() {
	case "S":
		n = len([]rune(*v.S))
	case "B":
		n = len(v.B)
	case "M":
		n = len(v.M)
	case "L":
		n = len(v.L)
	case "SS":
		n = len(v.SS)
	case "NS":
		n = len(v.NS)
	case "BS":
		n = len(v.BS)
	default:
		return nil, nil
	}
	return numAV(strconv.Itoa(n)), nil
}

func (o ifNotExistsOperand) eval(it Item) (*AV, error) {
	if v := getPath(it, o.p); v != nil {
		return v, nil
	}
	return o.def.eval(it)
}

func (o listAppendOperand) eval(it Item) (*AV, error) {
	a, err := o.a.eval(it)
	if err != nil {
		return nil, err
	}
	b, err := o.b.eval(it)
	if err != nil {
		return nil, err
	}
	if a.Type() != "L" || b.Type() != "L" {
		return nil, apiErrorf(
			"Invalid UpdateExpression: Incorrect operand type for operator or function; operator or function: list_append, operand type: %s",
			a.Type()+b.Type(),
		)
	}
	out := make([]*AV, 0, len(a.L)+len(b.L))
	for _, x := range append(append([]*AV{}, a.L...), b.L...) {
		out = append(out, x.clone())
	}
	return &AV{L: out}, nil
}

func (o arithOperand) eval(it Item) (*AV, error) {
	a, err := o.a.eval(it)
	if err != nil {
		return nil, err
	}
	b, err := o.b.eval(it)
	if err != nil {
		return nil, err
	}
	if a == nil || b == nil {
		return nil, apiErrorf("The provided expression refers to an attribute that does not exist in the item")
	}
	if a.Type() != "N" || b.Type() != "N" {
		return nil, apiErrorf("An operand in the update expression has an incorrect data type")
	}
	x, _ := parseNum(*a.N)
	y, _ := parseNum(*b.N)
	if o.op == "+" {
		return numAV(formatRat(new(big.Rat).Add(x, y))), nil
	}
	return numAV(formatRat(new(big.Rat).Sub(x, y))), nil
}

func (p *parser) parseOperand() (operand, error) {
	t := p.peek()
	switch {
	case t.kind == tValue:
		p.next()
		v, ok := p.values[t.text]
		if !ok {
			return nil, apiErrorf(
				"Invalid expression: An expression attribute value used in expression is not defined; attribute value: %s",
				t.text,
			)
		}
		p.usedValues[t.text] = true
		return valueOperand{v}, nil
	case t.kind == tIdent && strings.EqualFold(t.text, "size") && p.toks[p.pos+1].text == "(":
		p.next()
		p.next()
		arg, err := p.parseOperand()
		if err != nil {
			return nil, err
		}
		return sizeOperand{arg}, p.expectPunct(")")
	case t.kind == tIdent || t.kind == tName:
		pa, err := p.parsePath()
		if err != nil {
			return nil, err
		}
		return pathOperand{pa}, nil
	}
	return nil, p.syntaxError()
}

// ---- conditions ----

type condition interface {
	eval(it Item) bool
}

type (
	andCond struct{ a, b condition }
	orCond  struct{ a, b condition }
	notCond struct{ c condition }
	cmpCond struct {
		a  operand
		b  operand
		op string
	}
)

type (
	betweenCond struct{ v, lo, hi operand }
	inCond      struct {
		v    operand
		list []operand
	}
)

type funcCond struct {
	name string
	args []operand
	p    path
}

func (c andCond) eval(it Item) bool { return c.a.eval(it) && c.b.eval(it) }
func (c orCond) eval(it Item) bool  { return c.a.eval(it) || c.b.eval(it) }
func (c notCond) eval(it Item) bool { return !c.c.eval(it) }

func (c cmpCond) eval(it Item) bool {
	a, _ := c.a.eval(it)
	b, _ := c.b.eval(it)
	if a == nil || b == nil {
		return c.op == "<>" && (a == nil) != (b == nil)
	}
	switch c.op {
	case "=":
		return equal(a, b)
	case "<>":
		return !equal(a, b)
	}
	n, ok := compare(a, b)
	if !ok {
		return false
	}
	switch c.op {
	case "<":
		return n < 0
	case "<=":
		return n <= 0
	case ">":
		return n > 0
	case ">=":
		return n >= 0
	}
	return false
}

func (c betweenCond) eval(it Item) bool {
	v, _ := c.v.eval(it)
	lo, _ := c.lo.eval(it)
	hi, _ := c.hi.eval(it)
	a, ok1 := compare(v, lo)
	b, ok2 := compare(v, hi)
	return ok1 && ok2 && a >= 0 && b <= 0
}

func (c inCond) eval(it Item) bool {
	v, _ := c.v.eval(it)
	for _, o := range c.list {
		x, _ := o.eval(it)
		if equal(v, x) {
			return true
		}
	}
	return false
}

func (c funcCond) eval(it Item) bool {
	switch c.name {
	case "attribute_exists":
		return getPath(it, c.p) != nil
	case "attribute_not_exists":
		return getPath(it, c.p) == nil
	case "attribute_type":
		v := getPath(it, c.p)
		t, _ := c.args[0].eval(it)
		return v != nil && t != nil && t.S != nil && v.Type() == *t.S
	case "begins_with":
		a, _ := c.args[0].eval(it)
		b, _ := c.args[1].eval(it)
		switch {
		case a != nil && b != nil && a.S != nil && b.S != nil:
			return strings.HasPrefix(*a.S, *b.S)
		case a != nil && b != nil && a.B != nil && b.B != nil:
			return bytes.HasPrefix(a.B, b.B)
		}
		return false
	case "contains":
		a, _ := c.args[0].eval(it)
		b, _ := c.args[1].eval(it)
		if a == nil || b == nil {
			return false
		}
		switch a.Type() {
		case "S":
			return b.S != nil && strings.Contains(*a.S, *b.S)
		case "B":
			return b.B != nil && bytes.Contains(a.B, b.B)
		case "SS":
			for _, s := range a.SS {
				if b.S != nil && s == *b.S {
					return true
				}
			}
		case "NS":
			for _, s := range a.NS {
				if b.N != nil && compareNum(s, *b.N) == 0 {
					return true
				}
			}
		case "BS":
			for _, x := range a.BS {
				if b.B != nil && bytes.Equal(x, b.B) {
					return true
				}
			}
		case "L":
			for _, x := range a.L {
				if equal(x, b) {
					return true
				}
			}
		}
	}
	return false
}

func (p *parser) parseCondition() (condition, error) {
	left, err := p.parseAnd()
	if err != nil {
		return nil, err
	}
	for p.isKeyword("OR") {
		p.next()
		right, err := p.parseAnd()
		if err != nil {
			return nil, err
		}
		left = orCond{left, right}
	}
	return left, nil
}

func (p *parser) parseAnd() (condition, error) {
	left, err := p.parseNot()
	if err != nil {
		return nil, err
	}
	for p.isKeyword("AND") {
		p.next()
		right, err := p.parseNot()
		if err != nil {
			return nil, err
		}
		left = andCond{left, right}
	}
	return left, nil
}

func (p *parser) parseNot() (condition, error) {
	if p.isKeyword("NOT") {
		p.next()
		c, err := p.parseNot()
		if err != nil {
			return nil, err
		}
		return notCond{c}, nil
	}
	return p.parsePrimary()
}

var condFuncs = map[string]int{
	"attribute_exists":     1,
	"attribute_not_exists": 1,
	"attribute_type":       2,
	"begins_with":          2,
	"contains":             2,
}

func (p *parser) parsePrimary() (condition, error) {
	if p.isPunct("(") {
		p.next()
		c, err := p.parseCondition()
		if err != nil {
			return nil, err
		}
		return c, p.expectPunct(")")
	}
	t := p.peek()
	if t.kind == tIdent && p.toks[p.pos+1].text == "(" {
		name := strings.ToLower(t.text)
		if nargs, ok := condFuncs[name]; ok {
			p.next()
			p.next()
			fc := funcCond{name: name}
			for i := 0; i < nargs; i++ {
				if i > 0 {
					if err := p.expectPunct(","); err != nil {
						return nil, err
					}
				}
				if i == 0 && name != "begins_with" && name != "contains" {
					pa, err := p.parsePath()
					if err != nil {
						return nil, err
					}
					fc.p = pa
					continue
				}
				o, err := p.parseOperand()
				if err != nil {
					return nil, err
				}
				fc.args = append(fc.args, o)
			}
			return fc, p.expectPunct(")")
		}
	}
	left, err := p.parseOperand()
	if err != nil {
		return nil, err
	}
	switch {
	case p.isKeyword("BETWEEN"):
		p.next()
		lo, err := p.parseOperand()
		if err != nil {
			return nil, err
		}
		if !p.isKeyword("AND") {
			return nil, p.syntaxError()
		}
		p.next()
		hi, err := p.parseOperand()
		if err != nil {
			return nil, err
		}
		return betweenCond{left, lo, hi}, nil
	case p.isKeyword("IN"):
		p.next()
		if err := p.expectPunct("("); err != nil {
			return nil, err
		}
		var list []operand
		for {
			o, err := p.parseOperand()
			if err != nil {
				return nil, err
			}
			list = append(list, o)
			if p.isPunct(",") {
				p.next()
				continue
			}
			break
		}
		return inCond{left, list}, p.expectPunct(")")
	}
	t = p.peek()
	if t.kind == tPunct {
		switch t.text {
		case "=", "<>", "<", "<=", ">", ">=":
			p.next()
			right, err := p.parseOperand()
			if err != nil {
				return nil, err
			}
			return cmpCond{op: t.text, a: left, b: right}, nil
		}
	}
	return nil, p.syntaxError()
}

// parseConditionExpr parses a condition, filter or key condition expression.
func parseConditionExpr(expr string, names map[string]string, values map[string]*AV) (condition, error) {
	if strings.TrimSpace(expr) == "" {
		return nil, nil
	}
	p, err := newParser(expr, names, values)
	if err != nil {
		return nil, err
	}
	c, err := p.parseCondition()
	if err != nil {
		return nil, err
	}
	return c, p.done()
}

// ---- update expressions ----

type setAction struct {
	p path
	v operand
}

type addAction struct {
	p path
	v operand
}

type updateExpr struct {
	sets    []setAction
	removes []path
	adds    []addAction
	deletes []addAction
}

func (p *parser) parseSetValue() (operand, error) {
	left, err := p.parseSetOperand()
	if err != nil {
		return nil, err
	}
	if p.isPunct("+") || p.isPunct("-") {
		op := p.next().text
		right, err := p.parseSetOperand()
		if err != nil {
			return nil, err
		}
		return arithOperand{op: op, a: left, b: right}, nil
	}
	return left, nil
}

func (p *parser) parseSetOperand() (operand, error) {
	t := p.peek()
	if t.kind == tIdent && p.toks[p.pos+1].text == "(" {
		switch strings.ToLower(t.text) {
		case "if_not_exists":
			p.next()
			p.next()
			pa, err := p.parsePath()
			if err != nil {
				return nil, err
			}
			if err := p.expectPunct(","); err != nil {
				return nil, err
			}
			def, err := p.parseSetValue()
			if err != nil {
				return nil, err
			}
			return ifNotExistsOperand{p: pa, def: def}, p.expectPunct(")")
		case "list_append":
			p.next()
			p.next()
			a, err := p.parseSetValue()
			if err != nil {
				return nil, err
			}
			if err := p.expectPunct(","); err != nil {
				return nil, err
			}
			b, err := p.parseSetValue()
			if err != nil {
				return nil, err
			}
			return listAppendOperand{a, b}, p.expectPunct(")")
		}
	}
	return p.parseOperand()
}

func parseUpdateExpr(expr string, names map[string]string, values map[string]*AV) (*updateExpr, error) {
	p, err := newParser(expr, names, values)
	if err != nil {
		return nil, err
	}
	u := &updateExpr{}
	seen := map[string]bool{}
	for p.peek().kind != tEOF {
		t := p.next()
		if t.kind != tIdent {
			p.pos--
			return nil, p.syntaxError()
		}
		clause := strings.ToUpper(t.text)
		if seen[clause] {
			return nil, apiErrorf(
				"Invalid UpdateExpression: The \"%s\" section can only be used once in an update expression;",
				clause,
			)
		}
		seen[clause] = true
		for {
			pa, err := p.parsePath()
			if err != nil {
				return nil, err
			}
			switch clause {
			case "SET":
				if err := p.expectPunct("="); err != nil {
					return nil, err
				}
				v, err := p.parseSetValue()
				if err != nil {
					return nil, err
				}
				u.sets = append(u.sets, setAction{pa, v})
			case "REMOVE":
				u.removes = append(u.removes, pa)
			case "ADD", "DELETE":
				v, err := p.parseOperand()
				if err != nil {
					return nil, err
				}
				if clause == "ADD" {
					u.adds = append(u.adds, addAction{pa, v})
				} else {
					u.deletes = append(u.deletes, addAction{pa, v})
				}
			default:
				return nil, apiErrorf("Invalid UpdateExpression: Syntax error; token: %q", t.text)
			}
			if !p.isPunct(",") {
				break
			}
			p.next()
		}
	}
	if len(seen) == 0 {
		return nil, apiErrorf("Invalid UpdateExpression: The expression can not be empty;")
	}
	return u, nil
}

// apply runs an update against an item in place. Every value is computed from the
// item as it was before the update, as DynamoDB does.
func (u *updateExpr) apply(it Item) error {
	orig := it.clone()
	type pending struct {
		p path
		v *AV
	}
	var sets []pending
	for _, s := range u.sets {
		v, err := s.v.eval(orig)
		if err != nil {
			return err
		}
		if v == nil {
			return apiErrorf("The provided expression refers to an attribute that does not exist in the item")
		}
		sets = append(sets, pending{s.p, v.clone()})
	}
	for _, s := range sets {
		if err := setPath(it, s.p, s.v); err != nil {
			return err
		}
	}
	for _, pa := range u.removes {
		removePath(it, pa)
	}
	for _, a := range u.adds {
		v, err := a.v.eval(orig)
		if err != nil {
			return err
		}
		cur := getPath(it, a.p)
		var next *AV
		switch {
		case cur == nil:
			next = v.clone()
		case cur.Type() == "N" && v.Type() == "N":
			x, _ := parseNum(*cur.N)
			y, _ := parseNum(*v.N)
			next = numAV(formatRat(new(big.Rat).Add(x, y)))
		case cur.Type() == v.Type() && (v.SS != nil || v.NS != nil || v.BS != nil):
			next = setUnion(cur, v)
		default:
			return apiErrorf(
				"Invalid UpdateExpression: Incorrect operand type for operator or function; operator: ADD, operand type: %s",
				v.Type(),
			)
		}
		if err := setPath(it, a.p, next); err != nil {
			return err
		}
	}
	for _, d := range u.deletes {
		v, err := d.v.eval(orig)
		if err != nil {
			return err
		}
		cur := getPath(it, d.p)
		if cur == nil {
			continue
		}
		if cur.Type() != v.Type() {
			return apiErrorf(
				"Invalid UpdateExpression: Incorrect operand type for operator or function; operator: DELETE, operand type: %s",
				v.Type(),
			)
		}
		next := setDifference(cur, v)
		if next == nil {
			removePath(it, d.p)
		} else if err := setPath(it, d.p, next); err != nil {
			return err
		}
	}
	return nil
}

func setUnion(a, b *AV) *AV {
	out := a.clone()
	switch {
	case a.SS != nil:
		for _, s := range b.SS {
			if !containsStr(out.SS, s) {
				out.SS = append(out.SS, s)
			}
		}
	case a.NS != nil:
		for _, s := range b.NS {
			if !containsStr(out.NS, s) {
				out.NS = append(out.NS, s)
			}
		}
	case a.BS != nil:
		for _, x := range b.BS {
			found := false
			for _, y := range out.BS {
				found = found || bytes.Equal(x, y)
			}
			if !found {
				out.BS = append(out.BS, x)
			}
		}
	}
	return out
}

// setDifference returns a minus b, or nil when nothing is left (the attribute is removed).
func setDifference(a, b *AV) *AV {
	out := &AV{}
	switch {
	case a.SS != nil:
		for _, s := range a.SS {
			if !containsStr(b.SS, s) {
				out.SS = append(out.SS, s)
			}
		}
		if len(out.SS) == 0 {
			return nil
		}
	case a.NS != nil:
		for _, s := range a.NS {
			if !containsStr(b.NS, s) {
				out.NS = append(out.NS, s)
			}
		}
		if len(out.NS) == 0 {
			return nil
		}
	case a.BS != nil:
		for _, x := range a.BS {
			found := false
			for _, y := range b.BS {
				found = found || bytes.Equal(x, y)
			}
			if !found {
				out.BS = append(out.BS, x)
			}
		}
		if len(out.BS) == 0 {
			return nil
		}
	}
	return out
}

func containsStr(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// ---- projections ----

func parseProjection(expr string, names map[string]string) ([]path, error) {
	if strings.TrimSpace(expr) == "" {
		return nil, nil
	}
	p, err := newParser(expr, names, nil)
	if err != nil {
		return nil, err
	}
	var paths []path
	for {
		pa, err := p.parsePath()
		if err != nil {
			return nil, err
		}
		paths = append(paths, pa)
		if !p.isPunct(",") {
			break
		}
		p.next()
	}
	return paths, p.done()
}

func project(it Item, paths []path) Item {
	if paths == nil || it == nil {
		return it
	}
	out := Item{}
	for _, pa := range paths {
		v := getPath(it, pa)
		if v == nil {
			continue
		}
		if len(pa) == 1 {
			out[pa[0].name] = v.clone()
			continue
		}
		// Rebuild the nesting down to the projected element.
		cur, ok := out[pa[0].name]
		if !ok {
			cur = emptyContainer(pa[1])
			out[pa[0].name] = cur
		}
		for i := 1; i < len(pa); i++ {
			last := i == len(pa)-1
			e := pa[i]
			var child *AV
			if last {
				child = v.clone()
			} else {
				child = emptyContainer(pa[i+1])
			}
			if e.isIdx {
				if cur.L == nil {
					break
				}
				cur.L = append(cur.L, child)
				cur = child
				continue
			}
			if cur.M == nil {
				break
			}
			if existing, ok := cur.M[e.name]; ok && !last {
				cur = existing
				continue
			}
			cur.M[e.name] = child
			cur = child
		}
	}
	return out
}

func emptyContainer(next pathElem) *AV {
	if next.isIdx {
		return &AV{L: []*AV{}}
	}
	return &AV{M: map[string]*AV{}}
}

// ---- paths ----

func getPath(it Item, pa path) *AV {
	if len(pa) == 0 {
		return nil
	}
	cur := it[pa[0].name]
	for _, e := range pa[1:] {
		if cur == nil {
			return nil
		}
		if e.isIdx {
			if cur.L == nil || e.index >= len(cur.L) {
				return nil
			}
			cur = cur.L[e.index]
		} else {
			if cur.M == nil {
				return nil
			}
			cur = cur.M[e.name]
		}
	}
	return cur
}

func setPath(it Item, pa path, v *AV) error {
	if len(pa) == 1 {
		it[pa[0].name] = v
		return nil
	}
	parent := getPath(it, pa[:len(pa)-1])
	last := pa[len(pa)-1]
	invalid := apiErrorf("The document path provided in the update expression is invalid for update")
	if parent == nil {
		return invalid
	}
	if last.isIdx {
		if parent.L == nil {
			return invalid
		}
		if last.index >= len(parent.L) {
			parent.L = append(parent.L, v)
		} else {
			parent.L[last.index] = v
		}
		return nil
	}
	if parent.M == nil {
		return invalid
	}
	parent.M[last.name] = v
	return nil
}

func removePath(it Item, pa path) {
	if len(pa) == 1 {
		delete(it, pa[0].name)
		return
	}
	parent := getPath(it, pa[:len(pa)-1])
	if parent == nil {
		return
	}
	last := pa[len(pa)-1]
	if last.isIdx {
		if parent.L != nil && last.index < len(parent.L) {
			parent.L = append(parent.L[:last.index], parent.L[last.index+1:]...)
		}
		return
	}
	if parent.M != nil {
		delete(parent.M, last.name)
	}
}
