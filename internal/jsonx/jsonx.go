// Package jsonx is an order-preserving JSON model with encoders that reproduce
// the exact output of Python's json.dumps and Node's JSON.stringify.
//
// The reference services are written in Python (most) and Node.js (lists).
// Both keep object keys in insertion order (Node puts integer-like keys first),
// and both print numbers their own way (Python: 1.0, 1e-05; Node: 1, 0.00001).
// Go's encoding/json does neither, so every response goes through here.
//
// Values are plain Go values:
//
//	nil, bool, string, int, int64, uint64, *big.Int  (integers)
//	float64                                          (floats - printed per style)
//	Raw                                              (a number literal, printed as is)
//	*Obj                                             (ordered object)
//	[]any                                            (array)
package jsonx

import (
	"fmt"
	"math"
	"math/big"
	"sort"
	"strconv"
	"strings"
)

// Obj is an ordered JSON object.
type Obj struct {
	keys []string
	vals map[string]any
}

// NewObj returns an object with the given key/value pairs (k1, v1, k2, v2, ...).
func NewObj(kv ...any) *Obj {
	o := &Obj{vals: make(map[string]any, len(kv)/2)}
	for i := 0; i+1 < len(kv); i += 2 {
		o.Set(kv[i].(string), kv[i+1])
	}
	return o
}

// O is shorthand for NewObj.
func O(kv ...any) *Obj { return NewObj(kv...) }

// Set adds or replaces a key; a replaced key keeps its position.
func (o *Obj) Set(k string, v any) *Obj {
	if o.vals == nil {
		o.vals = map[string]any{}
	}
	if _, ok := o.vals[k]; !ok {
		o.keys = append(o.keys, k)
	}
	o.vals[k] = v
	return o
}

// Get returns the value for k.
func (o *Obj) Get(k string) (any, bool) {
	if o == nil || o.vals == nil {
		return nil, false
	}
	v, ok := o.vals[k]
	return v, ok
}

// V returns the value for k or nil.
func (o *Obj) V(k string) any {
	v, _ := o.Get(k)
	return v
}

// Has reports whether k is present.
func (o *Obj) Has(k string) bool {
	_, ok := o.Get(k)
	return ok
}

// Delete removes k.
func (o *Obj) Delete(k string) {
	if o == nil || o.vals == nil {
		return
	}
	if _, ok := o.vals[k]; !ok {
		return
	}
	delete(o.vals, k)
	for i, x := range o.keys {
		if x == k {
			o.keys = append(o.keys[:i:i], o.keys[i+1:]...)
			break
		}
	}
}

// Keys returns the keys in order.
func (o *Obj) Keys() []string {
	if o == nil {
		return nil
	}
	return append([]string(nil), o.keys...)
}

// Len is the number of keys.
func (o *Obj) Len() int {
	if o == nil {
		return 0
	}
	return len(o.keys)
}

// Update copies every key of other into o (Python dict.update / JS spread).
func (o *Obj) Update(other *Obj) *Obj {
	if other == nil {
		return o
	}
	for _, k := range other.keys {
		o.Set(k, other.vals[k])
	}
	return o
}

// Copy is a shallow copy.
func (o *Obj) Copy() *Obj {
	n := &Obj{vals: make(map[string]any, len(o.vals))}
	if o == nil {
		return n
	}
	n.keys = append(n.keys, o.keys...)
	for k, v := range o.vals {
		n.vals[k] = v
	}
	return n
}

// Raw is a number literal written to the output exactly as held.
type Raw string

// Style selects the dialect of the encoder.
type Style struct {
	JS       bool   // Node.js JSON.stringify rules (numbers, key order), else Python json.dumps
	Indent   int    // 0 = compact
	ItemSep  string // between items; default "," with indent, ", " (Python) / "," (JS) without
	KeySep   string // between key and value; default ": " (Python) / ":" (JS compact) / ": " (JS indent)
	SortKeys bool
	ASCII    bool // Python ensure_ascii=True: \uXXXX above 0x7f
}

// Python json.dumps(obj, indent=2, ensure_ascii=False): what common.respond sends.
var PyPretty = Style{Indent: 2}

// Python json.dumps(obj) defaults.
var PyCompact = Style{}

// Python json.dumps(obj, separators=(',', ':')).
var PyTight = Style{ItemSep: ",", KeySep: ":"}

// JSON.stringify(obj, null, 2).
var JSPretty = Style{JS: true, Indent: 2}

// JSON.stringify(obj).
var JSCompact = Style{JS: true}

// Marshal encodes v in the given style.
func Marshal(v any, st Style) string {
	var b strings.Builder
	e := encoder{st: st, b: &b}
	if st.ItemSep == "" {
		if st.Indent > 0 || st.JS {
			e.item = ","
		} else {
			e.item = ", "
		}
	} else {
		e.item = st.ItemSep
	}
	if st.KeySep == "" {
		if st.JS && st.Indent == 0 {
			e.key = ":"
		} else {
			e.key = ": "
		}
	} else {
		e.key = st.KeySep
	}
	e.value(v, 0)
	return b.String()
}

// Py is Marshal(v, PyPretty).
func Py(v any) string { return Marshal(v, PyPretty) }

// JS is Marshal(v, JSPretty).
func JS(v any) string { return Marshal(v, JSPretty) }

type encoder struct {
	st   Style
	b    *strings.Builder
	item string
	key  string
}

func (e *encoder) nl(depth int) {
	if e.st.Indent > 0 {
		e.b.WriteByte('\n')
		e.b.WriteString(strings.Repeat(" ", e.st.Indent*depth))
	}
}

func (e *encoder) value(v any, depth int) {
	switch x := v.(type) {
	case nil:
		e.b.WriteString("null")
	case bool:
		if x {
			e.b.WriteString("true")
		} else {
			e.b.WriteString("false")
		}
	case string:
		e.str(x)
	case int:
		e.b.WriteString(strconv.Itoa(x))
	case int64:
		e.b.WriteString(strconv.FormatInt(x, 10))
	case int32:
		e.b.WriteString(strconv.FormatInt(int64(x), 10))
	case uint64:
		e.b.WriteString(strconv.FormatUint(x, 10))
	case *big.Int:
		e.b.WriteString(x.String())
	case float64:
		if e.st.JS {
			if math.IsNaN(x) || math.IsInf(x, 0) {
				e.b.WriteString("null")
			} else {
				e.b.WriteString(JSNumber(x))
			}
		} else {
			e.b.WriteString(PyFloat(x))
		}
	case Raw:
		e.b.WriteString(string(x))
	case *Obj:
		if x == nil {
			e.b.WriteString("null")
			return
		}
		keys := x.keys
		if e.st.SortKeys {
			keys = append([]string(nil), keys...)
			sort.Strings(keys)
		} else if e.st.JS {
			keys = JSKeyOrder(keys)
		}
		if len(keys) == 0 {
			e.b.WriteString("{}")
			return
		}
		e.b.WriteByte('{')
		for i, k := range keys {
			if i > 0 {
				e.b.WriteString(e.item)
			}
			e.nl(depth + 1)
			e.str(k)
			e.b.WriteString(e.key)
			e.value(x.vals[k], depth+1)
		}
		e.nl(depth)
		e.b.WriteByte('}')
	case []any:
		if x == nil && e.st.JS {
			// a nil slice is still an empty array
		}
		if len(x) == 0 {
			e.b.WriteString("[]")
			return
		}
		e.b.WriteByte('[')
		for i, it := range x {
			if i > 0 {
				e.b.WriteString(e.item)
			}
			e.nl(depth + 1)
			e.value(it, depth+1)
		}
		e.nl(depth)
		e.b.WriteByte(']')
	case []string:
		arr := make([]any, len(x))
		for i, s := range x {
			arr[i] = s
		}
		e.value(arr, depth)
	case []*Obj:
		arr := make([]any, len(x))
		for i, s := range x {
			arr[i] = s
		}
		e.value(arr, depth)
	case []int:
		arr := make([]any, len(x))
		for i, s := range x {
			arr[i] = s
		}
		e.value(arr, depth)
	case []int64:
		arr := make([]any, len(x))
		for i, s := range x {
			arr[i] = s
		}
		e.value(arr, depth)
	default:
		panic("jsonx: cannot encode value of this type")
	}
}

// JSKeyOrder orders keys the way a JavaScript object does: array-index keys
// (canonical integers below 2^32-1) first in ascending order, then the rest
// in insertion order.
func JSKeyOrder(keys []string) []string {
	var idx []string
	var rest []string
	for _, k := range keys {
		if isArrayIndex(k) {
			idx = append(idx, k)
		} else {
			rest = append(rest, k)
		}
	}
	if len(idx) == 0 {
		return keys
	}
	sort.Slice(idx, func(i, j int) bool {
		a, _ := strconv.ParseUint(idx[i], 10, 64)
		b, _ := strconv.ParseUint(idx[j], 10, 64)
		return a < b
	})
	return append(idx, rest...)
}

func isArrayIndex(k string) bool {
	if k == "" || len(k) > 10 {
		return false
	}
	if k != "0" && k[0] == '0' {
		return false
	}
	for _, c := range k {
		if c < '0' || c > '9' {
			return false
		}
	}
	n, err := strconv.ParseUint(k, 10, 64)
	return err == nil && n < 4294967295
}

const hexd = "0123456789abcdef"

// WriteString writes s as a JSON string literal (no \u escaping above 0x1f).
func WriteString(b *strings.Builder, s string) {
	b.WriteByte('"')
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch c {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		case '\b':
			b.WriteString(`\b`)
		case '\f':
			b.WriteString(`\f`)
		default:
			if c < 0x20 {
				b.WriteString(`\u00`)
				b.WriteByte(hexd[c>>4])
				b.WriteByte(hexd[c&15])
			} else {
				b.WriteByte(c)
			}
		}
	}
	b.WriteByte('"')
}

func (e *encoder) str(s string) {
	if !e.st.ASCII {
		WriteString(e.b, s)
		return
	}
	var t strings.Builder
	WriteString(&t, s)
	for _, r := range t.String() {
		switch {
		case r < 0x80:
			e.b.WriteRune(r)
		case r > 0xFFFF:
			r -= 0x10000
			fmt.Fprintf(e.b, "\\u%04x\\u%04x", 0xD800+(r>>10), 0xDC00+(r&0x3FF))
		default:
			fmt.Fprintf(e.b, "\\u%04x", r)
		}
	}
}

// Quote returns s as a JSON string literal.
func Quote(s string) string {
	var b strings.Builder
	WriteString(&b, s)
	return b.String()
}

// shortest returns the shortest round-trip decimal digits of x (x > 0, finite)
// and the decimal exponent n such that x = 0.digits * 10^n.
func shortest(x float64) (string, int) {
	s := strconv.FormatFloat(x, 'e', -1, 64) // d.ddde±XX
	mant, exp, _ := strings.Cut(s, "e")
	digits := strings.Replace(mant, ".", "", 1)
	e, _ := strconv.Atoi(exp)
	return digits, e + 1
}

// PyFloat formats x as Python's repr(float) (and json.dumps) does.
func PyFloat(x float64) string {
	if math.IsNaN(x) {
		return "NaN"
	}
	if math.IsInf(x, 1) {
		return "Infinity"
	}
	if math.IsInf(x, -1) {
		return "-Infinity"
	}
	if x == 0 {
		if math.Signbit(x) {
			return "-0.0"
		}
		return "0.0"
	}
	sign := ""
	if x < 0 {
		sign = "-"
		x = -x
	}
	digits, decpt := shortest(x)
	if decpt <= -4 || decpt > 16 {
		// d[.ddd]e±XX, at least two exponent digits
		out := digits[:1]
		if len(digits) > 1 {
			out += "." + digits[1:]
		}
		e := decpt - 1
		es := "+"
		if e < 0 {
			es = "-"
			e = -e
		}
		ed := strconv.Itoa(e)
		if len(ed) < 2 {
			ed = "0" + ed
		}
		return sign + out + "e" + es + ed
	}
	if decpt <= 0 {
		return sign + "0." + strings.Repeat("0", -decpt) + digits
	}
	if decpt >= len(digits) {
		return sign + digits + strings.Repeat("0", decpt-len(digits)) + ".0"
	}
	return sign + digits[:decpt] + "." + digits[decpt:]
}

// JSNumber formats x as JavaScript's Number.prototype.toString does.
func JSNumber(x float64) string {
	if math.IsNaN(x) {
		return "NaN"
	}
	if math.IsInf(x, 1) {
		return "Infinity"
	}
	if math.IsInf(x, -1) {
		return "-Infinity"
	}
	if x == 0 {
		return "0"
	}
	sign := ""
	if x < 0 {
		sign = "-"
		x = -x
	}
	digits, n := shortest(x)
	k := len(digits)
	switch {
	case k <= n && n <= 21:
		return sign + digits + strings.Repeat("0", n-k)
	case 0 < n && n <= 21:
		return sign + digits[:n] + "." + digits[n:]
	case -6 < n && n <= 0:
		return sign + "0." + strings.Repeat("0", -n) + digits
	}
	e := n - 1
	es := "+"
	if e < 0 {
		es = "-"
		e = -e
	}
	out := digits[:1]
	if k > 1 {
		out += "." + digits[1:]
	}
	return sign + out + "e" + es + strconv.Itoa(e)
}

// PyRound is Python's round(x, n) for floats (correctly rounded, ties to even
// on the exact binary value).
func PyRound(x float64, n int) float64 {
	if math.IsNaN(x) || math.IsInf(x, 0) {
		return x
	}
	s := strconv.FormatFloat(x, 'f', n, 64)
	r, _ := strconv.ParseFloat(s, 64)
	if r == 0 && math.Signbit(x) {
		return math.Copysign(0, -1)
	}
	return r
}
