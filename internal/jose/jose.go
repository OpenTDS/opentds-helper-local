// Package jose holds what jwt.js and idp.js get from Node's crypto module:
// reading private keys as people hold them (PEM, DER, JWK, encrypted), JWK
// export in Node's member order, JWS signing and verification, and the
// base64 and random helpers, with Node's error texts where they reach the caller.
package jose

import (
	"bytes"
	"crypto"
	"crypto/aes"
	"crypto/cipher"
	"crypto/des"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/x509"
	"encoding/asn1"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"hash"
	"math/big"

	"helperapi/internal/jsonx"
)

// ------------------------------------------------------------------ base64 and random

// B64URL is Buffer.toString('base64url').
func B64URL(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

// B64Std is Buffer.toString('base64').
func B64Std(b []byte) string { return base64.StdEncoding.EncodeToString(b) }

// B64Lenient is Buffer.from(s, 'base64') / 'base64url': both alphabets, other
// characters skipped, decoding stops at the first '='.
func B64Lenient(s string) []byte {
	var vals []byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		var v int
		switch {
		case c >= 'A' && c <= 'Z':
			v = int(c - 'A')
		case c >= 'a' && c <= 'z':
			v = int(c-'a') + 26
		case c >= '0' && c <= '9':
			v = int(c-'0') + 52
		case c == '+' || c == '-':
			v = 62
		case c == '/' || c == '_':
			v = 63
		case c == '=':
			i = len(s)
			continue
		default:
			continue
		}
		vals = append(vals, byte(v))
	}
	out := make([]byte, 0, len(vals)*3/4)
	for i := 0; i+1 < len(vals); i += 4 {
		n := len(vals) - i
		if n > 4 {
			n = 4
		}
		var acc uint32
		for j := 0; j < 4; j++ {
			acc <<= 6
			if j < n {
				acc |= uint32(vals[i+j])
			}
		}
		out = append(out, byte(acc>>16))
		if n > 2 {
			out = append(out, byte(acc>>8))
		}
		if n > 3 {
			out = append(out, byte(acc))
		}
	}
	return out
}

// RandomHex is crypto.randomBytes(n).toString('hex').
func RandomHex(n int) string { return hex.EncodeToString(RandomBytes(n)) }

// RandomBytes is crypto.randomBytes(n).
func RandomBytes(n int) []byte {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return b
}

// UUID is crypto.randomUUID().
func UUID() string {
	b := RandomBytes(16)
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	h := hex.EncodeToString(b)
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

// SHA256Hex is createHash('sha256').update(s).digest('hex').
func SHA256Hex(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

// ------------------------------------------------------------------ keys

// Key is a private key as Node's KeyObject sees it. Signer is nil for a kind
// this build cannot sign with (Node can read it, but jwt refuses it anyway).
type Key struct {
	Type   string // asymmetricKeyType: rsa, rsa-pss, ec, ed25519, ed448, x25519, x448, dsa, dh
	Curve  string // namedCurve (OpenSSL name) for ec
	Bits   int    // modulusLength for rsa
	Signer crypto.Signer
}

// KeyError is a failure to read a key, with Node's message.
type KeyError struct{ Msg string }

func (e *KeyError) Error() string { return e.Msg }

const decoderUnsupported = "error:1E08010C:DECODER routines::unsupported"

var (
	oidRSA        = asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 1, 1}
	oidRSAPSS     = asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 1, 10}
	oidEC         = asn1.ObjectIdentifier{1, 2, 840, 10045, 2, 1}
	oidEd25519    = asn1.ObjectIdentifier{1, 3, 101, 112}
	oidEd448      = asn1.ObjectIdentifier{1, 3, 101, 113}
	oidX25519     = asn1.ObjectIdentifier{1, 3, 101, 110}
	oidX448       = asn1.ObjectIdentifier{1, 3, 101, 111}
	oidDSA        = asn1.ObjectIdentifier{1, 2, 840, 10040, 4, 1}
	oidDH         = asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 3, 1}
	oidPBES2      = asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 5, 13}
	oidPBKDF2     = asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 5, 12}
	oidScrypt     = asn1.ObjectIdentifier{1, 3, 6, 1, 4, 1, 11591, 4, 11}
	oidHMACSHA1   = asn1.ObjectIdentifier{1, 2, 840, 113549, 2, 7}
	oidHMACSHA224 = asn1.ObjectIdentifier{1, 2, 840, 113549, 2, 8}
	oidHMACSHA256 = asn1.ObjectIdentifier{1, 2, 840, 113549, 2, 9}
	oidHMACSHA384 = asn1.ObjectIdentifier{1, 2, 840, 113549, 2, 10}
	oidHMACSHA512 = asn1.ObjectIdentifier{1, 2, 840, 113549, 2, 11}
	oidAES128CBC  = asn1.ObjectIdentifier{2, 16, 840, 1, 101, 3, 4, 1, 2}
	oidAES192CBC  = asn1.ObjectIdentifier{2, 16, 840, 1, 101, 3, 4, 1, 22}
	oidAES256CBC  = asn1.ObjectIdentifier{2, 16, 840, 1, 101, 3, 4, 1, 42}
	oidDESEDE3CBC = asn1.ObjectIdentifier{1, 2, 840, 113549, 3, 7}
)

// curves: OID -> OpenSSL name, for the names Node reports.
var curveNames = map[string]string{
	"1.2.840.10045.3.1.7":   "prime256v1",
	"1.3.132.0.34":          "secp384r1",
	"1.3.132.0.35":          "secp521r1",
	"1.3.132.0.10":          "secp256k1",
	"1.3.132.0.33":          "secp224r1",
	"1.2.840.10045.3.1.1":   "prime192v1",
	"1.3.36.3.3.2.8.1.1.7":  "brainpoolP256r1",
	"1.3.36.3.3.2.8.1.1.11": "brainpoolP384r1",
	"1.3.36.3.3.2.8.1.1.13": "brainpoolP512r1",
}

var goCurves = map[string]elliptic.Curve{
	"prime256v1": elliptic.P256(), "secp384r1": elliptic.P384(), "secp521r1": elliptic.P521(),
}

// CurveOf is the OpenSSL name of a Go curve.
func CurveOf(c elliptic.Curve) string {
	switch c {
	case elliptic.P256():
		return "prime256v1"
	case elliptic.P384():
		return "secp384r1"
	case elliptic.P521():
		return "secp521r1"
	}
	return ""
}

type pkcs8 struct {
	Version    int
	Algo       algID
	PrivateKey []byte
}

type algID struct {
	Algorithm  asn1.ObjectIdentifier
	Parameters asn1.RawValue `asn1:"optional"`
}

type sec1 struct {
	Version       int
	PrivateKey    []byte
	NamedCurveOID asn1.ObjectIdentifier `asn1:"optional,explicit,tag:0"`
	PublicKey     asn1.BitString        `asn1:"optional,explicit,tag:1"`
}

type pkcs1 struct {
	Version int
	N, E    *big.Int
	D, P, Q *big.Int
	Dp, Dq  *big.Int
	Qinv    *big.Int
	Rest    []asn1.RawValue `asn1:"optional"`
}

func unsupported() error { return &KeyError{decoderUnsupported} }

func fromKey(k any) (*Key, error) {
	switch x := k.(type) {
	case *rsa.PrivateKey:
		return &Key{Type: "rsa", Bits: x.N.BitLen(), Signer: x}, nil
	case *ecdsa.PrivateKey:
		return &Key{Type: "ec", Curve: CurveOf(x.Curve), Signer: x}, nil
	case ed25519.PrivateKey:
		return &Key{Type: "ed25519", Signer: x}, nil
	}
	return nil, unsupported()
}

// ParsePKCS1 reads an RSA key in PKCS#1 DER without Go's size checks (the
// caller decides what sizes it signs with, as jwt.js does).
func ParsePKCS1(der []byte) (*Key, error) {
	var k pkcs1
	if rest, err := asn1.Unmarshal(der, &k); err != nil || len(rest) > 0 || k.N == nil || k.N.Sign() <= 0 {
		return nil, unsupported()
	}
	bits := k.N.BitLen()
	if bits < 1024 || bits > 16384 || !k.E.IsInt64() {
		return &Key{Type: "rsa", Bits: bits}, nil
	}
	key := &rsa.PrivateKey{PublicKey: rsa.PublicKey{N: k.N, E: int(k.E.Int64())}, D: k.D, Primes: []*big.Int{k.P, k.Q}}
	key.Precompute()
	if bits < 2048 || bits > 4096 {
		return &Key{Type: "rsa", Bits: bits}, nil
	}
	return &Key{Type: "rsa", Bits: bits, Signer: key}, nil
}

// ParseSEC1 reads an EC key in SEC1 DER.
func ParseSEC1(der []byte, curveOID asn1.ObjectIdentifier) (*Key, error) {
	var k sec1
	if rest, err := asn1.Unmarshal(der, &k); err != nil || len(rest) > 0 {
		return nil, unsupported()
	}
	oid := k.NamedCurveOID
	if len(oid) == 0 {
		oid = curveOID
	}
	name, ok := curveNames[oid.String()]
	if !ok {
		if len(oid) == 0 {
			return nil, unsupported()
		}
		name = oid.String()
	}
	if _, ok := goCurves[name]; !ok {
		return &Key{Type: "ec", Curve: name}, nil
	}
	full := der
	if len(k.NamedCurveOID) == 0 {
		// Go wants the curve inside the key: put it there.
		k.NamedCurveOID = oid
		full, _ = asn1.Marshal(k)
	}
	key, err := x509.ParseECPrivateKey(full)
	if err != nil {
		return nil, unsupported()
	}
	return fromKey(key)
}

// ParsePKCS8 reads a PKCS#8 PrivateKeyInfo.
func ParsePKCS8(der []byte) (*Key, error) {
	var k pkcs8
	if rest, err := asn1.Unmarshal(der, &k); err != nil || len(rest) > 0 {
		return nil, unsupported()
	}
	a := k.Algo.Algorithm
	switch {
	case a.Equal(oidRSA):
		return ParsePKCS1(k.PrivateKey)
	case a.Equal(oidRSAPSS):
		key, err := ParsePKCS1(k.PrivateKey)
		if err != nil {
			return nil, err
		}
		return &Key{Type: "rsa-pss", Bits: key.Bits}, nil
	case a.Equal(oidEC):
		var curve asn1.ObjectIdentifier
		if _, err := asn1.Unmarshal(k.Algo.Parameters.FullBytes, &curve); err != nil {
			return nil, unsupported()
		}
		return ParseSEC1(k.PrivateKey, curve)
	case a.Equal(oidEd25519):
		key, err := x509.ParsePKCS8PrivateKey(der)
		if err != nil {
			return nil, unsupported()
		}
		return fromKey(key)
	case a.Equal(oidEd448):
		return &Key{Type: "ed448"}, nil
	case a.Equal(oidX25519):
		return &Key{Type: "x25519"}, nil
	case a.Equal(oidX448):
		return &Key{Type: "x448"}, nil
	case a.Equal(oidDSA):
		return &Key{Type: "dsa"}, nil
	case a.Equal(oidDH):
		return &Key{Type: "dh"}, nil
	}
	return nil, unsupported()
}

// ParseDER is createPrivateKey({key: der, format: 'der', type}).
func ParseDER(der []byte, typ string) (*Key, error) {
	switch typ {
	case "pkcs8":
		return ParsePKCS8(der)
	case "pkcs1":
		return ParsePKCS1(der)
	case "sec1":
		return ParseSEC1(der, nil)
	}
	return nil, unsupported()
}

// BadDecrypt is the error for a wrong password (or a damaged encrypted key).
var BadDecrypt = &KeyError{"error:1C800064:Provider routines::bad decrypt"}

// ParsePEM is createPrivateKey({key: pem, format: 'pem', passphrase}).
// password is nil when none was given.
func ParsePEM(text string, password *string) (*Key, error) {
	block, _ := pem.Decode([]byte(text))
	if block == nil {
		return nil, unsupported()
	}
	der := block.Bytes
	if x509.IsEncryptedPEMBlock(block) { //nolint:staticcheck // legacy OpenSSL encryption, as Node reads it
		if password == nil {
			return nil, BadDecrypt
		}
		d, err := x509.DecryptPEMBlock(block, []byte(*password)) //nolint:staticcheck
		if err != nil {
			return nil, BadDecrypt
		}
		der = d
	}
	switch block.Type {
	case "PRIVATE KEY":
		return ParsePKCS8(der)
	case "RSA PRIVATE KEY":
		return ParsePKCS1(der)
	case "EC PRIVATE KEY":
		return ParseSEC1(der, nil)
	case "DSA PRIVATE KEY":
		return &Key{Type: "dsa"}, nil
	case "ENCRYPTED PRIVATE KEY":
		if password == nil {
			return nil, BadDecrypt
		}
		plain, err := decryptPKCS8(der, []byte(*password))
		if err != nil {
			return nil, err
		}
		return ParsePKCS8(plain)
	}
	return nil, unsupported()
}

type encryptedInfo struct {
	Algo algID
	Data []byte
}

type pbes2Params struct {
	KDF    algID
	Scheme algID
}

type pbkdf2Params struct {
	Salt      []byte
	Iter      int
	KeyLength int   `asn1:"optional"`
	PRF       algID `asn1:"optional"`
}

type scryptParams struct {
	Salt      []byte
	N         int
	R         int
	P         int
	KeyLength int `asn1:"optional"`
}

// decryptPKCS8 opens an EncryptedPrivateKeyInfo made with PBES2 (what
// OpenSSL 3 and Node write): PBKDF2 or scrypt, then AES-CBC or 3DES-CBC.
func decryptPKCS8(der, password []byte) ([]byte, error) {
	var info encryptedInfo
	if _, err := asn1.Unmarshal(der, &info); err != nil {
		return nil, unsupported()
	}
	if !info.Algo.Algorithm.Equal(oidPBES2) {
		return nil, unsupported()
	}
	var p pbes2Params
	if _, err := asn1.Unmarshal(info.Algo.Parameters.FullBytes, &p); err != nil {
		return nil, unsupported()
	}
	var keyLen int
	var newCipher func([]byte) (cipher.Block, error)
	s := p.Scheme.Algorithm
	switch {
	case s.Equal(oidAES128CBC):
		keyLen, newCipher = 16, aes.NewCipher
	case s.Equal(oidAES192CBC):
		keyLen, newCipher = 24, aes.NewCipher
	case s.Equal(oidAES256CBC):
		keyLen, newCipher = 32, aes.NewCipher
	case s.Equal(oidDESEDE3CBC):
		keyLen, newCipher = 24, des.NewTripleDESCipher
	default:
		return nil, unsupported()
	}
	var iv []byte
	if _, err := asn1.Unmarshal(p.Scheme.Parameters.FullBytes, &iv); err != nil {
		return nil, unsupported()
	}
	var key []byte
	switch {
	case p.KDF.Algorithm.Equal(oidPBKDF2):
		var kp pbkdf2Params
		if _, err := asn1.Unmarshal(p.KDF.Parameters.FullBytes, &kp); err != nil {
			return nil, unsupported()
		}
		var h func() hash.Hash
		switch prf := kp.PRF.Algorithm; {
		case len(prf) == 0 || prf.Equal(oidHMACSHA1):
			h = sha1.New
		case prf.Equal(oidHMACSHA224):
			h = sha256.New224
		case prf.Equal(oidHMACSHA256):
			h = sha256.New
		case prf.Equal(oidHMACSHA384):
			h = sha512.New384
		case prf.Equal(oidHMACSHA512):
			h = sha512.New
		default:
			return nil, unsupported()
		}
		k, err := pbkdf2.Key(h, string(password), kp.Salt, kp.Iter, keyLen)
		if err != nil {
			return nil, BadDecrypt
		}
		key = k
	case p.KDF.Algorithm.Equal(oidScrypt):
		var sp scryptParams
		if _, err := asn1.Unmarshal(p.KDF.Parameters.FullBytes, &sp); err != nil {
			return nil, unsupported()
		}
		k, err := Scrypt(password, sp.Salt, sp.N, sp.R, sp.P, keyLen)
		if err != nil {
			return nil, BadDecrypt
		}
		key = k
	default:
		return nil, unsupported()
	}
	block, err := newCipher(key)
	if err != nil || len(iv) != block.BlockSize() || len(info.Data)%block.BlockSize() != 0 || len(info.Data) == 0 {
		return nil, BadDecrypt
	}
	out := make([]byte, len(info.Data))
	cipher.NewCBCDecrypter(block, iv).CryptBlocks(out, info.Data)
	pad := int(out[len(out)-1])
	if pad == 0 || pad > block.BlockSize() || !bytes.Equal(out[len(out)-pad:], bytes.Repeat([]byte{byte(pad)}, pad)) {
		return nil, BadDecrypt
	}
	return out[:len(out)-pad], nil
}

// ------------------------------------------------------------------ JWK

func jwkStr(o *jsonx.Obj, name string) (string, bool) {
	v, ok := o.Get(name)
	s, isStr := v.(string)
	return s, ok && isStr
}

// ParseJWK is createPrivateKey({key: jwk, format: 'jwk'}) for a private JWK.
func ParseJWK(o *jsonx.Obj) (*Key, error) {
	kty, ok := jwkStr(o, "kty")
	if !ok {
		return nil, &KeyError{"Invalid JWK format"}
	}
	b := func(name string) ([]byte, bool) {
		s, ok := jwkStr(o, name)
		if !ok {
			return nil, false
		}
		return B64Lenient(s), true
	}
	switch kty {
	case "RSA":
		var parts [8][]byte
		for i, n := range []string{"n", "e", "d", "p", "q", "dp", "dq", "qi"} {
			v, ok := b(n)
			if !ok {
				return nil, &KeyError{"Invalid JWK RSA key"}
			}
			parts[i] = v
		}
		bi := func(i int) *big.Int { return new(big.Int).SetBytes(parts[i]) }
		n, e := bi(0), bi(1)
		bits := n.BitLen()
		if bits == 0 || !e.IsInt64() || e.Sign() <= 0 {
			return nil, &KeyError{"Invalid JWK RSA key"}
		}
		key := &rsa.PrivateKey{PublicKey: rsa.PublicKey{N: n, E: int(e.Int64())}, D: bi(2), Primes: []*big.Int{bi(3), bi(4)}}
		key.Precompute()
		if bits < 2048 || bits > 4096 {
			return &Key{Type: "rsa", Bits: bits}, nil
		}
		return &Key{Type: "rsa", Bits: bits, Signer: key}, nil
	case "EC":
		crv, ok := jwkStr(o, "crv")
		names := map[string]string{"P-256": "prime256v1", "P-384": "secp384r1", "P-521": "secp521r1", "secp256k1": "secp256k1"}
		name, known := names[crv]
		if !ok || !known {
			return nil, &KeyError{"Invalid EC curve name"}
		}
		x, okx := b("x")
		y, oky := b("y")
		d, okd := b("d")
		if !okx || !oky || !okd {
			return nil, &KeyError{"Invalid JWK EC key"}
		}
		curve, ok := goCurves[name]
		if !ok {
			return &Key{Type: "ec", Curve: name}, nil
		}
		size := (curve.Params().BitSize + 7) / 8
		if len(x) != size || len(y) != size || len(d) != size {
			return nil, &KeyError{"Invalid JWK EC key"}
		}
		raw := append([]byte{4}, append(append([]byte{}, x...), y...)...)
		pub, err := ecdsa.ParseUncompressedPublicKey(curve, raw)
		if err != nil {
			return nil, &KeyError{"Invalid JWK EC key"}
		}
		priv, err := ecdsa.ParseRawPrivateKey(curve, d)
		if err != nil || !priv.PublicKey.Equal(pub) {
			return nil, &KeyError{"Invalid JWK EC key"}
		}
		return &Key{Type: "ec", Curve: name, Signer: priv}, nil
	case "OKP":
		crv, _ := jwkStr(o, "crv")
		x, okx := b("x")
		d, okd := b("d")
		types := map[string]string{"Ed25519": "ed25519", "Ed448": "ed448", "X25519": "x25519", "X448": "x448"}
		t, known := types[crv]
		if !known || !okx || !okd {
			return nil, &KeyError{"Invalid JWK OKP key"}
		}
		if t != "ed25519" {
			return &Key{Type: t}, nil
		}
		if len(d) != ed25519.SeedSize {
			return nil, &KeyError{"Invalid JWK OKP key"}
		}
		priv := ed25519.NewKeyFromSeed(d)
		_ = x
		return &Key{Type: "ed25519", Signer: priv}, nil
	}
	return nil, &KeyError{kty + " is not a supported JWK key type"}
}

// PublicJWK is publicKey.export({format: 'jwk'}), members in Node's order.
func PublicJWK(pub crypto.PublicKey) *jsonx.Obj {
	switch k := pub.(type) {
	case *rsa.PublicKey:
		return jsonx.O("kty", "RSA", "n", B64URL(k.N.Bytes()), "e", B64URL(big.NewInt(int64(k.E)).Bytes()))
	case *ecdsa.PublicKey:
		raw, _ := k.Bytes()
		size := (len(raw) - 1) / 2
		crv := map[string]string{"prime256v1": "P-256", "secp384r1": "P-384", "secp521r1": "P-521"}[CurveOf(k.Curve)]
		return jsonx.O("kty", "EC", "x", B64URL(raw[1:1+size]), "y", B64URL(raw[1+size:]), "crv", crv)
	case ed25519.PublicKey:
		return jsonx.O("crv", "Ed25519", "x", B64URL(k), "kty", "OKP")
	}
	panic("jose: no JWK for this key")
}

// PublicFromPEM reads the SPKI PEM jwt keeps.
func PublicFromPEM(text string) (crypto.PublicKey, error) {
	block, _ := pem.Decode([]byte(text))
	if block == nil {
		return nil, errors.New("not a PEM public key")
	}
	return x509.ParsePKIXPublicKey(block.Bytes)
}

// PEM writes a block with 64-character lines, as OpenSSL does.
func PEM(label string, der []byte) string {
	return string(pem.EncodeToMemory(&pem.Block{Type: label, Bytes: der}))
}

// SPKIPEM is publicKey.export({format: 'pem', type: 'spki'}).
func SPKIPEM(pub crypto.PublicKey) string {
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		panic(err)
	}
	return PEM("PUBLIC KEY", der)
}

// PKCS8DER is privateKey.export({format: 'der', type: 'pkcs8'}).
func PKCS8DER(k crypto.Signer) []byte {
	der, err := x509.MarshalPKCS8PrivateKey(k)
	if err != nil {
		panic(err)
	}
	return der
}

// ------------------------------------------------------------------ JWS

func hashFor(alg string) (crypto.Hash, bool) {
	switch alg[2:] {
	case "256":
		return crypto.SHA256, true
	case "384":
		return crypto.SHA384, true
	case "512":
		return crypto.SHA512, true
	}
	return 0, false
}

func digest(h crypto.Hash, data []byte) []byte {
	w := h.New()
	w.Write(data)
	return w.Sum(nil)
}

// Sign is the JWS signature of data with alg (RSnnn, PSnnn, ESnnn or EdDSA).
// ECDSA signatures are r || s (ieee-p1363).
func Sign(alg string, key crypto.Signer, data []byte) []byte {
	if alg == "EdDSA" {
		return ed25519.Sign(key.(ed25519.PrivateKey), data)
	}
	h, _ := hashFor(alg)
	d := digest(h, data)
	switch alg[:2] {
	case "RS":
		sig, err := rsa.SignPKCS1v15(rand.Reader, key.(*rsa.PrivateKey), h, d)
		if err != nil {
			panic(err)
		}
		return sig
	case "PS":
		sig, err := rsa.SignPSS(rand.Reader, key.(*rsa.PrivateKey), h, d, &rsa.PSSOptions{SaltLength: rsa.PSSSaltLengthEqualsHash})
		if err != nil {
			panic(err)
		}
		return sig
	}
	k := key.(*ecdsa.PrivateKey)
	r, s, err := ecdsa.Sign(rand.Reader, k, d)
	if err != nil {
		panic(err)
	}
	size := (k.Curve.Params().BitSize + 7) / 8
	out := make([]byte, 2*size)
	r.FillBytes(out[:size])
	s.FillBytes(out[size:])
	return out
}

// Verify checks a JWS signature; a malformed one is false, as in Node.
func Verify(alg string, pub crypto.PublicKey, data, sig []byte) bool {
	if alg == "EdDSA" {
		k, ok := pub.(ed25519.PublicKey)
		return ok && len(sig) == ed25519.SignatureSize && ed25519.Verify(k, data, sig)
	}
	h, ok := hashFor(alg)
	if !ok {
		return false
	}
	d := digest(h, data)
	switch alg[:2] {
	case "RS":
		k, ok := pub.(*rsa.PublicKey)
		return ok && rsa.VerifyPKCS1v15(k, h, d, sig) == nil
	case "PS":
		k, ok := pub.(*rsa.PublicKey)
		return ok && rsa.VerifyPSS(k, h, d, sig, &rsa.PSSOptions{SaltLength: rsa.PSSSaltLengthEqualsHash}) == nil
	case "ES":
		k, ok := pub.(*ecdsa.PublicKey)
		if !ok {
			return false
		}
		size := (k.Curve.Params().BitSize + 7) / 8
		if len(sig) != 2*size {
			return false
		}
		r := new(big.Int).SetBytes(sig[:size])
		s := new(big.Int).SetBytes(sig[size:])
		return ecdsa.Verify(k, d, r, s)
	}
	return false
}

// GenerateRSA makes an RSA key pair with e = 65537.
func GenerateRSA(bits int) *rsa.PrivateKey {
	k, err := rsa.GenerateKey(rand.Reader, bits)
	if err != nil {
		panic(err)
	}
	return k
}

// GenerateEC makes an EC key on P-256, P-384 or P-521.
func GenerateEC(c elliptic.Curve) *ecdsa.PrivateKey {
	k, err := ecdsa.GenerateKey(c, rand.Reader)
	if err != nil {
		panic(err)
	}
	return k
}

// GenerateEd25519 makes an Ed25519 key.
func GenerateEd25519() ed25519.PrivateKey {
	_, k, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		panic(err)
	}
	return k
}

// SameHash is crypto.timingSafeEqual on the SHA-256 of two strings.
func SameHash(a, b string) bool {
	x := sha256.Sum256([]byte(a))
	y := sha256.Sum256([]byte(b))
	return hmac.Equal([]byte(hex.EncodeToString(x[:])), []byte(hex.EncodeToString(y[:])))
}

var _ = fmt.Sprintf
