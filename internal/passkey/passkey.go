// Package passkey ports src/passkey.py: a software WebAuthn authenticator.
package passkey

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"

	"helperapi/internal/api"
	"helperapi/internal/ddb"
	"helperapi/internal/env"
	"helperapi/internal/jsonx"
	"helperapi/internal/pyx"
)

const (
	flagUP = 0x01
	flagUV = 0x04
	flagBE = 0x08
	flagBS = 0x10
	flagAT = 0x40
)

var corruptRegister = []string{"challenge", "rpid", "type", "flags"}
var corruptSign = []string{"signature", "challenge", "rpid", "type", "flags"}
var algByCose = map[int]string{-7: "es256", -8: "eddsa", -257: "rs256"}

func pyStrip(s string) string { return pyx.Strip(s) }

type service struct{ e *env.Env }

func (s *service) retentionS() int64 {
	d := s.e.Cfg.PasskeyRetentionDays
	if d == 0 {
		d = 30
	}
	return int64(d) * 86400
}

func (s *service) maxPerKey() int {
	if s.e.Cfg.PasskeyMaxPerKey == 0 {
		return 100
	}
	return s.e.Cfg.PasskeyMaxPerKey
}

// ------------------------------------------------------------------ allow-list

// AllowedRpIDs is allowed_rp_ids().
func AllowedRpIDs(raw string) []string {
	var out []string
	for _, part := range strings.Split(strings.ReplaceAll(raw, ";", ","), ",") {
		p := strings.TrimLeft(strings.TrimLeft(pyx.Lower(pyx.Strip(part)), "*"), ".")
		if p != "" && !contains(out, p) {
			out = append(out, p)
		}
	}
	if !contains(out, "localhost") {
		out = append(out, "localhost")
	}
	return out
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func strsAny(a []string) []any {
	out := make([]any, len(a))
	for i, s := range a {
		out[i] = s
	}
	return out
}

func (s *service) allowed() []string { return AllowedRpIDs(s.e.Cfg.PasskeyRpIds) }

func (s *service) rpAllowed(rp string) bool {
	for _, a := range s.allowed() {
		if rp == a || strings.HasSuffix(rp, "."+a) {
			return true
		}
	}
	return false
}

// strOf is `(v or ”)` used as a string: a non-string truthy value is the
// AttributeError Python would raise on .strip().
func strOf(v any) string {
	if !pyx.Truthy(v) {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	panic(&api.Internal{Type: "AttributeError", Err: fmt.Errorf("object has no attribute 'strip'")})
}

func (s *service) checkRpID(v any) string {
	rp := pyx.Lower(pyx.Strip(strOf(v)))
	if rp == "" {
		api.Fail(400, "No relying-party id: pass 'rpid', or options that contain rp.id (registration) or rpId (sign-in), or an 'origin'.")
	}
	bad := pyx.RuneLen(rp) > 253 || strings.HasPrefix(rp, ".") || strings.HasSuffix(rp, ".") || strings.Contains(rp, "..")
	if !bad {
		for _, c := range rp {
			if !(c < 0x80 && (c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '-')) {
				bad = true
				break
			}
		}
	}
	if bad {
		api.Fail(400, "'rpid' must be a domain name such as example.com.", "received", rp)
	}
	if !s.rpAllowed(rp) {
		api.Fail(403, fmt.Sprintf("This deployment does not act as an authenticator for '%s'.", rp),
			"allowed", strsAny(s.allowed()),
			"hint", "The relying-party ids are set when the API is deployed (PasskeyRpIds); each also covers its subdomains. Deploy your own copy to test another domain.")
	}
	return rp
}

func origin(req *api.Req, rp string) string {
	o, ok := req.Text("origin")
	if !ok {
		if rp == "localhost" {
			return "http://localhost"
		}
		return "https://" + rp
	}
	u, err := pyx.URLSplit(o)
	if err != nil {
		panic(&api.Internal{Type: "ValueError", Err: err})
	}
	if (u.Scheme != "http" && u.Scheme != "https") || !u.HasHost || (u.Path != "" && u.Path != "/") || u.Query != "" || u.Fragment != "" {
		api.Fail(400, "'origin' must be scheme://host[:port], e.g. https://app.example.com.", "received", o)
	}
	return strings.TrimRight(o, "/")
}

func originHost(req *api.Req) any {
	o, ok := req.Text("origin")
	if !ok {
		return nil
	}
	u, err := pyx.URLSplit(o)
	if err != nil || !u.HasHost {
		return nil
	}
	return u.Hostname
}

// ------------------------------------------------------------------ inputs

func options(req *api.Req, kind string) *jsonx.Obj {
	var raw string
	has := false
	if v, _ := req.Get("options64"); v != "" {
		b := api.B64Decode(v)
		if !utf8Valid(b) {
			api.Fail(400, "'options64' does not decode to UTF-8 text.")
		}
		raw, has = string(b), true
	} else if req.Method == "POST" && req.Event.HasBody() {
		raw, has = strings.ToValidUTF8(string(req.BodyBytes()), "�"), true
	}
	if !has || pyx.Strip(raw) == "" {
		return jsonx.O()
	}
	o, err := jsonx.ParsePy(raw)
	if err != nil {
		api.Fail(400, fmt.Sprintf("The %s options are not valid JSON.", kind), "detail", err.Error())
	}
	obj, ok := o.(*jsonx.Obj)
	if !ok {
		api.Fail(400, fmt.Sprintf("The %s options must be a JSON object.", kind))
	}
	if pk, ok := obj.V("publicKey").(*jsonx.Obj); ok {
		obj = pk
	}
	return obj
}

func bytesParam(v any, name string) []byte {
	str, ok := v.(string)
	if !ok {
		api.Fail(400, fmt.Sprintf("'%s' must be a base64url string.", name))
	}
	b, err := b64urlDecode(str)
	if err != nil {
		r := []rune(str)
		if len(r) > 80 {
			r = r[:80]
		}
		api.Fail(400, fmt.Sprintf("'%s' is not valid base64url.", name), "received", string(r))
	}
	if len(b) == 0 {
		api.Fail(400, fmt.Sprintf("'%s' is empty.", name))
	}
	return b
}

// iterable is `for a in (v or [])`.
func iterable(v any) []any {
	if !pyx.Truthy(v) {
		return nil
	}
	switch x := v.(type) {
	case []any:
		return x
	case *jsonx.Obj:
		out := make([]any, 0, x.Len())
		for _, k := range x.Keys() {
			out = append(out, k)
		}
		return out
	case string:
		out := []any{}
		for _, c := range x {
			out = append(out, string(c))
		}
		return out
	}
	panic(&api.Internal{Type: "TypeError", Err: fmt.Errorf("object is not iterable")})
}

func ids(entries any) []string {
	out := []string{}
	for _, a := range iterable(entries) {
		o, ok := a.(*jsonx.Obj)
		if !ok {
			continue
		}
		id, ok := o.V("id").(string)
		if !ok {
			continue
		}
		if b, err := b64urlDecode(id); err == nil {
			out = append(out, b64url(b))
		}
	}
	return out
}

func flip(b []byte) []byte {
	c := append([]byte{}, b...)
	c[len(c)/2] ^= 0x01
	return c
}

func corruptParam(req *api.Req, allowed []string) string {
	c := pyx.Lower(req.TextOr("corrupt", ""))
	if c == "" {
		return ""
	}
	if !contains(allowed, c) {
		api.Fail(400, "'corrupt' must be one of: "+strings.Join(allowed, ", ")+".", "received", c, "allowed", strsAny(allowed))
	}
	return c
}

var tightASCII = jsonx.Style{ItemSep: ",", KeySep: ":", ASCII: true}

func clientData(kind string, challenge []byte, origin, corrupt string) []byte {
	t := kind
	if corrupt == "type" {
		if kind == "webauthn.create" {
			t = "webauthn.get"
		} else {
			t = "webauthn.create"
		}
	}
	if corrupt == "challenge" {
		challenge = flip(challenge)
	}
	return []byte(jsonx.Marshal(jsonx.O("type", t, "challenge", b64url(challenge), "origin", origin, "crossOrigin", false), tightASCII))
}

func authData(rp string, flags int, count int64, attested []byte, corrupt string) []byte {
	h := sha256.Sum256([]byte(rp))
	hb := h[:]
	if corrupt == "rpid" {
		hb = flip(hb)
	}
	if corrupt == "flags" {
		flags &^= flagUP | flagUV
	}
	c := uint32(count & 0xffffffff)
	out := append(append([]byte{}, hb...), byte(flags), byte(c>>24), byte(c>>16), byte(c>>8), byte(c))
	return append(out, attested...)
}

func flagsFor(uv, synced, attested bool) int {
	f := flagUP
	if uv {
		f |= flagUV
	}
	if synced {
		f |= flagBE | flagBS
	}
	if attested {
		f |= flagAT
	}
	return f
}

func fmtParam(req *api.Req) string {
	f := pyx.Lower(req.TextOr("format", "json"))
	if f != "json" && f != "credential" {
		api.Fail(400, "'format' must be json or credential.", "received", f, "allowed", []any{"json", "credential"})
	}
	return f
}

func randBytes(n int) []byte {
	b := make([]byte, n)
	rand.Read(b)
	return b
}

func utf8Valid(b []byte) bool { return utf8.Valid(b) }

// ------------------------------------------------------------------ storage

func live(it *ddb.Map, now int64) bool {
	ttl := env.Int(it, "ttl", 0)
	if ttl == 0 {
		ttl = now + 1
	}
	return ttl > now
}

func (s *service) items(key string) []*ddb.Map {
	var out []*ddb.Map
	now := s.e.NowS()
	in := ddb.QueryInput{Table: env.PasskeyTable, KeyCondition: "#k = :k",
		Expr: ddb.Expr{Names: map[string]string{"#k": "key"}, Values: map[string]*ddb.AV{":k": ddb.S(key)}}}
	for {
		page, err := s.e.DB.Query(in)
		env.Must(err)
		for _, it := range page.Items {
			if live(it, now) {
				out = append(out, it)
			}
		}
		if page.LastEvaluatedKey == nil {
			return out
		}
		in.ExclusiveStartKey = page.LastEvaluatedKey
	}
}

func (s *service) item(key, cred string) *ddb.Map {
	it, err := s.e.DB.GetItem(ddb.GetInput{Table: env.PasskeyTable, Key: ddb.NewMap("key", ddb.S(key), "cred", ddb.S(cred))})
	env.Must(err)
	if it != nil && live(it, s.e.NowS()) {
		return it
	}
	return nil
}

func keypair(it *ddb.Map) *KeyPair {
	data, err := base64.StdEncoding.DecodeString(env.Str(it, "priv", ""))
	if err != nil {
		panic(&api.Internal{Type: "Error", Err: err})
	}
	kp, err := FromPKCS8(data)
	if err != nil {
		panic(&api.Internal{Type: "ValueError", Err: err})
	}
	return kp
}

func attrAny(it *ddb.Map, name string) any {
	return env.Py(it.Get(name))
}

func truthyAttr(it *ddb.Map, name string) bool {
	a := it.Get(name)
	return a != nil && pyx.Truthy(env.Py(a))
}

func summary(it *ddb.Map) *jsonx.Obj {
	alg := env.Str(it, "alg", "")
	created := env.Int(it, "createdTime", 0)
	last := env.Int(it, "lastUsedTime", 0)
	if last == 0 {
		last = created
	}
	return jsonx.O("credentialId", env.Str(it, "cred", ""), "user", attrAny(it, "user"), "userId", attrAny(it, "userId"),
		"rpId", env.Str(it, "rpId", ""), "alg", alg, "coseAlg", algs[alg],
		"synced", truthyAttr(it, "synced"), "discoverable", truthyAttr(it, "discoverable"),
		"signCount", env.Int(it, "signCount", 0), "createdTime", created, "lastUsedTime", last)
}

func (s *service) store(key, cred string, kp *KeyPair, user, userID, rp string, synced, discoverable bool, count int64) int64 {
	now := s.e.NowS()
	_, err := s.e.DB.PutItem(ddb.PutInput{Table: env.PasskeyTable, Item: ddb.NewMap(
		"key", ddb.S(key), "cred", ddb.S(cred), "user", ddb.S(user), "userId", ddb.S(userID), "rpId", ddb.S(rp),
		"alg", ddb.S(kp.alg), "priv", ddb.S(base64.StdEncoding.EncodeToString(kp.PKCS8())),
		"signCount", ddb.Int(count), "synced", ddb.Bool(synced), "discoverable", ddb.Bool(discoverable),
		"createdTime", ddb.Int(now), "lastUsedTime", ddb.Int(now), "ttl", ddb.Int(now+s.retentionS()))})
	env.Must(err)
	return now
}

func (s *service) room(held []*ddb.Map, replacing string) {
	n := 0
	for _, it := range held {
		if env.Str(it, "cred", "") != replacing {
			n++
		}
	}
	if n >= s.maxPerKey() {
		api.Fail(409, fmt.Sprintf("This key already holds %d passkeys, the most one key may hold.", n),
			"limit", s.maxPerKey(), "hint", "Delete some with passkey/delete or passkey/clear, or use another key.")
	}
}

// ------------------------------------------------------------------ register

func pickAlg(req *api.Req, opts *jsonx.Obj, warnings *[]any) string {
	name := pyx.Lower(req.TextOr("alg", ""))
	var offered []any
	for _, p := range iterable(opts.V("pubKeyCredParams")) {
		if o, ok := p.(*jsonx.Obj); ok {
			offered = append(offered, o.V("alg"))
		}
	}
	if offered == nil {
		offered = []any{}
	}
	inOffered := func(n int) bool {
		for _, a := range offered {
			if pyx.NumEq(a, int64(n)) {
				return true
			}
		}
		return false
	}
	if name != "" {
		c, ok := algs[name]
		if !ok {
			api.Fail(400, "'alg' must be es256, eddsa or rs256.", "received", name, "allowed", []any{"eddsa", "es256", "rs256"})
		}
		if len(offered) > 0 && !inOffered(c) {
			*warnings = append(*warnings, fmt.Sprintf("alg %s (%d) is not in the options' pubKeyCredParams %s: the application should refuse this credential.",
				name, c, pyx.ReprValue(offered)))
		}
		return name
	}
	for _, a := range offered {
		for _, c := range []int{-7, -8, -257} {
			if pyx.NumEq(a, int64(c)) {
				if _, isBool := a.(bool); !isBool {
					return algByCose[c]
				}
			}
		}
	}
	if len(offered) > 0 {
		api.Fail(400, "None of the algorithms the options offer can be used.", "offered", offered,
			"hint", "Supported: -7 (ES256), -8 (EdDSA), -257 (RS256).")
	}
	return "es256"
}

func objOrEmpty(v any) *jsonx.Obj {
	if o, ok := v.(*jsonx.Obj); ok {
		return o
	}
	return jsonx.O()
}

func textAny(req *api.Req, name string) any {
	if v, ok := req.Text(name); ok {
		return v
	}
	return nil
}

func (s *service) register(req *api.Req) *api.Response {
	key := req.Key("key")
	opts := options(req, "creation")
	warnings := []any{}
	corrupt := corruptParam(req, corruptRegister)
	rp := objOrEmpty(opts.V("rp"))
	ouser := objOrEmpty(opts.V("user"))

	rpID := s.checkRpID(pyx.Or(textAny(req, "rpid"), rp.V("id"), originHost(req)))
	orig := origin(req, rpID)

	ch := pyx.Or(textAny(req, "challenge"), opts.V("challenge"))
	if !pyx.Truthy(ch) {
		api.Fail(400, "Missing the challenge: pass the application's creation options (options64= or a POST body) or 'challenge'.")
	}
	challenge := bytesParam(ch, "challenge")

	u := pyx.Or(textAny(req, "user"), ouser.V("name"))
	user, isStr := u.(string)
	if !pyx.Truthy(u) || !isStr {
		api.Fail(400, "Missing 'user': pass it, or options whose user.name is set.")
	}
	uid := pyx.Or(textAny(req, "userid"), ouser.V("id"))
	var userID string
	if pyx.Truthy(uid) {
		userID = b64url(bytesParam(uid, "userid"))
	} else {
		userID = b64url(randBytes(16))
	}

	alg := pickAlg(req, opts, &warnings)
	uv := req.Boolean("uv", true)
	synced := req.Boolean("synced", true)
	discoverable := req.Boolean("discoverable", true)
	format := fmtParam(req)

	held := s.items(key)
	excluded := map[string]bool{}
	for _, id := range ids(opts.V("excludeCredentials")) {
		excluded[id] = true
	}
	for _, it := range held {
		if c := env.Str(it, "cred", ""); excluded[c] && env.Str(it, "rpId", "") == rpID {
			api.Fail(409, "This key already holds a passkey the options exclude, so an authenticator would refuse to make another (InvalidStateError).",
				"credentialId", c, "excluded", true, "hint", "Use another key, or passkey/delete the existing one first.")
		}
	}
	if corrupt == "" {
		s.room(held, "\x00")
	}

	kp := Generate(alg)
	credRaw := randBytes(16)
	credID := b64url(credRaw)
	attested := append(make([]byte, 16), byte(len(credRaw)>>8), byte(len(credRaw)))
	attested = append(append(attested, credRaw...), kp.cose()...)
	auth := authData(rpID, flagsFor(uv, synced, true), 0, attested, corrupt)
	cdj := clientData("webauthn.create", challenge, orig, corrupt)
	att := cbor(cborMap{{"fmt", "none"}, {"attStmt", cborMap{}}, {"authData", auth}})

	ext := jsonx.O()
	if eo, ok := opts.V("extensions").(*jsonx.Obj); ok && pyx.Truthy(eo.V("credProps")) {
		ext.Set("credProps", jsonx.O("rk", discoverable))
	}
	credential := jsonx.O("id", credID, "rawId", credID, "type", "public-key",
		"authenticatorAttachment", "platform",
		"response", jsonx.O("clientDataJSON", b64url(cdj), "attestationObject", b64url(att),
			"authenticatorData", b64url(auth), "transports", []any{"hybrid", "internal"},
			"publicKeyAlgorithm", kp.coseAlg(), "publicKey", b64url(kp.SPKI())),
		"clientExtensionResults", ext)

	now, saved := s.e.NowS(), false
	if corrupt == "" {
		now = s.store(key, credID, kp, user, userID, rpID, synced, discoverable, 0)
		saved = true
	} else {
		warnings = append(warnings, fmt.Sprintf("corrupt=%s: the application should reject this credential; it was not kept.", corrupt))
	}
	if format == "credential" {
		return api.RespondPy(200, credential)
	}
	return api.RespondPy(200, jsonx.O("key", key, "user", user, "userId", userID, "credentialId", credID,
		"rpId", rpID, "origin", orig, "alg", alg, "coseAlg", kp.coseAlg(),
		"uv", uv, "synced", synced, "discoverable", discoverable, "signCount", 0,
		"saved", saved, "createdTime", now, "corrupt", nullable(corrupt), "warnings", warnings,
		"credential", credential))
}

func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// ------------------------------------------------------------------ sign

func (s *service) choose(req *api.Req, key string, opts *jsonx.Obj, rpHint string) (*ddb.Map, []any) {
	warnings := []any{}
	cred, hasCred := req.Text("credentialid")
	user, hasUser := req.Text("user")
	allowed := ids(opts.V("allowCredentials"))
	if hasCred {
		cred = b64url(bytesParam(cred, "credentialid"))
		it := s.item(key, cred)
		if it == nil {
			api.Fail(404, "No passkey with this credentialId under this key.", "key", key, "credentialId", cred,
				"hint", "passkey/list shows the credentials the key holds.")
		}
		if len(allowed) > 0 && !contains(allowed, cred) {
			warnings = append(warnings, "credentialid is not in the options' allowCredentials: a real authenticator would not offer it, and the application should refuse it.")
		}
		return it, warnings
	}
	held := s.items(key)
	if rpHint != "" {
		var f []*ddb.Map
		for _, it := range held {
			if env.Str(it, "rpId", "") == rpHint {
				f = append(f, it)
			}
		}
		held = f
	}
	var cands []*ddb.Map
	for _, it := range held {
		if len(allowed) > 0 {
			if contains(allowed, env.Str(it, "cred", "")) {
				cands = append(cands, it)
			}
		} else if truthyAttr(it, "discoverable") {
			cands = append(cands, it)
		}
	}
	if hasUser {
		var f []*ddb.Map
		for _, it := range cands {
			if a := it.Get("user"); a != nil && a.K == ddb.KS && a.S == user {
				f = append(f, it)
			}
		}
		cands = f
	}
	if len(cands) == 0 {
		var u any
		if hasUser {
			u = user
		}
		api.Fail(404, "No passkey under this key fits this sign-in.", "key", key, "rpId", nullable(rpHint), "user", u,
			"allowCredentials", len(allowed),
			"hint", "Register one first with passkey/register (or import one with passkey/set); passkey/list shows what the key holds.")
	}
	if len(cands) > 1 {
		var list []any
		for i, it := range cands {
			if i >= 20 {
				break
			}
			list = append(list, jsonx.O("credentialId", env.Str(it, "cred", ""), "user", attrAny(it, "user"), "rpId", env.Str(it, "rpId", "")))
		}
		api.Fail(409, fmt.Sprintf("%d passkeys under this key fit this sign-in: say which.", len(cands)),
			"key", key, "candidates", list, "hint", "Add 'user' or 'credentialid'.")
	}
	return cands[0], warnings
}

func (s *service) count(key string, it *ddb.Map, counter *int64, synced bool, now int64) int64 {
	k := ddb.NewMap("key", ddb.S(key), "cred", it.Get("cred"))
	names := map[string]string{"#t": "ttl"}
	if counter == nil && !synced {
		r, err := s.e.DB.UpdateItem(ddb.UpdateInput{Table: env.PasskeyTable, Key: k,
			Update: "SET lastUsedTime = :n, #t = :e ADD signCount :one",
			Expr: ddb.Expr{Names: names, Values: map[string]*ddb.AV{":n": ddb.Int(now), ":e": ddb.Int(now + s.retentionS()),
				":one": ddb.Int(1)}},
			ReturnValues: "UPDATED_NEW"})
		env.Must(err)
		return env.Int(r, "signCount", 0)
	}
	_, err := s.e.DB.UpdateItem(ddb.UpdateInput{Table: env.PasskeyTable, Key: k,
		Update: "SET lastUsedTime = :n, #t = :e",
		Expr:   ddb.Expr{Names: names, Values: map[string]*ddb.AV{":n": ddb.Int(now), ":e": ddb.Int(now + s.retentionS())}}})
	env.Must(err)
	if counter == nil {
		return 0
	}
	_, err = s.e.DB.UpdateItem(ddb.UpdateInput{Table: env.PasskeyTable, Key: k,
		Update: "SET signCount = :c", Condition: "signCount < :c",
		Expr: ddb.Expr{Values: map[string]*ddb.AV{":c": ddb.Int(*counter)}}})
	if err != nil && !ddb.IsConditionFailed(err) {
		env.Must(err)
	}
	return *counter
}

func (s *service) sign(req *api.Req) *api.Response {
	key := req.Key("key")
	opts := options(req, "request")
	corrupt := corruptParam(req, corruptSign)
	hintV := pyx.Or(textAny(req, "rpid"), opts.V("rpId"), originHost(req), "")
	rpHint := ""
	if hs, ok := hintV.(string); ok {
		rpHint = pyx.Lower(pyx.Strip(hs))
	}
	if rpHint != "" {
		s.checkRpID(rpHint)
	}
	ch := pyx.Or(textAny(req, "challenge"), opts.V("challenge"))
	if !pyx.Truthy(ch) {
		api.Fail(400, "Missing the challenge: pass the application's request options (options64= or a POST body) or 'challenge'.")
	}
	challenge := bytesParam(ch, "challenge")
	var counter *int64
	if c, ok := req.Integer("counter", api.IntOpts{Lo: api.I64(0), Hi: api.I64(0xffffffff), NoClamp: true}); ok {
		counter = &c
	}
	uv := req.Boolean("uv", true)
	format := fmtParam(req)

	it, warnings := s.choose(req, key, opts, rpHint)
	itRp := env.Str(it, "rpId", "")
	hint := rpHint
	if hint == "" {
		hint = itRp
	}
	rpID := s.checkRpID(hint)
	if rpID != itRp {
		warnings = append(warnings, fmt.Sprintf("This passkey belongs to rpId '%s', not '%s': a real authenticator would not offer it.", itRp, rpID))
	}
	orig := origin(req, rpID)
	synced := truthyAttr(it, "synced")
	now := s.e.NowS()
	cnt := s.count(key, it, counter, synced, now)

	kp := keypair(it)
	auth := authData(rpID, flagsFor(uv, synced, false), cnt, nil, corrupt)
	cdj := clientData("webauthn.get", challenge, orig, corrupt)
	h := sha256.Sum256(cdj)
	sig := kp.Sign(append(append([]byte{}, auth...), h[:]...))
	if corrupt == "signature" {
		sig = flip(sig)
	}
	cred := env.Str(it, "cred", "")
	credential := jsonx.O("id", cred, "rawId", cred, "type", "public-key",
		"authenticatorAttachment", "platform",
		"response", jsonx.O("clientDataJSON", b64url(cdj), "authenticatorData", b64url(auth),
			"signature", b64url(sig), "userHandle", attrAny(it, "userId")),
		"clientExtensionResults", jsonx.O())
	if format == "credential" {
		return api.RespondPy(200, credential)
	}
	if corrupt != "" {
		warnings = append(warnings, fmt.Sprintf("corrupt=%s: the application should reject this sign-in.", corrupt))
	}
	alg := env.Str(it, "alg", "")
	return api.RespondPy(200, jsonx.O("key", key, "user", attrAny(it, "user"), "userId", attrAny(it, "userId"),
		"credentialId", cred, "rpId", rpID, "origin", orig, "alg", alg,
		"coseAlg", algs[alg], "uv", uv, "synced", synced, "signCount", cnt,
		"lastUsedTime", now, "corrupt", nullable(corrupt), "warnings", warnings,
		"credential", credential))
}

// ------------------------------------------------------------------ list / get / set / delete / clear

func (s *service) list(req *api.Req) *api.Response {
	key := req.Key("key")
	user, hasUser := req.Text("user")
	rp := pyx.Lower(req.TextOr("rpid", ""))
	items := s.items(key)
	var out []*ddb.Map
	for _, it := range items {
		if hasUser {
			if a := it.Get("user"); a == nil || a.K != ddb.KS || a.S != user {
				continue
			}
		}
		if rp != "" && env.Str(it, "rpId", "") != rp {
			continue
		}
		out = append(out, it)
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := env.Int(out[i], "createdTime", 0), env.Int(out[j], "createdTime", 0)
		if a != b {
			return a < b
		}
		return env.Str(out[i], "cred", "") < env.Str(out[j], "cred", "")
	})
	creds := make([]any, len(out))
	for i, it := range out {
		creds[i] = summary(it)
	}
	return api.RespondPy(200, jsonx.O("key", key, "count", len(out), "credentials", creds))
}

func std(v any) any {
	s, ok := v.(string)
	if !ok || s == "" {
		return nil
	}
	b, err := b64urlDecode(s)
	if err != nil {
		panic(&api.Internal{Type: "Error", Err: err})
	}
	return base64.StdEncoding.EncodeToString(b)
}

func (s *service) get(req *api.Req) *api.Response {
	key := req.Key("key")
	cred := b64url(bytesParam(req.Required("credentialid"), "credentialid"))
	it := s.item(key, cred)
	if it == nil {
		api.Fail(404, "No passkey with this credentialId under this key.", "key", key, "credentialId", cred,
			"hint", "passkey/list shows the credentials the key holds.")
	}
	kp := keypair(it)
	pk8 := base64.StdEncoding.EncodeToString(kp.PKCS8())
	out := jsonx.O("key", key)
	out.Update(summary(it))
	out.Set("publicKeyJwk", kp.jwk())
	out.Set("publicKeyPem", kp.pem())
	out.Set("publicKeyCose", b64url(kp.cose()))
	out.Set("privateKey", pk8)
	out.Set("privateKeyPem", pemBlock("PRIVATE KEY", kp.PKCS8()))
	out.Set("cdp", jsonx.O("credentialId", std(env.Str(it, "cred", "")),
		"isResidentCredential", truthyAttr(it, "discoverable"),
		"rpId", env.Str(it, "rpId", ""), "privateKey", pk8, "userHandle", std(attrAny(it, "userId")),
		"signCount", env.Int(it, "signCount", 0),
		"backupEligibility", truthyAttr(it, "synced"), "backupState", truthyAttr(it, "synced")))
	return api.RespondPy(200, out)
}

// bytesSplitLines is bytes.splitlines().
func bytesSplitLines(b []byte) [][]byte {
	var out [][]byte
	start := 0
	for i := 0; i < len(b); i++ {
		switch b[i] {
		case '\n':
			out = append(out, b[start:i])
			start = i + 1
		case '\r':
			out = append(out, b[start:i])
			if i+1 < len(b) && b[i+1] == '\n' {
				i++
			}
			start = i + 1
		}
	}
	if start < len(b) {
		out = append(out, b[start:])
	}
	return out
}

func (s *service) set(req *api.Req) *api.Response {
	key := req.Key("key")
	user := req.Required("user")
	cred := b64url(bytesParam(req.Required("credentialid"), "credentialid"))
	rp := s.checkRpID(req.Required("rpid"))
	raw, _ := req.Get("privatekey64")
	if raw == "" {
		api.Fail(400, "Missing required query parameter 'privatekey64' (a PKCS#8 private key in base64; base64 of PEM text also works).")
	}
	data := api.B64Decode(raw)
	if bytes.HasPrefix(bytes.TrimLeft(data, " \t\n\r\v\f"), []byte("-----BEGIN")) {
		var body []byte
		for _, ln := range bytesSplitLines(bytes.Trim(data, " \t\n\r\v\f")) {
			if !bytes.HasPrefix(ln, []byte("-----")) {
				body = append(body, ln...)
			}
		}
		d, err := api.PyA2B(string(body))
		if err != nil {
			api.Fail(400, "'privatekey64' holds PEM text whose body is not base64.")
		}
		data = d
	}
	kp, err := FromPKCS8(data)
	if err != nil {
		api.Fail(400, "'privatekey64' is not a usable PKCS#8 private key.", "detail", err.Error())
	}
	var userID string
	if uid, ok := req.Text("userid"); ok {
		userID = b64url(bytesParam(uid, "userid"))
	} else {
		userID = b64url(randBytes(16))
	}
	count, _ := req.Integer("counter", api.IntOpts{Default: 0, Lo: api.I64(0), Hi: api.I64(0xffffffff), NoClamp: true})
	synced := req.Boolean("synced", true)
	discoverable := req.Boolean("discoverable", true)
	s.room(s.items(key), cred)
	now := s.store(key, cred, kp, user, userID, rp, synced, discoverable, count)
	return api.RespondPy(200, jsonx.O("key", key, "user", user, "userId", userID, "credentialId", cred,
		"rpId", rp, "alg", kp.alg, "coseAlg", kp.coseAlg(),
		"synced", synced, "discoverable", discoverable, "signCount", count,
		"saved", true, "createdTime", now))
}

func (s *service) delete(req *api.Req) *api.Response {
	key := req.Key("key")
	cred := b64url(bytesParam(req.Required("credentialid"), "credentialid"))
	old, err := s.e.DB.DeleteItem(ddb.DeleteInput{Table: env.PasskeyTable, Key: ddb.NewMap("key", ddb.S(key), "cred", ddb.S(cred)), ReturnValues: "ALL_OLD"})
	env.Must(err)
	return api.RespondPy(200, jsonx.O("key", key, "credentialId", cred, "deleted", old != nil && old.Len() > 0))
}

func (s *service) clear(req *api.Req) *api.Response {
	key := req.Key("key")
	deleted := 0
	in := ddb.QueryInput{Table: env.PasskeyTable, KeyCondition: "#k = :k", Projection: "#k, cred",
		Expr: ddb.Expr{Names: map[string]string{"#k": "key"}, Values: map[string]*ddb.AV{":k": ddb.S(key)}}}
	var dels []ddb.WriteRequest
	for {
		page, err := s.e.DB.Query(in)
		env.Must(err)
		for _, it := range page.Items {
			dels = append(dels, ddb.WriteRequest{Delete: ddb.NewMap("key", it.Get("key"), "cred", it.Get("cred"))})
			deleted++
		}
		if page.LastEvaluatedKey == nil {
			break
		}
		in.ExclusiveStartKey = page.LastEvaluatedKey
	}
	for len(dels) > 0 {
		n := min(25, len(dels))
		env.Must(s.e.DB.BatchWriteItem(env.PasskeyTable, dels[:n]))
		dels = dels[n:]
	}
	return api.RespondPy(200, jsonx.O("key", key, "deleted", deleted))
}

// New is the passkey service.
func New(e *env.Env) *api.Service {
	s := &service{e}
	return &api.Service{Name: "passkey", Flavor: api.Python,
		Routes: map[string]api.Handler{"register": s.register, "sign": s.sign, "list": s.list, "get": s.get,
			"set": s.set, "delete": s.delete, "clear": s.clear},
		Index: func() *jsonx.Obj {
			return jsonx.O("description", "A software authenticator: register passkeys and sign in with them from scripts, for the relying parties on this deployment's allow-list.",
				"rpIds", strsAny(s.allowed()))
		}}
}

var _ = errors.New
