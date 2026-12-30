// Package jwt ports the Node.js jwt service (jwt.js, jwt_page.js): it signs
// JSON Web Tokens with a kept private key and publishes the public half.
package jwt

import (
	"crypto"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/hkdf"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"math"
	"regexp"
	"strings"
	"sync"

	"helperapi/internal/api"
	"helperapi/internal/ddb"
	"helperapi/internal/env"
	"helperapi/internal/jose"
	"helperapi/internal/jsonx"
	"helperapi/internal/jsx"
)

const (
	hour    = 3600
	maxBody = 64 * 1024
	part    = "key"
)

var (
	refRe = regexp.MustCompile(`^j[0-9a-f]{40}$`)
	idRe  = regexp.MustCompile(`^[0-9a-f]{20}$`)
	kidRe = regexp.MustCompile(`^[\x21-\x7e]{1,200}$`)

	rsaAlgs  = []string{"RS256", "RS384", "RS512", "PS256", "PS384", "PS512"}
	algCurve = map[string]elliptic.Curve{"ES256": elliptic.P256(), "ES384": elliptic.P384(), "ES512": elliptic.P521()}
	curveAlg = map[string]string{"prime256v1": "ES256", "secp384r1": "ES384", "secp521r1": "ES512"}
	algs     = append(append([]string{}, rsaAlgs...), "ES256", "ES384", "ES512", "EdDSA")
	corrupts = []string{"signature", "key", "payload", "kid", "none"}

	publicRe = regexp.MustCompile(`(?i)^([^/]+)/(jwks\.json|\.well-known/openid-configuration)$`)
)

type service struct {
	e         *env.Env
	mu        sync.Mutex
	strangers map[string]crypto.Signer // corrupt=key: a key pair per algorithm that no JWKS publishes
}

// New builds the jwt service.
func New(e *env.Env) *api.Service {
	s := &service{e: e, strangers: map[string]crypto.Signer{}}
	routes := map[string]api.Handler{
		"keys/save": s.keysSave, "keys/create": s.keysCreate, "keys/get": s.keysGet,
		"keys/delete": s.keysDelete, "keys/upload": s.keysUpload,
		"sign": s.sign, "verify": s.verify,
		"{id}/jwks.json": s.jwks, "{id}/.well-known/openid-configuration": s.openidConfiguration,
	}
	svc := &api.Service{Name: "jwt", Flavor: api.Node, Routes: routes,
		Index: func() *jsonx.Obj {
			return jsonx.O("description", "Signs JSON Web Tokens with a private key you save or have made here, and publishes the "+
				"public key (JWKS, OpenID Connect discovery), with negative tests.",
				"algorithms", strs(algs), "maxLifeSeconds", e.MaxLife())
		}}
	svc.Route = RoutePublic(publicRe, "jwtId")
	return svc
}

// RoutePublic rewrites the addresses a relying party fetches, which carry an
// id in the path, to their documented route names.
func RoutePublic(re *regexp.Regexp, name string) func(ev *api.Event) *api.Event {
	return func(ev *api.Event) *api.Event {
		m := re.FindStringSubmatch(strings.Trim(ev.Proxy, "/"))
		if m == nil {
			return ev
		}
		cp := *ev
		cp.Vars = map[string]string{name: strings.ToLower(m[1])}
		cp.Proxy = "{id}/" + m[2]
		return &cp
	}
}

func strs(s []string) []any {
	out := make([]any, len(s))
	for i, x := range s {
		out[i] = x
	}
	return out
}

func (s *service) now() int64 { return s.e.NowS() }

// ------------------------------------------------------------------ parameters

// Whole is whole() in jwt.js: out of range is a 400, not clamped.
func Whole(req *api.Req, name string, dflt, lo, hi float64) float64 {
	n, _ := req.JSInt(name, dflt, true)
	if n < lo || n > hi {
		api.Fail(400, fmt.Sprintf("'%s' must be from %s to %s.", name, jsonx.JSNumber(lo), jsonx.JSNumber(hi)),
			"received", n, "minimum", lo, "maximum", hi)
	}
	return n
}

func choice(req *api.Req, name string, allowed []string, dflt string) string {
	v, ok := req.Text(name)
	if !ok {
		return dflt
	}
	for _, a := range allowed {
		if strings.ToLower(a) == strings.ToLower(v) {
			return a
		}
	}
	api.Fail(400, fmt.Sprintf("'%s' must be one of: %s.", name, strings.Join(allowed, ", ")), "received", v, "allowed", strs(allowed))
	return ""
}

func kidParam(req *api.Req) string {
	v, ok := req.Text("kid")
	if ok && !kidRe.MatchString(v) {
		api.Fail(400, "'kid' must be 1-200 visible ASCII characters.", "received", v)
	}
	return v
}

var b64Re = regexp.MustCompile(`^[A-Za-z0-9+/]*$`)

// B64Text is b64text(): a base64 parameter, or nil when absent.
func B64Text(req *api.Req, name string) []byte {
	v, ok := req.Text(name)
	if !ok {
		return nil
	}
	t := strings.NewReplacer(" ", "+", "-", "+", "_", "/").Replace(v)
	t = strings.TrimRight(t, "=")
	if !b64Re.MatchString(t) || len(t)%4 == 1 {
		api.Fail(400, fmt.Sprintf("'%s' is not valid base64.", name))
	}
	b := jose.B64Lenient(t)
	if b == nil {
		b = []byte{}
	}
	return b
}

func payload(req *api.Req, name, what string) []byte {
	body := req.BodyBytes()
	given := B64Text(req, name)
	if len(body) > 0 && given != nil {
		api.Fail(400, fmt.Sprintf("Send %s as the body or as '%s', not both.", what, name))
	}
	buf := given
	if len(body) > 0 {
		buf = body
	}
	if len(buf) == 0 {
		api.Fail(400, fmt.Sprintf("Missing %s: POST it as the body, or pass it in '%s' (base64).", what, name))
	}
	if len(buf) > maxBody {
		api.Fail(400, fmt.Sprintf("%s%s is over %d KB.", strings.ToUpper(what[:1]), what[1:], maxBody/1024), "bytes", len(buf))
	}
	return buf
}

// JSONObject is jsonObject(): the bytes parsed as a JSON object.
func JSONObject(buf []byte, what string) *jsonx.Obj {
	text := strings.TrimPrefix(jsx.Decode(buf), "\uFEFF")
	v, err := jsonx.ParseJS(text)
	if err != nil {
		api.Fail(400, what+" must be a JSON object.", "hint", jsx.Slice(err.Error(), 160))
	}
	o, ok := v.(*jsonx.Obj)
	if !ok {
		api.Fail(400, what+` must be a JSON object, e.g. {"sub": "ann"}.`)
	}
	return o
}

func refParam(req *api.Req) string {
	ref := req.Required("ref")
	if !refRe.MatchString(ref) {
		msg := "'ref' is not a signing reference: keys/save and keys/create return one (j and 40 hex digits)."
		if idRe.MatchString(ref) {
			api.Fail(400, msg, "hint", "this looks like the public id, which cannot sign")
		}
		api.Fail(400, msg)
	}
	return ref
}

// ------------------------------------------------------------------ keys

func idOf(ref string) string { return jose.SHA256Hex("jwt-id:" + ref)[:20] }

func wrapKey(ref string) []byte {
	k, err := hkdf.Key(sha256.New, []byte(ref), nil, "jwt-private-key", 32)
	if err != nil {
		panic(err)
	}
	return k
}

func seal(ref, id string, der []byte) string {
	iv := jose.RandomBytes(12)
	block, _ := aes.NewCipher(wrapKey(ref))
	gcm, _ := cipher.NewGCM(block)
	out := gcm.Seal(nil, iv, der, []byte(id)) // body || tag
	body, tag := out[:len(out)-16], out[len(out)-16:]
	return base64.StdEncoding.EncodeToString(append(append(iv, tag...), body...))
}

func unseal(ref, id, sealed string) crypto.Signer {
	b, err := base64.StdEncoding.DecodeString(sealed)
	if err != nil || len(b) < 28 {
		panic(fmt.Errorf("jwt: sealed key is damaged"))
	}
	block, _ := aes.NewCipher(wrapKey(ref))
	gcm, _ := cipher.NewGCM(block)
	der, err := gcm.Open(nil, b[:12], append(append([]byte{}, b[28:]...), b[12:28]...), []byte(id))
	if err != nil {
		panic(&api.Internal{Type: "Error", Err: fmt.Errorf("Unsupported state or unable to authenticate data")})
	}
	k, err := jose.ParsePKCS8(der)
	if err != nil || k.Signer == nil {
		panic(fmt.Errorf("jwt: sealed key is unreadable"))
	}
	return k.Signer
}

// kindOf describes a key the way algsFor sees it.
func kindOf(pub crypto.PublicKey) *jose.Key {
	switch k := pub.(type) {
	case *rsa.PublicKey:
		return &jose.Key{Type: "rsa", Bits: k.N.BitLen()}
	case *ecdsa.PublicKey:
		return &jose.Key{Type: "ec", Curve: jose.CurveOf(k.Curve)}
	case ed25519.PublicKey:
		return &jose.Key{Type: "ed25519"}
	}
	return &jose.Key{}
}

// algsFor lists the algorithms a key can sign with, the first being its default.
func algsFor(k *jose.Key) []string {
	if k.Type == "rsa" {
		if k.Bits < 2048 || k.Bits > 4096 {
			api.Fail(400, fmt.Sprintf("RSA keys must be 2048 to 4096 bits; this one is %d.", k.Bits))
		}
		return rsaAlgs
	}
	if k.Type == "ec" {
		if a, ok := curveAlg[k.Curve]; ok {
			return []string{a}
		}
	}
	if k.Type == "ed25519" {
		return []string{"EdDSA"}
	}
	recv := k.Type
	if k.Curve != "" {
		recv += " " + k.Curve
	}
	api.Fail(400, "Not a kind of key this service signs with.", "received", recv,
		"allowed", []any{"RSA 2048-4096", "EC P-256", "EC P-384", "EC P-521", "Ed25519"})
	return nil
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

type readKey struct {
	key      *jose.Key
	kid, alg any // from a JWK, as given
}

var derTextRe = regexp.MustCompile(`^[A-Za-z0-9+/_=\s-]+$`)

func bad(msg string, extra ...any) { api.Fail(400, msg, extra...) }

// readPrivateKey: PEM (PKCS#8, PKCS#1, SEC1, encrypted), a JWK, a JWKS with one
// private key, or DER in base64.
func readPrivateKey(buf []byte, password *string) readKey {
	text := jsx.Trim(strings.TrimPrefix(jsx.Decode(buf), "\uFEFF"))
	if strings.HasPrefix(text, "{") {
		jwk := JSONObject([]byte(text), "The JWK")
		if ks, ok := jwk.Get("keys"); ok {
			if arr, ok := ks.([]any); ok {
				var priv []*jsonx.Obj
				for _, k := range arr {
					if o, ok := k.(*jsonx.Obj); ok && jsx.Truthy(o.V("d")) {
						priv = append(priv, o)
					}
				}
				if len(priv) != 1 {
					bad(fmt.Sprintf("The key set holds %d private keys; send one.", len(priv)))
				}
				jwk = priv[0]
			}
		}
		if kty, ok := jwk.Get("kty"); ok && kty == "oct" {
			bad("This is a shared secret (kty oct), not a private key. Only key pairs are kept here.")
		}
		if !jsx.Truthy(jwk.V("d")) {
			bad(`This JWK is a public key: it has no "d". Signing needs the private key.`)
		}
		k, err := jose.ParseJWK(jwk)
		if err != nil {
			bad("The JWK is not a usable private key.", "hint", jsx.Slice(err.Error(), 160))
		}
		return readKey{key: k, kid: jwk.V("kid"), alg: jwk.V("alg")}
	}
	if !strings.Contains(text, "-----BEGIN") && derTextRe.MatchString(text) {
		clean := strings.Map(func(r rune) rune {
			if jsx.IsSpace(r) {
				return -1
			}
			return r
		}, text)
		der := jose.B64Lenient(strings.NewReplacer("-", "+", "_", "/").Replace(clean))
		if strings.Contains(string(der), "-----BEGIN") {
			text = jsx.Decode(der)
		} else {
			for _, typ := range []string{"pkcs8", "pkcs1", "sec1"} {
				if k, err := jose.ParseDER(der, typ); err == nil {
					return readKey{key: k}
				}
			}
		}
	}
	text = strings.ReplaceAll(strings.ReplaceAll(text, `\r`, ""), `\n`, "\n")
	blocks := pemBlocks(text)
	var block []string
	for _, b := range blocks {
		if strings.Contains(b[1], "PRIVATE KEY") {
			block = b
			break
		}
	}
	if block == nil {
		for _, b := range blocks {
			if strings.Contains(b[1], "PUBLIC KEY") || strings.Contains(b[1], "CERTIFICATE") {
				bad(fmt.Sprintf("This is a %s, not a private key.", strings.ToLower(b[1])))
			}
		}
		bad("No private key found. Send the text of a PEM key file, or a JWK.",
			"hint", "for a .pfx or .p12 file: openssl pkcs12 -in file.pfx -nocerts -nodes -out key.pem")
	}
	legacy := strings.Contains(block[2], "Proc-Type") || strings.Contains(block[2], "DEK-Info")
	pemText := block[0]
	if !legacy {
		body := strings.Map(func(r rune) rune {
			if jsx.IsSpace(r) {
				return -1
			}
			return r
		}, block[2])
		var lines []string
		for len(body) > 64 {
			lines = append(lines, body[:64])
			body = body[64:]
		}
		lines = append(lines, body)
		pemText = "-----BEGIN " + block[1] + "-----\n" + strings.TrimSpace(strings.Join(lines, "\n")) + "\n-----END " + block[1] + "-----\n"
	}
	encrypted := legacy || strings.Contains(block[1], "ENCRYPTED")
	if encrypted && password == nil {
		api.Fail(422, "The private key is encrypted: pass its password.", "passwordRequired", true)
	}
	k, err := jose.ParsePEM(pemText, password)
	if err != nil {
		if encrypted {
			api.Fail(422, "The private key could not be decrypted with that password.", "passwordIncorrect", true)
		}
		bad("The PEM text is not a usable private key.", "hint", jsx.Slice(err.Error(), 160))
	}
	return readKey{key: k}
}

// pemBlocks is [...text.matchAll(PEM_RE)] with its backreference: the END
// label must match the BEGIN label, and a block ends at the first such END.
func pemBlocks(text string) [][]string {
	var out [][]string
	begin := regexp.MustCompile(`-----BEGIN ([A-Z0-9 ]+)-----`)
	pos := 0
	for pos < len(text) {
		loc := begin.FindStringSubmatchIndex(text[pos:])
		if loc == nil {
			break
		}
		start := pos + loc[0]
		label := text[pos+loc[2] : pos+loc[3]]
		bodyStart := pos + loc[1]
		endMark := "-----END " + label + "-----"
		e := strings.Index(text[bodyStart:], endMark)
		if e < 0 {
			pos = start + 1
			continue
		}
		end := bodyStart + e + len(endMark)
		out = append(out, []string{text[start:end], label, text[bodyStart : bodyStart+e]})
		pos = end
	}
	return out
}

// Thumbprint is the RFC 7638 thumbprint of a public JWK.
func Thumbprint(jwk *jsonx.Obj) string {
	fields := map[string][]string{"RSA": {"e", "kty", "n"}, "EC": {"crv", "kty", "x", "y"}, "OKP": {"crv", "kty", "x"}}[jwk.V("kty").(string)]
	o := jsonx.O()
	for _, f := range fields {
		o.Set(f, jwk.V(f))
	}
	h := sha256.Sum256([]byte(jsonx.Marshal(o, jsonx.JSCompact)))
	return jose.B64URL(h[:])
}

func (s *service) keep(req *api.Req, key *jose.Key, kid, alg, origin string) *jsonx.Obj {
	allowed := algsFor(key)
	if alg != "" && !contains(allowed, alg) {
		api.Fail(400, fmt.Sprintf("This key cannot sign with %s.", alg), "received", alg, "allowed", strs(allowed))
	}
	pub := key.Signer.Public()
	jwk := jose.PublicJWK(pub)
	ref := "j" + jose.RandomHex(20)
	id := idOf(ref)
	if kid == "" {
		kid = Thumbprint(jwk)
	}
	if alg == "" {
		alg = allowed[0]
	}
	item := ddb.NewMap("id", ddb.S(id), "part", ddb.S(part), "kid", ddb.S(kid), "alg", ddb.S(alg),
		"origin", ddb.S(origin), "publicKeyPem", ddb.S(jose.SPKIPEM(pub)),
		"jwk", ddb.S(jsonx.Marshal(jwk, jsonx.JSCompact)),
		"sealed", ddb.S(seal(ref, id, jose.PKCS8DER(key.Signer))), "createdTime", ddb.Int(s.now()))
	_, err := s.e.DB.PutItem(ddb.PutInput{Table: env.JwtTable, Item: item})
	env.MustNode(err)
	out := jsonx.O("ref", ref)
	out.Update(describe(req, item))
	out.Set("comment", "Keep ref: it is shown only now, cannot be recovered, and is all anyone needs to sign with this key.")
	return out
}

func issuerOf(req *api.Req, id string) string { return req.Event.BaseURL + "/jwt/" + id }

func itemJWK(item *ddb.Map) *jsonx.Obj {
	v, err := jsonx.ParseJS(env.Str(item, "jwk", "{}"))
	if err != nil {
		panic(err)
	}
	return v.(*jsonx.Obj)
}

func itemPub(item *ddb.Map) crypto.PublicKey {
	pub, err := jose.PublicFromPEM(env.Str(item, "publicKeyPem", ""))
	if err != nil {
		panic(err)
	}
	return pub
}

func describe(req *api.Req, item *ddb.Map) *jsonx.Obj {
	id := env.Str(item, "id", "")
	issuer := issuerOf(req, id)
	jwk := itemJWK(item)
	var curve, bits any
	if c, ok := jwk.Get("crv"); ok {
		curve = c
	}
	if n, ok := jwk.Get("n"); ok {
		bits = int64(len(jose.B64Lenient(n.(string))) * 8)
	}
	return jsonx.O("id", id, "kid", env.Str(item, "kid", ""), "alg", env.Str(item, "alg", ""),
		"algorithms", strs(algsFor(kindOf(itemPub(item)))),
		"keyType", jwk.V("kty"), "curve", curve, "bits", bits,
		"origin", env.Str(item, "origin", ""), "createdTime", env.Int(item, "createdTime", 0),
		"issuer", issuer, "jwksUrl", issuer+"/jwks.json", "openidConfigurationUrl", issuer+"/.well-known/openid-configuration",
		"publicKeyJwk", publicJwk(item), "publicKeyPem", env.Str(item, "publicKeyPem", ""))
}

func publicJwk(item *ddb.Map) *jsonx.Obj {
	o := itemJWK(item)
	o.Set("kid", env.Str(item, "kid", ""))
	o.Set("use", "sig")
	o.Set("alg", env.Str(item, "alg", ""))
	return o
}

func (s *service) load(id string) *ddb.Map {
	var it *ddb.Map
	if idRe.MatchString(id) {
		var err error
		it, err = s.e.DB.GetItem(ddb.GetInput{Table: env.JwtTable, Key: ddb.NewMap("id", ddb.S(id), "part", ddb.S(part)), ConsistentRead: true})
		env.MustNode(err)
	}
	if it == nil {
		api.Fail(404, "No such key: it was deleted, or never existed.")
	}
	return it
}

// idParam: the key a caller names by its public id or its ref ("" when neither).
func idParam(req *api.Req) string {
	if _, ok := req.Text("ref"); ok {
		return idOf(refParam(req))
	}
	id, ok := req.Text("id")
	if !ok {
		return ""
	}
	if !idRe.MatchString(strings.ToLower(id)) {
		api.Fail(400, "'id' must be a key's public id (20 hex digits).", "received", id)
	}
	return strings.ToLower(id)
}

func (s *service) keysSave(req *api.Req) *api.Response {
	kid := kidParam(req)
	alg := choice(req, "alg", algs, "")
	var password *string
	if pw, ok := req.QS.Get("password"); ok && pw != "" {
		password = &pw
	}
	read := readPrivateKey(payload(req, "privatekey64", "the private key"), password)
	if a, ok := read.alg.(string); ok && contains(algs, a) && alg == "" {
		alg = a
	}
	if k, ok := read.kid.(string); ok && kidRe.MatchString(k) && kid == "" {
		kid = k
	}
	return api.RespondJS(200, s.keep(req, read.key, kid, alg, "saved"))
}

func (s *service) keysCreate(req *api.Req) *api.Response {
	kid := kidParam(req)
	alg := choice(req, "alg", algs, "RS256")
	bitsText := choice(req, "bits", []string{"2048", "3072", "4096"}, "2048")
	if _, ok := req.Text("bits"); ok && !contains(rsaAlgs, alg) {
		api.Fail(400, fmt.Sprintf("'bits' is for RSA keys; %s has a fixed size.", alg))
	}
	bits := map[string]int{"2048": 2048, "3072": 3072, "4096": 4096}[bitsText]
	signer := generate(alg, bits)
	key, _ := jose.ParsePKCS8(jose.PKCS8DER(signer))
	out := s.keep(req, key, kid, alg, "created")
	out.Set("privateKeyPem", jose.PEM("PRIVATE KEY", jose.PKCS8DER(signer)))
	return api.RespondJS(200, out)
}

func generate(alg string, bits int) crypto.Signer {
	if contains(rsaAlgs, alg) {
		return jose.GenerateRSA(bits)
	}
	if c, ok := algCurve[alg]; ok {
		return jose.GenerateEC(c)
	}
	return jose.GenerateEd25519()
}

func (s *service) keysGet(req *api.Req) *api.Response {
	id := idParam(req)
	if id == "" {
		api.Fail(400, "Missing required query parameter 'id' (or 'ref').")
	}
	return api.RespondJS(200, describe(req, s.load(id)))
}

func (s *service) keysDelete(req *api.Req) *api.Response {
	id := idOf(refParam(req))
	s.load(id)
	_, err := s.e.DB.DeleteItem(ddb.DeleteInput{Table: env.JwtTable, Key: ddb.NewMap("id", ddb.S(id), "part", ddb.S(part))})
	env.MustNode(err)
	return api.RespondJS(200, jsonx.O("id", id, "deleted", true))
}

func (s *service) keysUpload(req *api.Req) *api.Response {
	base := jsonx.Marshal(req.Event.BaseURL+"/jwt", jsonx.JSCompact)
	return api.Raw(200, []byte(strings.Replace(uploadPage, "{BASE_JSON}", strings.ReplaceAll(base, "<", `\u003c`), 1)),
		"text/html; charset=utf-8")
}

// ------------------------------------------------------------------ what a relying party fetches

var cache = api.Header{Name: "Cache-Control", Value: "public, max-age=300"}

func (s *service) jwks(req *api.Req) *api.Response {
	item := s.load(req.Event.Vars["jwtId"])
	return api.RespondJS(200, jsonx.O("keys", []any{publicJwk(item)}), cache)
}

func (s *service) openidConfiguration(req *api.Req) *api.Response {
	item := s.load(req.Event.Vars["jwtId"])
	issuer := issuerOf(req, env.Str(item, "id", ""))
	return api.RespondJS(200, jsonx.O(
		"issuer", issuer,
		"jwks_uri", issuer+"/jwks.json",
		"authorization_endpoint", issuer+"/authorize",
		"response_types_supported", []any{"id_token"},
		"subject_types_supported", []any{"public"},
		"id_token_signing_alg_values_supported", describe(req, item).V("algorithms"),
		"claims_supported", []any{"iss", "sub", "aud", "exp", "nbf", "iat", "jti"},
	), cache)
}

// ------------------------------------------------------------------ sign

// B64JSON is Buffer.from(JSON.stringify(o)).toString('base64url').
func B64JSON(o any) string { return jose.B64URL([]byte(jsonx.Marshal(o, jsonx.JSCompact))) }

func numericDate(claims *jsonx.Obj, name string) float64 {
	v := claims.V(name)
	n, ok := v.(float64)
	if !ok || math.IsInf(n, 0) || math.IsNaN(n) {
		api.Fail(400, fmt.Sprintf("The claim '%s' must be a number: UTC epoch seconds.", name), "received", v)
	}
	return n
}

func (s *service) buildClaims(req *api.Req, given *jsonx.Obj, issuer string) (*jsonx.Obj, float64) {
	now := float64(s.now())
	mx := float64(s.e.MaxLife())
	life := Whole(req, "life", math.Min(hour, mx), -mx, mx)
	delay := Whole(req, "delay", 0, 0, mx)
	if life == 0 {
		api.Fail(400, "'life' cannot be 0: use a positive number, or a negative one for a token that has already expired.")
	}
	var exp float64
	if v, ok := given.Get("exp"); ok {
		if v == nil {
			api.Fail(400, "A token must expire: exp cannot be left out.")
		}
		if _, set := req.Text("life"); set || delay != 0 {
			api.Fail(400, "Give the claim 'exp' or the parameters 'life' and 'delay', not both.")
		}
		exp = numericDate(given, "exp")
	} else {
		if life < 0 && delay != 0 {
			api.Fail(400, "'delay' cannot be used with a negative 'life'.")
		}
		exp = now + delay + life
	}
	if exp > now+mx {
		api.Fail(400, fmt.Sprintf("This deployment signs tokens for at most %s seconds from now.", jsonx.JSNumber(mx)),
			"received", exp-now, "maximum", mx)
	}
	start := now
	nbf := now + delay
	if exp <= now {
		start = exp - hour
		nbf = start
	}
	filled := jsonx.O("iss", issuer, "iat", start, "nbf", nbf, "exp", exp, "jti", jose.UUID())
	claims := filled.Copy()
	for _, k := range given.Keys() {
		claims.Set(k, given.V(k))
	}
	claims.Set("exp", exp)
	for _, n := range []string{"iat", "nbf"} {
		if v, ok := given.Get(n); ok && v != nil {
			numericDate(given, n)
		}
	}
	for _, n := range filled.Keys() {
		if v, ok := claims.Get(n); ok && v == nil {
			claims.Delete(n)
		}
	}
	return claims, now
}

func (s *service) stranger(alg string) crypto.Signer {
	s.mu.Lock()
	defer s.mu.Unlock()
	if k, ok := s.strangers[alg]; ok {
		return k
	}
	k := generate(alg, 2048)
	s.strangers[alg] = k
	return k
}

func (s *service) sign(req *api.Req) *api.Response {
	ref := refParam(req)
	wanted := choice(req, "alg", algs, "")
	corrupt := choice(req, "corrupt", corrupts, "")
	format := choice(req, "format", []string{"json", "token"}, "json")
	typ := req.TextOr("typ", "JWT")
	mx := float64(s.e.MaxLife())
	Whole(req, "life", math.Min(hour, mx), -mx, mx)
	Whole(req, "delay", 0, 0, mx)
	header64 := jsonx.O()
	if extra := B64Text(req, "header64"); extra != nil {
		header64 = JSONObject(extra, "'header64'")
	}
	if header64.Has("alg") {
		api.Fail(400, "Set the algorithm with 'alg', not in 'header64'.")
	}

	id := idOf(ref)
	item := s.load(id)
	allowed := algsFor(kindOf(itemPub(item)))
	itemAlg := env.Str(item, "alg", "")
	alg := wanted
	if alg == "" {
		alg = itemAlg
	}
	if !contains(allowed, alg) {
		api.Fail(400, fmt.Sprintf("This key cannot sign with %s.", alg), "received", alg, "allowed", strs(allowed))
	}

	given := JSONObject(payload(req, "claims64", "the claims"), "The claims")
	claims, now := s.buildClaims(req, given, issuerOf(req, id))

	header := jsonx.O("alg", alg, "typ", typ, "kid", env.Str(item, "kid", ""))
	for _, k := range header64.Keys() {
		header.Set(k, header64.V(k))
	}
	for _, k := range header.Keys() {
		if header.V(k) == nil {
			header.Delete(k)
		}
	}
	if corrupt == "kid" {
		header.Set("kid", "unknown-"+jose.RandomHex(6))
	}
	if corrupt == "none" {
		header.Set("alg", "none")
	}

	key := unseal(ref, id, env.Str(item, "sealed", ""))
	if corrupt == "key" {
		key = s.stranger(alg)
	}
	signed := B64JSON(header) + "." + B64JSON(claims)
	var sig []byte
	if corrupt != "none" {
		sig = jose.Sign(alg, key, []byte(signed))
	}
	if corrupt == "signature" {
		sig = append([]byte{}, sig...)
		sig[len(sig)>>1] ^= 0xff
	}
	sent := claims
	if corrupt == "payload" {
		sent = claims.Copy()
		sent.Set("tampered", true)
	}
	token := B64JSON(header) + "." + B64JSON(sent) + "." + jose.B64URL(sig)
	if format == "token" {
		return api.Raw(200, []byte(token), "text/plain; charset=utf-8")
	}

	warnings := []any{}
	if corrupt != "" {
		warnings = append(warnings, fmt.Sprintf("corrupt=%s: the application must reject this token.", corrupt))
	}
	exp := claims.V("exp").(float64)
	if exp <= now {
		warnings = append(warnings, "The token has already expired: the application must reject it.")
	}
	if nbf, ok := claims.V("nbf").(float64); ok && nbf > now {
		warnings = append(warnings, fmt.Sprintf("The token is not valid for another %s seconds.", jsonx.JSNumber(math.Ceil(nbf-now))))
	}
	if alg != itemAlg {
		warnings = append(warnings, fmt.Sprintf("Signed with %s, but the JWKS lists this key for %s: a strict application will refuse it.", alg, itemAlg))
	}
	for _, n := range []string{"sub", "aud"} {
		if !claims.Has(n) {
			warnings = append(warnings, fmt.Sprintf("No '%s' claim: OpenID Connect ID tokens must have one.", n))
		}
	}
	var kid any
	if v, ok := header.Get("kid"); ok {
		kid = v
	}
	var corruptOut any
	if corrupt != "" {
		corruptOut = corrupt
	}
	return api.RespondJS(200, jsonx.O("id", id, "kid", kid, "alg", header.V("alg"), "token", token,
		"header", header, "claims", sent, "issuedTime", now, "expiresTime", exp, "lifeSeconds", exp-now,
		"corrupt", corruptOut, "warnings", warnings))
}

// ------------------------------------------------------------------ verify

// DecodePart is decodePart(): a base64url part holding a JSON object, else nil.
func DecodePart(s string) *jsonx.Obj {
	v, err := jsonx.ParseJS(jsx.Decode(jose.B64Lenient(s)))
	if err != nil {
		return nil
	}
	o, _ := v.(*jsonx.Obj)
	return o
}

var bearerRe = regexp.MustCompile(`(?i)^Bearer\s+`)

// jsonText is JSON.stringify(v) as a template literal shows it.
func jsonText(v any, present bool) string {
	if !present {
		return "undefined"
	}
	return jsonx.Marshal(v, jsonx.JSCompact)
}

func (s *service) verify(req *api.Req) *api.Response {
	id := idParam(req)
	leeway := Whole(req, "leeway", 0, 0, 300)
	body := jsx.Trim(jsx.Decode(req.BodyBytes()))
	param, hasParam := req.Text("token")
	if body != "" && hasParam {
		api.Fail(400, "Send the token as the body or as 'token', not both.")
	}
	token := body
	if token == "" {
		token = param
	}
	token = bearerRe.ReplaceAllString(token, "")
	if token == "" {
		api.Fail(400, "Missing the token: POST it as the body, or pass it in 'token'.")
	}
	if jsx.Len(token) > 2*maxBody {
		api.Fail(400, "The token is too long.")
	}
	parts := strings.Split(token, ".")
	var header, claims *jsonx.Obj
	if len(parts) == 3 {
		header, claims = DecodePart(parts[0]), DecodePart(parts[1])
	}
	if id == "" {
		own := req.Event.BaseURL + "/jwt/"
		iss := ""
		if claims != nil {
			iss, _ = claims.V("iss").(string)
		}
		if strings.HasPrefix(iss, own) && idRe.MatchString(iss[len(own):]) {
			id = iss[len(own):]
		} else {
			api.Fail(400, "Missing required query parameter 'id' (or 'ref'): the token's issuer does not say which key to check it with.")
		}
	}
	item := s.load(id)
	reasons := []any{}
	signatureValid := false
	now := float64(s.now())
	if header == nil || claims == nil {
		reasons = append(reasons, "malformed: not three base64url parts holding JSON objects")
	} else {
		pub := itemPub(item)
		alg, hasAlg := header.Get("alg")
		algStr, isStr := alg.(string)
		if !isStr || !contains(algsFor(kindOf(pub)), algStr) {
			reasons = append(reasons, fmt.Sprintf("algorithm: %s is not one this key signs with", jsonText(alg, hasAlg)))
		} else {
			data := []byte(parts[0] + "." + parts[1])
			signatureValid = jose.Verify(algStr, pub, data, jose.B64Lenient(parts[2]))
			if !signatureValid {
				reasons = append(reasons, "signature: not made by this key, or the token was changed")
			}
		}
		if kid, ok := header.Get("kid"); ok && !jsx.StrictEq(kid, env.Str(item, "kid", "")) {
			reasons = append(reasons, "kid: the JWKS has no such key")
		}
		if exp, ok := claims.V("exp").(float64); !ok {
			reasons = append(reasons, "exp: missing or not a number")
		} else if exp+leeway <= now {
			reasons = append(reasons, fmt.Sprintf("exp: expired %s seconds ago", jsonx.JSNumber(math.Floor(now-exp))))
		}
		if nbf, ok := claims.V("nbf").(float64); ok && nbf-leeway > now {
			reasons = append(reasons, fmt.Sprintf("nbf: not valid for another %s seconds", jsonx.JSNumber(math.Ceil(nbf-now))))
		}
		if iss, ok := req.Text("iss"); ok && !jsx.StrictEq(claims.V("iss"), iss) {
			reasons = append(reasons, "iss: not the issuer asked for")
		}
		if aud, ok := req.Text("aud"); ok {
			found := false
			switch a := claims.V("aud").(type) {
			case []any:
				for _, x := range a {
					if x == aud {
						found = true
					}
				}
			case string:
				found = a == aud
			}
			if !found {
				reasons = append(reasons, "aud: does not include the audience asked for")
			}
		}
	}
	var h, c any
	if header != nil {
		h = header
	}
	if claims != nil {
		c = claims
	}
	return api.RespondJS(200, jsonx.O("id", id, "valid", len(reasons) == 0, "signatureValid", signatureValid,
		"reasons", reasons, "header", h, "claims", c, "checkedTime", now))
}

var _ = hex.EncodeToString
