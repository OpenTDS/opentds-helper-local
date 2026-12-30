// Package pyrand reproduces Python's random.Random (MT19937) exactly for the
// calls the reference uses: seeding from a str, choice(), getrandbits() and
// _randbelow(), so a seeded request returns the same persona as the Python
// service does.
package pyrand

import (
	"crypto/sha512"
	"math/big"
)

const (
	n         = 624
	m         = 397
	matrixA   = 0x9908b0df
	upperMask = 0x80000000
	lowerMask = 0x7fffffff
)

// Rand is one MT19937 generator.
type Rand struct {
	mt  [n]uint32
	mti int
}

func (r *Rand) initGenrand(s uint32) {
	r.mt[0] = s
	for r.mti = 1; r.mti < n; r.mti++ {
		r.mt[r.mti] = 1812433253*(r.mt[r.mti-1]^(r.mt[r.mti-1]>>30)) + uint32(r.mti)
	}
}

func (r *Rand) initByArray(key []uint32) {
	r.initGenrand(19650218)
	i, j := 1, 0
	k := n
	if len(key) > k {
		k = len(key)
	}
	for ; k > 0; k-- {
		r.mt[i] = (r.mt[i] ^ ((r.mt[i-1] ^ (r.mt[i-1] >> 30)) * 1664525)) + key[j] + uint32(j)
		i++
		j++
		if i >= n {
			r.mt[0] = r.mt[n-1]
			i = 1
		}
		if j >= len(key) {
			j = 0
		}
	}
	for k = n - 1; k > 0; k-- {
		r.mt[i] = (r.mt[i] ^ ((r.mt[i-1] ^ (r.mt[i-1] >> 30)) * 1566083941)) - uint32(i)
		i++
		if i >= n {
			r.mt[0] = r.mt[n-1]
			i = 1
		}
	}
	r.mt[0] = 0x80000000
}

// Uint32 is genrand_uint32.
func (r *Rand) Uint32() uint32 {
	mag01 := [2]uint32{0, matrixA}
	if r.mti >= n {
		var kk int
		for kk = 0; kk < n-m; kk++ {
			y := (r.mt[kk] & upperMask) | (r.mt[kk+1] & lowerMask)
			r.mt[kk] = r.mt[kk+m] ^ (y >> 1) ^ mag01[y&1]
		}
		for ; kk < n-1; kk++ {
			y := (r.mt[kk] & upperMask) | (r.mt[kk+1] & lowerMask)
			r.mt[kk] = r.mt[kk+(m-n)] ^ (y >> 1) ^ mag01[y&1]
		}
		y := (r.mt[n-1] & upperMask) | (r.mt[0] & lowerMask)
		r.mt[n-1] = r.mt[m-1] ^ (y >> 1) ^ mag01[y&1]
		r.mti = 0
	}
	y := r.mt[r.mti]
	r.mti++
	y ^= y >> 11
	y ^= (y << 7) & 0x9d2c5680
	y ^= (y << 15) & 0xefc60000
	y ^= y >> 18
	return y
}

// NewFromString is random.Random(s) for a str seed (seed version 2).
func NewFromString(s string) *Rand {
	b := []byte(s)
	h := sha512.Sum512(b)
	a := new(big.Int).SetBytes(append(b, h[:]...))
	return newFromBig(a)
}

func newFromBig(a *big.Int) *Rand {
	a = new(big.Int).Abs(a)
	var key []uint32
	mask := big.NewInt(0xffffffff)
	t := new(big.Int).Set(a)
	for t.Sign() > 0 {
		key = append(key, uint32(new(big.Int).And(t, mask).Uint64()))
		t.Rsh(t, 32)
	}
	if len(key) == 0 {
		key = []uint32{0}
	}
	r := &Rand{}
	r.initByArray(key)
	return r
}

// GetRandBits is getrandbits(k) for 1 <= k <= 64.
func (r *Rand) GetRandBits(k int) uint64 {
	if k <= 32 {
		return uint64(r.Uint32() >> (32 - k))
	}
	lo := uint64(r.Uint32())
	hi := uint64(r.Uint32() >> (64 - k))
	return lo | hi<<32
}

// RandBelow is _randbelow_with_getrandbits(n).
func (r *Rand) RandBelow(nn int) int {
	if nn <= 0 {
		return 0
	}
	k := 0
	for x := nn; x > 0; x >>= 1 {
		k++
	}
	v := r.GetRandBits(k)
	for v >= uint64(nn) {
		v = r.GetRandBits(k)
	}
	return int(v)
}

// Choice is random.choice(seq) on a slice length: the index chosen.
func (r *Rand) Choice(length int) int { return r.RandBelow(length) }
