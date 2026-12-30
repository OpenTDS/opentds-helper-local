// Package totp ports src/totp.py: RFC 6238 codes from stored or given secrets.
package totp

import (
	"crypto/hmac"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/binary"
	"errors"
	"fmt"
	"hash"
	"math"
	"strings"

	"helperapi/internal/api"
	"helperapi/internal/ddb"
	"helperapi/internal/env"
	"helperapi/internal/jsonx"
)

var algorithms = map[string]func() hash.Hash{"sha1": sha1.New, "sha256": sha256.New, "sha512": sha512.New}

const timeMax = 100_000_000_000

// PyUpper is str.upper() for the cases that differ from Go's ToUpper.
func PyUpper(s string) string {
	r := strings.NewReplacer("ß", "SS", "ﬀ", "FF", "ﬁ", "FI", "ﬂ", "FL", "ﬃ", "FFI", "ﬄ", "FFL", "ﬅ", "ST", "ﬆ", "ST")
	return strings.ToUpper(r.Replace(s))
}

func pyStrip(s string) string {
	return strings.TrimFunc(s, func(c rune) bool {
		switch c {
		case ' ', '\t', '\n', '\r', '\v', '\f', 0x1c, 0x1d, 0x1e, 0x1f, 0x85, 0xa0, 0x1680,
			0x2028, 0x2029, 0x202f, 0x205f, 0x3000:
			return true
		}
		return c >= 0x2000 && c <= 0x200a
	})
}

// B32Decode is base64.b32decode(s, casefold=True) with Python's error texts.
func B32Decode(s string) ([]byte, error) {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return nil, errors.New("string argument should contain only ASCII characters")
		}
	}
	if len(s)%8 != 0 {
		return nil, errors.New("Incorrect padding")
	}
	s = strings.ToUpper(s)
	l := len(s)
	s = strings.TrimRight(s, "=")
	padchars := l - len(s)
	var decoded []byte
	var acc uint64
	for i := 0; i < len(s); i += 8 {
		end := i + 8
		if end > len(s) {
			end = len(s)
		}
		acc = 0
		for _, c := range []byte(s[i:end]) {
			var v uint64
			switch {
			case c >= 'A' && c <= 'Z':
				v = uint64(c - 'A')
			case c >= '2' && c <= '7':
				v = uint64(c-'2') + 26
			default:
				return nil, errors.New("Non-base32 digit found")
			}
			acc = acc<<5 + v
		}
		var b [8]byte
		binary.BigEndian.PutUint64(b[:], acc)
		decoded = append(decoded, b[3:]...)
	}
	if l%8 != 0 || !(padchars == 0 || padchars == 1 || padchars == 3 || padchars == 4 || padchars == 6) {
		return nil, errors.New("Incorrect padding")
	}
	if padchars > 0 && len(decoded) > 0 {
		acc <<= uint(5 * padchars)
		var b [8]byte
		binary.BigEndian.PutUint64(b[:], acc)
		last := b[3:]
		leftover := (43 - 5*padchars) / 8
		decoded = append(decoded[:len(decoded)-5], last[:leftover]...)
	}
	return decoded, nil
}

func secretBytes(secret string) ([]byte, error) {
	s := PyUpper(strings.ReplaceAll(strings.ReplaceAll(pyStrip(secret), " ", ""), "-", ""))
	n := len([]rune(s))
	s += strings.Repeat("=", (8-n%8)%8)
	return B32Decode(s)
}

// Code is totp() in totp.py.
func Code(secret string, when float64, period, digits int64, algorithm string) string {
	key, err := secretBytes(secret)
	if err != nil {
		panic(&api.Internal{Type: "Error", Err: err})
	}
	counter := math.Floor(when / float64(period))
	if counter < 0 || counter >= 18446744073709551616.0 {
		// struct.pack('>Q', negative) raises struct.error
		panic(&api.Internal{Type: "error", Err: errors.New("argument out of range")})
	}
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], uint64(counter))
	m := hmac.New(algorithms[algorithm], key)
	m.Write(msg[:])
	mac := m.Sum(nil)
	off := mac[len(mac)-1] & 0x0f
	bin := uint64(mac[off]&0x7f)<<24 | uint64(mac[off+1])<<16 | uint64(mac[off+2])<<8 | uint64(mac[off+3])
	mod := uint64(math.Pow10(int(digits)))
	return fmt.Sprintf("%0*d", digits, bin%mod)
}

type service struct{ e *env.Env }

func (s *service) options(req *api.Req) (int64, int64, string) {
	digits, _ := req.Integer("digits", api.IntOpts{Default: 6})
	period, _ := req.Integer("period", api.IntOpts{Default: 30})
	algorithm := strings.ReplaceAll(strings.ToLower(req.TextOr("algorithm", "sha1")), "-", "")
	if digits < 6 || digits > 8 {
		api.Fail(400, "'digits' must be 6, 7 or 8.", "received", digits)
	}
	if period < 10 || period > 300 {
		api.Fail(400, "'period' must be between 10 and 300 seconds.", "received", period)
	}
	if _, ok := algorithms[algorithm]; !ok {
		api.Fail(400, "'algorithm' must be sha1, sha256 or sha512.", "received", algorithm)
	}
	return digits, period, algorithm
}

func validateSecret(secret string) {
	b, err := secretBytes(secret)
	if err == nil && len(b) == 0 {
		err = errors.New("empty")
	}
	if err != nil {
		api.Fail(400, "'secret' is not a valid base32 TOTP secret.", "detail", err.Error())
	}
}

func at(req *api.Req) (float64, bool) {
	t, ok := req.Number("time")
	if !ok {
		return 0, false
	}
	if !(t >= 0 && t <= timeMax) {
		raw, _ := req.Get("time")
		api.Fail(400, fmt.Sprintf("'time' must be UTC epoch seconds between 0 and %d.", timeMax), "received", raw)
	}
	return t, true
}

func (s *service) codes(secret string, digits, period int64, algorithm string, when float64, fixed bool) *jsonx.Obj {
	now := when
	if !fixed {
		now = s.e.NowF()
	}
	p := float64(period)
	out := jsonx.O(
		"code", Code(secret, now, period, digits, algorithm),
		"nextCode", Code(secret, now+p, period, digits, algorithm),
		"previousCode", Code(secret, now-p, period, digits, algorithm),
		"secondsRemaining", jsonx.PyRound(p-math.Mod(now, p), 2),
		"period", period, "digits", digits, "algorithm", algorithm)
	if fixed {
		if when == math.Trunc(when) {
			out.Set("atTime", int64(when))
		} else {
			out.Set("atTime", when)
		}
	}
	return out
}

func (s *service) set(req *api.Req) *api.Response {
	key := req.Key("key")
	user := req.Required("user")
	secret := req.Required("secret")
	digits, period, algorithm := s.options(req)
	validateSecret(secret)
	now := s.e.NowS()
	_, err := s.e.DB.PutItem(ddb.PutInput{Table: env.TotpTable, Item: ddb.NewMap(
		"key", ddb.S(key), "user", ddb.S(user), "secret", ddb.S(secret),
		"digits", ddb.Int(digits), "period", ddb.Int(period),
		"algorithm", ddb.S(algorithm), "savedTime", ddb.Int(now))})
	env.Must(err)
	return api.RespondPy(200, jsonx.O("key", key, "user", user, "saved", true, "savedTime", now,
		"digits", digits, "period", period, "algorithm", algorithm))
}

func (s *service) get(req *api.Req) *api.Response {
	secret, hasSecret := req.Text("secret")
	if _, hasKey := req.Text("key"); hasSecret && !hasKey {
		digits, period, algorithm := s.options(req)
		validateSecret(secret)
		t, fixed := at(req)
		return api.RespondPy(200, s.codes(secret, digits, period, algorithm, t, fixed))
	}
	key := req.Key("key")
	user := req.Required("user")
	t, fixed := at(req)
	it, err := s.e.DB.GetItem(ddb.GetInput{Table: env.TotpTable, Key: ddb.NewMap("key", ddb.S(key), "user", ddb.S(user))})
	env.Must(err)
	if it == nil {
		api.Fail(404, "No secret stored for this key and user.", "key", key, "user", user)
	}
	out := jsonx.O("key", key, "user", user)
	out.Update(s.codes(env.Str(it, "secret", ""), env.Int(it, "digits", 6), env.Int(it, "period", 30),
		env.Str(it, "algorithm", "sha1"), t, fixed))
	return api.RespondPy(200, out)
}

// New is the totp service.
func New(e *env.Env) *api.Service {
	s := &service{e}
	return &api.Service{Name: "totp", Flavor: api.Python,
		Routes: map[string]api.Handler{"set": s.set, "get": s.get},
		Index: func() *jsonx.Obj {
			return jsonx.O("description", "Store TOTP secrets and generate RFC 6238 codes.")
		}}
}
