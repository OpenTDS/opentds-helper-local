// Package health ports src/health.py: health/get and the end-to-end health/check.
//
// Locally the probes go through the same router as any caller (in process, not
// over the network), so routing and every service are exercised. The probes for
// the services this build leaves out (mail, sms, voice) are not run.
package health

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"helperapi/internal/api"
	"helperapi/internal/ddb"
	"helperapi/internal/env"
	"helperapi/internal/jsonx"
	"helperapi/internal/passkey"
)

const (
	cacheSeconds = 60
	freshFloorS  = 30
	deadlineS    = 20
	leaseS       = 26
	resultTTLS   = 7 * 86400
)

// Services is SERVICES, less the services this build leaves out (mail, sms,
// voice and trace), so health/get lists only what this executable answers.
var Services = []any{"lists", "names", "lock", "webhook", "totp", "passkey", "jwt", "idp", "qr", "perf",
	"recon", "health"}

var core = []string{"lists", "lock", "webhook"}

// Standalone marks this executable: no tracing, so no trace links.
const Standalone = true

// Resp is one probe response.
type Resp struct {
	Status  int
	Headers map[string]string // lower-case names
	Body    []byte
}

// Caller sends one request to this API (in process).
type Caller func(method, url string, body []byte, headers map[string]string) Resp

type fail struct {
	msg, hint, status string
	detail            *jsonx.Obj
}

func (f *fail) Error() string { return f.msg }

func newFail(msg string, kv ...any) *fail {
	return &fail{msg: msg, status: "fail", detail: jsonx.O(kv...)}
}

type timeout struct{ path string }

func (t *timeout) Error() string { return t.path }

type ctx struct {
	call            Caller
	base, ns, runID string
	deadline        time.Time
	builds          map[string]bool
	calls           int
	mu              sync.Mutex
}

func (c *ctx) left() float64 { return time.Until(c.deadline).Seconds() }

type param struct{ k, v string }

func (c *ctx) req(path string, params []param, method string, body []byte, headers map[string]string, expect int) Resp {
	if c.left() <= 0.5 {
		panic(&timeout{"deadline reached before " + path})
	}
	u := c.base + "/" + path
	if len(params) > 0 {
		q := make([]string, len(params))
		for i, p := range params {
			q[i] = url.QueryEscape(p.k) + "=" + url.QueryEscape(p.v)
		}
		u += "?" + strings.Join(q, "&")
	}
	r := c.call(method, u, body, headers)
	c.mu.Lock()
	c.calls++
	if b := r.Headers["x-build"]; b != "" {
		c.builds[b] = true
	}
	c.mu.Unlock()
	if expect != 0 && r.Status != expect {
		var detail map[string]any
		json.Unmarshal(r.Body, &detail)
		var e any
		if detail != nil {
			e = detail["error"]
		}
		panic(&fail{msg: fmt.Sprintf("%s returned HTTP %d (expected %d)", path, r.Status, expect), status: "fail",
			detail: jsonx.O("error", e, "gatewayError", nil)})
	}
	return r
}

func (c *ctx) get(path string, params ...param) map[string]any {
	return asJSON(c.req(path, params, "GET", nil, nil, 200))
}

func asJSON(r Resp) map[string]any {
	var out any
	d := json.NewDecoder(bytes.NewReader(r.Body))
	d.UseNumber()
	if err := d.Decode(&out); err != nil {
		b := r.Body
		if len(b) > 200 {
			b = b[:200]
		}
		panic(newFail(fmt.Sprintf("HTTP %d with a body that is not JSON", r.Status), "body", strings.ToValidUTF8(string(b), "�")))
	}
	m, _ := out.(map[string]any)
	if m == nil {
		m = map[string]any{}
	}
	return m
}

func expect(cond bool, msg string, kv ...any) {
	if !cond {
		panic(newFail(msg, kv...))
	}
}

func p(k, v string) param { return param{k, v} }

func str(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case json.Number:
		return x.String()
	case nil:
		return "None"
	}
	return fmt.Sprint(v)
}

func num(v any) float64 {
	if n, ok := v.(json.Number); ok {
		f, _ := n.Float64()
		return f
	}
	return 0
}

func obj(v any) map[string]any {
	if m, ok := v.(map[string]any); ok {
		return m
	}
	return map[string]any{}
}

// ------------------------------------------------------------------ probes

func probeLists(c *ctx) *jsonx.Obj {
	k := c.ns + ".lists"
	c.get("lists/clear", p("key", k))
	for _, n := range []string{"1", "2"} {
		c.get("lists/push", p("key", k), p("n", n), p("run", c.runID))
	}
	for _, n := range []string{"1", "2"} {
		b := c.get("lists/pop", p("key", k))
		rec := obj(b["record"])
		expect(b["exhausted"] != true && str(rec["n"]) == n && rec["run"] == c.runID,
			"lists/pop returned the wrong record", "expected", n, "received", rec)
	}
	b := c.get("lists/pop", p("key", k))
	expect(b["exhausted"] == true, "lists/pop of an empty list did not report exhausted")
	c.get("lists/clear", p("key", k))
	c.get("lists/vars/set", p("key", k), p("name", "probe"), p("value", c.runID))
	b = c.get("lists/vars/get", p("key", k), p("name", "probe"))
	expect(b["value"] == c.runID, "lists/vars/get returned the wrong value", "received", b["value"])
	added := c.get("lists/counters/add", p("key", k), p("name", "probe"))
	b = c.get("lists/counters/get", p("key", k), p("name", "probe"))
	expect(str(b["value"]) == str(added["value"]), "lists/counters/get disagrees with counters/add",
		"added", added["value"], "received", b["value"])
	return jsonx.O("checked", "push, pop, exhausted pop, clear, vars, counters")
}

func probeLock(c *ctx) *jsonx.Obj {
	k := c.ns + ".lock"
	a := c.get("lock/acquire", p("key", k), p("wait", "0"))
	expect(a["locked"] == true && a["ref"] != nil && a["ref"] != "", "lock/acquire on a free key did not lock")
	var r map[string]any
	func() {
		defer func() { r = c.get("lock/release", p("ref", str(a["ref"]))) }()
		b := c.get("lock/acquire", p("key", k), p("wait", "0"))
		expect(b["locked"] == false, "a second lock/acquire took a held lock")
	}()
	expect(r["released"] == true, "lock/release did not release", "reason", r["reason"])
	return jsonx.O("checked", "acquire, contention, release")
}

func probeNames(c *ctx) *jsonx.Obj {
	b := c.get("names/get", p("region", "AU"), p("seed", "health-check"))
	ok := b["femaleFullName"] == "Grace Debbie Gallo" && b["maleFullName"] == "Clive Neville Gallo"
	expect(ok, "names/get with a fixed seed returned a different persona",
		"expected", jsonx.O("femaleFullName", "Grace Debbie Gallo", "maleFullName", "Clive Neville Gallo"),
		"received", jsonx.O("femaleFullName", b["femaleFullName"], "maleFullName", b["maleFullName"]))
	return jsonx.O("checked", "seeded persona matches the known answer")
}

const qrSHA = "c7f11a94fa5c390539e0bb2fbea90e7c7a937f9dec598f34a516470e78c04a6f"

func probeQR(c *ctx) *jsonx.Obj {
	r := c.req("qr/get", []param{p("text", "HEALTH CHECK"), p("format", "svg")}, "GET", nil, nil, 200)
	h := sha256.Sum256(r.Body)
	got := hex.EncodeToString(h[:])
	expect(got == qrSHA, "qr/get returned a different SVG for a fixed text", "expected", qrSHA, "received", got)
	return jsonx.O("checked", "SVG matches the known answer")
}

func probeTOTP(c *ctx) *jsonx.Obj {
	for _, v := range []struct{ t, code string }{{"59", "94287082"}, {"1111111109", "07081804"}, {"20000000000", "65353130"}} {
		b := c.get("totp/get", p("secret", "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ"), p("digits", "8"), p("time", v.t))
		t, _ := strconv.ParseInt(v.t, 10, 64)
		expect(b["code"] == v.code, "totp/get disagrees with the RFC 6238 test vector",
			"time", t, "expected", v.code, "received", b["code"])
	}
	return jsonx.O("checked", "RFC 6238 test vectors")
}

func b64url(b []byte) string { return strings.TrimRight(base64URL(b), "=") }

func probePasskey(c *ctx) *jsonx.Obj {
	k := c.ns + ".passkey"
	c.get("passkey/clear", p("key", k))
	reg := c.get("passkey/register", p("key", k), p("user", "probe"), p("rpid", "localhost"), p("alg", "es256"),
		p("synced", "false"), p("challenge", b64url(randBytes(16))))
	pubS, _ := obj(obj(reg["credential"])["response"])["publicKey"].(string)
	pub, _ := unb64url(pubS)
	expect(reg["saved"] == true && len(pub) > 0, "passkey/register did not keep a credential", "received", reg["credentialId"])
	challenge := randBytes(16)
	b := c.get("passkey/sign", p("key", k), p("rpid", "localhost"), p("challenge", b64url(challenge)))
	r := obj(obj(b["credential"])["response"])
	dec := func(name string) []byte {
		s, ok := r[name].(string)
		if !ok {
			panic(newFail("passkey/sign returned a malformed credential", "error", "'"+name+"'"))
		}
		d, err := unb64url(s)
		if err != nil {
			panic(newFail("passkey/sign returned a malformed credential", "error", err.Error()))
		}
		return d
	}
	auth, cdj, sig := dec("authenticatorData"), dec("clientDataJSON"), dec("signature")
	var client map[string]any
	if err := json.Unmarshal(cdj, &client); err != nil {
		panic(newFail("passkey/sign returned a malformed credential", "error", err.Error()))
	}
	rpHash := sha256.Sum256([]byte("localhost"))
	expect(len(auth) >= 37 && bytes.Equal(auth[:32], rpHash[:]), "passkey/sign signed for the wrong rpId")
	expect(client["challenge"] == b64url(challenge) && client["type"] == "webauthn.get",
		"passkey/sign put the wrong challenge or type in clientDataJSON", "received", client)
	cnt := int64(auth[33])<<24 | int64(auth[34])<<16 | int64(auth[35])<<8 | int64(auth[36])
	expect(cnt == 1 && num(b["signCount"]) == 1, "passkey/sign did not advance the counter", "received", b["signCount"])
	h := sha256.Sum256(cdj)
	expect(passkey.ES256Verify(pub, sig, append(append([]byte{}, auth...), h[:]...)),
		"the passkey/sign signature does not verify against the registered public key")
	c.get("passkey/clear", p("key", k))
	return jsonx.O("checked", "register, sign, signature verified (ES256), counter, clear")
}

func split3(token any, what string) (head, claims string, sig []byte, header, payload map[string]any) {
	t, _ := token.(string)
	parts := strings.Split(t, ".")
	bad := func(err string) { panic(newFail(what+" is malformed", "error", err)) }
	if len(parts) != 3 {
		bad(fmt.Sprintf("not enough values to unpack (expected 3, got %d)", len(parts)))
	}
	dec := func(s string) []byte {
		d, err := unb64url(s)
		if err != nil {
			bad(err.Error())
		}
		return d
	}
	h, c := dec(parts[0]), dec(parts[1])
	if json.Unmarshal(h, &header) != nil || json.Unmarshal(c, &payload) != nil {
		bad("Expecting value")
	}
	return parts[0], parts[1], dec(parts[2]), header, payload
}

func firstKey(b map[string]any) map[string]any {
	if ks, ok := b["keys"].([]any); ok && len(ks) > 0 {
		return obj(ks[0])
	}
	return map[string]any{}
}

func probeJWT(c *ctx) *jsonx.Obj {
	k := c.get("jwt/keys/create", p("alg", "ES256"), p("kid", "health-check"))
	expect(str(k["ref"]) != "None" && k["ref"] != "" && k["id"] != nil && k["id"] != "", "jwt/keys/create did not return a key")
	ref, id := str(k["ref"]), str(k["id"])
	defer c.req("jwt/keys/delete", []param{p("ref", ref)}, "GET", nil, nil, 0)
	body := []byte(`{"sub": "` + c.runID + `", "aud": "health"}`)
	s := asJSON(c.req("jwt/sign", []param{p("ref", ref), p("life", "60")}, "POST", body, map[string]string{"Content-Type": "application/json"}, 200))
	doc := c.get("jwt/" + id + "/.well-known/openid-configuration")
	expect(doc["issuer"] == k["issuer"] && doc["jwks_uri"] == k["jwksUrl"], "the discovery document does not match the key", "received", doc["issuer"])
	jwk := firstKey(c.get("jwt/" + id + "/jwks.json"))
	head, claims, sig, header, payload := split3(s["token"], "jwt/sign or the JWKS")
	xs, _ := jwk["x"].(string)
	ys, _ := jwk["y"].(string)
	x, errX := unb64url(xs)
	y, errY := unb64url(ys)
	if xs == "" || ys == "" || errX != nil || errY != nil {
		panic(newFail("jwt/sign or the JWKS is malformed", "error", "'x'"))
	}
	expect(header["alg"] == "ES256" && header["kid"] == jwk["kid"] && jwk["kid"] == "health-check",
		"the token does not name the key in the JWKS", "received", header)
	expect(payload["sub"] == c.runID && payload["iss"] == k["issuer"], "jwt/sign changed the claims", "received", payload)
	expect(es256Raw(x, y, sig, []byte(head+"."+claims)),
		"the token signature does not verify against the published JWKS")
	return jsonx.O("checked", "key made, token signed, verified from the JWKS (ES256), key deleted")
}

func probeIDP(c *ctx) *jsonx.Obj {
	pr := c.get("idp/create", p("life", "60"))
	expect(pr["ref"] != nil && pr["ref"] != "" && pr["id"] != nil && pr["id"] != "", "idp/create did not return a provider")
	ref, id := str(pr["ref"]), str(pr["id"])
	defer c.req("idp/delete", []param{p("ref", ref)}, "GET", nil, nil, 0)
	u := c.get("idp/users/save", p("ref", ref), p("user", "health"), p("password", c.runID))
	k := c.get("idp/clients/save", p("ref", ref), p("client", "health"), p("redirect", "https://localhost/"))
	enc := "grant_type=password&client_id=health&client_secret=" + url.QueryEscape(str(k["secret"])) +
		"&username=health&password=" + url.QueryEscape(c.runID) + "&scope=openid"
	t := asJSON(c.req("idp/"+id+"/token", nil, "POST", []byte(enc), map[string]string{"Content-Type": "application/x-www-form-urlencoded"}, 200))
	jwk := firstKey(c.get("idp/" + id + "/jwks.json"))
	head, claims, sig, header, payload := split3(t["id_token"], "the ID token or the JWKS")
	ns, _ := jwk["n"].(string)
	es, _ := jwk["e"].(string)
	n, errN := unb64url(ns)
	e, errE := unb64url(es)
	if ns == "" || es == "" || errN != nil || errE != nil {
		panic(newFail("the ID token or the JWKS is malformed", "error", "'n'"))
	}
	expect(header["alg"] == "RS256" && header["kid"] == jwk["kid"], "the ID token does not name the key in the JWKS", "received", header)
	expect(payload["iss"] == pr["issuer"] && payload["sub"] == u["sub"] && payload["aud"] == "health",
		"the ID token has the wrong issuer, user or client", "received", payload)
	expect(rs256Verify(n, e, sig, []byte(head+"."+claims)), "the ID token signature does not verify against the published JWKS")
	who := asJSON(c.req("idp/"+id+"/userinfo", nil, "GET", nil, map[string]string{"Authorization": "Bearer " + str(t["access_token"])}, 200))
	expect(who["sub"] == u["sub"], "userinfo returned another user", "received", who)
	return jsonx.O("checked", "provider made, user signed in, ID token verified from the JWKS (RS256), userinfo, provider deleted")
}

func es256Raw(x, y, sig, data []byte) bool {
	pub := &ecdsa.PublicKey{Curve: elliptic.P256(), X: new(big.Int).SetBytes(x), Y: new(big.Int).SetBytes(y)}
	if len(sig) != 64 || !pub.Curve.IsOnCurve(pub.X, pub.Y) {
		return false
	}
	h := sha256.Sum256(data)
	return ecdsa.Verify(pub, h[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:]))
}

func rs256Verify(n, e, sig, data []byte) bool {
	pub := &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: int(new(big.Int).SetBytes(e).Int64())}
	h := sha256.Sum256(data)
	return rsa.VerifyPKCS1v15(pub, crypto.SHA256, h[:], sig) == nil
}

func probeWebhook(c *ctx) *jsonx.Obj {
	k := c.ns + ".webhook"
	c.get("webhook/clear", p("key", k))
	payload := []byte(`{"run": "` + c.runID + `"}`)
	b := asJSON(c.req("webhook/receive", []param{p("key", k)}, "POST", payload, map[string]string{"Content-Type": "application/json"}, 200))
	expect(b["received"] == true, "webhook/receive did not store the event")
	b = c.get("webhook/list", p("key", k))
	evs, _ := b["events"].([]any)
	ev := map[string]any{}
	if len(evs) > 0 {
		ev = obj(evs[0])
	}
	expect(num(b["count"]) >= 1 && obj(ev["json"])["run"] == c.runID, "webhook/list did not return the event", "received", ev["body"])
	c.get("webhook/clear", p("key", k))
	return jsonx.O("checked", "receive (POST), list, clear")
}

func probePerf(c *ctx) *jsonx.Obj {
	k := c.ns + ".perf"
	c.get("perf/clear", p("key", k))
	c.get("perf/add", p("key", k), p("value", "1,2,3,4,5,6,7,8,9,10"))
	b := c.get("perf/stats", p("key", k))
	ok := num(b["count"]) == 10 && num(b["min"]) == 1 && num(b["max"]) == 10 && num(b["sum"]) == 55
	expect(ok, "perf/stats of 1..10 is wrong", "expected", jsonx.O("count", 10, "min", 1, "max", 10, "sum", 55),
		"received", jsonx.O("count", b["count"], "min", b["min"], "max", b["max"], "sum", b["sum"]))
	c.get("perf/clear", p("key", k))
	return jsonx.O("checked", "add, stats, clear")
}

func probeRecon(c *ctx) *jsonx.Obj {
	k := c.ns + ".recon"
	c.get("recon/clear", p("key", k))
	expected := "111110001\n222220001\n111110002\n222220002\n333330002\n111110003"
	confirmed := "xxxxx0001\nxxxxx0001\nxxxxx0002\nxxxxx0002\nxxxxx0003\nxxxxx0003"
	for _, s := range []struct {
		side, body string
		extra      []param
	}{{"expect", expected, []param{p("suffix", "4")}}, {"confirm", confirmed, nil}} {
		b := asJSON(c.req("recon/"+s.side, append([]param{p("key", k)}, s.extra...), "POST", []byte(s.body),
			map[string]string{"Content-Type": "text/plain"}, 200))
		expect(num(b["recorded"]) == 6, fmt.Sprintf("recon/%s did not record every value", s.side), "expected", 6, "received", b["recorded"])
	}
	b := c.get("recon/list", p("key", k), p("status", "all"))
	got := map[string]string{}
	groups, _ := b["groups"].([]any)
	for _, g := range groups {
		gm := obj(g)
		by := gm["shortBy"]
		if by == nil || num(by) == 0 {
			by = gm["overBy"]
		}
		cands, _ := gm["candidates"].([]any)
		got[str(gm["value"])] = fmt.Sprintf("%s|%s|%s|%s|%d", str(gm["status"]), str(gm["expected"]), str(gm["confirmed"]), str(by), len(cands))
	}
	want := map[string]string{"0001": "reconciledByCount|2|2|None|2", "0002": "short|3|2|1|3", "0003": "over|1|2|1|1"}
	same := len(got) == len(want)
	for k, v := range want {
		if got[k] != v {
			same = false
		}
	}
	expect(same, "recon/list groups are wrong", "expected", fmt.Sprint(want), "received", fmt.Sprint(got))
	b = c.get("recon/get", p("key", k))
	fields := []string{"expected", "confirmed", "matched", "outstanding", "unexpected", "ambiguousGroups"}
	wantN := []float64{6, 6, 5, 1, 1, 3}
	gotO, wantO := jsonx.O(), jsonx.O()
	ok := true
	for i, f := range fields {
		gotO.Set(f, b[f])
		wantO.Set(f, int(wantN[i]))
		if num(b[f]) != wantN[i] {
			ok = false
		}
	}
	expect(ok, "recon/get counts are wrong", "expected", wantO, "received", gotO)
	c.get("recon/clear", p("key", k))
	return jsonx.O("checked", "count matching: 2 vs 2, 3 vs 2, 1 vs 2 (suffix=4)")
}

type probe struct {
	name string
	fn   func(*ctx) *jsonx.Obj
}

var probes = []probe{{"lists", probeLists}, {"names", probeNames}, {"lock", probeLock}, {"webhook", probeWebhook},
	{"totp", probeTOTP}, {"passkey", probePasskey}, {"jwt", probeJWT}, {"idp", probeIDP}, {"qr", probeQR}, {"perf", probePerf}, {"recon", probeRecon}}

func jsonAny(v any) any {
	// map[string]any from encoding/json -> something jsonx can print
	switch x := v.(type) {
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		o := jsonx.O()
		for _, k := range keys {
			o.Set(k, jsonAny(x[k]))
		}
		return o
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = jsonAny(e)
		}
		return out
	case json.Number:
		if i, err := x.Int64(); err == nil {
			return i
		}
		f, _ := x.Float64()
		return f
	case *jsonx.Obj:
		o := jsonx.O()
		for _, k := range x.Keys() {
			o.Set(k, jsonAny(x.V(k)))
		}
		return o
	}
	return v
}

func runProbe(pr probe, parent *ctx) *jsonx.Obj {
	started := time.Now()
	sub := &ctx{call: parent.call, base: parent.base, ns: parent.ns, runID: parent.runID, deadline: parent.deadline, builds: map[string]bool{}}
	var out *jsonx.Obj
	func() {
		defer func() {
			rec := recover()
			if rec == nil {
				return
			}
			switch x := rec.(type) {
			case *fail:
				out = jsonx.O("status", x.status, "error", x.msg)
				if x.hint != "" {
					out.Set("hint", x.hint)
				}
				d := jsonx.O()
				for _, k := range x.detail.Keys() {
					if v := x.detail.V(k); v != nil {
						d.Set(k, jsonAny(v))
					}
				}
				if d.Len() > 0 {
					out.Set("detail", d)
				}
			case *timeout:
				out = jsonx.O("status", "timeout", "error", fmt.Sprintf("did not finish within %d s", deadlineS))
			default:
				out = jsonx.O("status", "fail", "error", api.Scrub(fmt.Sprintf("Exception: %v", rec)))
			}
		}()
		out = jsonx.O("status", "ok")
		out.Update(pr.fn(sub))
	}()
	out.Set("elapsedMs", time.Since(started).Milliseconds())
	out.Set("requests", sub.calls)
	if len(sub.builds) > 0 {
		var bs []string
		for b := range sub.builds {
			bs = append(bs, b)
		}
		sort.Strings(bs)
		if len(bs) == 1 {
			out.Set("build", bs[0])
		} else {
			out.Set("build", strsAny(bs))
		}
	}
	return out
}

func strsAny(a []string) []any {
	out := make([]any, len(a))
	for i, s := range a {
		out[i] = s
	}
	return out
}

// ------------------------------------------------------------------ service

type service struct {
	e    *env.Env
	call Caller
}

func (s *service) key(sk string) *ddb.Map { return ddb.NewMap("PK", ddb.S("health"), "SK", ddb.S(sk)) }

func (s *service) getItem(sk string) *ddb.Map {
	it, err := s.e.DB.GetItem(ddb.GetInput{Table: env.HealthTable, Key: s.key(sk)})
	if err != nil {
		return nil
	}
	return it
}

func (s *service) namespace() string {
	if it := s.getItem("config"); it != nil && env.Str(it, "namespace", "") != "" {
		return env.Str(it, "namespace", "")
	}
	ns := "health-" + api.TokenHex(6)
	_, err := s.e.DB.PutItem(ddb.PutInput{Table: env.HealthTable,
		Item:      ddb.NewMap("PK", ddb.S("health"), "SK", ddb.S("config"), "namespace", ddb.S(ns), "createdTime", ddb.Int(s.e.NowS())),
		Condition: "attribute_not_exists(PK)"})
	if err != nil {
		if !ddb.IsConditionFailed(err) {
			env.Must(err)
		}
		return env.Str(s.getItem("config"), "namespace", "")
	}
	return ns
}

func (s *service) takeLease(now int64) bool {
	_, err := s.e.DB.PutItem(ddb.PutInput{Table: env.HealthTable,
		Item:      ddb.NewMap("PK", ddb.S("health"), "SK", ddb.S("lease"), "until", ddb.Int(now+leaseS), "ttl", ddb.Int(now+3600)),
		Condition: "attribute_not_exists(PK) OR #u < :now",
		Expr:      ddb.Expr{Names: map[string]string{"#u": "until"}, Values: map[string]*ddb.AV{":now": ddb.Int(now)}}})
	if err != nil {
		if ddb.IsConditionFailed(err) {
			return false
		}
		env.Must(err)
	}
	return true
}

func (s *service) dropLease() {
	s.e.DB.DeleteItem(ddb.DeleteInput{Table: env.HealthTable, Key: s.key("lease")})
}

func (s *service) cached() *jsonx.Obj {
	it := s.getItem("result")
	if it == nil || env.Str(it, "result", "") == "" {
		return nil
	}
	v, err := jsonx.ParsePy(env.Str(it, "result", ""))
	if err != nil {
		return nil
	}
	o, _ := v.(*jsonx.Obj)
	return o
}

func (s *service) store(result *jsonx.Obj) {
	checked := result.V("checkedTime").(int64)
	_, err := s.e.DB.PutItem(ddb.PutInput{Table: env.HealthTable, Item: ddb.NewMap(
		"PK", ddb.S("health"), "SK", ddb.S("result"),
		"result", ddb.S(jsonx.Marshal(result, jsonx.Style{ItemSep: ", ", KeySep: ": ", ASCII: true})),
		"checkedTime", ddb.Int(checked), "ttl", ddb.Int(checked+resultTTLS))})
	env.Must(err)
}

func traceHeader(req *api.Req) string { return req.Header("x-amzn-trace-id") }

func (s *service) traceInfo(header, base string) *jsonx.Obj {
	fields := map[string]string{}
	for _, part := range strings.Split(header, ";") {
		if i := strings.Index(part, "="); i >= 0 {
			fields[part[:i]] = part[i+1:]
		}
	}
	var root any
	if r := strings.ToLower(fields["Root"]); r != "" {
		root = r
	}
	sampled := fields["Sampled"] == "1"
	traced := root != nil && sampled
	out := jsonx.O("traceId", root, "traceSampled", sampled, "traceUrl", nil, "traceDataUrl", nil, "traceConsoleUrl", nil)
	// The standalone build has no X-Ray and no trace service, so a trace URL
	// would point at nothing: a sampled trace header is reported, not linked.
	if traced && !Standalone {
		out.Set("traceUrl", fmt.Sprintf("%s/trace/get?ref=%s&format=html", base, root))
		out.Set("traceDataUrl", fmt.Sprintf("%s/trace/get?ref=%s", base, root))
		if s.e.Cfg.Region != "" {
			out.Set("traceConsoleUrl", fmt.Sprintf("https://console.aws.amazon.com/xray/home?region=%s#/traces/%s", s.e.Cfg.Region, root))
		}
	} else if Standalone {
		out.Set("traceComment", "this request was not traced: the standalone build has no tracing (the trace service needs AWS X-Ray)")
	} else {
		out.Set("traceComment", "this request was not traced: tracing is switched off on this deployment (Tracing=false), or X-Ray sampling skipped it")
	}
	return out
}

func (s *service) region() any {
	if s.e.Cfg.Region == "" {
		return nil
	}
	return s.e.Cfg.Region
}

func overall(services *jsonx.Obj, mismatch []any) string {
	anyOK, coreOK, allOK := false, false, true
	for _, n := range services.Keys() {
		st := services.V(n).(*jsonx.Obj).V("status")
		if st == "ok" {
			anyOK = true
			for _, c := range core {
				if c == n {
					coreOK = true
				}
			}
		} else {
			allOK = false
		}
	}
	if !anyOK || !coreOK {
		return "down"
	}
	if !allOK || len(mismatch) > 0 {
		return "degraded"
	}
	return "ok"
}

func (s *service) runCheck(base, trace string) *jsonx.Obj {
	started := s.e.Now()
	traced := s.traceInfo(trace, base)
	c := &ctx{call: s.call, base: base, ns: s.namespace(), runID: api.TokenHex(4),
		deadline: time.Now().Add(deadlineS * time.Second), builds: map[string]bool{}}
	results := make([]*jsonx.Obj, len(probes))
	var wg sync.WaitGroup
	for i, pr := range probes {
		wg.Add(1)
		go func(i int, pr probe) {
			defer wg.Done()
			results[i] = runProbe(pr, c)
		}(i, pr)
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After((deadlineS + 2) * time.Second):
	}
	names := make([]string, len(probes))
	byName := map[string]*jsonx.Obj{}
	for i, pr := range probes {
		names[i] = pr.name
		r := results[i]
		if r == nil {
			r = jsonx.O("status", "timeout", "error", fmt.Sprintf("did not finish within %d s", deadlineS))
		}
		byName[pr.name] = r
	}
	services := jsonx.O()
	for _, pr := range probes {
		services.Set(pr.name, byName[pr.name])
	}
	mismatch := []any{}
	sorted := append([]string{}, names...)
	sort.Strings(sorted)
	for _, n := range sorted {
		seen := byName[n].V("build")
		var list []any
		switch x := seen.(type) {
		case string:
			list = []any{x}
		case []any:
			list = x
		}
		for _, b := range list {
			if b != api.Build.Build {
				mismatch = append(mismatch, jsonx.O("service", n, "build", b))
			}
		}
	}
	passed := 0
	for _, n := range names {
		if byName[n].V("status") == "ok" {
			passed++
		}
	}
	summary := fmt.Sprintf("%d of %d probes passed", passed, len(names))
	if len(mismatch) > 0 {
		summary += fmt.Sprintf("; %d build mismatch(es)", len(mismatch))
	}
	result := api.BuildInfo()
	result.Update(jsonx.O("status", overall(services, mismatch), "region", s.region(),
		"checkedTime", started.Unix(), "elapsedMs", s.e.Now().Sub(started).Milliseconds(),
		"summary", summary, "services", services, "functionsChecked", 0, "buildMismatch", mismatch,
		"checkTraceId", traced.V("traceId"), "checkTraceUrl", traced.V("traceUrl"), "checkTraceDataUrl", traced.V("traceDataUrl")))
	return result
}

func toInt(v any) int64 {
	switch x := v.(type) {
	case int64:
		return x
	case int:
		return int64(x)
	case float64:
		return int64(x)
	}
	return 0
}

func (s *service) present(result *jsonx.Obj, cached bool, trace, base, comment string) *jsonx.Obj {
	out := jsonx.O()
	out.Update(result)
	out.Update(s.traceInfo(trace, base))
	out.Set("cached", cached)
	out.Set("ageSeconds", max(0, s.e.NowS()-toInt(result.V("checkedTime"))))
	if comment != "" {
		out.Set("comment", comment)
	}
	return out
}

func (s *service) check(req *api.Req) *api.Response {
	fresh := req.Boolean("fresh", false)
	strict := req.Boolean("strict", false)
	answer := func(out *jsonx.Obj) *api.Response {
		st := 200
		if strict && out.V("status") != "ok" {
			st = 503
		}
		return api.RespondPy(st, out)
	}
	trace := traceHeader(req)
	base := req.Event.BaseURL
	now := s.e.NowS()
	cached := s.cached()
	var age int64
	if cached != nil {
		age = now - toInt(cached.V("checkedTime"))
	}
	if cached != nil && age < freshFloorS {
		comment := ""
		if fresh {
			comment = fmt.Sprintf("fresh=true refused: the last check is under %d s old", freshFloorS)
		}
		return answer(s.present(cached, true, trace, base, comment))
	}
	if cached != nil && age < cacheSeconds && !fresh {
		return answer(s.present(cached, true, trace, base, ""))
	}
	if !s.takeLease(now) {
		until := time.Now().Add((deadlineS + 3) * time.Second)
		for time.Now().Before(until) {
			time.Sleep(500 * time.Millisecond)
			if latest := s.cached(); latest != nil && toInt(latest.V("checkedTime")) >= now-leaseS {
				return answer(s.present(latest, true, trace, base, "another caller started this check"))
			}
		}
		if cached != nil {
			return answer(s.present(cached, true, trace, base, "a check is running; this is the last one"))
		}
		api.Fail(503, "A health check is already running; call again in a few seconds.", "retryAfterSeconds", 5)
	}
	var result *jsonx.Obj
	func() {
		defer s.dropLease()
		result = s.runCheck(base, trace)
		// round-trip through JSON so the stored and the returned copy match exactly
		s.store(result)
	}()
	return answer(s.present(result, false, trace, base, ""))
}

func (s *service) get(req *api.Req) *api.Response {
	base := req.Event.BaseURL
	out := api.BuildInfo()
	var mail any
	if s.e.Cfg.MailDomain != "" {
		mail = s.e.Cfg.MailDomain
	}
	out.Update(jsonx.O("region", s.region(), "baseUrl", base, "mailDomain", mail, "services", Services,
		"checkUrl", base+"/health/check", "lastCheck", nil))
	out.Update(s.traceInfo(traceHeader(req), base))
	if last := s.cached(); last != nil {
		out.Set("lastCheck", jsonx.O("status", last.V("status"), "summary", last.V("summary"),
			"build", last.V("build"), "checkedTime", last.V("checkedTime"), "traceUrl", last.V("checkTraceUrl"),
			"ageSeconds", max(0, s.e.NowS()-toInt(last.V("checkedTime")))))
	}
	return api.RespondPy(200, out)
}

// New is the health service; call sends a request through this API's router.
func New(e *env.Env, call Caller) *api.Service {
	s := &service{e: e, call: call}
	return &api.Service{Name: "health", Flavor: api.Python,
		Routes: map[string]api.Handler{"get": s.get, "check": s.check},
		Index: func() *jsonx.Obj {
			return jsonx.O("description", "Which build is deployed (health/get), and an end-to-end self-test that sends a real request with a known answer to every service (health/check).")
		}}
}

// ------------------------------------------------------------------ small helpers

func randBytes(n int) []byte {
	b := make([]byte, n)
	rand.Read(b)
	return b
}

func base64URL(b []byte) string {
	const a = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"
	var sb strings.Builder
	for i := 0; i < len(b); i += 3 {
		var n uint32
		k := min(3, len(b)-i)
		for j := 0; j < 3; j++ {
			n <<= 8
			if j < k {
				n |= uint32(b[i+j])
			}
		}
		for j := 0; j < k+1; j++ {
			sb.WriteByte(a[(n>>(18-6*j))&63])
		}
	}
	return sb.String()
}

func unb64url(s string) ([]byte, error) {
	const a = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"
	s = strings.TrimRight(strings.TrimSpace(s), "=")
	var out []byte
	var acc uint32
	bits := 0
	for _, c := range s {
		i := strings.IndexRune(a, c)
		if i < 0 {
			return nil, errors.New("invalid base64url")
		}
		acc = acc<<6 | uint32(i)
		bits += 6
		if bits >= 8 {
			bits -= 8
			out = append(out, byte(acc>>bits))
		}
	}
	return out, nil
}
