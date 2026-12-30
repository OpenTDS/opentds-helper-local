package jsonx

import (
	"fmt"
	"math"
	"math/big"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// ParseOptions selects the dialect of the parser.
type ParseOptions struct {
	// JS: every number is a float64 (Node's JSON.parse); errors read like V8's.
	// Otherwise Python json.loads: integers stay exact, NaN/Infinity accepted,
	// errors read like Python's.
	JS bool
	// BigIntAsString (JS only): an integer literal outside the safe-integer
	// range comes back as its source text (the lists import reviver).
	BigIntAsString bool
	// BigInts counts the integers kept as strings.
	BigInts *int
}

// SyntaxError carries the dialect-specific message.
type SyntaxError struct {
	Msg string
	Pos int // character (Python) or UTF-16 unit (JS) offset
}

func (e *SyntaxError) Error() string { return e.Msg }

// ParsePy parses like Python's json.loads.
func ParsePy(s string) (any, error) { return Parse(s, ParseOptions{}) }

// ParseJS parses like JSON.parse.
func ParseJS(s string) (any, error) { return Parse(s, ParseOptions{JS: true}) }

// Parse parses s.
func Parse(s string, opt ParseOptions) (v any, err error) {
	p := &parser{s: s, opt: opt}
	defer func() {
		if r := recover(); r != nil {
			if se, ok := r.(*SyntaxError); ok {
				v, err = nil, se
				return
			}
			panic(r)
		}
	}()
	p.ws()
	if opt.JS && p.i >= len(p.s) {
		p.fail("end", p.i)
	}
	v = p.value()
	p.ws()
	if p.i < len(p.s) {
		if opt.JS {
			p.fail("extra", p.i)
		}
		p.fail("Extra data", p.i)
	}
	return v, nil
}

type parser struct {
	s   string
	i   int
	opt ParseOptions
}

// charIndex converts a byte offset to a character offset (Python) or a
// UTF-16 offset (JS).
func (p *parser) charIndex(b int) int {
	if b > len(p.s) {
		b = len(p.s)
	}
	n := 0
	for _, r := range p.s[:b] {
		if p.opt.JS && r >= 0x10000 {
			n += 2
		} else {
			n++
		}
	}
	return n
}

func (p *parser) fail(msg string, at int) {
	pos := p.charIndex(at)
	if !p.opt.JS {
		before := p.s[:min(at, len(p.s))]
		line := strings.Count(before, "\n") + 1
		col := pos + 1
		if j := strings.LastIndex(before, "\n"); j >= 0 {
			col = pos - p.charIndex(j)
		}
		panic(&SyntaxError{Msg: fmt.Sprintf("%s: line %d column %d (char %d)", msg, line, col, pos), Pos: pos})
	}
	panic(&SyntaxError{Msg: p.jsMessage(msg, at, pos), Pos: pos})
}

// V8's JSON.parse messages (Node 24).
func (p *parser) jsMessage(kind string, at, pos int) string {
	where := func() string {
		before := p.s[:min(at, len(p.s))]
		line := strings.Count(before, "\n") + 1
		col := pos + 1
		if j := strings.LastIndex(before, "\n"); j >= 0 {
			col = pos - p.charIndex(j)
		}
		return fmt.Sprintf(" in JSON at position %d (line %d column %d)", pos, line, col)
	}
	switch kind {
	case "end":
		return "Unexpected end of JSON input"
	case "extra":
		return "Unexpected non-whitespace character after JSON" + where()
	case "propname":
		return "Expected property name or '}'" + where()
	case "colon":
		return "Expected ':' after property name" + where()
	case "objsep":
		return "Expected ',' or '}' after property value" + where()
	case "arrsep":
		return "Expected ',' or ']' after array element" + where()
	case "unterminated":
		return "Unterminated string" + where()
	case "control":
		return "Bad control character in string literal" + where()
	case "escape":
		return "Bad escaped character" + where()
	case "unicode":
		return "Bad Unicode escape" + where()
	case "minus":
		return "No number after minus sign" + where()
	case "fraction":
		return "Unterminated fractional number" + where()
	case "exponent":
		return "Exponent part is missing a number" + where()
	}
	// unexpected token
	if at >= len(p.s) {
		return "Unexpected end of JSON input"
	}
	r, _ := utf8.DecodeRuneInString(p.s[at:])
	src := p.s
	if utf8.RuneCountInString(src) <= 40 {
		return fmt.Sprintf("Unexpected token '%c', \"%s\" is not valid JSON", r, src)
	}
	lo := at - 10
	if lo < 0 {
		lo = 0
	}
	hi := at + 10
	if hi > len(src) {
		hi = len(src)
	}
	for lo > 0 && !utf8.RuneStart(src[lo]) {
		lo--
	}
	for hi < len(src) && !utf8.RuneStart(src[hi]) {
		hi++
	}
	pre, post := "...", "..."
	if lo == 0 {
		pre = ""
	}
	if hi == len(src) {
		post = ""
	}
	return fmt.Sprintf("Unexpected token '%c', %s\"%s\"%s is not valid JSON", r, pre, src[lo:hi], post)
}

func (p *parser) ws() {
	for p.i < len(p.s) {
		switch p.s[p.i] {
		case ' ', '\t', '\n', '\r':
			p.i++
		default:
			return
		}
	}
}

func (p *parser) value() any {
	if p.i >= len(p.s) {
		if p.opt.JS {
			p.fail("end", p.i)
		}
		p.fail("Expecting value", p.i)
	}
	c := p.s[p.i]
	switch {
	case c == '{':
		return p.object()
	case c == '[':
		return p.array()
	case c == '"':
		return p.str()
	case c == '-' || (c >= '0' && c <= '9'):
		if !p.opt.JS && strings.HasPrefix(p.s[p.i:], "-Infinity") {
			p.i += 9
			return math.Inf(-1)
		}
		return p.number()
	case strings.HasPrefix(p.s[p.i:], "true"):
		p.i += 4
		return true
	case strings.HasPrefix(p.s[p.i:], "false"):
		p.i += 5
		return false
	case strings.HasPrefix(p.s[p.i:], "null"):
		p.i += 4
		return nil
	case !p.opt.JS && strings.HasPrefix(p.s[p.i:], "NaN"):
		p.i += 3
		return math.NaN()
	case !p.opt.JS && strings.HasPrefix(p.s[p.i:], "Infinity"):
		p.i += 8
		return math.Inf(1)
	}
	if p.opt.JS {
		p.fail("token", p.i)
	}
	p.fail("Expecting value", p.i)
	return nil
}

func (p *parser) object() any {
	start := p.i
	_ = start
	p.i++
	o := &Obj{vals: map[string]any{}}
	p.ws()
	if p.i < len(p.s) && p.s[p.i] == '}' {
		p.i++
		return o
	}
	for {
		if p.i >= len(p.s) || p.s[p.i] != '"' {
			if p.opt.JS {
				if p.i >= len(p.s) {
					p.fail("end", p.i)
				}
				p.fail("propname", p.i)
			}
			p.fail("Expecting property name enclosed in double quotes", p.i)
		}
		k := p.str()
		p.ws()
		if p.i >= len(p.s) || p.s[p.i] != ':' {
			if p.opt.JS {
				if p.i >= len(p.s) {
					p.fail("end", p.i)
				}
				p.fail("colon", p.i)
			}
			p.fail("Expecting ':' delimiter", p.i)
		}
		p.i++
		p.ws()
		v := p.value()
		o.Set(k, v)
		p.ws()
		if p.i < len(p.s) && p.s[p.i] == '}' {
			p.i++
			return o
		}
		if p.i >= len(p.s) || p.s[p.i] != ',' {
			if p.opt.JS {
				if p.i >= len(p.s) {
					p.fail("end", p.i)
				}
				p.fail("objsep", p.i)
			}
			p.fail("Expecting ',' delimiter", p.i)
		}
		p.i++
		p.ws()
	}
}

func (p *parser) array() any {
	p.i++
	arr := []any{}
	p.ws()
	if p.i < len(p.s) && p.s[p.i] == ']' {
		p.i++
		return arr
	}
	for {
		v := p.value()
		arr = append(arr, v)
		p.ws()
		if p.i < len(p.s) && p.s[p.i] == ']' {
			p.i++
			return arr
		}
		if p.i >= len(p.s) || p.s[p.i] != ',' {
			if p.opt.JS {
				if p.i >= len(p.s) {
					p.fail("end", p.i)
				}
				p.fail("arrsep", p.i)
			}
			p.fail("Expecting ',' delimiter", p.i)
		}
		p.i++
		p.ws()
	}
}

func (p *parser) str() string {
	begin := p.i
	p.i++
	var b strings.Builder
	for {
		if p.i >= len(p.s) {
			if p.opt.JS {
				p.fail("unterminated", p.i)
			}
			p.fail("Unterminated string starting at", begin)
		}
		c := p.s[p.i]
		switch {
		case c == '"':
			p.i++
			return b.String()
		case c == '\\':
			if p.i+1 >= len(p.s) {
				if p.opt.JS {
					p.fail("unterminated", p.i+1)
				}
				p.fail("Unterminated string starting at", begin)
			}
			e := p.s[p.i+1]
			switch e {
			case '"', '\\', '/':
				b.WriteByte(e)
				p.i += 2
			case 'b':
				b.WriteByte('\b')
				p.i += 2
			case 'f':
				b.WriteByte('\f')
				p.i += 2
			case 'n':
				b.WriteByte('\n')
				p.i += 2
			case 'r':
				b.WriteByte('\r')
				p.i += 2
			case 't':
				b.WriteByte('\t')
				p.i += 2
			case 'u':
				r1, ok := p.hex4(p.i + 2)
				if !ok {
					if p.opt.JS {
						p.fail("unicode", p.i+2)
					}
					p.fail("Invalid \\uXXXX escape", p.i+1)
				}
				p.i += 6
				if utf16.IsSurrogate(r1) && r1 < 0xdc00 && strings.HasPrefix(p.s[p.i:], `\u`) {
					if r2, ok2 := p.hex4(p.i + 2); ok2 && r2 >= 0xdc00 && r2 <= 0xdfff {
						b.WriteRune(utf16.DecodeRune(r1, r2))
						p.i += 6
						continue
					}
				}
				if utf16.IsSurrogate(r1) {
					b.WriteRune(utf8.RuneError)
				} else {
					b.WriteRune(r1)
				}
			default:
				if p.opt.JS {
					p.fail("escape", p.i+1)
				}
				p.fail("Invalid \\escape", p.i)
			}
		case c < 0x20:
			if p.opt.JS {
				p.fail("control", p.i)
			}
			p.fail("Invalid control character at", p.i)
		default:
			j := p.i
			for j < len(p.s) && p.s[j] != '"' && p.s[j] != '\\' && p.s[j] >= 0x20 {
				j++
			}
			b.WriteString(p.s[p.i:j])
			p.i = j
		}
	}
}

func (p *parser) hex4(at int) (rune, bool) {
	if at+4 > len(p.s) {
		return 0, false
	}
	n, err := strconv.ParseUint(p.s[at:at+4], 16, 32)
	if err != nil {
		return 0, false
	}
	return rune(n), true
}

func (p *parser) number() any {
	start := p.i
	if p.s[p.i] == '-' {
		p.i++
	}
	if p.i >= len(p.s) || p.s[p.i] < '0' || p.s[p.i] > '9' {
		if p.opt.JS {
			p.fail("minus", p.i)
		}
		p.fail("Expecting value", start)
	}
	if p.s[p.i] == '0' {
		p.i++
	} else {
		for p.i < len(p.s) && p.s[p.i] >= '0' && p.s[p.i] <= '9' {
			p.i++
		}
	}
	isInt := true
	if p.i < len(p.s) && p.s[p.i] == '.' {
		if p.i+1 < len(p.s) && p.s[p.i+1] >= '0' && p.s[p.i+1] <= '9' {
			isInt = false
			p.i++
			for p.i < len(p.s) && p.s[p.i] >= '0' && p.s[p.i] <= '9' {
				p.i++
			}
		} else if p.opt.JS {
			p.fail("fraction", p.i+1)
		}
	}
	if p.i < len(p.s) && (p.s[p.i] == 'e' || p.s[p.i] == 'E') {
		j := p.i + 1
		if j < len(p.s) && (p.s[j] == '+' || p.s[j] == '-') {
			j++
		}
		if j < len(p.s) && p.s[j] >= '0' && p.s[j] <= '9' {
			isInt = false
			p.i = j
			for p.i < len(p.s) && p.s[p.i] >= '0' && p.s[p.i] <= '9' {
				p.i++
			}
		} else if p.opt.JS {
			p.fail("exponent", j)
		}
	}
	lit := p.s[start:p.i]
	if p.opt.JS {
		f, _ := strconv.ParseFloat(lit, 64)
		if p.opt.BigIntAsString && isInt && math.Abs(f) > 9007199254740991 {
			if p.opt.BigInts != nil {
				*p.opt.BigInts++
			}
			return lit
		}
		return f
	}
	if isInt {
		if n, err := strconv.ParseInt(lit, 10, 64); err == nil {
			return n
		}
		bi, _ := new(big.Int).SetString(lit, 10)
		return bi
	}
	f, _ := strconv.ParseFloat(lit, 64)
	return f
}
