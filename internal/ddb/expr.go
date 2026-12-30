package ddb

import (
	"bytes"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

// ---------------------------------------------------------------- tokens

type tokKind int

const (
	tEOF tokKind = iota
	tIdent
	tName  // #name
	tValue // :value
	tNum   // integer (list index)
	tPunct
)

type token struct {
	k   tokKind
	s   string
	pos int
}

func tokenize(src string) ([]token, error) {
	var out []token
	i := 0
	for i < len(src) {
		c := src[i]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			i++
		case c == '#' || c == ':':
			j := i + 1
			for j < len(src) && isIdentChar(src[j]) {
				j++
			}
			if j == i+1 {
				return nil, validation("Invalid %s: Syntax error; token: \"%c\", near: \"%s\"", "expression", c, near(src, i))
			}
			k := tName
			if c == ':' {
				k = tValue
			}
			out = append(out, token{k, src[i:j], i})
			i = j
		case c >= '0' && c <= '9':
			j := i
			for j < len(src) && src[j] >= '0' && src[j] <= '9' {
				j++
			}
			out = append(out, token{tNum, src[i:j], i})
			i = j
		case isIdentChar(c):
			j := i
			for j < len(src) && isIdentChar(src[j]) {
				j++
			}
			out = append(out, token{tIdent, src[i:j], i})
			i = j
		case c == '<' && i+1 < len(src) && (src[i+1] == '>' || src[i+1] == '='):
			out = append(out, token{tPunct, src[i : i+2], i})
			i += 2
		case c == '>' && i+1 < len(src) && src[i+1] == '=':
			out = append(out, token{tPunct, ">=", i})
			i += 2
		case strings.ContainsRune("()[],.=<>+-", rune(c)):
			out = append(out, token{tPunct, string(c), i})
			i++
		default:
			r, _ := utf8.DecodeRuneInString(src[i:])
			return nil, validation("Invalid expression: Syntax error; token: \"%c\", near: \"%s\"", r, near(src, i))
		}
	}
	out = append(out, token{tEOF, "", len(src)})
	return out, nil
}

func near(src string, i int) string {
	lo := i - 5
	if lo < 0 {
		lo = 0
	}
	hi := i + 10
	if hi > len(src) {
		hi = len(src)
	}
	return src[lo:hi]
}

func isIdentChar(c byte) bool {
	return c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
}

// ---------------------------------------------------------------- AST

type pathElem struct {
	name  string
	index int
	isIdx bool
}

type path []pathElem

func (p path) String() string {
	var b strings.Builder
	for i, e := range p {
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

type operand interface{}

type opPath struct{ p path }
type opValue struct{ v *AV }
type opSize struct{ p path }
type opIfNotExists struct {
	p   path
	def operand
}
type opListAppend struct{ a, b operand }
type opArith struct {
	op   byte
	a, b operand
}

type cond interface{}

type cCmp struct {
	op   string
	a, b operand
}
type cBetween struct{ x, lo, hi operand }
type cIn struct {
	x    operand
	list []operand
}
type cFn struct {
	name string
	args []operand
}
type cAnd struct{ a, b cond }
type cOr struct{ a, b cond }
type cNot struct{ a cond }

// ---------------------------------------------------------------- parser

type exprCtx struct {
	names     map[string]string
	values    map[string]*AV
	usedNames map[string]bool
	usedVals  map[string]bool
	kind      string // for messages
}

func newCtx(names map[string]string, values map[string]*AV) *exprCtx {
	return &exprCtx{names: names, values: values, usedNames: map[string]bool{}, usedVals: map[string]bool{}}
}

// unused reports names/values supplied but never referenced.
func (c *exprCtx) unused() error {
	var un []string
	for k := range c.names {
		if !c.usedNames[k] {
			un = append(un, k)
		}
	}
	if len(un) > 0 {
		sort.Strings(un)
		return validation("Value provided in ExpressionAttributeNames unused in expressions: keys: {%s}", strings.Join(un, ", "))
	}
	for k := range c.values {
		if !c.usedVals[k] {
			un = append(un, k)
		}
	}
	if len(un) > 0 {
		sort.Strings(un)
		return validation("Value provided in ExpressionAttributeValues unused in expressions: keys: {%s}", strings.Join(un, ", "))
	}
	return nil
}

type eparser struct {
	toks []token
	i    int
	ctx  *exprCtx
	src  string
	kind string
}

func (p *eparser) peek() token { return p.toks[p.i] }
func (p *eparser) next() token { t := p.toks[p.i]; p.i++; return t }

func (p *eparser) errAt(t token) error {
	if t.k == tEOF {
		return validation("Invalid %s: Syntax error; token: \"<EOF>\", near: \"%s\"", p.kind, near(p.src, len(p.src)))
	}
	return validation("Invalid %s: Syntax error; token: \"%s\", near: \"%s\"", p.kind, t.s, near(p.src, t.pos))
}

func (p *eparser) isPunct(s string) bool {
	t := p.peek()
	return t.k == tPunct && t.s == s
}

func (p *eparser) isKeyword(s string) bool {
	t := p.peek()
	return t.k == tIdent && strings.EqualFold(t.s, s)
}

func (p *eparser) expect(s string) error {
	t := p.next()
	if t.k != tPunct || t.s != s {
		return p.errAt(t)
	}
	return nil
}

func (p *eparser) name(t token) (string, error) {
	if t.k == tName {
		n, ok := p.ctx.names[t.s]
		if !ok {
			return "", validation("Invalid %s: An expression attribute name used in the document path is not defined; attribute name: %s", p.kind, t.s)
		}
		p.ctx.usedNames[t.s] = true
		return n, nil
	}
	if t.k == tIdent {
		return t.s, nil
	}
	return "", p.errAt(t)
}

func (p *eparser) parsePath() (path, error) {
	t := p.next()
	n, err := p.name(t)
	if err != nil {
		return nil, err
	}
	out := path{{name: n}}
	for {
		if p.isPunct(".") {
			p.next()
			n, err := p.name(p.next())
			if err != nil {
				return nil, err
			}
			out = append(out, pathElem{name: n})
			continue
		}
		if p.isPunct("[") {
			p.next()
			t := p.next()
			if t.k != tNum {
				return nil, p.errAt(t)
			}
			idx, _ := strconv.Atoi(t.s)
			if err := p.expect("]"); err != nil {
				return nil, err
			}
			out = append(out, pathElem{index: idx, isIdx: true})
			continue
		}
		return out, nil
	}
}

func (p *eparser) value(t token) (*AV, error) {
	v, ok := p.ctx.values[t.s]
	if !ok {
		return nil, validation("Invalid %s: An expression attribute value used in expression is not defined; attribute value: %s", p.kind, t.s)
	}
	p.ctx.usedVals[t.s] = true
	return v, nil
}

// operand: path | :value | size(path) (conditions); update operands add if_not_exists / list_append.
func (p *eparser) parseOperand(update bool) (operand, error) {
	t := p.peek()
	switch t.k {
	case tValue:
		p.next()
		v, err := p.value(t)
		if err != nil {
			return nil, err
		}
		return opValue{v}, nil
	case tIdent:
		if p.toks[p.i+1].k == tPunct && p.toks[p.i+1].s == "(" {
			fn := t.s
			switch {
			case fn == "size" && !update:
				p.next()
				p.next()
				pa, err := p.parsePath()
				if err != nil {
					return nil, err
				}
				if err := p.expect(")"); err != nil {
					return nil, err
				}
				return opSize{pa}, nil
			case fn == "if_not_exists" && update:
				p.next()
				p.next()
				pa, err := p.parsePath()
				if err != nil {
					return nil, err
				}
				if err := p.expect(","); err != nil {
					return nil, err
				}
				d, err := p.parseOperand(true)
				if err != nil {
					return nil, err
				}
				if err := p.expect(")"); err != nil {
					return nil, err
				}
				return opIfNotExists{pa, d}, nil
			case fn == "list_append" && update:
				p.next()
				p.next()
				a, err := p.parseOperand(true)
				if err != nil {
					return nil, err
				}
				if err := p.expect(","); err != nil {
					return nil, err
				}
				b, err := p.parseOperand(true)
				if err != nil {
					return nil, err
				}
				if err := p.expect(")"); err != nil {
					return nil, err
				}
				return opListAppend{a, b}, nil
			default:
				return nil, validation("Invalid %s: Invalid function name; function: %s", p.kind, fn)
			}
		}
		pa, err := p.parsePath()
		if err != nil {
			return nil, err
		}
		return opPath{pa}, nil
	case tName:
		pa, err := p.parsePath()
		if err != nil {
			return nil, err
		}
		return opPath{pa}, nil
	}
	return nil, p.errAt(t)
}

var condFns = map[string]int{"attribute_exists": 1, "attribute_not_exists": 1, "attribute_type": 2,
	"begins_with": 2, "contains": 2}

func (p *eparser) parseCond() (cond, error) { return p.parseOr() }

func (p *eparser) parseOr() (cond, error) {
	a, err := p.parseAnd()
	if err != nil {
		return nil, err
	}
	for p.isKeyword("OR") {
		p.next()
		b, err := p.parseAnd()
		if err != nil {
			return nil, err
		}
		a = cOr{a, b}
	}
	return a, nil
}

func (p *eparser) parseAnd() (cond, error) {
	a, err := p.parseNot()
	if err != nil {
		return nil, err
	}
	for p.isKeyword("AND") {
		p.next()
		b, err := p.parseNot()
		if err != nil {
			return nil, err
		}
		a = cAnd{a, b}
	}
	return a, nil
}

func (p *eparser) parseNot() (cond, error) {
	if p.isKeyword("NOT") {
		p.next()
		a, err := p.parseNot()
		if err != nil {
			return nil, err
		}
		return cNot{a}, nil
	}
	return p.parsePrimary()
}

func (p *eparser) parsePrimary() (cond, error) {
	if p.isPunct("(") {
		p.next()
		c, err := p.parseCond()
		if err != nil {
			return nil, err
		}
		if err := p.expect(")"); err != nil {
			return nil, err
		}
		return c, nil
	}
	t := p.peek()
	if t.k == tIdent && p.toks[p.i+1].k == tPunct && p.toks[p.i+1].s == "(" {
		if n, ok := condFns[t.s]; ok {
			p.next()
			p.next()
			var args []operand
			pa, err := p.parsePath()
			if err != nil {
				return nil, err
			}
			args = append(args, opPath{pa})
			for i := 1; i < n; i++ {
				if err := p.expect(","); err != nil {
					return nil, err
				}
				o, err := p.parseOperand(false)
				if err != nil {
					return nil, err
				}
				args = append(args, o)
			}
			if err := p.expect(")"); err != nil {
				return nil, err
			}
			return cFn{t.s, args}, nil
		}
	}
	a, err := p.parseOperand(false)
	if err != nil {
		return nil, err
	}
	t = p.peek()
	if t.k == tPunct {
		switch t.s {
		case "=", "<>", "<", "<=", ">", ">=":
			p.next()
			b, err := p.parseOperand(false)
			if err != nil {
				return nil, err
			}
			return cCmp{t.s, a, b}, nil
		}
	}
	if p.isKeyword("BETWEEN") {
		p.next()
		lo, err := p.parseOperand(false)
		if err != nil {
			return nil, err
		}
		if !p.isKeyword("AND") {
			return nil, p.errAt(p.peek())
		}
		p.next()
		hi, err := p.parseOperand(false)
		if err != nil {
			return nil, err
		}
		return cBetween{a, lo, hi}, nil
	}
	if p.isKeyword("IN") {
		p.next()
		if err := p.expect("("); err != nil {
			return nil, err
		}
		var list []operand
		for {
			o, err := p.parseOperand(false)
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
		if err := p.expect(")"); err != nil {
			return nil, err
		}
		return cIn{a, list}, nil
	}
	return nil, p.errAt(p.peek())
}

func parseCondition(src, kind string, ctx *exprCtx) (cond, error) {
	toks, err := tokenize(src)
	if err != nil {
		return nil, err
	}
	p := &eparser{toks: toks, ctx: ctx, src: src, kind: kind}
	if p.peek().k == tEOF {
		return nil, validation("Invalid %s: The expression can not be empty;", kind)
	}
	c, err := p.parseCond()
	if err != nil {
		return nil, err
	}
	if p.peek().k != tEOF {
		return nil, p.errAt(p.peek())
	}
	return c, nil
}

// ---------------------------------------------------------------- update AST

type setAction struct {
	p path
	v operand
}

type pathVal struct {
	p path
	v *AV
}

type updateExpr struct {
	set    []setAction
	remove []path
	add    []pathVal
	del    []pathVal
}

func parseUpdate(src string, ctx *exprCtx) (*updateExpr, error) {
	toks, err := tokenize(src)
	if err != nil {
		return nil, err
	}
	p := &eparser{toks: toks, ctx: ctx, src: src, kind: "UpdateExpression"}
	u := &updateExpr{}
	seen := map[string]bool{}
	if p.peek().k == tEOF {
		return nil, validation("Invalid UpdateExpression: The expression can not be empty;")
	}
	for p.peek().k != tEOF {
		t := p.next()
		if t.k != tIdent {
			return nil, p.errAt(t)
		}
		clause := strings.ToUpper(t.s)
		if clause != "SET" && clause != "REMOVE" && clause != "ADD" && clause != "DELETE" {
			return nil, p.errAt(t)
		}
		if seen[clause] {
			return nil, validation("Invalid UpdateExpression: The \"%s\" section can only be used once in an update expression;", clause)
		}
		seen[clause] = true
		for {
			pa, err := p.parsePath()
			if err != nil {
				return nil, err
			}
			switch clause {
			case "SET":
				if err := p.expect("="); err != nil {
					return nil, err
				}
				a, err := p.parseOperand(true)
				if err != nil {
					return nil, err
				}
				if p.isPunct("+") || p.isPunct("-") {
					op := p.next().s[0]
					b, err := p.parseOperand(true)
					if err != nil {
						return nil, err
					}
					a = opArith{op, a, b}
				}
				u.set = append(u.set, setAction{pa, a})
			case "REMOVE":
				u.remove = append(u.remove, pa)
			case "ADD", "DELETE":
				t := p.next()
				if t.k != tValue {
					return nil, p.errAt(t)
				}
				v, err := p.value(t)
				if err != nil {
					return nil, err
				}
				if clause == "ADD" {
					u.add = append(u.add, pathVal{pa, v})
				} else {
					u.del = append(u.del, pathVal{pa, v})
				}
			}
			if p.isPunct(",") {
				p.next()
				continue
			}
			break
		}
	}
	// Two actions on the same (or an overlapping) path are refused.
	var all []path
	for _, s := range u.set {
		all = append(all, s.p)
	}
	all = append(all, u.remove...)
	for _, a := range u.add {
		all = append(all, a.p)
	}
	for _, d := range u.del {
		all = append(all, d.p)
	}
	for i := 0; i < len(all); i++ {
		for j := i + 1; j < len(all); j++ {
			if overlaps(all[i], all[j]) {
				return nil, validation("Invalid UpdateExpression: Two document paths overlap with each other; must remove or rewrite one of these paths; path one: [%s], path two: [%s]",
					pathList(all[i]), pathList(all[j]))
			}
		}
	}
	return u, nil
}

func pathList(p path) string {
	var parts []string
	for _, e := range p {
		if e.isIdx {
			parts = append(parts, "["+strconv.Itoa(e.index)+"]")
		} else {
			parts = append(parts, e.name)
		}
	}
	return strings.Join(parts, ", ")
}

func overlaps(a, b path) bool {
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	for i := 0; i < n; i++ {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// ---------------------------------------------------------------- evaluation

func resolve(item *Map, p path) *AV {
	if item == nil || len(p) == 0 {
		return nil
	}
	cur := item.Get(p[0].name)
	for _, e := range p[1:] {
		if cur == nil {
			return nil
		}
		if e.isIdx {
			if cur.K != KL || e.index >= len(cur.L) {
				return nil
			}
			cur = cur.L[e.index]
		} else {
			if cur.K != KM {
				return nil
			}
			cur = cur.M.Get(e.name)
		}
	}
	return cur
}

func evalOperand(item *Map, o operand) (*AV, error) {
	switch x := o.(type) {
	case opValue:
		return x.v, nil
	case opPath:
		return resolve(item, x.p), nil
	case opSize:
		v := resolve(item, x.p)
		if v == nil {
			return nil, nil
		}
		var n int
		switch v.K {
		case KS:
			n = utf8.RuneCountInString(v.S)
		case KB:
			n = len(v.B)
		case KSS, KNS:
			n = len(v.SS)
		case KBS:
			n = len(v.BS)
		case KL:
			n = len(v.L)
		case KM:
			n = v.M.Len()
		default:
			return nil, nil
		}
		return Int(int64(n)), nil
	case opIfNotExists:
		if v := resolve(item, x.p); v != nil {
			return v, nil
		}
		return evalOperand(item, x.def)
	case opListAppend:
		a, err := evalOperand(item, x.a)
		if err != nil {
			return nil, err
		}
		b, err := evalOperand(item, x.b)
		if err != nil {
			return nil, err
		}
		if a == nil || b == nil {
			return nil, validation("The provided expression refers to an attribute that does not exist in the item")
		}
		if a.K != KL || b.K != KL {
			return nil, validation("An operand in the update expression has an incorrect data type")
		}
		out := append(append([]*AV{}, a.L...), b.L...)
		return L(out...), nil
	case opArith:
		a, err := evalOperand(item, x.a)
		if err != nil {
			return nil, err
		}
		b, err := evalOperand(item, x.b)
		if err != nil {
			return nil, err
		}
		if a == nil || b == nil {
			return nil, validation("The provided expression refers to an attribute that does not exist in the item")
		}
		if a.K != KN || b.K != KN {
			return nil, validation("An operand in the update expression has an incorrect data type")
		}
		var r Dec
		if x.op == '+' {
			r = a.Dec().Add(b.Dec())
		} else {
			r = a.Dec().Sub(b.Dec())
		}
		if err := checkRange(r); err != nil {
			return nil, err
		}
		return &AV{K: KN, S: r.String()}, nil
	}
	return nil, validation("bad operand")
}

func evalCond(item *Map, c cond) (bool, error) {
	switch x := c.(type) {
	case cAnd:
		a, err := evalCond(item, x.a)
		if err != nil || !a {
			return false, err
		}
		return evalCond(item, x.b)
	case cOr:
		a, err := evalCond(item, x.a)
		if err != nil {
			return false, err
		}
		if a {
			return true, nil
		}
		return evalCond(item, x.b)
	case cNot:
		a, err := evalCond(item, x.a)
		return !a, err
	case cCmp:
		a, err := evalOperand(item, x.a)
		if err != nil {
			return false, err
		}
		b, err := evalOperand(item, x.b)
		if err != nil {
			return false, err
		}
		if a == nil || b == nil {
			return false, nil
		}
		switch x.op {
		case "=":
			return Equal(a, b), nil
		case "<>":
			return !Equal(a, b), nil
		}
		cmp, ok := compareScalar(a, b)
		if !ok {
			return false, nil
		}
		switch x.op {
		case "<":
			return cmp < 0, nil
		case "<=":
			return cmp <= 0, nil
		case ">":
			return cmp > 0, nil
		case ">=":
			return cmp >= 0, nil
		}
	case cBetween:
		v, err := evalOperand(item, x.x)
		if err != nil {
			return false, err
		}
		lo, err := evalOperand(item, x.lo)
		if err != nil {
			return false, err
		}
		hi, err := evalOperand(item, x.hi)
		if err != nil {
			return false, err
		}
		c1, ok1 := compareScalar(v, lo)
		c2, ok2 := compareScalar(v, hi)
		return ok1 && ok2 && c1 >= 0 && c2 <= 0, nil
	case cIn:
		v, err := evalOperand(item, x.x)
		if err != nil || v == nil {
			return false, err
		}
		for _, o := range x.list {
			w, err := evalOperand(item, o)
			if err != nil {
				return false, err
			}
			if w != nil && Equal(v, w) {
				return true, nil
			}
		}
		return false, nil
	case cFn:
		target := resolve(item, x.args[0].(opPath).p)
		switch x.name {
		case "attribute_exists":
			return target != nil, nil
		case "attribute_not_exists":
			return target == nil, nil
		case "attribute_type":
			t, err := evalOperand(item, x.args[1])
			if err != nil {
				return false, err
			}
			if t == nil || t.K != KS {
				return false, validation("Invalid ConditionExpression: Incorrect operand type for operator or function; operator or function: attribute_type, operand type: %s", kindName(t))
			}
			return target != nil && target.K.String() == t.S, nil
		case "begins_with":
			pre, err := evalOperand(item, x.args[1])
			if err != nil {
				return false, err
			}
			if target == nil || pre == nil {
				return false, nil
			}
			if target.K == KS && pre.K == KS {
				return strings.HasPrefix(target.S, pre.S), nil
			}
			if target.K == KB && pre.K == KB {
				return bytes.HasPrefix(target.B, pre.B), nil
			}
			return false, nil
		case "contains":
			op, err := evalOperand(item, x.args[1])
			if err != nil {
				return false, err
			}
			if target == nil || op == nil {
				return false, nil
			}
			switch target.K {
			case KS:
				return op.K == KS && strings.Contains(target.S, op.S), nil
			case KB:
				return op.K == KB && bytes.Contains(target.B, op.B), nil
			case KSS:
				if op.K != KS {
					return false, nil
				}
				for _, s := range target.SS {
					if s == op.S {
						return true, nil
					}
				}
				return false, nil
			case KNS:
				if op.K != KN {
					return false, nil
				}
				for _, s := range target.SS {
					if d, _ := ParseDec(s); d.Cmp(op.Dec()) == 0 {
						return true, nil
					}
				}
				return false, nil
			case KBS:
				if op.K != KB {
					return false, nil
				}
				for _, b := range target.BS {
					if bytes.Equal(b, op.B) {
						return true, nil
					}
				}
				return false, nil
			case KL:
				for _, e := range target.L {
					if Equal(e, op) {
						return true, nil
					}
				}
				return false, nil
			}
			return false, nil
		}
	}
	return false, validation("bad condition")
}

func kindName(a *AV) string {
	if a == nil {
		return "NULL"
	}
	return a.K.String()
}

// ---------------------------------------------------------------- applying updates

func setAt(item *Map, p path, v *AV) error {
	if len(p) == 1 {
		item.Set(p[0].name, v)
		return nil
	}
	parent := resolve(item, p[:len(p)-1])
	last := p[len(p)-1]
	if parent == nil {
		return validation("The document path provided in the update expression is invalid for update")
	}
	if last.isIdx {
		if parent.K != KL {
			return validation("The document path provided in the update expression is invalid for update")
		}
		if last.index >= len(parent.L) {
			parent.L = append(parent.L, v)
		} else {
			parent.L[last.index] = v
		}
		return nil
	}
	if parent.K != KM {
		return validation("The document path provided in the update expression is invalid for update")
	}
	parent.M.Set(last.name, v)
	return nil
}

func removeAt(item *Map, p path) {
	if len(p) == 1 {
		item.Delete(p[0].name)
		return
	}
	parent := resolve(item, p[:len(p)-1])
	last := p[len(p)-1]
	if parent == nil {
		return
	}
	if last.isIdx {
		if parent.K == KL && last.index < len(parent.L) {
			parent.L = append(parent.L[:last.index:last.index], parent.L[last.index+1:]...)
		}
		return
	}
	if parent.K == KM {
		parent.M.Delete(last.name)
	}
}

// applyUpdate returns the new item (old is not modified) and the top-level
// attribute names the expression touched.
func applyUpdate(old *Map, u *updateExpr) (*Map, []string, error) {
	// Every SET right-hand side is evaluated against the item as it was.
	vals := make([]*AV, len(u.set))
	for i, s := range u.set {
		v, err := evalOperand(old, s.v)
		if err != nil {
			return nil, nil, err
		}
		if v == nil {
			return nil, nil, validation("The provided expression refers to an attribute that does not exist in the item")
		}
		vals[i] = v.Clone()
	}
	item := old.Clone()
	if item == nil {
		item = NewMap()
	}
	var touched []string
	touch := func(p path) { touched = append(touched, p[0].name) }
	for i, s := range u.set {
		if err := setAt(item, s.p, vals[i]); err != nil {
			return nil, nil, err
		}
		touch(s.p)
	}
	for _, p := range u.remove {
		removeAt(item, p)
		touch(p)
	}
	for _, a := range u.add {
		cur := resolve(item, a.p)
		switch a.v.K {
		case KN:
			if cur == nil {
				if err := setAt(item, a.p, a.v.Clone()); err != nil {
					return nil, nil, err
				}
			} else if cur.K != KN {
				return nil, nil, validation("An operand in the update expression has an incorrect data type")
			} else {
				r := cur.Dec().Add(a.v.Dec())
				if err := checkRange(r); err != nil {
					return nil, nil, err
				}
				if err := setAt(item, a.p, &AV{K: KN, S: r.String()}); err != nil {
					return nil, nil, err
				}
			}
		case KSS, KNS, KBS:
			if cur == nil {
				if err := setAt(item, a.p, a.v.Clone()); err != nil {
					return nil, nil, err
				}
			} else if cur.K != a.v.K {
				return nil, nil, validation("An operand in the update expression has an incorrect data type")
			} else {
				n := cur.Clone()
				setUnion(n, a.v)
				if err := setAt(item, a.p, n); err != nil {
					return nil, nil, err
				}
			}
		default:
			return nil, nil, validation("Invalid UpdateExpression: Incorrect operand type for operator or function; operator: ADD, operand type: %s", a.v.K)
		}
		touch(a.p)
	}
	for _, d := range u.del {
		if d.v.K != KSS && d.v.K != KNS && d.v.K != KBS {
			return nil, nil, validation("Invalid UpdateExpression: Incorrect operand type for operator or function; operator: DELETE, operand type: %s", d.v.K)
		}
		cur := resolve(item, d.p)
		if cur != nil {
			if cur.K != d.v.K {
				return nil, nil, validation("An operand in the update expression has an incorrect data type")
			}
			n := cur.Clone()
			setDiff(n, d.v)
			if len(n.SS) == 0 && len(n.BS) == 0 {
				removeAt(item, d.p)
			} else if err := setAt(item, d.p, n); err != nil {
				return nil, nil, err
			}
		}
		touch(d.p)
	}
	return item, touched, nil
}

func setUnion(dst, add *AV) {
	if dst.K == KBS {
		for _, b := range add.BS {
			found := false
			for _, x := range dst.BS {
				if bytes.Equal(x, b) {
					found = true
					break
				}
			}
			if !found {
				dst.BS = append(dst.BS, append([]byte(nil), b...))
			}
		}
		return
	}
	for _, s := range add.SS {
		found := false
		for _, x := range dst.SS {
			if x == s || (dst.K == KNS && decEq(x, s)) {
				found = true
				break
			}
		}
		if !found {
			dst.SS = append(dst.SS, s)
		}
	}
}

func setDiff(dst, del *AV) {
	if dst.K == KBS {
		var keep [][]byte
		for _, x := range dst.BS {
			drop := false
			for _, b := range del.BS {
				if bytes.Equal(x, b) {
					drop = true
				}
			}
			if !drop {
				keep = append(keep, x)
			}
		}
		dst.BS = keep
		return
	}
	var keep []string
	for _, x := range dst.SS {
		drop := false
		for _, s := range del.SS {
			if x == s || (dst.K == KNS && decEq(x, s)) {
				drop = true
			}
		}
		if !drop {
			keep = append(keep, x)
		}
	}
	dst.SS = keep
}

func decEq(a, b string) bool {
	x, _ := ParseDec(a)
	y, _ := ParseDec(b)
	return x.Cmp(y) == 0
}

// ---------------------------------------------------------------- projection

func parseProjection(src string, ctx *exprCtx) ([]path, error) {
	toks, err := tokenize(src)
	if err != nil {
		return nil, err
	}
	p := &eparser{toks: toks, ctx: ctx, src: src, kind: "ProjectionExpression"}
	var out []path
	for {
		pa, err := p.parsePath()
		if err != nil {
			return nil, err
		}
		out = append(out, pa)
		if p.isPunct(",") {
			p.next()
			continue
		}
		break
	}
	if p.peek().k != tEOF {
		return nil, p.errAt(p.peek())
	}
	return out, nil
}

func project(item *Map, paths []path) *Map {
	out := NewMap()
	for _, p := range paths {
		v := resolve(item, p)
		if v == nil {
			continue
		}
		if len(p) == 1 {
			out.Set(p[0].name, v.Clone())
			continue
		}
		// nested: rebuild the enclosing maps
		top := p[0].name
		if out.Get(top) == nil {
			out.Set(top, item.Get(top).Clone())
		}
	}
	return out
}
