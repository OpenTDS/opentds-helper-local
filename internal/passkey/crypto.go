package passkey

// Port of src/passkey_crypto.py: key pairs, signatures, DER/CBOR/JWK formats.

import (
	"bytes"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"math/big"
	"sort"
	"strings"

	"helperapi/internal/api"
	"helperapi/internal/jsonx"
)

func b64url(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

// b64urlDecode is b64url_decode(): strip, pad, then urlsafe_b64decode.
func b64urlDecode(s string) ([]byte, error) {
	t := pyStrip(s)
	for i := 0; i < len(t); i++ {
		if t[i] >= 0x80 {
			return nil, errors.New("string argument should contain only ASCII characters")
		}
	}
	t += strings.Repeat("=", (4-len(t)%4)%4)
	return api.PyA2B(strings.NewReplacer("-", "+", "_", "/").Replace(t))
}

func i2b(n *big.Int, length int) []byte {
	if length == 0 {
		length = (n.BitLen() + 7) / 8
		if length < 1 {
			length = 1
		}
	}
	out := make([]byte, length)
	n.FillBytes(out)
	return out
}

func b2i(b []byte) *big.Int { return new(big.Int).SetBytes(b) }

// ------------------------------------------------------------------ CBOR

type cborMap []cborKV
type cborKV struct {
	k, v any
}

func cbor(v any) []byte {
	switch x := v.(type) {
	case bool:
		if x {
			return []byte{0xf5}
		}
		return []byte{0xf4}
	case nil:
		return []byte{0xf6}
	case int:
		if x >= 0 {
			return cborHead(0, uint64(x))
		}
		return cborHead(1, uint64(-1-x))
	case []byte:
		return append(cborHead(2, uint64(len(x))), x...)
	case string:
		return append(cborHead(3, uint64(len(x))), x...)
	case []any:
		out := cborHead(4, uint64(len(x)))
		for _, e := range x {
			out = append(out, cbor(e)...)
		}
		return out
	case cborMap:
		type enc struct{ k, v []byte }
		items := make([]enc, len(x))
		for i, kv := range x {
			items[i] = enc{cbor(kv.k), cbor(kv.v)}
		}
		sort.SliceStable(items, func(i, j int) bool {
			if len(items[i].k) != len(items[j].k) {
				return len(items[i].k) < len(items[j].k)
			}
			return bytes.Compare(items[i].k, items[j].k) < 0
		})
		out := cborHead(5, uint64(len(items)))
		for _, it := range items {
			out = append(out, it.k...)
			out = append(out, it.v...)
		}
		return out
	}
	panic("cannot CBOR-encode")
}

func cborHead(major byte, n uint64) []byte {
	if n < 24 {
		return []byte{major<<5 | byte(n)}
	}
	for _, s := range []struct {
		ai   byte
		size int
	}{{24, 1}, {25, 2}, {26, 4}, {27, 8}} {
		if s.size == 8 || n < 1<<(8*s.size) {
			out := []byte{major<<5 | s.ai}
			for i := s.size - 1; i >= 0; i-- {
				out = append(out, byte(n>>(8*i)))
			}
			return out
		}
	}
	return nil
}

// ------------------------------------------------------------------ DER

func derLen(n int) []byte {
	if n < 0x80 {
		return []byte{byte(n)}
	}
	b := i2b(big.NewInt(int64(n)), 0)
	return append([]byte{0x80 | byte(len(b))}, b...)
}

func der(tag byte, content []byte) []byte {
	out := append([]byte{tag}, derLen(len(content))...)
	return append(out, content...)
}

func derInt(n *big.Int) []byte {
	b := i2b(n, 0)
	if b[0]&0x80 != 0 {
		b = append([]byte{0}, b...)
	}
	return der(0x02, b)
}

func derSeq(parts ...[]byte) []byte { return der(0x30, bytes.Join(parts, nil)) }

func derOID(nums ...int) []byte {
	out := []byte{byte(40*nums[0] + nums[1])}
	for _, n := range nums[2:] {
		chunk := []byte{byte(n & 0x7f)}
		n >>= 7
		for n > 0 {
			chunk = append(chunk, 0x80|byte(n&0x7f))
			n >>= 7
		}
		for i := len(chunk) - 1; i >= 0; i-- {
			out = append(out, chunk[i])
		}
	}
	return der(0x06, out)
}

func derParse(data []byte, pos int) (byte, []byte, int, error) {
	if pos+2 > len(data) {
		return 0, nil, 0, errors.New("truncated DER")
	}
	tag := data[pos]
	ln := int(data[pos+1])
	pos += 2
	if ln&0x80 != 0 {
		k := ln & 0x7f
		if k == 0 || k > 4 || pos+k > len(data) {
			return 0, nil, 0, errors.New("bad DER length")
		}
		ln = int(b2i(data[pos : pos+k]).Int64())
		pos += k
	}
	if pos+ln > len(data) {
		return 0, nil, 0, errors.New("truncated DER")
	}
	return tag, data[pos : pos+ln], pos + ln, nil
}

type tlv struct {
	tag byte
	c   []byte
}

func derChildren(content []byte) ([]tlv, error) {
	var out []tlv
	pos := 0
	for pos < len(content) {
		tag, c, np, err := derParse(content, pos)
		if err != nil {
			return nil, err
		}
		out = append(out, tlv{tag, c})
		pos = np
	}
	return out, nil
}

var (
	oidEC      = derOID(1, 2, 840, 10045, 2, 1)
	oidP256    = derOID(1, 2, 840, 10045, 3, 1, 7)
	oidEd25519 = derOID(1, 3, 101, 112)
	oidRSA     = derOID(1, 2, 840, 113549, 1, 1, 1)
	derNull    = []byte{0x05, 0x00}
)

// ------------------------------------------------------------------ P-256

var curve = elliptic.P256()
var nP256 = curve.Params().N

func p256Mul(k *big.Int) (*big.Int, *big.Int) {
	kk := new(big.Int).Mod(k, nP256)
	return curve.ScalarBaseMult(i2b(kk, 32))
}

func rfc6979K(d *big.Int, h1 []byte) *big.Int {
	x := i2b(d, 32)
	h := i2b(new(big.Int).Mod(b2i(h1), nP256), 32)
	mac := func(key []byte, parts ...[]byte) []byte {
		m := hmac.New(sha256.New, key)
		for _, p := range parts {
			m.Write(p)
		}
		return m.Sum(nil)
	}
	V := bytes.Repeat([]byte{1}, 32)
	K := make([]byte, 32)
	K = mac(K, V, []byte{0}, x, h)
	V = mac(K, V)
	K = mac(K, V, []byte{1}, x, h)
	V = mac(K, V)
	for {
		V = mac(K, V)
		k := b2i(V)
		if k.Sign() > 0 && k.Cmp(nP256) < 0 {
			return k
		}
		K = mac(K, V, []byte{0})
		V = mac(K, V)
	}
}

func es256Sign(d *big.Int, message []byte) []byte {
	s1 := sha256.Sum256(message)
	h1 := s1[:]
	e := new(big.Int).Mod(b2i(h1), nP256)
	var r, s *big.Int
	for {
		k := rfc6979K(d, h1)
		x, _ := p256Mul(k)
		r = new(big.Int).Mod(x, nP256)
		if r.Sign() == 0 {
			h := sha256.Sum256(h1)
			h1 = h[:]
			continue
		}
		s = new(big.Int).ModInverse(k, nP256)
		s.Mul(s, new(big.Int).Add(e, new(big.Int).Mul(r, d)))
		s.Mod(s, nP256)
		if s.Sign() != 0 {
			break
		}
		h := sha256.Sum256(h1)
		h1 = h[:]
	}
	half := new(big.Int).Rsh(nP256, 1)
	if s.Cmp(half) > 0 {
		s = new(big.Int).Sub(nP256, s)
	}
	return derSeq(derInt(r), derInt(s))
}

// ES256Verify is es256_verify() (health/check proves a round trip with it).
func ES256Verify(spkiDER, sigDER, message []byte) bool {
	_, body, _, err := derParse(spkiDER, 0)
	if err != nil {
		return false
	}
	kids, err := derChildren(body)
	if err != nil || len(kids) != 2 {
		return false
	}
	algid, bits := kids[0], kids[1]
	var point []byte
	if bits.tag == 0x03 && len(bits.c) > 0 {
		point = bits.c[1:]
	}
	ak, err := derChildren(algid.c)
	if err != nil || len(ak) == 0 || !bytes.Equal(der(0x06, ak[0].c), oidEC) || len(point) != 65 || point[0] != 4 {
		return false
	}
	qx, qy := b2i(point[1:33]), b2i(point[33:])
	if !curve.IsOnCurve(qx, qy) {
		return false
	}
	_, sig, _, err := derParse(sigDER, 0)
	if err != nil {
		return false
	}
	sk, err := derChildren(sig)
	if err != nil || len(sk) != 2 {
		return false
	}
	r, s := b2i(sk[0].c), b2i(sk[1].c)
	if r.Sign() < 1 || r.Cmp(nP256) >= 0 || s.Sign() < 1 || s.Cmp(nP256) >= 0 {
		return false
	}
	h := sha256.Sum256(message)
	e := new(big.Int).Mod(b2i(h[:]), nP256)
	w := new(big.Int).ModInverse(s, nP256)
	u1 := new(big.Int).Mod(new(big.Int).Mul(e, w), nP256)
	u2 := new(big.Int).Mod(new(big.Int).Mul(r, w), nP256)
	var x, y *big.Int
	if u1.Sign() != 0 {
		x, y = curve.ScalarBaseMult(i2b(u1, 32))
	}
	if u2.Sign() != 0 {
		x2, y2 := curve.ScalarMult(qx, qy, i2b(u2, 32))
		if x == nil {
			x, y = x2, y2
		} else {
			x, y = curve.Add(x, y, x2, y2)
		}
	}
	if x == nil || (x.Sign() == 0 && y.Sign() == 0) {
		return false
	}
	return new(big.Int).Mod(x, nP256).Cmp(r) == 0
}

// ------------------------------------------------------------------ RSA

var smallPrimes = func() []int64 {
	var out []int64
	for p := int64(3); p < 2000; p++ {
		ok := true
		for q := int64(2); q*q <= p; q++ {
			if p%q == 0 {
				ok = false
				break
			}
		}
		if ok {
			out = append(out, p)
		}
	}
	return out
}()

func rsaPrime(bits int, e int64) *big.Int {
	for {
		buf := make([]byte, bits/8)
		rand.Read(buf)
		c := new(big.Int).SetBytes(buf)
		c.Or(c, new(big.Int).Lsh(big.NewInt(3), uint(bits-2)))
		c.SetBit(c, 0, 1)
		if new(big.Int).Mod(new(big.Int).Sub(c, big.NewInt(1)), big.NewInt(e)).Sign() == 0 {
			continue
		}
		div := false
		for _, p := range smallPrimes {
			if new(big.Int).Mod(c, big.NewInt(p)).Sign() == 0 {
				div = true
				break
			}
		}
		if !div && c.ProbablyPrime(40) {
			return c
		}
	}
}

type rsaKey struct{ n, e, d, p, q *big.Int }

func rsaGenerate() *rsaKey {
	e := int64(65537)
	for {
		p, q := rsaPrime(1024, e), rsaPrime(1024, e)
		if p.Cmp(q) == 0 {
			continue
		}
		n := new(big.Int).Mul(p, q)
		if n.BitLen() != 2048 {
			continue
		}
		if p.Cmp(q) < 0 {
			p, q = q, p
		}
		phi := new(big.Int).Mul(new(big.Int).Sub(p, big.NewInt(1)), new(big.Int).Sub(q, big.NewInt(1)))
		d := new(big.Int).ModInverse(big.NewInt(e), phi)
		return &rsaKey{n, big.NewInt(e), d, p, q}
	}
}

var sha256Prefix = []byte{0x30, 0x31, 0x30, 0x0d, 0x06, 0x09, 0x60, 0x86, 0x48, 0x01, 0x65, 0x03, 0x04, 0x02, 0x01, 0x05, 0x00, 0x04, 0x20}

func rs256Sign(k *rsaKey, message []byte) []byte {
	size := (k.n.BitLen() + 7) / 8
	h := sha256.Sum256(message)
	t := append(append([]byte{}, sha256Prefix...), h[:]...)
	em := append([]byte{0, 1}, bytes.Repeat([]byte{0xff}, max(0, size-len(t)-3))...)
	em = append(append(em, 0), t...)
	m := b2i(em)
	one := big.NewInt(1)
	pm1, qm1 := new(big.Int).Sub(k.p, one), new(big.Int).Sub(k.q, one)
	m1 := new(big.Int).Exp(m, new(big.Int).Mod(k.d, pm1), k.p)
	m2 := new(big.Int).Exp(m, new(big.Int).Mod(k.d, qm1), k.q)
	qinv := new(big.Int).ModInverse(k.q, k.p)
	hh := new(big.Int).Mul(qinv, new(big.Int).Sub(m1, m2))
	hh.Mod(hh, k.p)
	res := new(big.Int).Add(m2, new(big.Int).Mul(hh, k.q))
	return i2b(res, size)
}

// ------------------------------------------------------------------ key objects

var algs = map[string]int{"es256": -7, "eddsa": -8, "rs256": -257}

// KeyPair is one credential's key.
type KeyPair struct {
	alg   string
	ecD   *big.Int
	ecX   *big.Int
	ecY   *big.Int
	seed  []byte
	edPub []byte
	rsa   *rsaKey
}

func newKeyPair(alg string, ecD *big.Int, seed []byte, rk *rsaKey) *KeyPair {
	kp := &KeyPair{alg: alg, ecD: ecD, seed: seed, rsa: rk}
	switch alg {
	case "es256":
		kp.ecX, kp.ecY = p256Mul(ecD)
	case "eddsa":
		kp.edPub = ed25519.NewKeyFromSeed(seed).Public().(ed25519.PublicKey)
	}
	return kp
}

// Generate makes a new key pair.
func Generate(alg string) *KeyPair {
	switch alg {
	case "es256":
		d, _ := rand.Int(rand.Reader, new(big.Int).Sub(nP256, big.NewInt(1)))
		return newKeyPair(alg, d.Add(d, big.NewInt(1)), nil, nil)
	case "eddsa":
		seed := make([]byte, 32)
		rand.Read(seed)
		return newKeyPair(alg, nil, seed, nil)
	}
	return newKeyPair(alg, nil, nil, rsaGenerate())
}

func (k *KeyPair) coseAlg() int { return algs[k.alg] }

// Sign signs message.
func (k *KeyPair) Sign(message []byte) []byte {
	switch k.alg {
	case "es256":
		return es256Sign(k.ecD, message)
	case "eddsa":
		return ed25519.Sign(ed25519.NewKeyFromSeed(k.seed), message)
	}
	return rs256Sign(k.rsa, message)
}

func (k *KeyPair) cose() []byte {
	switch k.alg {
	case "es256":
		return cbor(cborMap{{1, 2}, {3, -7}, {-1, 1}, {-2, i2b(k.ecX, 32)}, {-3, i2b(k.ecY, 32)}})
	case "eddsa":
		return cbor(cborMap{{1, 1}, {3, -8}, {-1, 6}, {-2, []byte(k.edPub)}})
	}
	return cbor(cborMap{{1, 3}, {3, -257}, {-1, i2b(k.rsa.n, 0)}, {-2, i2b(k.rsa.e, 0)}})
}

func (k *KeyPair) point() []byte {
	return append(append([]byte{4}, i2b(k.ecX, 32)...), i2b(k.ecY, 32)...)
}

// SPKI is the DER SubjectPublicKeyInfo.
func (k *KeyPair) SPKI() []byte {
	switch k.alg {
	case "es256":
		return derSeq(derSeq(oidEC, oidP256), der(0x03, append([]byte{0}, k.point()...)))
	case "eddsa":
		return derSeq(derSeq(oidEd25519), der(0x03, append([]byte{0}, k.edPub...)))
	}
	rsapub := derSeq(derInt(k.rsa.n), derInt(k.rsa.e))
	return derSeq(derSeq(oidRSA, derNull), der(0x03, append([]byte{0}, rsapub...)))
}

func pemBlock(label string, derBytes []byte) string {
	b := base64.StdEncoding.EncodeToString(derBytes)
	var lines []string
	for i := 0; i < len(b); i += 64 {
		lines = append(lines, b[i:min(i+64, len(b))])
	}
	return "-----BEGIN " + label + "-----\n" + strings.Join(lines, "\n") + "\n-----END " + label + "-----\n"
}

func (k *KeyPair) pem() string { return pemBlock("PUBLIC KEY", k.SPKI()) }

func (k *KeyPair) jwk() *jsonx.Obj {
	switch k.alg {
	case "es256":
		return jsonx.O("kty", "EC", "crv", "P-256", "alg", "ES256", "x", b64url(i2b(k.ecX, 32)), "y", b64url(i2b(k.ecY, 32)))
	case "eddsa":
		return jsonx.O("kty", "OKP", "crv", "Ed25519", "alg", "EdDSA", "x", b64url(k.edPub))
	}
	return jsonx.O("kty", "RSA", "alg", "RS256", "n", b64url(i2b(k.rsa.n, 0)), "e", b64url(i2b(k.rsa.e, 0)))
}

// PKCS8 is the private key as PKCS#8 DER.
func (k *KeyPair) PKCS8() []byte {
	switch k.alg {
	case "es256":
		ecpriv := derSeq(derInt(big.NewInt(1)), der(0x04, i2b(k.ecD, 32)),
			der(0xa1, der(0x03, append([]byte{0}, k.point()...))))
		return derSeq(derInt(big.NewInt(0)), derSeq(oidEC, oidP256), der(0x04, ecpriv))
	case "eddsa":
		return derSeq(derInt(big.NewInt(0)), derSeq(oidEd25519), der(0x04, der(0x04, k.seed)))
	}
	r := k.rsa
	one := big.NewInt(1)
	rsapriv := derSeq(derInt(big.NewInt(0)), derInt(r.n), derInt(r.e), derInt(r.d), derInt(r.p), derInt(r.q),
		derInt(new(big.Int).Mod(r.d, new(big.Int).Sub(r.p, one))),
		derInt(new(big.Int).Mod(r.d, new(big.Int).Sub(r.q, one))),
		derInt(new(big.Int).ModInverse(r.q, r.p)))
	return derSeq(derInt(big.NewInt(0)), derSeq(oidRSA, derNull), der(0x04, rsapriv))
}

// FromPKCS8 parses a PKCS#8 PrivateKeyInfo for P-256, Ed25519 or RSA.
func FromPKCS8(data []byte) (*KeyPair, error) {
	tag, body, end, err := derParse(data, 0)
	if err != nil {
		return nil, err
	}
	if tag != 0x30 || end != len(data) {
		return nil, errors.New("not a PKCS#8 PrivateKeyInfo (expected one DER SEQUENCE)")
	}
	kids, err := derChildren(body)
	if err != nil {
		return nil, err
	}
	if len(kids) < 3 || kids[0].tag != 0x02 || kids[1].tag != 0x30 || kids[2].tag != 0x04 {
		return nil, errors.New("not a PKCS#8 PrivateKeyInfo")
	}
	algid, err := derChildren(kids[1].c)
	if err != nil {
		return nil, err
	}
	var oid []byte
	if len(algid) > 0 && algid[0].tag == 0x06 {
		oid = der(0x06, algid[0].c)
	}
	inner := kids[2].c
	switch {
	case oid != nil && bytes.Equal(oid, oidEC):
		if len(algid) < 2 || !bytes.Equal(der(0x06, algid[1].c), oidP256) {
			return nil, errors.New("only the P-256 curve is supported for EC keys")
		}
		t, ec, _, err := derParse(inner, 0)
		if err != nil {
			return nil, err
		}
		parts, err := derChildren(ec)
		if err != nil {
			return nil, err
		}
		if t != 0x30 || len(parts) < 2 || parts[1].tag != 0x04 {
			return nil, errors.New("malformed ECPrivateKey")
		}
		d := b2i(parts[1].c)
		if d.Sign() < 1 || d.Cmp(nP256) >= 0 {
			return nil, errors.New("EC private key out of range")
		}
		return newKeyPair("es256", d, nil, nil), nil
	case oid != nil && bytes.Equal(oid, oidEd25519):
		t, seed, _, err := derParse(inner, 0)
		if err != nil {
			return nil, err
		}
		if t != 0x04 || len(seed) != 32 {
			return nil, errors.New("malformed Ed25519 private key")
		}
		return newKeyPair("eddsa", nil, append([]byte{}, seed...), nil), nil
	case oid != nil && bytes.Equal(oid, oidRSA):
		t, rk, _, err := derParse(inner, 0)
		if err != nil {
			return nil, err
		}
		parts, err := derChildren(rk)
		if err != nil {
			return nil, err
		}
		if t != 0x30 || len(parts) < 6 {
			return nil, errors.New("malformed RSAPrivateKey")
		}
		n, e, d, p, q := b2i(parts[1].c), b2i(parts[2].c), b2i(parts[3].c), b2i(parts[4].c), b2i(parts[5].c)
		if new(big.Int).Mul(p, q).Cmp(n) != 0 {
			return nil, errors.New("RSA key is inconsistent (p*q != n)")
		}
		if p.Cmp(q) < 0 {
			p, q = q, p
		}
		return newKeyPair("rs256", nil, nil, &rsaKey{n, e, d, p, q}), nil
	}
	return nil, errors.New("unsupported key type: P-256 (EC), Ed25519 and RSA only")
}
