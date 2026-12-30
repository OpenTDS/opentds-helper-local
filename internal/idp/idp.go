// Package idp ports the Node.js idp service (idp.js, idp_page.js): an
// OpenID Connect / OAuth 2.0 identity provider to federate an application
// with during a test.
package idp

import (
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"math"
	"math/big"
	"regexp"
	"sort"
	"strings"
	"time"

	"helperapi/internal/api"
	"helperapi/internal/ddb"
	"helperapi/internal/env"
	"helperapi/internal/jose"
	"helperapi/internal/jsonx"
	"helperapi/internal/jsx"
	"helperapi/internal/jwt"
)

const (
	codeLife    = 60
	refreshLife = 86400
	maxClaims   = 8 * 1024
	maxForm     = 32 * 1024
	maxMethods  = 50
	none        = "none"
	table       = env.IdpTable
)

var (
	refRe      = regexp.MustCompile(`^i[0-9a-f]{40}$`)
	idRe       = regexp.MustCompile(`^[0-9a-f]{20}$`)
	verifierRe = regexp.MustCompile(`^[A-Za-z0-9._~-]{43,128}$`)
	subRe      = regexp.MustCompile(`^[\x21-\x7e]{1,255}$`)
	visibleRe  = regexp.MustCompile(`^[\x21-\x7e]+$`)
	appRe      = regexp.MustCompile(`^[a-z][a-z0-9+-]*(\.[a-z0-9+-]+)+:$`)
	amrRe      = regexp.MustCompile(`^[\x21-\x7e]{1,100}$`)
	errRe      = regexp.MustCompile(`^[a-z_]{3,60}$`)
	basicRe    = regexp.MustCompile(`(?i)^Basic\s+(\S+)$`)
	bearerRe   = regexp.MustCompile(`(?i)^Bearer\s+(\S+)$`)
	partRe     = regexp.MustCompile(`^(user|client)#`)
	publicRe   = regexp.MustCompile(`(?i)^([^/]+)/(jwks\.json|authorize|token|userinfo|introspect|revoke|logout|\.well-known/openid-configuration)$`)

	reserved = []string{"iss", "sub", "aud", "exp", "nbf", "iat", "jti", "auth_time", "nonce", "azp",
		"at_hash", "c_hash", "client_id", "scope"}
	responseTypes = []string{"code", "token", "id_token", "id_token token", "code id_token", "code token", "code id_token token"}
	responseModes = []string{"query", "fragment", "form_post"}
	grants        = []string{"authorization_code", "implicit", "password", "client_credentials", "refresh_token"}
	request       = []string{"client_id", "redirect_uri", "response_type", "scope", "state", "nonce", "code_challenge",
		"code_challenge_method", "response_mode", "acr_values"}
)

type service struct{ e *env.Env }

// New builds the idp service.
func New(e *env.Env) *api.Service {
	s := &service{e: e}
	routes := map[string]api.Handler{
		"create": s.create, "get": s.get, "delete": s.del,
		"users/save": s.usersSave, "users/list": s.usersList, "users/delete": s.usersDelete,
		"clients/save": s.clientsSave, "clients/list": s.clientsList, "clients/delete": s.clientsDelete,
		"methods/save": s.methodsSave, "methods/list": s.methodsList, "methods/delete": s.methodsDelete,
		"{id}/.well-known/openid-configuration": s.openidConfiguration,
		"{id}/jwks.json":                        s.jwks,
		"{id}/authorize":                        s.authorize,
		"{id}/token":                            s.oauth(s.token),
		"{id}/userinfo":                         s.oauth(s.userinfo),
		"{id}/introspect":                       s.oauth(s.introspect),
		"{id}/revoke":                           s.oauth(s.revoke),
		"{id}/logout":                           s.logout,
	}
	svc := &api.Service{Name: "idp", Flavor: api.Node, Routes: routes,
		Index: func() *jsonx.Obj {
			return jsonx.O("description", "An OpenID Connect identity provider for tests: users, clients, a sign-in page and signed "+
				"tokens. Point the application at its issuer.",
				"grantTypes", strs(grants), "responseTypes", strs(responseTypes), "responseModes", strs(responseModes),
				"maxLifeSeconds", e.MaxLife())
		}}
	svc.Route = jwt.RoutePublic(publicRe, "idpId")
	return svc
}

func strs(s []string) []any {
	out := make([]any, len(s))
	for i, x := range s {
		out[i] = x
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

func (s *service) now() int64 { return s.e.NowS() }

// ------------------------------------------------------------------ storage

func (s *service) read(id, part string) *ddb.Map {
	it, err := s.e.DB.GetItem(ddb.GetInput{Table: table, Key: ddb.NewMap("id", ddb.S(id), "part", ddb.S(part)), ConsistentRead: true})
	env.MustNode(err)
	return it
}

func (s *service) write(it *ddb.Map) {
	_, err := s.e.DB.PutItem(ddb.PutInput{Table: table, Item: it})
	env.MustNode(err)
}

func (s *service) writeNew(it *ddb.Map) bool {
	_, err := s.e.DB.PutItem(ddb.PutInput{Table: table, Item: it, Condition: "attribute_not_exists(id)"})
	if ddb.IsConditionFailed(err) {
		return false
	}
	env.MustNode(err)
	return true
}

func (s *service) remove(id, part string) {
	_, err := s.e.DB.DeleteItem(ddb.DeleteInput{Table: table, Key: ddb.NewMap("id", ddb.S(id), "part", ddb.S(part))})
	env.MustNode(err)
}

func (s *service) take(id, part string) *ddb.Map {
	old, err := s.e.DB.DeleteItem(ddb.DeleteInput{Table: table, Key: ddb.NewMap("id", ddb.S(id), "part", ddb.S(part)), ReturnValues: "ALL_OLD"})
	env.MustNode(err)
	return old
}

func str(it *ddb.Map, k string) string { return env.Str(it, k, "") }

func has(it *ddb.Map, k string) bool { return it != nil && it.Get(k) != nil }

func list(it *ddb.Map, k string) []string {
	a := it.Get(k)
	if a == nil || a.K != ddb.KL {
		return nil
	}
	out := []string{}
	for _, x := range a.L {
		out = append(out, x.S)
	}
	return out
}

func strL(v []string) *ddb.AV {
	items := make([]*ddb.AV, len(v))
	for i, x := range v {
		items[i] = ddb.S(x)
	}
	return ddb.L(items...)
}

func anyList(v []string) []any { return strs(v) }

// ------------------------------------------------------------------ providers

func sha(s string) string { return jose.SHA256Hex(s) }

func sha64(s string) string {
	h := sha256.Sum256([]byte(s))
	return jose.B64URL(h[:])
}

func idOf(ref string) string { return sha("idp-id:" + ref)[:20] }

func secret() string { return jose.B64URL(jose.RandomBytes(32)) }

func (s *service) provider(id string) *ddb.Map {
	var p *ddb.Map
	if idRe.MatchString(id) {
		p = s.read(id, "provider")
	}
	if p == nil {
		api.Fail(404, "No such identity provider: it was deleted, or never existed.")
	}
	return p
}

func refParam(req *api.Req) string {
	ref := req.Required("ref")
	if !refRe.MatchString(ref) {
		msg := "'ref' is not a provider's reference: idp/create returns one (i and 40 hex digits)."
		if idRe.MatchString(ref) {
			api.Fail(400, msg, "hint", "this looks like the public id, which cannot change anything")
		}
		api.Fail(400, msg)
	}
	return ref
}

func (s *service) owned(req *api.Req) *ddb.Map { return s.provider(idOf(refParam(req))) }

func issuerOf(req *api.Req, id string) string { return req.Event.BaseURL + "/idp/" + id }

func describe(req *api.Req, p *ddb.Map) *jsonx.Obj {
	issuer := issuerOf(req, str(p, "id"))
	return jsonx.O("id", str(p, "id"), "issuer", issuer, "kid", str(p, "kid"), "lifeSeconds", env.Int(p, "life", 0),
		"createdTime", env.Int(p, "createdTime", 0),
		"openidConfigurationUrl", issuer+"/.well-known/openid-configuration",
		"authorizeUrl", issuer+"/authorize", "tokenUrl", issuer+"/token", "userinfoUrl", issuer+"/userinfo",
		"jwksUrl", issuer+"/jwks.json", "introspectUrl", issuer+"/introspect", "revokeUrl", issuer+"/revoke",
		"logoutUrl", issuer+"/logout")
}

func (s *service) create(req *api.Req) *api.Response {
	mx := float64(s.e.MaxLife())
	life, _ := req.JSInt("life", math.Min(3600, mx), true)
	if life < 60 || life > mx {
		api.Fail(400, fmt.Sprintf("'life' must be from 60 to %s.", jsonx.JSNumber(mx)), "received", life, "minimum", 60, "maximum", mx)
	}
	key := jose.GenerateRSA(2048)
	jwk := jose.PublicJWK(&key.PublicKey)
	n, e := jwk.V("n").(string), jwk.V("e").(string)
	ref := "i" + jose.RandomHex(20)
	p := ddb.NewMap("id", ddb.S(idOf(ref)), "part", ddb.S("provider"), "life", ddb.N(jsonx.JSNumber(life)),
		"n", ddb.S(n), "e", ddb.S(e),
		"kid", ddb.S(sha64(jsonx.Marshal(jsonx.O("e", e, "kty", "RSA", "n", n), jsonx.JSCompact))),
		"privateKeyPem", ddb.S(jose.PEM("PRIVATE KEY", jose.PKCS8DER(key))),
		"createdTime", ddb.Int(s.now()))
	s.write(p)
	out := jsonx.O("ref", ref)
	out.Update(describe(req, p))
	out.Set("comment", "Keep ref: it is shown only now, cannot be recovered, and is all anyone needs to add users who can sign in.")
	return api.RespondJS(200, out)
}

func (s *service) get(req *api.Req) *api.Response {
	if _, ok := req.Text("ref"); ok {
		return api.RespondJS(200, describe(req, s.owned(req)))
	}
	id, ok := req.Text("id")
	if !ok {
		api.Fail(400, "Missing required query parameter 'id' (or 'ref').")
	}
	if !idRe.MatchString(strings.ToLower(id)) {
		api.Fail(400, "'id' must be a provider's public id (20 hex digits).", "received", id)
	}
	return api.RespondJS(200, describe(req, s.provider(strings.ToLower(id))))
}

// del removes everything under the provider, the provider itself last.
func (s *service) del(req *api.Req) *api.Response {
	p := s.owned(req)
	id := str(p, "id")
	stop := time.Now().Add(20 * time.Second)
	deleted := 0
	t := true
	for {
		r, err := s.e.DB.Query(ddb.QueryInput{Table: table, KeyCondition: "id = :i",
			Expr: ddb.Expr{Values: map[string]*ddb.AV{":i": ddb.S(id)}}, Projection: "part", Limit: 500, ConsistentRead: true, ScanForward: &t})
		env.MustNode(err)
		var parts []string
		for _, it := range r.Items {
			if pt := str(it, "part"); pt != "provider" {
				parts = append(parts, pt)
			}
		}
		if len(parts) == 0 && r.LastEvaluatedKey == nil {
			break
		}
		if time.Now().After(stop) {
			return api.RespondJS(200, jsonx.O("id", id, "deleted", false, "more", true))
		}
		for i := 0; i < len(parts); i += 25 {
			var batch []ddb.WriteRequest
			for _, pt := range parts[i:min(i+25, len(parts))] {
				batch = append(batch, ddb.WriteRequest{Delete: ddb.NewMap("id", ddb.S(id), "part", ddb.S(pt))})
			}
			env.MustNode(s.e.DB.BatchWriteItem(table, batch))
		}
		for _, pt := range parts {
			if partRe.MatchString(pt) {
				deleted++
			}
		}
	}
	s.remove(id, "provider")
	return api.RespondJS(200, jsonx.O("id", id, "deleted", true, "more", false, "itemsDeleted", deleted))
}

// ------------------------------------------------------------------ users

func scrypt(password, salt string) string {
	k, err := jose.Scrypt([]byte(password), []byte(salt), 4096, 8, 1, 32)
	if err != nil {
		panic(err)
	}
	return base64.StdEncoding.EncodeToString(k)
}

func claimsParam(req *api.Req) *jsonx.Obj {
	body := req.BodyBytes()
	given, hasGiven := req.Text("claims64")
	if len(body) > 0 && hasGiven {
		api.Fail(400, "Send the claims as the body or as 'claims64', not both.")
	}
	if len(body) == 0 && !hasGiven {
		return nil
	}
	buf := body
	if len(body) == 0 {
		buf = jose.B64Lenient(strings.ReplaceAll(given, " ", "+"))
	}
	if len(buf) > maxClaims {
		api.Fail(400, fmt.Sprintf("The claims are over %d KB.", maxClaims/1024), "bytes", len(buf))
	}
	v, err := jsonx.ParseJS(strings.TrimPrefix(jsx.Decode(buf), "\uFEFF"))
	o, ok := v.(*jsonx.Obj)
	if err != nil || !ok {
		api.Fail(400, `The claims must be a JSON object, e.g. {"email": "ann@example.com"}.`)
	}
	var bad []string
	for _, k := range jsonx.JSKeyOrder(o.Keys()) {
		if contains(reserved, k) {
			bad = append(bad, k)
		}
	}
	if len(bad) > 0 {
		msg := fmt.Sprintf("The provider sets these claims itself: %s.", strings.Join(bad, ", "))
		if contains(bad, "sub") {
			api.Fail(400, msg, "hint", "give sub as the query parameter 'sub'")
		}
		api.Fail(400, msg)
	}
	if o.Has("password") {
		api.Fail(400, "Claims go into tokens: give the password as the query parameter 'password'.")
	}
	return o
}

func parseClaims(it *ddb.Map) *jsonx.Obj {
	v, err := jsonx.ParseJS(env.Str(it, "claims", "{}"))
	if err != nil {
		panic(err)
	}
	return v.(*jsonx.Obj)
}

func describeUser(u *ddb.Map) *jsonx.Obj {
	var method any
	if m := str(u, "method"); m != "" {
		method = m
	}
	return jsonx.O("user", str(u, "user"), "sub", str(u, "sub"), "method", method, "claims", parseClaims(u),
		"createdTime", env.Int(u, "createdTime", 0))
}

func (s *service) usersSave(req *api.Req) *api.Response {
	ref := refParam(req)
	user := req.Key("user")
	sub, hasSub := req.Text("sub")
	if hasSub && !subRe.MatchString(sub) {
		api.Fail(400, "'sub' must be 1-255 visible ASCII characters.", "received", sub)
	}
	claims := claimsParam(req)
	given, _ := req.QS.Get("password")
	method, hasMethod := req.KeyOpt("method", false)
	p := s.provider(idOf(ref))
	pid := str(p, "id")
	if hasMethod && method != none && s.read(pid, "method#"+method) == nil {
		api.Fail(400, "This provider has no such sign-in method: add it with idp/methods/save first.", "received", method)
	}
	old := s.read(pid, "user#"+user)
	if old != nil && hasSub && sub != str(old, "sub") {
		api.Fail(409, "This user already has another 'sub', and an application knows it by that. Delete the user first.", "sub", str(old, "sub"))
	}
	var u *ddb.Map
	if old != nil {
		u = old
	} else {
		if !hasSub {
			sub = jose.UUID()
		}
		u = ddb.NewMap("id", ddb.S(pid), "part", ddb.S("user#"+user), "user", ddb.S(user), "sub", ddb.S(sub),
			"claims", ddb.S("{}"), "createdTime", ddb.Int(s.now()))
	}
	if claims != nil {
		u.Set("claims", ddb.S(jsonx.Marshal(claims, jsonx.JSCompact)))
	}
	if hasMethod {
		if method == none {
			u.Delete("method")
		} else {
			u.Set("method", ddb.S(method))
		}
	}
	password := given
	if password == "" && old == nil {
		password = jose.B64URL(jose.RandomBytes(12))
	}
	if password != "" {
		salt := jose.B64Std(jose.RandomBytes(16))
		u.Set("salt", ddb.S(salt))
		u.Set("hash", ddb.S(scrypt(password, salt)))
	}
	usub := str(u, "sub")
	_, err := s.e.DB.PutItem(ddb.PutInput{Table: table, Item: ddb.NewMap("id", ddb.S(pid), "part", ddb.S("sub#"+usub), "user", ddb.S(user)),
		Condition: "attribute_not_exists(id) OR #u = :u",
		Expr:      ddb.Expr{Names: map[string]string{"#u": "user"}, Values: map[string]*ddb.AV{":u": ddb.S(user)}}})
	if ddb.IsConditionFailed(err) {
		api.Fail(409, "Another user of this provider has this 'sub'.", "received", usub)
	}
	env.MustNode(err)
	if old != nil {
		s.write(u)
	} else if !s.writeNew(u) {
		theirs := s.read(pid, "user#"+user)
		if theirs == nil || str(theirs, "sub") != usub {
			s.remove(pid, "sub#"+usub)
		}
		return s.usersSave(req)
	}
	out := jsonx.O("id", pid)
	out.Update(describeUser(u))
	out.Set("created", old == nil)
	var pw any
	if password != "" {
		pw = password
	}
	out.Set("password", pw)
	return api.RespondJS(200, out)
}

func (s *service) listing(req *api.Req, prefix, name string, shape func(*ddb.Map) *jsonx.Obj) *api.Response {
	p := s.owned(req)
	pid := str(p, "id")
	limitF, _ := req.JSInt("limit", 100, false)
	limit := int(math.Max(1, math.Min(1000, limitF)))
	var items []*ddb.Map
	var from *ddb.Map
	t := true
	for {
		r, err := s.e.DB.Query(ddb.QueryInput{Table: table, KeyCondition: "id = :i AND begins_with(part, :p)",
			Expr: ddb.Expr{Values: map[string]*ddb.AV{":i": ddb.S(pid), ":p": ddb.S(prefix)}}, Limit: limit + 1,
			ExclusiveStartKey: from, ScanForward: &t})
		env.MustNode(err)
		items = append(items, r.Items...)
		from = r.LastEvaluatedKey
		if from == nil || len(items) > limit {
			break
		}
	}
	page := items
	if len(page) > limit {
		page = page[:limit]
	}
	out := make([]any, len(page))
	for i, it := range page {
		out[i] = shape(it)
	}
	return api.RespondJS(200, jsonx.O("id", pid, "count", len(page), "more", len(items) > limit, name, out))
}

func (s *service) usersList(req *api.Req) *api.Response {
	return s.listing(req, "user#", "users", describeUser)
}

func (s *service) usersDelete(req *api.Req) *api.Response {
	ref := refParam(req)
	user := req.Key("user")
	p := s.provider(idOf(ref))
	pid := str(p, "id")
	u := s.take(pid, "user#"+user)
	if u == nil {
		api.Fail(404, "No such user.", "received", user)
	}
	s.remove(pid, "sub#"+str(u, "sub"))
	return api.RespondJS(200, jsonx.O("id", pid, "user", user, "deleted", true))
}

func (s *service) userBySub(id, sub string) *ddb.Map {
	x := s.read(id, "sub#"+sub)
	if x == nil {
		return nil
	}
	return s.read(id, "user#"+str(x, "user"))
}

func (s *service) checkPassword(p *ddb.Map, user, password string, hasUser bool) *ddb.Map {
	var u *ddb.Map
	if hasUser && user != "" && jsx.Len(user) <= 128 {
		u = s.read(str(p, "id"), "user#"+user)
	}
	salt := "none"
	if u != nil {
		salt = str(u, "salt")
	}
	hash := scrypt(jsx.Slice(password, 1024), salt)
	if u != nil && jose.SameHash(hash, str(u, "hash")) {
		return u
	}
	return nil
}

// ------------------------------------------------------------------ clients

func urls(req *api.Req, name string) ([]string, bool) {
	v, ok := req.Text(name)
	if !ok {
		return nil, false
	}
	l := jsx.SplitWS(v)
	if len(l) > 10 {
		api.Fail(400, fmt.Sprintf("'%s' takes at most 10 addresses, separated by spaces.", name))
	}
	for _, x := range l {
		u, ok := jsx.ParseURL(x)
		local := ok && u.Protocol == "http:" && contains([]string{"localhost", "127.0.0.1", "[::1]"}, u.Hostname)
		app := ok && appRe.MatchString(u.Protocol)
		if !ok || !(len(x) <= 2000 && visibleRe.MatchString(x)) || !(u.Protocol == "https:" || local || app) || u.Username != "" || u.Password != "" || strings.Contains(x, "#") {
			api.Fail(400, fmt.Sprintf("'%s' must be a full https address with no # part (http only for localhost).", name), "received", x)
		}
	}
	return l, true
}

func describeClient(c *ddb.Map) *jsonx.Obj {
	pub := c.Get("public")
	return jsonx.O("client", str(c, "client"), "public", pub != nil && pub.Bool, "redirects", anyList(list(c, "redirects")),
		"logouts", anyList(list(c, "logouts")), "createdTime", env.Int(c, "createdTime", 0))
}

func isPublic(c *ddb.Map) bool {
	a := c.Get("public")
	return a != nil && a.Bool
}

func (s *service) clientsSave(req *api.Req) *api.Response {
	ref := refParam(req)
	client, ok := req.KeyOpt("client", false)
	if !ok {
		client = "client-" + jose.RandomHex(8)
	}
	redirects, hasRedirects := urls(req, "redirect")
	logouts, hasLogouts := urls(req, "logout")
	var public *bool
	if _, ok := req.Text("public"); ok {
		b := req.Boolean("public", false)
		public = &b
	}
	renew := req.Boolean("newsecret", false)
	p := s.provider(idOf(ref))
	pid := str(p, "id")
	old := s.read(pid, "client#"+client)
	if old != nil && public != nil && *public != isPublic(old) {
		api.Fail(409, "A client cannot change between public and not. Delete it first.")
	}
	c := old
	if c == nil {
		c = ddb.NewMap("id", ddb.S(pid), "part", ddb.S("client#"+client), "client", ddb.S(client),
			"public", ddb.Bool(public != nil && *public), "redirects", strL(nil), "logouts", strL(nil), "createdTime", ddb.Int(s.now()))
	}
	if hasRedirects {
		c.Set("redirects", strL(redirects))
	}
	if hasLogouts {
		c.Set("logouts", strL(logouts))
	}
	if isPublic(c) && renew {
		api.Fail(400, "A public client has no secret.")
	}
	made := ""
	if !isPublic(c) && (old == nil || renew) {
		made = secret()
		c.Set("secretHash", ddb.S(sha(made)))
	}
	if old != nil {
		s.write(c)
	} else if !s.writeNew(c) {
		return s.clientsSave(req)
	}
	out := jsonx.O("id", pid, "issuer", issuerOf(req, pid))
	out.Update(describeClient(c))
	out.Set("created", old == nil)
	comment := "The secret has not changed."
	var sec any
	if made != "" {
		sec = made
		comment = "Keep secret: it is shown only now."
	} else if isPublic(c) {
		comment = "A public client has no secret: it must use PKCE."
	}
	out.Set("secret", sec)
	out.Set("comment", comment)
	return api.RespondJS(200, out)
}

func (s *service) clientsList(req *api.Req) *api.Response {
	return s.listing(req, "client#", "clients", describeClient)
}

func (s *service) clientsDelete(req *api.Req) *api.Response {
	ref := refParam(req)
	client := req.Key("client")
	p := s.provider(idOf(ref))
	pid := str(p, "id")
	if s.take(pid, "client#"+client) == nil {
		api.Fail(404, "No such client.", "received", client)
	}
	return api.RespondJS(200, jsonx.O("id", pid, "client", client, "deleted", true))
}

// ------------------------------------------------------------------ sign-in methods

func describeMethod(m *ddb.Map) *jsonx.Obj {
	var amr, acr, errV any
	if has(m, "amr") {
		amr = anyList(list(m, "amr"))
	}
	if v := str(m, "acr"); v != "" {
		acr = v
	}
	if v := str(m, "error"); v != "" {
		errV = v
	}
	return jsonx.O("method", str(m, "method"), "amr", amr, "acr", acr, "age", env.Int(m, "age", 0), "error", errV,
		"createdTime", env.Int(m, "createdTime", 0))
}

func (s *service) methodsSave(req *api.Req) *api.Response {
	ref := refParam(req)
	method := req.Key("method")
	if method == none {
		api.Fail(400, "'none' means no sign-in method, so it cannot be the name of one.")
	}
	amr, hasAmr := req.Text("amr")
	var l []string
	if hasAmr {
		for _, v := range jsx.SplitWS(amr) {
			if !contains(l, v) {
				l = append(l, v)
			}
		}
		badV := len(l) > 20
		for _, v := range l {
			if !amrRe.MatchString(v) {
				badV = true
			}
		}
		if badV {
			api.Fail(400, "'amr' takes up to 20 values separated by spaces, each 1-100 visible ASCII characters.", "received", amr)
		}
	}
	acr, hasAcr := req.Text("acr")
	if hasAcr && !subRe.MatchString(acr) {
		api.Fail(400, "'acr' must be 1-255 visible ASCII characters with no spaces.", "received", acr)
	}
	age, _ := req.JSInt("age", 0, true)
	if age < 0 || age > 31536000 {
		api.Fail(400, "'age' must be from 0 to 31536000 seconds (a year).", "received", age)
	}
	errV, hasErr := req.Text("error")
	if hasErr && !errRe.MatchString(errV) {
		api.Fail(400, "'error' must be an OAuth error code, such as access_denied or unmet_authentication_requirements.", "received", errV)
	}
	if hasErr && (hasAmr || hasAcr || age != 0) {
		api.Fail(400, "A method with 'error' refuses the sign-in, so it cannot have amr, acr or age.")
	}
	p := s.provider(idOf(ref))
	pid := str(p, "id")
	all := s.methodsOf(pid)
	var old *ddb.Map
	for _, m := range all {
		if str(m, "method") == method {
			old = m
		}
	}
	if old == nil && len(all) >= maxMethods {
		api.Fail(409, fmt.Sprintf("A provider holds at most %d sign-in methods.", maxMethods))
	}
	created := s.now()
	if old != nil {
		created = env.Int(old, "createdTime", 0)
	}
	m := ddb.NewMap("id", ddb.S(pid), "part", ddb.S("method#"+method), "method", ddb.S(method))
	if hasAmr {
		m.Set("amr", strL(l))
	}
	if hasAcr {
		m.Set("acr", ddb.S(acr))
	}
	m.Set("age", ddb.N(jsonx.JSNumber(age)))
	if hasErr {
		m.Set("error", ddb.S(errV))
	}
	m.Set("createdTime", ddb.Int(created))
	s.write(m)
	out := jsonx.O("id", pid)
	out.Update(describeMethod(m))
	out.Set("created", old == nil)
	return api.RespondJS(200, out)
}

func (s *service) methodsList(req *api.Req) *api.Response {
	return s.listing(req, "method#", "methods", describeMethod)
}

func (s *service) methodsDelete(req *api.Req) *api.Response {
	ref := refParam(req)
	method := req.Key("method")
	p := s.provider(idOf(ref))
	pid := str(p, "id")
	if s.take(pid, "method#"+method) == nil {
		api.Fail(404, "No such sign-in method.", "received", method)
	}
	return api.RespondJS(200, jsonx.O("id", pid, "method", method, "deleted", true))
}

func (s *service) methodsOf(pid string) []*ddb.Map {
	t := true
	r, err := s.e.DB.Query(ddb.QueryInput{Table: table, KeyCondition: "id = :i AND begins_with(part, :p)",
		Expr: ddb.Expr{Values: map[string]*ddb.AV{":i": ddb.S(pid), ":p": ddb.S("method#")}}, ConsistentRead: true, ScanForward: &t})
	env.MustNode(err)
	return r.Items
}

func wants(acrValues string) []string {
	var out []string
	for _, v := range jsx.SplitWS(acrValues) {
		if v != "" {
			out = append(out, v)
		}
	}
	return out
}

func meeting(methods []*ddb.Map, acrValues string) *ddb.Map {
	for _, v := range wants(acrValues) {
		for _, m := range methods {
			if str(m, "acr") == v && has(m, "acr") {
				return m
			}
		}
	}
	return nil
}

// how is what a sign-in method says: amr and acr (either may be absent).
type how struct {
	amr    []string
	hasAmr bool
	acr    string
}

func (h *how) av() *ddb.AV {
	m := ddb.NewMap()
	if h.hasAmr {
		m.Set("amr", strL(h.amr))
	}
	if h.acr != "" {
		m.Set("acr", ddb.S(h.acr))
	}
	return ddb.M(m)
}

func howOf(it *ddb.Map) *how {
	a := it.Get("how")
	if a == nil || a.K != ddb.KM {
		return nil
	}
	h := &how{acr: env.Str(a.M, "acr", "")}
	if a.M.Has("amr") {
		h.amr, h.hasAmr = list(a.M, "amr"), true
	}
	return h
}

type made struct {
	bad       bool
	err, text string
	how       *how
	authTime  int64
}

func (s *service) signedInWith(pid string, u *ddb.Map, chosen, acrValues string) made {
	now := s.now()
	name := chosen
	if name == "" {
		name = str(u, "method")
	}
	var m *ddb.Map
	if name != "" && name != none {
		if jsx.Len(name) <= 128 {
			m = s.read(pid, "method#"+name)
		}
		if m == nil {
			return made{bad: true, err: "invalid_request", text: fmt.Sprintf("This provider has no sign-in method '%s'.", jsx.Slice(name, 128))}
		}
	} else if name == "" && len(wants(acrValues)) > 0 {
		m = meeting(s.methodsOf(pid), acrValues)
	}
	if m == nil {
		return made{authTime: now}
	}
	if e := str(m, "error"); e != "" {
		return made{err: e, text: fmt.Sprintf("The sign-in method '%s' refuses the sign-in.", str(m, "method"))}
	}
	h := &how{acr: str(m, "acr")}
	if has(m, "amr") {
		h.amr, h.hasAmr = list(m, "amr"), true
	}
	return made{how: h, authTime: now - env.Int(m, "age", 0)}
}

// withMethod: a sign-in made with a method has its amr and acr, not the user's own.
func withMethod(claims *jsonx.Obj, h *how) *jsonx.Obj {
	if h == nil {
		return claims
	}
	out := jsonx.O()
	for _, k := range jsonx.JSKeyOrder(claims.Keys()) {
		if k != "amr" && k != "acr" {
			out.Set(k, claims.V(k))
		}
	}
	if h.hasAmr && h.amr != nil {
		out.Set("amr", anyList(h.amr))
	}
	if h.acr != "" {
		out.Set("acr", h.acr)
	}
	return out
}

// ------------------------------------------------------------------ what an application fetches

var cache = api.Header{Name: "Cache-Control", Value: "public, max-age=300"}

func (s *service) openidConfiguration(req *api.Req) *api.Response {
	p := s.provider(req.Event.Vars["idpId"])
	i := issuerOf(req, str(p, "id"))
	var acrs []string
	for _, m := range s.methodsOf(str(p, "id")) {
		if a := str(m, "acr"); a != "" && !contains(acrs, a) {
			acrs = append(acrs, a)
		}
	}
	out := jsonx.O("issuer", i,
		"authorization_endpoint", i+"/authorize", "token_endpoint", i+"/token", "userinfo_endpoint", i+"/userinfo",
		"jwks_uri", i+"/jwks.json", "introspection_endpoint", i+"/introspect", "revocation_endpoint", i+"/revoke",
		"end_session_endpoint", i+"/logout",
		"grant_types_supported", strs(grants),
		"response_types_supported", strs(responseTypes),
		"response_modes_supported", strs(responseModes),
		"code_challenge_methods_supported", []any{"S256", "plain"},
		"subject_types_supported", []any{"public"},
		"id_token_signing_alg_values_supported", []any{"RS256"},
		"token_endpoint_auth_methods_supported", []any{"client_secret_basic", "client_secret_post", "none"},
		"scopes_supported", []any{"openid", "profile", "email"})
	if len(acrs) > 0 {
		out.Set("acr_values_supported", strs(acrs))
	}
	out.Set("claims_supported", []any{"iss", "sub", "aud", "exp", "iat", "auth_time", "nonce", "acr", "amr", "email", "email_verified", "name",
		"given_name", "family_name", "preferred_username"})
	return api.RespondJS(200, out, cache)
}

func (s *service) jwks(req *api.Req) *api.Response {
	p := s.provider(req.Event.Vars["idpId"])
	return api.RespondJS(200, jsonx.O("keys", []any{jsonx.O("kty", "RSA", "n", str(p, "n"), "e", str(p, "e"),
		"kid", str(p, "kid"), "use", "sig", "alg", "RS256")}), cache)
}

// ------------------------------------------------------------------ tokens

func privateKey(p *ddb.Map) crypto.Signer {
	k, err := jose.ParsePEM(str(p, "privateKeyPem"), nil)
	if err != nil || k.Signer == nil {
		panic(fmt.Errorf("idp: provider key is unreadable"))
	}
	return k.Signer
}

func jws(p *ddb.Map, claims *jsonx.Obj) string {
	signed := jwt.B64JSON(jsonx.O("alg", "RS256", "typ", "JWT", "kid", str(p, "kid"))) + "." + jwt.B64JSON(claims)
	return signed + "." + jose.B64URL(jose.Sign("RS256", privateKey(p), []byte(signed)))
}

func publicKey(p *ddb.Map) *rsa.PublicKey {
	n := new(big.Int).SetBytes(jose.B64Lenient(str(p, "n")))
	e := new(big.Int).SetBytes(jose.B64Lenient(str(p, "e")))
	return &rsa.PublicKey{N: n, E: int(e.Int64())}
}

// readToken: the claims of a token this provider signed (unexpired unless
// allowExpired), else nil.
func (s *service) readToken(req *api.Req, p *ddb.Map, text string, allowExpired bool) *jsonx.Obj {
	parts := strings.Split(text, ".")
	if len(parts) != 3 || parts[2] == "" {
		return nil
	}
	hv, err := jsonx.ParseJS(jsx.Decode(jose.B64Lenient(parts[0])))
	if err != nil {
		return nil
	}
	if h, ok := hv.(*jsonx.Obj); !ok || h.V("alg") != "RS256" {
		return nil
	}
	if !jose.Verify("RS256", publicKey(p), []byte(parts[0]+"."+parts[1]), jose.B64Lenient(parts[2])) {
		return nil
	}
	cv, err := jsonx.ParseJS(jsx.Decode(jose.B64Lenient(parts[1])))
	if err != nil {
		return nil
	}
	c, ok := cv.(*jsonx.Obj)
	if !ok {
		return nil
	}
	if c.V("iss") != issuerOf(req, str(p, "id")) {
		return nil
	}
	if exp, ok := jsx.Number(c.V("exp")); !allowExpired && ok && exp <= float64(s.now()) {
		return nil
	}
	return c
}

func (s *service) readAccess(req *api.Req, p *ddb.Map, text string) *jsonx.Obj {
	c := s.readToken(req, p, text, false)
	if c == nil {
		return nil
	}
	if _, ok := c.V("scope").(string); !ok {
		return nil
	}
	if s.read("revoked:"+jsx.String(jtiOf(c)), str(p, "id")) != nil {
		return nil
	}
	return c
}

func jtiOf(c *jsonx.Obj) any {
	if v, ok := c.Get("jti"); ok {
		return v
	}
	return "undefined"
}

type grantInfo struct {
	sub, client, scope, nonce string
	how                       *how
	authTime                  int64
}

func (s *service) accessToken(req *api.Req, p *ddb.Map, g grantInfo) string {
	now := s.now()
	c := jsonx.O("iss", issuerOf(req, str(p, "id")), "sub", g.sub, "aud", g.client, "iat", now, "exp", now+env.Int(p, "life", 0),
		"jti", jose.UUID(), "client_id", g.client, "scope", g.scope)
	if g.how != nil {
		c.Update(withMethod(jsonx.O("auth_time", g.authTime), g.how))
	}
	return jws(p, c)
}

func half(s string) string {
	h := sha256.Sum256([]byte(s))
	return jose.B64URL(h[:16])
}

func (s *service) idToken(req *api.Req, p *ddb.Map, u *ddb.Map, g grantInfo, access, code string) string {
	now := s.now()
	c := withMethod(parseClaims(u), g.how).Copy()
	for _, kv := range [][2]any{{"iss", issuerOf(req, str(p, "id"))}, {"sub", str(u, "sub")}, {"aud", g.client},
		{"iat", now}, {"exp", now + env.Int(p, "life", 0)}, {"auth_time", g.authTime}} {
		c.Set(kv[0].(string), kv[1])
	}
	if g.nonce != "" {
		c.Set("nonce", g.nonce)
	}
	if access != "" {
		c.Set("at_hash", half(access))
	}
	if code != "" {
		c.Set("c_hash", half(code))
	}
	return jws(p, c)
}

func hasOpenid(scope string) bool { return contains(strings.Split(scope, " "), "openid") }

func (s *service) grant(req *api.Req, p *ddb.Map, u *ddb.Map, g grantInfo) *api.Response {
	g.sub = str(u, "sub")
	access := s.accessToken(req, p, g)
	refresh := secret()
	it := ddb.NewMap("id", ddb.S("refresh:"+sha(refresh)), "part", ddb.S(str(p, "id")), "client", ddb.S(g.client),
		"sub", ddb.S(g.sub), "scope", ddb.S(g.scope), "authTime", ddb.Int(g.authTime))
	if g.how != nil {
		it.Set("how", g.how.av())
	}
	it.Set("ttl", ddb.Int(s.now()+refreshLife))
	s.write(it)
	out := jsonx.O("access_token", access, "token_type", "Bearer", "expires_in", env.Int(p, "life", 0), "scope", g.scope,
		"refresh_token", refresh)
	if hasOpenid(g.scope) {
		out.Set("id_token", s.idToken(req, p, u, g, access, ""))
	}
	return api.RespondJS(200, out)
}

// ------------------------------------------------------------------ authorize: the sign-in page

var pageHeaders = []api.Header{
	{Name: "Content-Security-Policy", Value: "default-src 'none'; style-src 'unsafe-inline'; base-uri 'none'; frame-ancestors 'none'"},
	{Name: "X-Frame-Options", Value: "DENY"}, {Name: "X-Content-Type-Options", Value: "nosniff"},
	{Name: "Referrer-Policy", Value: "origin"},
}

const submit = "document.forms[0].submit()"

func html(status int, body string) *api.Response {
	return api.Raw(status, []byte(body), "text/html; charset=utf-8", pageHeaders...)
}

func posting(body string) *api.Response {
	h := sha256.Sum256([]byte(submit))
	hs := append([]api.Header{}, pageHeaders...)
	hs[0].Value += "; script-src 'sha256-" + base64.StdEncoding.EncodeToString(h[:]) + "'"
	return api.Raw(200, []byte(body), "text/html; charset=utf-8", hs...)
}

func redirect(to string) *api.Response {
	return api.Raw(302, []byte{}, "text/plain; charset=utf-8", api.Header{Name: "Location", Value: to},
		api.Header{Name: "Referrer-Policy", Value: "no-referrer"})
}

// form is the posted form (an empty one for other methods).
func form(req *api.Req) (map[string]string, []string) {
	if req.Method != "POST" {
		return map[string]string{}, nil
	}
	buf := req.BodyBytes()
	if len(buf) > maxForm {
		api.Fail(400, fmt.Sprintf("The form is over %d KB.", maxForm/1024))
	}
	return jsx.FromEntries(jsx.ParseForm(jsx.Decode(buf)))
}

// param is a value that is either a string or undefined.
type param struct {
	v  string
	ok bool
}

func withParams(uri string, f *fields, sep string) string {
	var pairs []jsx.Pair
	for _, k := range f.keys {
		if v := f.vals[k]; v != "" {
			pairs = append(pairs, jsx.Pair{K: k, V: v})
		}
	}
	q := jsx.FormString(pairs)
	switch {
	case sep == "#":
		return uri + "#" + q
	case strings.Contains(uri, "?"):
		return uri + "&" + q
	}
	return uri + "?" + q
}

func hostOf(uri string) string {
	u, ok := jsx.ParseURL(uri)
	if !ok {
		return ""
	}
	if h := u.Host(); h != "" {
		return h
	}
	return u.Protocol
}

func (s *service) authorize(req *api.Req) *api.Response {
	p := s.provider(req.Event.Vars["idpId"])
	pid := str(p, "id")
	posted, _ := form(req)
	q := map[string]string{}
	for _, k := range req.QS.Keys() {
		v, _ := req.QS.Get(k)
		q[k] = v
	}
	for k, v := range posted {
		q[k] = v
	}
	get := func(k string) (string, bool) { v, ok := q[k]; return v, ok }
	refuse := func(text, detail string) *api.Response {
		return html(400, notice("This sign-in cannot go on", text, detail, nil))
	}
	if _, ok := req.QS.Get("password"); ok {
		return refuse("A password must not be in the address. POST username and password as a form.", "")
	}
	clientID, _ := get("client_id")
	var c *ddb.Map
	if clientID != "" && jsx.Len(clientID) <= 128 {
		c = s.read(pid, "client#"+clientID)
	}
	if c == nil {
		return refuse("The client_id is not one of this provider's clients. Add it with idp/clients/save.", clientID)
	}
	redirectURI, _ := get("redirect_uri")
	if redirectURI == "" || !contains(list(c, "redirects"), redirectURI) {
		d := redirectURI
		if d == "" {
			d = "(none)"
		}
		return refuse("The redirect_uri is not one this client is registered with. It must match exactly. Add it with idp/clients/save.", d)
	}

	rt, _ := get("response_type")
	tparts := strings.Split(rt, " ")
	jsx.SortStrings(tparts)
	typ := strings.Join(tparts, " ")
	mode, _ := get("response_mode")
	if mode == "" {
		mode = "query"
		if strings.Contains(typ, "token") {
			mode = "fragment"
		}
	}
	state, hasState := get("state")
	back := func(params *fields) *way {
		f := &fields{}
		for _, k := range params.keys {
			f.add(k, params.vals[k])
		}
		if hasState {
			f.add("state", state)
		} else if _, ok := f.vals["state"]; !ok {
			f.keys = append(f.keys, "state")
			if f.vals == nil {
				f.vals = map[string]string{}
			}
			f.vals["state"] = ""
		}
		if mode == "form_post" {
			kept := &fields{}
			for _, k := range f.keys {
				if v := f.vals[k]; v != "" {
					kept.add(k, v)
				}
			}
			if kept.vals == nil {
				kept.vals = map[string]string{}
			}
			return &way{post: redirectURI, fields: kept}
		}
		sep := "?"
		if mode == "fragment" {
			sep = "#"
		}
		return &way{url: withParams(redirectURI, f, sep)}
	}
	host := hostOf(redirectURI)
	answer := func(params *fields) *api.Response {
		to := back(params)
		if to.url != "" {
			return redirect(to.url)
		}
		to.host = host
		return posting(postPage(to, submit))
	}
	errFields := func(code, text string) *fields {
		f := &fields{}
		f.add("error", code)
		f.add("error_description", text)
		return f
	}
	fail := func(code, text string) *api.Response {
		link := back(errFields(code, text))
		link.host = host
		return html(400, notice("This sign-in cannot go on", text, code, link))
	}

	if !contains(responseTypes, typ) {
		return fail("unsupported_response_type", "response_type must be one of: "+strings.Join(responseTypes, ", ")+".")
	}
	if !contains(responseModes, mode) {
		return fail("invalid_request", "response_mode must be one of: "+strings.Join(responseModes, ", ")+".")
	}
	if mode == "query" && strings.Contains(typ, "token") {
		return fail("invalid_request", "Tokens must not be in the query: use response_mode fragment or form_post.")
	}
	scopeIn, _ := get("scope")
	if scopeIn == "" {
		scopeIn = "openid"
	}
	scope := strings.Join(jsx.SplitWS(jsx.Trim(scopeIn)), " ")
	nonce, _ := get("nonce")
	if strings.Contains(typ, "id_token") && !hasOpenid(scope) {
		return fail("invalid_scope", "An ID token needs the scope openid.")
	}
	if strings.Contains(typ, "id_token") && nonce == "" {
		return fail("invalid_request", "A response_type with id_token needs a nonce.")
	}
	method, _ := get("code_challenge_method")
	if method == "" {
		method = "plain"
	}
	challenge, _ := get("code_challenge")
	if challenge != "" && method != "S256" && method != "plain" {
		return fail("invalid_request", "code_challenge_method must be S256 or plain.")
	}
	if strings.Contains(typ, "code") && isPublic(c) && challenge == "" {
		return fail("invalid_request", "A public client must use PKCE: code_challenge is missing.")
	}
	prompt, _ := get("prompt")
	if contains(strings.Split(prompt, " "), "none") {
		return fail("login_required", "prompt=none: this provider keeps no sign-in session, so a user must always sign in.")
	}

	methods := s.methodsOf(pid)
	acrValues, _ := get("acr_values")
	asked := meeting(methods, acrValues)
	show := func(status int, errText string) *api.Response {
		var opts []methodOption
		for _, m := range methods {
			says := ""
			if e := str(m, "error"); e != "" {
				says = "refuses: " + e
			} else {
				var bits []string
				if has(m, "amr") && len(list(m, "amr")) >= 0 {
					if j := strings.Join(list(m, "amr"), " "); j != "" || true {
						if j != "" {
							bits = append(bits, j)
						}
					}
				}
				if a := str(m, "acr"); a != "" {
					bits = append(bits, a)
				}
				if age := env.Int(m, "age", 0); age != 0 {
					bits = append(bits, fmt.Sprintf("%d s ago", age))
				}
				says = strings.Join(bits, ", ")
				if says == "" {
					says = "no amr or acr"
				}
			}
			opts = append(opts, methodOption{str(m, "method"), says})
		}
		f := &fields{}
		for _, k := range request {
			if v, ok := q[k]; ok {
				f.add(k, v)
			}
		}
		if f.vals == nil {
			f.vals = map[string]string{}
		}
		meets := ""
		if asked != nil {
			meets = str(asked, "method")
		}
		user := posted["username"]
		if user == "" {
			user = q["login_hint"]
		}
		cancel := back(errFields("access_denied", "The user cancelled."))
		return html(status, signIn(signInPage{
			methods: opts, chosen: posted["method"], asks: strings.Join(wants(acrValues), " "), meets: meets,
			action: issuerOf(req, pid) + "/authorize", client: str(c, "client"), host: host, err: errText,
			fields: f, user: user, cancel: cancel,
		}))
	}
	username, hasUser := posted["username"]
	password, hasPassword := posted["password"]
	if !hasUser && !hasPassword {
		return show(200, "")
	}
	u := s.checkPassword(p, username, password, hasUser)
	if u == nil {
		return show(401, "Unknown user name, or wrong password.")
	}

	m := s.signedInWith(pid, u, posted["method"], acrValues)
	if m.bad {
		return fail(m.err, m.text)
	}
	if m.err != "" {
		return answer(errFields(m.err, m.text))
	}
	g := grantInfo{sub: str(u, "sub"), client: str(c, "client"), scope: scope, nonce: nonce, how: m.how, authTime: m.authTime}
	code := ""
	if strings.Contains(typ, "code") {
		code = secret()
		it := ddb.NewMap("id", ddb.S("code:"+sha(code)), "part", ddb.S(pid), "client", ddb.S(g.client),
			"redirect", ddb.S(redirectURI), "sub", ddb.S(g.sub), "scope", ddb.S(scope))
		if nonce != "" {
			it.Set("nonce", ddb.S(nonce))
		} else if v, ok := q["nonce"]; ok {
			it.Set("nonce", ddb.S(v))
		}
		if challenge != "" {
			it.Set("challenge", ddb.S(challenge))
		}
		it.Set("method", ddb.S(method))
		it.Set("authTime", ddb.Int(m.authTime))
		if m.how != nil {
			it.Set("how", m.how.av())
		}
		it.Set("ttl", ddb.Int(s.now()+codeLife))
		s.write(it)
	}
	access := ""
	if contains(strings.Split(typ, " "), "token") {
		access = s.accessToken(req, p, g)
	}
	out := &fields{}
	if code != "" {
		out.add("code", code)
	} else {
		out.add("code", "")
	}
	if access != "" {
		out.add("access_token", access)
		out.add("token_type", "Bearer")
		out.add("expires_in", fmt.Sprint(env.Int(p, "life", 0)))
		out.add("scope", scope)
	}
	if strings.Contains(typ, "id_token") {
		out.add("id_token", s.idToken(req, p, u, g, access, code))
	}
	return answer(out)
}

// ------------------------------------------------------------------ OAuth endpoints

type oauthError struct {
	status  int
	code    string
	text    string
	headers []api.Header
}

func (s *service) oauth(fn func(*api.Req, *ddb.Map) *api.Response) api.Handler {
	return func(req *api.Req) (resp *api.Response) {
		p := s.provider(req.Event.Vars["idpId"])
		defer func() {
			if r := recover(); r != nil {
				e, ok := r.(*oauthError)
				if !ok {
					panic(r)
				}
				resp = api.RespondJS(e.status, jsonx.O("error", e.code, "error_description", e.text, "status", e.status), e.headers...)
			}
		}()
		return fn(req, p)
	}
}

func oerr(status int, code, text string, headers ...api.Header) *oauthError {
	return &oauthError{status, code, text, headers}
}

func invalidGrant(text string) *oauthError { return oerr(400, "invalid_grant", text) }

func formOnly(req *api.Req) map[string]string {
	if req.Method != "POST" {
		panic(oerr(405, "invalid_request", "POST a form (application/x-www-form-urlencoded).", api.Header{Name: "Allow", Value: "POST"}))
	}
	f, _ := form(req)
	return f
}

func (s *service) clientOf(req *api.Req, p *ddb.Map, d map[string]string) *ddb.Map {
	id, hasID := d["client_id"]
	given, hasGiven := d["client_secret"]
	auth, _ := req.Headers.Get("authorization")
	if m := basicRe.FindStringSubmatch(auth); m != nil {
		text := jsx.Decode(jose.B64Lenient(m[1]))
		u := utf16Units(text)
		i := indexUnits(u, ':')
		plain := func(x string) string {
			if v, ok := jsx.DecodeURIComponent(strings.ReplaceAll(x, "+", " ")); ok {
				return v
			}
			return x
		}
		if i < 0 {
			id, given = sliceUnits(u, 0, len(u)-1), text
		} else {
			id, given = sliceUnits(u, 0, i), sliceUnits(u, i+1, len(u))
		}
		hasID, hasGiven = true, true
		if strings.Contains(id, "%") {
			id = plain(id)
		}
		given = plain(given)
	}
	var c *ddb.Map
	if hasID && id != "" && jsx.Len(id) <= 128 {
		c = s.read(str(p, "id"), "client#"+id)
	}
	if c == nil || (!isPublic(c) && !(hasGiven && given != "" && jose.SameHash(sha(given), str(c, "secretHash")))) {
		panic(oerr(401, "invalid_client", "Unknown client, or wrong client secret.", api.Header{Name: "WWW-Authenticate", Value: `Basic realm="idp"`}))
	}
	return c
}

func (s *service) token(req *api.Req, p *ddb.Map) *api.Response {
	d := formOnly(req)
	c := s.clientOf(req, p, d)
	client := str(c, "client")
	pid := str(p, "id")
	now := s.now()
	scopeOr := func(dflt string) string {
		v := d["scope"]
		if v == "" {
			v = dflt
		}
		return strings.Join(jsx.SplitWS(jsx.Trim(v)), " ")
	}
	switch d["grant_type"] {
	case "authorization_code":
		var k *ddb.Map
		if code := d["code"]; code != "" {
			k = s.take("code:"+sha(code), pid)
		}
		if k == nil || env.Int(k, "ttl", 0) <= now {
			panic(invalidGrant("The code is unknown, already used, or older than 60 seconds."))
		}
		if str(k, "client") != client {
			panic(invalidGrant("The code was issued to another client."))
		}
		if ru, ok := d["redirect_uri"]; !ok || str(k, "redirect") != ru {
			panic(invalidGrant("redirect_uri is not the one the sign-in used."))
		}
		if has(k, "challenge") {
			v := d["code_verifier"]
			want := v
			if str(k, "method") == "S256" {
				want = sha64(v)
			}
			if !verifierRe.MatchString(v) || !jose.SameHash(want, str(k, "challenge")) {
				panic(invalidGrant("code_verifier does not match the code_challenge (PKCE)."))
			}
		} else if d["code_verifier"] != "" {
			panic(invalidGrant("code_verifier was sent, but the sign-in had no code_challenge."))
		}
		u := s.userBySub(pid, str(k, "sub"))
		if u == nil {
			panic(invalidGrant("The user has been deleted."))
		}
		return s.grant(req, p, u, grantInfo{client: client, scope: str(k, "scope"), nonce: str(k, "nonce"),
			authTime: env.Int(k, "authTime", 0), how: howOf(k)})
	case "refresh_token":
		key := ""
		if rt := d["refresh_token"]; rt != "" {
			key = "refresh:" + sha(rt)
		}
		var seen *ddb.Map
		if key != "" {
			seen = s.read(key, pid)
		}
		if seen == nil || env.Int(seen, "ttl", 0) <= now || str(seen, "client") != client {
			panic(invalidGrant("The refresh token is unknown, already used, expired, or another client's."))
		}
		if s.take(key, pid) == nil {
			panic(invalidGrant("The refresh token has already been used."))
		}
		u := s.userBySub(pid, str(seen, "sub"))
		if u == nil {
			panic(invalidGrant("The user has been deleted."))
		}
		want := scopeOr(str(seen, "scope"))
		have := strings.Split(str(seen, "scope"), " ")
		for _, x := range strings.Split(want, " ") {
			if !contains(have, x) {
				panic(oerr(400, "invalid_scope", "A refresh cannot add scopes."))
			}
		}
		return s.grant(req, p, u, grantInfo{client: client, scope: want, authTime: env.Int(seen, "authTime", 0), how: howOf(seen)})
	case "password":
		user, hasUser := d["username"]
		u := s.checkPassword(p, user, d["password"], hasUser)
		if u == nil {
			panic(invalidGrant("Unknown user name, or wrong password."))
		}
		m := s.signedInWith(pid, u, d["method"], d["acr_values"])
		if m.err != "" {
			panic(oerr(400, m.err, m.text))
		}
		return s.grant(req, p, u, grantInfo{client: client, scope: scopeOr("openid"), authTime: m.authTime, how: m.how})
	case "client_credentials":
		if isPublic(c) {
			panic(oerr(400, "unauthorized_client", "A public client cannot use client_credentials: it has no secret."))
		}
		sc := ""
		if d["scope"] != "" {
			sc = scopeOr("")
		}
		return api.RespondJS(200, jsonx.O("access_token", s.accessToken(req, p, grantInfo{sub: client, client: client, scope: sc}),
			"token_type", "Bearer", "expires_in", env.Int(p, "life", 0), "scope", sc))
	}
	panic(oerr(400, "unsupported_grant_type", "grant_type must be authorization_code, refresh_token, password or client_credentials."))
}

func (s *service) userinfo(req *api.Req, p *ddb.Map) *api.Response {
	auth, _ := req.Headers.Get("authorization")
	t := ""
	if m := bearerRe.FindStringSubmatch(auth); m != nil {
		t = m[1]
	} else {
		f, _ := form(req)
		t = f["access_token"]
	}
	no := func(status int, code, text string) *oauthError {
		return oerr(status, code, text, api.Header{Name: "WWW-Authenticate", Value: `Bearer error="` + code + `"`})
	}
	if t == "" {
		panic(no(401, "invalid_token", "Send the access token as Authorization: Bearer."))
	}
	c := s.readAccess(req, p, t)
	var u *ddb.Map
	if c != nil {
		if sub, ok := c.V("sub").(string); ok {
			u = s.userBySub(str(p, "id"), sub)
		}
	}
	if u == nil {
		panic(no(401, "invalid_token", "Not an access token of this provider's, or expired, revoked, or for no user."))
	}
	if !hasOpenid(c.V("scope").(string)) {
		panic(no(403, "insufficient_scope", "The access token does not have the scope openid."))
	}
	var h *how
	if jsx.Truthy(c.V("auth_time")) {
		h = &how{}
		if a, ok := c.V("amr").([]any); ok {
			h.hasAmr = true
			for _, x := range a {
				h.amr = append(h.amr, jsx.String(x))
			}
		}
		if a, ok := c.V("acr").(string); ok {
			h.acr = a
		}
	}
	out := withMethod(parseClaims(u), h).Copy()
	out.Set("sub", str(u, "sub"))
	return api.RespondJS(200, out)
}

func (s *service) introspect(req *api.Req, p *ddb.Map) *api.Response {
	d := formOnly(req)
	s.clientOf(req, p, d)
	tok := d["token"]
	if tok == "" {
		panic(oerr(400, "invalid_request", "token is missing."))
	}
	if r := s.read("refresh:"+sha(tok), str(p, "id")); r != nil && env.Int(r, "ttl", 0) > s.now() {
		return api.RespondJS(200, jsonx.O("active", true, "token_type", "refresh_token", "sub", str(r, "sub"),
			"client_id", str(r, "client"), "scope", str(r, "scope"), "exp", env.Int(r, "ttl", 0)))
	}
	c := s.readAccess(req, p, tok)
	if c == nil {
		return api.RespondJS(200, jsonx.O("active", false))
	}
	out := jsonx.O("active", true, "token_type", "Bearer")
	for _, k := range jsonx.JSKeyOrder(c.Keys()) {
		out.Set(k, c.V(k))
	}
	return api.RespondJS(200, out)
}

func (s *service) revoke(req *api.Req, p *ddb.Map) *api.Response {
	d := formOnly(req)
	c := s.clientOf(req, p, d)
	tok := d["token"]
	if tok == "" {
		panic(oerr(400, "invalid_request", "token is missing."))
	}
	pid := str(p, "id")
	key := "refresh:" + sha(tok)
	if r := s.read(key, pid); r != nil && str(r, "client") == str(c, "client") {
		s.remove(key, pid)
	}
	if a := s.readToken(req, p, tok, false); a != nil && jsx.Truthy(a.V("jti")) && a.V("client_id") == str(c, "client") {
		it := ddb.NewMap("id", ddb.S("revoked:"+jsx.String(a.V("jti"))), "part", ddb.S(pid))
		if exp, ok := jsx.Number(a.V("exp")); ok {
			it.Set("ttl", ddb.N(jsonx.JSNumber(exp)))
		}
		s.write(it)
	}
	return api.RespondJS(200, jsonx.O())
}

func (s *service) logout(req *api.Req) *api.Response {
	p := s.provider(req.Event.Vars["idpId"])
	q := map[string]string{}
	for _, k := range req.QS.Keys() {
		v, _ := req.QS.Get(k)
		q[k] = v
	}
	f, _ := form(req)
	for k, v := range f {
		q[k] = v
	}
	to := q["post_logout_redirect_uri"]
	var hint *jsonx.Obj
	if h := q["id_token_hint"]; h != "" {
		hint = s.readToken(req, p, h, true)
	}
	if to == "" {
		return html(200, notice("Signed out", "You have been signed out.", "", nil))
	}
	id := q["client_id"]
	if id == "" && hint != nil {
		id = jsx.String(hint.V("aud"))
		if _, ok := hint.Get("aud"); !ok {
			id = ""
		}
	}
	var c *ddb.Map
	if id != "" && jsx.Len(id) <= 128 {
		c = s.read(str(p, "id"), "client#"+id)
	}
	if c == nil || !contains(list(c, "logouts"), to) {
		return html(400, notice("Signed out, but not sent back",
			"The post_logout_redirect_uri is not registered for this client, or neither client_id nor a valid id_token_hint says which client it is. Add it with logout= in idp/clients/save.",
			to, nil))
	}
	sf := &fields{}
	if st, ok := q["state"]; ok {
		sf.add("state", st)
	}
	url := withParams(to, sf, "?")
	url = strings.TrimSuffix(strings.TrimSuffix(url, "?"), "&")
	if strings.HasSuffix(url, "?") || strings.HasSuffix(url, "&") {
		url = url[:len(url)-1]
	}
	if hint != nil && hint.V("aud") == str(c, "client") {
		if exp, ok := jsx.Number(hint.V("exp")); ok && exp > float64(s.now()) {
			return redirect(url)
		}
	}
	return html(200, notice("Signed out", "You have been signed out.", "", &way{url: url, host: hostOf(to)}))
}

// ------------------------------------------------------------------ UTF-16 helpers for Basic credentials

func utf16Units(s string) []rune { return []rune(s) }

func indexUnits(u []rune, c rune) int {
	for i, r := range u {
		if r == c {
			return i
		}
	}
	return -1
}

func sliceUnits(u []rune, a, b int) string {
	if b < a {
		b = a
	}
	if b > len(u) {
		b = len(u)
	}
	return string(u[a:b])
}

var _ = sort.Strings
