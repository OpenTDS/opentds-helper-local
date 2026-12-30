package ddb

import (
	"math/big"
	"strings"
)

// Python decimal-context arithmetic on Dec values (the default context:
// 28 significant digits, ROUND_HALF_EVEN), so ported code rounds exactly
// where CPython's decimal module would.

// PyPrec is decimal.getcontext().prec.
const PyPrec = 28

func ndigits(x *big.Int) int {
	if x.Sign() == 0 {
		return 1
	}
	return len(new(big.Int).Abs(x).String())
}

// roundDiv divides n by 10^s (s > 0) with the given rounding of the remainder.
func roundDiv(n *big.Int, s int, halfUp bool) *big.Int {
	neg := n.Sign() < 0
	a := new(big.Int).Abs(n)
	if s > ndigits(a)+1 {
		return new(big.Int)
	}
	p := pow10(s)
	q, r := new(big.Int).QuoRem(a, p, new(big.Int))
	r2 := new(big.Int).Mul(r, big.NewInt(2))
	c := r2.Cmp(p)
	if c > 0 || (c == 0 && (halfUp || q.Bit(0) == 1)) {
		q.Add(q, big.NewInt(1))
	}
	if neg {
		q.Neg(q)
	}
	return q
}

// RoundSig rounds to prec significant digits, half-even.
func (d Dec) RoundSig(prec int) Dec {
	d = d.norm()
	n := ndigits(d.coef)
	if n <= prec {
		return d
	}
	s := n - prec
	return Dec{coef: roundDiv(d.coef, s, false), exp: d.exp + s}.norm()
}

// AddCtx is a + b in the default context.
func (d Dec) AddCtx(o Dec) Dec { return d.Add(o).RoundSig(PyPrec) }

// SubCtx is a - b in the default context.
func (d Dec) SubCtx(o Dec) Dec { return d.Sub(o).RoundSig(PyPrec) }

// MulCtx is a * b in the default context.
func (d Dec) MulCtx(o Dec) Dec { return d.Mul(o).RoundSig(PyPrec) }

// QuoCtx is a / b in the default context (b != 0).
func (d Dec) QuoCtx(o Dec) Dec {
	d, o = d.norm(), o.norm()
	if d.coef.Sign() == 0 {
		return Dec{coef: new(big.Int)}
	}
	// scale the dividend so the integer quotient carries prec+2 digits
	shift := PyPrec + 2 + ndigits(o.coef) - ndigits(d.coef)
	if shift < 0 {
		shift = 0
	}
	num := new(big.Int).Mul(d.coef, pow10(shift))
	q, r := new(big.Int).QuoRem(num, o.coef, new(big.Int))
	// sticky digit so an inexact quotient never looks like a tie
	q.Mul(q, big.NewInt(10))
	if r.Sign() != 0 {
		if q.Sign() < 0 || (q.Sign() == 0 && (d.coef.Sign() < 0) != (o.coef.Sign() < 0)) {
			q.Sub(q, big.NewInt(1))
		} else {
			q.Add(q, big.NewInt(1))
		}
	}
	return Dec{coef: q, exp: d.exp - o.exp - shift - 1}.RoundSig(PyPrec)
}

// Quantize rounds to a fixed exponent (e.g. -6), half-up or half-even.
func (d Dec) Quantize(exp int, halfUp bool) Dec {
	d = d.norm()
	if d.exp >= exp {
		return d
	}
	return Dec{coef: roundDiv(d.coef, exp-d.exp, halfUp), exp: exp}.norm()
}

// Exponent is the exponent the value would have when written as given
// (as_tuple().exponent); for a normalised Dec it is the smallest one.
func (d Dec) Exponent() int { return d.exp }

// IsZero reports d == 0.
func (d Dec) IsZero() bool { return d.coef == nil || d.coef.Sign() == 0 }

// PyDecimal parses a string like decimal.Decimal(str): surrounding whitespace
// and underscores are ignored. ok=false when it is not a number; finite=false
// for Infinity / NaN forms. exp is the exponent as written.
func PyDecimal(s string) (d Dec, exp int, finite, ok bool) {
	t := strings.ReplaceAll(strings.TrimSpace(s), "_", "")
	l := strings.ToLower(t)
	body := strings.TrimLeft(l, "+-")
	if len(l)-len(body) > 1 {
		return Dec{}, 0, false, false
	}
	switch {
	case body == "inf" || body == "infinity":
		return Dec{}, 0, false, true
	case strings.HasPrefix(body, "nan") || strings.HasPrefix(body, "snan"):
		rest := strings.TrimPrefix(strings.TrimPrefix(body, "s"), "nan")
		for _, c := range rest {
			if c < '0' || c > '9' {
				return Dec{}, 0, false, false
			}
		}
		return Dec{}, 0, false, true
	}
	mant := body
	e := 0
	if i := strings.IndexByte(body, 'e'); i >= 0 {
		mant = body[:i]
		es := body[i+1:]
		x := strings.TrimLeft(es, "+-")
		if x == "" || len(es)-len(x) > 1 {
			return Dec{}, 0, false, false
		}
		for _, c := range x {
			if c < '0' || c > '9' {
				return Dec{}, 0, false, false
			}
		}
		bi, _ := new(big.Int).SetString(es, 10)
		if !bi.IsInt64() || bi.Int64() > 1<<40 || bi.Int64() < -(1<<40) {
			return Dec{}, 0, false, false
		}
		e = int(bi.Int64())
	}
	ip, fp, _ := strings.Cut(mant, ".")
	if ip == "" && fp == "" {
		return Dec{}, 0, false, false
	}
	if strings.Count(mant, ".") > 1 {
		return Dec{}, 0, false, false
	}
	for _, c := range ip + fp {
		if c < '0' || c > '9' {
			return Dec{}, 0, false, false
		}
	}
	coef, _ := new(big.Int).SetString("0"+ip+fp, 10)
	if strings.HasPrefix(l, "-") {
		coef.Neg(coef)
	}
	exp = e - len(fp)
	return Dec{coef: coef, exp: exp}.norm(), exp, true, true
}

// NDec builds a Number attribute from a Dec.
func NDec(d Dec) *AV { return &AV{K: KN, S: d.norm().String()} }
