// Package ddb is an in-memory simulation of the parts of Amazon DynamoDB the
// helper APIs use: tables with hash/range keys, global secondary indexes,
// TTL, and the expression language (condition, update, key condition,
// filter and projection expressions) with DynamoDB's semantics - conditional
// writes, ReturnValues, atomic ADD, sets, if_not_exists, size(), contains(),
// 1 MB query pages, Limit, ExclusiveStartKey, the 400 KB item limit, and the
// same error codes (ConditionalCheckFailedException, ValidationException).
//
// Every single-item operation is atomic (one mutex per table), so concurrent
// callers see the same serialisable behaviour DynamoDB gives per item.
package ddb

import (
	"bytes"
	"fmt"
	"math/big"
	"sort"
	"strconv"
	"strings"
)

// Kind is a DynamoDB attribute type.
type Kind uint8

const (
	KS Kind = iota + 1
	KN
	KB
	KBOOL
	KNULL
	KM
	KL
	KSS
	KNS
	KBS
)

var kindNames = map[Kind]string{KS: "S", KN: "N", KB: "B", KBOOL: "BOOL", KNULL: "NULL",
	KM: "M", KL: "L", KSS: "SS", KNS: "NS", KBS: "BS"}

func (k Kind) String() string { return kindNames[k] }

// AV is one attribute value.
type AV struct {
	K    Kind
	S    string // S; N (normalised decimal text)
	B    []byte
	Bool bool
	M    *Map
	L    []*AV
	SS   []string // SS; NS (normalised)
	BS   [][]byte
}

// Map is an ordered attribute map (an item, or an M value).
type Map struct {
	keys []string
	m    map[string]*AV
}

// NewMap builds a map from name/value pairs.
func NewMap(kv ...any) *Map {
	m := &Map{m: map[string]*AV{}}
	for i := 0; i+1 < len(kv); i += 2 {
		m.Set(kv[i].(string), kv[i+1].(*AV))
	}
	return m
}

// Get returns the attribute or nil.
func (m *Map) Get(k string) *AV {
	if m == nil || m.m == nil {
		return nil
	}
	return m.m[k]
}

// Has reports whether k is present.
func (m *Map) Has(k string) bool { return m.Get(k) != nil }

// Set adds or replaces an attribute (a replaced one keeps its place).
func (m *Map) Set(k string, v *AV) {
	if m.m == nil {
		m.m = map[string]*AV{}
	}
	if _, ok := m.m[k]; !ok {
		m.keys = append(m.keys, k)
	}
	m.m[k] = v
}

// Delete removes an attribute.
func (m *Map) Delete(k string) {
	if m == nil || m.m == nil {
		return
	}
	if _, ok := m.m[k]; !ok {
		return
	}
	delete(m.m, k)
	for i, x := range m.keys {
		if x == k {
			m.keys = append(m.keys[:i:i], m.keys[i+1:]...)
			return
		}
	}
}

// Keys returns the attribute names in order.
func (m *Map) Keys() []string {
	if m == nil {
		return nil
	}
	return append([]string(nil), m.keys...)
}

// Len is the number of attributes.
func (m *Map) Len() int {
	if m == nil {
		return 0
	}
	return len(m.keys)
}

// Clone is a deep copy.
func (m *Map) Clone() *Map {
	if m == nil {
		return nil
	}
	n := &Map{keys: append([]string(nil), m.keys...), m: make(map[string]*AV, len(m.m))}
	for k, v := range m.m {
		n.m[k] = v.Clone()
	}
	return n
}

// Clone is a deep copy.
func (a *AV) Clone() *AV {
	if a == nil {
		return nil
	}
	c := *a
	if a.B != nil {
		c.B = append([]byte(nil), a.B...)
	}
	if a.M != nil {
		c.M = a.M.Clone()
	}
	if a.L != nil {
		c.L = make([]*AV, len(a.L))
		for i, x := range a.L {
			c.L[i] = x.Clone()
		}
	}
	if a.SS != nil {
		c.SS = append([]string(nil), a.SS...)
	}
	if a.BS != nil {
		c.BS = make([][]byte, len(a.BS))
		for i, x := range a.BS {
			c.BS[i] = append([]byte(nil), x...)
		}
	}
	return &c
}

// ---------------------------------------------------------------- constructors

// S is a string value.
func S(s string) *AV { return &AV{K: KS, S: s} }

// N is a number value from decimal text; panics on bad input (programmer error).
func N(s string) *AV {
	n, err := NormalizeNumber(s)
	if err != nil {
		panic(err)
	}
	return &AV{K: KN, S: n}
}

// Int is a number value.
func Int(n int64) *AV { return &AV{K: KN, S: strconv.FormatInt(n, 10)} }

// Bool is a boolean value.
func Bool(b bool) *AV { return &AV{K: KBOOL, Bool: b} }

// Null is the NULL value.
func Null() *AV { return &AV{K: KNULL, Bool: true} }

// Bin is a binary value.
func Bin(b []byte) *AV { return &AV{K: KB, B: b} }

// M is a map value.
func M(m *Map) *AV { return &AV{K: KM, M: m} }

// L is a list value.
func L(items ...*AV) *AV {
	if items == nil {
		items = []*AV{}
	}
	return &AV{K: KL, L: items}
}

// SS is a string set.
func SS(items ...string) *AV { return &AV{K: KSS, SS: items} }

// NS is a number set.
func NS(items ...string) *AV {
	out := make([]string, len(items))
	for i, s := range items {
		n, err := NormalizeNumber(s)
		if err != nil {
			panic(err)
		}
		out[i] = n
	}
	return &AV{K: KNS, SS: out}
}

// ---------------------------------------------------------------- accessors

// Str is the S value, or "" for anything else.
func (a *AV) Str() string {
	if a == nil || a.K != KS {
		return ""
	}
	return a.S
}

// Dec returns the N value as a decimal (zero for anything else).
func (a *AV) Dec() Dec {
	if a == nil || a.K != KN {
		return Dec{coef: new(big.Int)}
	}
	d, _ := ParseDec(a.S)
	return d
}

// Int64 is the N value truncated to an integer (Python int(Decimal)).
func (a *AV) Int64() int64 {
	if a == nil || a.K != KN {
		return 0
	}
	return a.Dec().Int64()
}

// Float is the N value as a float64.
func (a *AV) Float() float64 {
	if a == nil || a.K != KN {
		return 0
	}
	f, _ := strconv.ParseFloat(a.S, 64)
	return f
}

// IsIntegral reports whether an N value is a whole number.
func (a *AV) IsIntegral() bool {
	return a != nil && a.K == KN && !strings.Contains(a.S, ".")
}

// ---------------------------------------------------------------- numbers

// Dec is an exact decimal: coef * 10^exp.
type Dec struct {
	coef *big.Int
	exp  int
}

// ParseDec parses decimal text ("1.50", "-3e4", "+7").
func ParseDec(s string) (Dec, error) {
	t := strings.TrimSpace(s)
	if t == "" {
		return Dec{}, fmt.Errorf("empty number")
	}
	neg := false
	if t[0] == '+' || t[0] == '-' {
		neg = t[0] == '-'
		t = t[1:]
	}
	exp := 0
	if i := strings.IndexAny(t, "eE"); i >= 0 {
		e, err := strconv.Atoi(t[i+1:])
		if err != nil {
			return Dec{}, fmt.Errorf("bad exponent")
		}
		exp = e
		t = t[:i]
	}
	intPart, frac, hasDot := strings.Cut(t, ".")
	if intPart == "" && frac == "" {
		return Dec{}, fmt.Errorf("no digits")
	}
	_ = hasDot
	digits := intPart + frac
	for _, c := range digits {
		if c < '0' || c > '9' {
			return Dec{}, fmt.Errorf("not a number")
		}
	}
	exp -= len(frac)
	coef, ok := new(big.Int).SetString(digits, 10)
	if !ok {
		return Dec{}, fmt.Errorf("not a number")
	}
	if neg {
		coef.Neg(coef)
	}
	return Dec{coef: coef, exp: exp}.norm(), nil
}

// DecFromInt makes an integer decimal.
func DecFromInt(n int64) Dec { return Dec{coef: big.NewInt(n)} }

func (d Dec) norm() Dec {
	if d.coef == nil {
		d.coef = new(big.Int)
	}
	if d.coef.Sign() == 0 {
		return Dec{coef: new(big.Int), exp: 0}
	}
	c := new(big.Int).Set(d.coef)
	ten := big.NewInt(10)
	m := new(big.Int)
	for {
		q, r := new(big.Int).QuoRem(c, ten, m)
		if r.Sign() != 0 {
			break
		}
		c = q
		d.exp++
	}
	return Dec{coef: c, exp: d.exp}
}

// Sign is -1, 0 or 1.
func (d Dec) Sign() int {
	if d.coef == nil {
		return 0
	}
	return d.coef.Sign()
}

func align(a, b Dec) (*big.Int, *big.Int, int) {
	if a.coef == nil {
		a.coef = new(big.Int)
	}
	if b.coef == nil {
		b.coef = new(big.Int)
	}
	e := a.exp
	if b.exp < e {
		e = b.exp
	}
	x := new(big.Int).Mul(a.coef, pow10(a.exp-e))
	y := new(big.Int).Mul(b.coef, pow10(b.exp-e))
	return x, y, e
}

func pow10(n int) *big.Int {
	return new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(n)), nil)
}

// Add returns a+b.
func (d Dec) Add(o Dec) Dec {
	x, y, e := align(d, o)
	return Dec{coef: x.Add(x, y), exp: e}.norm()
}

// Sub returns a-b.
func (d Dec) Sub(o Dec) Dec {
	x, y, e := align(d, o)
	return Dec{coef: x.Sub(x, y), exp: e}.norm()
}

// Mul returns a*b.
func (d Dec) Mul(o Dec) Dec {
	return Dec{coef: new(big.Int).Mul(d.coef, o.coef), exp: d.exp + o.exp}.norm()
}

// Cmp compares a and b.
func (d Dec) Cmp(o Dec) int {
	x, y, _ := align(d, o)
	return x.Cmp(y)
}

// Int64 truncates toward zero.
func (d Dec) Int64() int64 {
	if d.coef == nil {
		return 0
	}
	if d.exp >= 0 {
		return new(big.Int).Mul(d.coef, pow10(d.exp)).Int64()
	}
	return new(big.Int).Quo(d.coef, pow10(-d.exp)).Int64()
}

// IsInt reports whether d is a whole number.
func (d Dec) IsInt() bool { return d.exp >= 0 || d.Sign() == 0 }

// Float64 converts (correctly rounded).
func (d Dec) Float64() float64 {
	f, _ := strconv.ParseFloat(d.String(), 64)
	return f
}

// Rat converts exactly.
func (d Dec) Rat() *big.Rat {
	r, _ := new(big.Rat).SetString(d.String())
	return r
}

// String is the plain decimal text (no exponent), DynamoDB's normal form.
func (d Dec) String() string {
	if d.coef == nil || d.coef.Sign() == 0 {
		return "0"
	}
	neg := d.coef.Sign() < 0
	digits := new(big.Int).Abs(d.coef).String()
	var s string
	switch {
	case d.exp >= 0:
		s = digits + strings.Repeat("0", d.exp)
	case -d.exp >= len(digits):
		s = "0." + strings.Repeat("0", -d.exp-len(digits)) + digits
	default:
		p := len(digits) + d.exp
		s = digits[:p] + "." + digits[p:]
	}
	if neg {
		return "-" + s
	}
	return s
}

// digits is the count of significant digits.
func (d Dec) digits() int {
	if d.coef == nil || d.coef.Sign() == 0 {
		return 1
	}
	return len(new(big.Int).Abs(d.coef).String())
}

// magnitude is the decimal exponent of the leading digit.
func (d Dec) magnitude() int { return d.digits() - 1 + d.exp }

// NormalizeNumber validates text as a DynamoDB number and returns its stored form.
func NormalizeNumber(s string) (string, error) {
	d, err := ParseDec(s)
	if err != nil {
		return "", &Error{Code: "ValidationException",
			Message: "A value provided cannot be converted into a number"}
	}
	if err := checkRange(d); err != nil {
		return "", err
	}
	return d.String(), nil
}

func checkRange(d Dec) error {
	if d.Sign() == 0 {
		return nil
	}
	if d.digits() > 38 {
		return &Error{Code: "ValidationException",
			Message: "Attempting to store more than 38 significant digits in a Number"}
	}
	m := d.magnitude()
	if m > 125 {
		return &Error{Code: "ValidationException",
			Message: "Number overflow. Attempting to store a number with magnitude larger than supported range"}
	}
	if m < -130 {
		return &Error{Code: "ValidationException",
			Message: "Number underflow. Attempting to store a number with magnitude smaller than supported range"}
	}
	return nil
}

// ---------------------------------------------------------------- comparison

// Equal is DynamoDB value equality (sets compare as sets).
func Equal(a, b *AV) bool {
	if a == nil || b == nil {
		return a == b
	}
	if a.K != b.K {
		return false
	}
	switch a.K {
	case KS:
		return a.S == b.S
	case KN:
		return a.Dec().Cmp(b.Dec()) == 0
	case KB:
		return bytes.Equal(a.B, b.B)
	case KBOOL:
		return a.Bool == b.Bool
	case KNULL:
		return true
	case KL:
		if len(a.L) != len(b.L) {
			return false
		}
		for i := range a.L {
			if !Equal(a.L[i], b.L[i]) {
				return false
			}
		}
		return true
	case KM:
		if a.M.Len() != b.M.Len() {
			return false
		}
		for _, k := range a.M.keys {
			if !Equal(a.M.Get(k), b.M.Get(k)) {
				return false
			}
		}
		return true
	case KSS, KNS:
		if len(a.SS) != len(b.SS) {
			return false
		}
		x := append([]string(nil), a.SS...)
		y := append([]string(nil), b.SS...)
		sort.Strings(x)
		sort.Strings(y)
		for i := range x {
			if x[i] != y[i] {
				return false
			}
		}
		return true
	case KBS:
		if len(a.BS) != len(b.BS) {
			return false
		}
		for _, x := range a.BS {
			found := false
			for _, y := range b.BS {
				if bytes.Equal(x, y) {
					found = true
					break
				}
			}
			if !found {
				return false
			}
		}
		return true
	}
	return false
}

// compareScalar orders two scalar values of the same key type (S, N, B).
func compareScalar(a, b *AV) (int, bool) {
	if a == nil || b == nil || a.K != b.K {
		return 0, false
	}
	switch a.K {
	case KS:
		return strings.Compare(a.S, b.S), true
	case KN:
		return a.Dec().Cmp(b.Dec()), true
	case KB:
		return bytes.Compare(a.B, b.B), true
	}
	return 0, false
}

// ---------------------------------------------------------------- size

// itemSize follows DynamoDB's item size rules closely enough for the 400 KB limit.
func itemSize(m *Map) int {
	n := 0
	for _, k := range m.keys {
		n += len(k) + valueSize(m.m[k])
	}
	return n
}

func valueSize(a *AV) int {
	switch a.K {
	case KS:
		return len(a.S)
	case KN:
		d := a.Dec()
		return (d.digits()+1)/2 + 1
	case KB:
		return len(a.B)
	case KBOOL, KNULL:
		return 1
	case KM:
		n := 3
		for _, k := range a.M.keys {
			n += 1 + len(k) + valueSize(a.M.m[k])
		}
		return n
	case KL:
		n := 3
		for _, x := range a.L {
			n += 1 + valueSize(x)
		}
		return n
	case KSS:
		n := 0
		for _, s := range a.SS {
			n += len(s)
		}
		return n
	case KNS:
		n := 0
		for _, s := range a.SS {
			d, _ := ParseDec(s)
			n += (d.digits()+1)/2 + 1
		}
		return n
	case KBS:
		n := 0
		for _, b := range a.BS {
			n += len(b)
		}
		return n
	}
	return 0
}

// MaxItemBytes is DynamoDB's item size limit.
const MaxItemBytes = 400 * 1024

// ---------------------------------------------------------------- validation

func validateValue(a *AV, path string) error {
	if a == nil {
		return &Error{Code: "ValidationException", Message: "Supplied AttributeValue is empty, must contain exactly one of the supported datatypes"}
	}
	switch a.K {
	case KN:
		n, err := NormalizeNumber(a.S)
		if err != nil {
			return err
		}
		a.S = n
	case KSS, KNS, KBS:
		n := len(a.SS)
		if a.K == KBS {
			n = len(a.BS)
		}
		if n == 0 {
			return &Error{Code: "ValidationException", Message: "One or more parameter values were invalid: An number set  may not be empty"}
		}
		if a.K == KNS {
			for i, s := range a.SS {
				v, err := NormalizeNumber(s)
				if err != nil {
					return err
				}
				a.SS[i] = v
			}
		}
		seen := map[string]bool{}
		for i := 0; i < n; i++ {
			var k string
			if a.K == KBS {
				k = string(a.BS[i])
			} else {
				k = a.SS[i]
			}
			if seen[k] {
				return &Error{Code: "ValidationException", Message: "One or more parameter values were invalid: Input collection contains duplicates"}
			}
			seen[k] = true
		}
	case KM:
		for _, k := range a.M.keys {
			if err := validateValue(a.M.m[k], k); err != nil {
				return err
			}
		}
	case KL:
		for _, x := range a.L {
			if err := validateValue(x, path); err != nil {
				return err
			}
		}
	}
	return nil
}

// Error is a DynamoDB error.
type Error struct {
	Code    string
	Message string
}

func (e *Error) Error() string { return e.Code + ": " + e.Message }

// IsConditionFailed reports a ConditionalCheckFailedException.
func IsConditionFailed(err error) bool {
	e, ok := err.(*Error)
	return ok && e.Code == "ConditionalCheckFailedException"
}

// IsValidation reports a ValidationException.
func IsValidation(err error) bool {
	e, ok := err.(*Error)
	return ok && e.Code == "ValidationException"
}

func validation(format string, args ...any) error {
	return &Error{Code: "ValidationException", Message: fmt.Sprintf(format, args...)}
}
