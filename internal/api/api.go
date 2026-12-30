// Package api reproduces the request/response plumbing the reference
// services share (src/common.py and src/common.js) and the parts of API
// Gateway's Lambda proxy integration they depend on: the event (lower-cased
// parameter names, last value wins, base64 for binary media types), the
// response headers (CORS, Cache-Control, X-Build), the uniform error shape,
// AWS id scrubbing, and the last-resort 500.
package api

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"log"
	"math"
	"net/url"
	"regexp"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"helperapi/internal/jsonx"
)

// ---------------------------------------------------------------- build stamp

// Build mirrors common.build_info(): the same for every service.
var Build = struct {
	Version      string
	Build        string
	Commit       any // string or nil
	DeployedTime any // int64 or nil
}{Version: "1.7.0", Build: "dev", Commit: nil, DeployedTime: nil}

// BuildInfo is {'version','build','commit','deployedTime'}.
func BuildInfo() *jsonx.Obj {
	return jsonx.O("version", Build.Version, "build", Build.Build, "commit", Build.Commit,
		"deployedTime", Build.DeployedTime)
}

// ---------------------------------------------------------------- params

// Params is an ordered name -> value list (last value wins, first position kept).
type Params struct {
	keys []string
	vals map[string]string
}

// NewParams makes an empty list.
func NewParams() *Params { return &Params{vals: map[string]string{}} }

// Set adds or replaces.
func (p *Params) Set(k, v string) {
	if _, ok := p.vals[k]; !ok {
		p.keys = append(p.keys, k)
	}
	p.vals[k] = v
}

// Get returns a value.
func (p *Params) Get(k string) (string, bool) {
	if p == nil {
		return "", false
	}
	v, ok := p.vals[k]
	return v, ok
}

// Keys returns the names in order.
func (p *Params) Keys() []string {
	if p == nil {
		return nil
	}
	return append([]string(nil), p.keys...)
}

// Len is the number of names.
func (p *Params) Len() int {
	if p == nil {
		return 0
	}
	return len(p.keys)
}

// ParseQuery splits a raw query string the way API Gateway fills
// queryStringParameters (form decoding: '+' is a space).
func ParseQuery(raw string) *Params {
	p := NewParams()
	for _, part := range strings.Split(raw, "&") {
		if part == "" {
			continue
		}
		k, v, _ := strings.Cut(part, "=")
		dk, err := url.QueryUnescape(k)
		if err != nil {
			dk = k
		}
		dv, err := url.QueryUnescape(v)
		if err != nil {
			dv = v
		}
		p.Set(dk, dv)
	}
	return p
}

// ---------------------------------------------------------------- event

// Event is what API Gateway hands a function.
type Event struct {
	Method    string
	Path      string // the request path, e.g. /v1/lists/push
	Proxy     string // {proxy+} below the service (the action), raw case
	Query     *Params
	Headers   *Params // names as received
	Body      []byte  // nil when there is none
	IsBase64  bool
	SourceIP  string
	RequestID string
	BaseURL   string            // https://host/v1 as the caller addressed it (or the configured one)
	Vars      map[string]string // set by a service's own routing (jwtId, idpId)
	RootURL   string
}

// HasBody is Python's bool(event['body']).
func (e *Event) HasBody() bool { return len(e.Body) > 0 }

// NewRequestID makes an API Gateway-like request id.
func NewRequestID() string {
	b := make([]byte, 16)
	rand.Read(b)
	h := hex.EncodeToString(b)
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

// ---------------------------------------------------------------- response

// Header is one response header.
type Header struct{ Name, Value string }

// Response is a Lambda proxy response.
type Response struct {
	Status  int
	Headers []Header
	Body    []byte
}

// SetHeader adds or replaces a header.
func (r *Response) SetHeader(name, value string) {
	for i, h := range r.Headers {
		if strings.EqualFold(h.Name, name) {
			r.Headers[i].Value = value
			return
		}
	}
	r.Headers = append(r.Headers, Header{name, value})
}

// HeaderValue returns a header.
func (r *Response) HeaderValue(name string) string {
	for _, h := range r.Headers {
		if strings.EqualFold(h.Name, name) {
			return h.Value
		}
	}
	return ""
}

var cors = []Header{
	{"Access-Control-Allow-Origin", "*"},
	{"Access-Control-Allow-Methods", "GET,POST,PUT,PATCH,DELETE,OPTIONS,HEAD"},
	// '*' does not cover Authorization (Fetch standard): a page needs it named to call idp userinfo.
	{"Access-Control-Allow-Headers", "*, Authorization"},
	{"Access-Control-Expose-Headers", "*"},
}

// Raw is common.raw(): a body with a content type.
func Raw(status int, body []byte, contentType string, extra ...Header) *Response {
	r := &Response{Status: status, Body: body}
	r.SetHeader("Content-Type", contentType)
	r.SetHeader("Cache-Control", "no-store")
	for _, h := range cors {
		r.SetHeader(h.Name, h.Value)
	}
	r.SetHeader("X-Build", Build.Build)
	for _, h := range extra {
		r.SetHeader(h.Name, h.Value)
	}
	return r
}

// RespondPy is common.respond() in Python: json.dumps(indent=2, ensure_ascii=False).
func RespondPy(status int, obj any, extra ...Header) *Response {
	return Raw(status, []byte(jsonx.Py(obj)), "application/json; charset=utf-8", extra...)
}

// RespondJS is common.respond() in Node: JSON.stringify(obj, null, 2).
func RespondJS(status int, obj any, extra ...Header) *Response {
	return Raw(status, []byte(jsonx.JS(obj)), "application/json; charset=utf-8", extra...)
}

// ---------------------------------------------------------------- errors

// ApiError is raised (panicked) anywhere in a handler for a uniform error body.
type ApiError struct {
	Status  int
	Message string
	Extra   *jsonx.Obj
}

func (e *ApiError) Error() string { return e.Message }

// Fail panics with an ApiError; extra is name/value pairs.
func Fail(status int, message string, extra ...any) {
	panic(&ApiError{Status: status, Message: message, Extra: jsonx.O(extra...)})
}

// Err builds an ApiError without raising it.
func Err(status int, message string, extra ...any) *ApiError {
	return &ApiError{Status: status, Message: message, Extra: jsonx.O(extra...)}
}

// Internal is an unexpected fault: errorType (and code) only reach the caller.
type Internal struct {
	Type string
	Code string
	Err  error
}

func (e *Internal) Error() string {
	if e.Err != nil {
		return e.Type + ": " + e.Err.Error()
	}
	return e.Type
}

var arnRe = regexp.MustCompile(`arn:aws[a-z-]*:[A-Za-z0-9-]*:[A-Za-z0-9-]*:(\d{12})?:[^\s"',;)]*`)

// Scrub replaces AWS ARNs and 12-digit account ids.
func Scrub(s string) string {
	s = arnRe.ReplaceAllString(s, "<aws-resource>")
	var b strings.Builder
	i := 0
	for i < len(s) {
		if s[i] >= '0' && s[i] <= '9' {
			j := i
			for j < len(s) && s[j] >= '0' && s[j] <= '9' {
				j++
			}
			if j-i == 12 {
				b.WriteString("<account>")
			} else {
				b.WriteString(s[i:j])
			}
			i = j
			continue
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}

func scrubValue(v any) any {
	switch x := v.(type) {
	case string:
		return Scrub(x)
	case *jsonx.Obj:
		o := jsonx.O()
		for _, k := range x.Keys() {
			o.Set(k, scrubValue(x.V(k)))
		}
		return o
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = scrubValue(e)
		}
		return out
	}
	return v
}

var scrubKeys = map[string]bool{"error": true, "detail": true, "hint": true, "message": true}

// ErrorBody is {"error": ..., "status": N, ...extra}.
func ErrorBody(status int, message string, extra *jsonx.Obj) *jsonx.Obj {
	body := jsonx.O("error", Scrub(message), "status", status)
	for _, k := range extra.Keys() {
		v := extra.V(k)
		if scrubKeys[k] {
			v = scrubValue(v)
		}
		body.Set(k, v)
	}
	return body
}

// Flavor selects Python or Node behaviour for a service.
type Flavor int

const (
	Python Flavor = iota
	Node
)

// ErrorResponse renders an ApiError.
func ErrorResponse(f Flavor, e *ApiError) *Response {
	body := ErrorBody(e.Status, e.Message, e.Extra)
	if f == Node {
		return RespondJS(e.Status, body)
	}
	return RespondPy(e.Status, body)
}

// Handler is one action.
type Handler func(r *Req) *Response

// Service is one v1 service.
type Service struct {
	Name   string
	Flavor Flavor
	Routes map[string]Handler
	Index  func() *jsonx.Obj   // extra fields for GET /v1/<service>
	Route  func(*Event) *Event // rewrites an event before routing (jwt and idp public addresses)
}

// Run routes an event to a route, like common.run().
func (s *Service) Run(ev *Event) (resp *Response) {
	defer func() {
		if rec := recover(); rec != nil {
			resp = Recover(s.Flavor, ev, rec)
		}
	}()
	if s.Route != nil {
		ev = s.Route(ev)
	}
	if strings.ToUpper(ev.Method) == "OPTIONS" {
		return Raw(204, []byte{}, "text/plain")
	}
	req := NewReq(ev, s.Name, s.Flavor)
	if req.Action == "" {
		body := jsonx.O("service", s.Name, "actions", s.actions())
		if s.Index != nil {
			body.Update(s.Index())
		}
		if s.Flavor == Node {
			return RespondJS(200, body)
		}
		return RespondPy(200, body)
	}
	fn, ok := s.Routes[req.Action]
	if !ok {
		return ErrorResponse(s.Flavor, Err(404, fmt.Sprintf("Unknown action '%s' for service '%s'.", req.Action, s.Name),
			"actions", s.actions()))
	}
	return fn(req)
}

func (s *Service) actions() []any {
	var names []string
	for k := range s.Routes {
		names = append(names, k)
	}
	sort.Strings(names)
	out := make([]any, len(names))
	for i, n := range names {
		out[i] = n
	}
	return out
}

// Recover turns a panic into the response the reference would give.
func Recover(f Flavor, ev *Event, rec any) *Response {
	switch x := rec.(type) {
	case *ApiError:
		return ErrorResponse(f, x)
	case *Internal:
		return InternalError(f, ev, x.Type, x.Code, x)
	case error:
		return InternalError(f, ev, "Exception", "", x)
	default:
		return InternalError(f, ev, "Exception", "", fmt.Errorf("%v", rec))
	}
}

// InternalError is the last-resort 500.
func InternalError(f Flavor, ev *Event, errType, code string, err error) *Response {
	rid := ev.RequestID
	log.Printf("INTERNAL_ERROR requestId=%s %v\n%s", rid, err, debug.Stack())
	extra := jsonx.O("errorType", errType)
	if code != "" {
		extra.Set("code", code)
	}
	if rid != "" {
		extra.Set("requestId", rid)
	}
	msg := "Internal error. The details are in the service log"
	if rid != "" {
		msg += " under this requestId."
	} else {
		msg += "."
	}
	return ErrorResponse(f, &ApiError{Status: 500, Message: msg, Extra: extra})
}

// ---------------------------------------------------------------- request

// Req is the parsed request (common.Req).
type Req struct {
	Event   *Event
	Service string
	Flavor  Flavor
	Method  string
	Action  string
	QS      *Params // lower-cased names
	Headers *Params // lower-cased names
}

// NewReq parses an event.
func NewReq(ev *Event, service string, f Flavor) *Req {
	r := &Req{Event: ev, Service: service, Flavor: f}
	r.Method = strings.ToUpper(ev.Method)
	if r.Method == "" {
		r.Method = "GET"
	}
	var parts []string
	for _, p := range strings.Split(strings.ToLower(ev.Proxy), "/") {
		if p != "" {
			parts = append(parts, p)
		}
	}
	r.Action = strings.Join(parts, "/")
	r.QS = NewParams()
	for _, k := range ev.Query.Keys() {
		v, _ := ev.Query.Get(k)
		r.QS.Set(strings.ToLower(k), v)
	}
	r.Headers = NewParams()
	for _, k := range ev.Headers.Keys() {
		v, _ := ev.Headers.Get(k)
		r.Headers.Set(strings.ToLower(k), v)
	}
	return r
}

// Has reports whether a (lower-case) parameter was sent.
func (r *Req) Has(name string) bool {
	_, ok := r.QS.Get(name)
	return ok
}

// Get is req.get(name): the raw value, ok=false when absent.
func (r *Req) Get(name string) (string, bool) { return r.QS.Get(name) }

// Header returns a request header (lower-case name).
func (r *Req) Header(name string) string {
	v, _ := r.Headers.Get(name)
	return v
}

func pyStrip(s string) string {
	return strings.TrimFunc(s, func(c rune) bool {
		return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\v' || c == '\f' ||
			c == 0x1c || c == 0x1d || c == 0x1e || c == 0x1f || c == 0x85 || c == 0xa0 ||
			c == 0x1680 || (c >= 0x2000 && c <= 0x200a) || c == 0x2028 || c == 0x2029 ||
			c == 0x202f || c == 0x205f || c == 0x3000
	})
}

func jsTrim(s string) string {
	return strings.TrimFunc(s, func(c rune) bool {
		return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\v' || c == '\f' ||
			c == 0xa0 || c == 0xfeff || c == 0x1680 || (c >= 0x2000 && c <= 0x200a) ||
			c == 0x2028 || c == 0x2029 || c == 0x202f || c == 0x205f || c == 0x3000
	})
}

// Strip trims the way the service's language does.
func (r *Req) Strip(s string) string {
	if r.Flavor == Node {
		return jsTrim(s)
	}
	return pyStrip(s)
}

// Text is req.text(): a trimmed string, ok=false when absent or blank.
func (r *Req) Text(name string) (string, bool) {
	v, ok := r.QS.Get(name)
	if !ok || r.Strip(v) == "" {
		return "", false
	}
	return r.Strip(v), true
}

// TextOr returns Text or a default.
func (r *Req) TextOr(name, def string) string {
	if v, ok := r.Text(name); ok {
		return v
	}
	return def
}

// Required is req.text(name, required=True).
func (r *Req) Required(name string) string {
	v, ok := r.Text(name)
	if !ok {
		Fail(400, fmt.Sprintf("Missing required query parameter '%s'.", name))
	}
	return v
}

// TextOr64 is req.text_or64(): name=... or name64=<base64>. ok=false when neither.
func (r *Req) TextOr64(name string, required bool) (string, bool, bool) {
	if raw, ok := r.QS.Get(name + "64"); ok && raw != "" {
		b := B64Decode(raw)
		if !utf8.Valid(b) {
			Fail(400, fmt.Sprintf("'%s64' does not decode to UTF-8 text.", name))
		}
		return string(b), true, true
	}
	if v, ok := r.QS.Get(name); ok && v != "" {
		return v, false, true
	}
	if required {
		Fail(400, fmt.Sprintf("Missing required query parameter '%s' (or '%s64').", name, name))
	}
	return "", false, false
}

// KeyRe is the universal namespace/item key rule.
var KeyRe = regexp.MustCompile(`^[A-Za-z0-9+][A-Za-z0-9._:@+=-]{0,127}$`)

// KeyRule describes KeyRe.
const KeyRule = "1-128 characters: letters, digits and . _ - : @ + =, starting with " +
	"a letter, digit or + (send + as %2B in a query string)"

// Key is req.key(name, required=True).
func (r *Req) Key(name string) string {
	v, _ := r.KeyOpt(name, true)
	return v
}

// KeyOpt is req.key(name, required=...).
func (r *Req) KeyOpt(name string, required bool) (string, bool) {
	v, ok := r.Text(name)
	if !ok {
		if required {
			Fail(400, fmt.Sprintf("Missing required query parameter '%s'.", name))
		}
		return "", false
	}
	if !KeyRe.MatchString(v) {
		Fail(400, fmt.Sprintf("'%s' must be %s.", name, KeyRule), "received", v)
	}
	return v, true
}

var trueSet = map[string]bool{"1": true, "true": true, "yes": true, "on": true, "y": true, "t": true}
var falseSet = map[string]bool{"0": true, "false": true, "no": true, "off": true, "n": true, "f": true, "": true}

// Boolean is req.boolean(name, default).
func (r *Req) Boolean(name string, def bool) bool {
	v, ok := r.QS.Get(name)
	if !ok {
		return def
	}
	s := strings.ToLower(r.Strip(v))
	if trueSet[s] {
		return true
	}
	if falseSet[s] {
		if s == "" {
			return def
		}
		return false
	}
	Fail(400, fmt.Sprintf("'%s' must be true or false.", name), "received", v)
	return false
}

// IntOpts are the integer() bounds.
type IntOpts struct {
	Default any // int64 or nil
	Lo, Hi  *int64
	NoClamp bool
}

// I64 is a helper for bounds.
func I64(n int64) *int64 { return &n }

// Integer is req.integer() (Python: int(float(v)); Node: Math.trunc(Number(v))).
// Returns (value, present). The value is the default when absent.
func (r *Req) Integer(name string, o IntOpts) (int64, bool) {
	v, ok := r.QS.Get(name)
	if !ok || r.Strip(v) == "" {
		if d, ok := o.Default.(int64); ok {
			return d, false
		}
		if d, ok := o.Default.(int); ok {
			return int64(d), false
		}
		return 0, false
	}
	var n int64
	if r.Flavor == Node {
		f := JSNumberParse(jsTrim(v))
		if math.IsNaN(f) || math.IsInf(f, 0) {
			Fail(400, fmt.Sprintf("'%s' must be a whole number.", name), "received", v)
		}
		n = clampF(math.Trunc(f))
		if o.Lo != nil && n < *o.Lo {
			return *o.Lo, true
		}
		if o.Hi != nil && n > *o.Hi {
			return *o.Hi, true
		}
		return n, true
	}
	f, err := PyFloatParse(pyStrip(v))
	if err != nil {
		Fail(400, fmt.Sprintf("'%s' must be a whole number.", name), "received", v)
	}
	if math.IsInf(f, 0) {
		panic(&Internal{Type: "OverflowError", Err: fmt.Errorf("cannot convert float infinity to integer")})
	}
	if math.IsNaN(f) {
		Fail(400, fmt.Sprintf("'%s' must be a whole number.", name), "received", v)
	}
	n = clampF(math.Trunc(f))
	if o.Lo != nil && n < *o.Lo {
		if o.NoClamp {
			Fail(400, fmt.Sprintf("'%s' must be at least %d.", name, *o.Lo), "received", v)
		}
		n = *o.Lo
	}
	if o.Hi != nil && n > *o.Hi {
		if o.NoClamp {
			Fail(400, fmt.Sprintf("'%s' must be at most %d.", name, *o.Hi), "received", v)
		}
		n = *o.Hi
	}
	return n, true
}

func clampF(f float64) int64 {
	if f > 9.2e18 {
		return math.MaxInt64
	}
	if f < -9.2e18 {
		return math.MinInt64
	}
	return int64(f)
}

// Number is req.number(): float or ok=false when absent.
func (r *Req) Number(name string) (float64, bool) {
	v, ok := r.QS.Get(name)
	if !ok || pyStrip(v) == "" {
		return 0, false
	}
	f, err := PyFloatParse(pyStrip(v))
	if err != nil {
		Fail(400, fmt.Sprintf("'%s' must be a number.", name), "received", v)
	}
	return f, true
}

// JSInt is Node's req.integer() without lo/hi: Math.trunc(Number(v)), as a
// float64 so that large values read as JavaScript has them. With whole, a
// fraction is a 400. ok=false when absent or blank (the default is returned).
func (r *Req) JSInt(name string, dflt float64, whole bool) (float64, bool) {
	v, ok := r.QS.Get(name)
	if !ok || jsTrim(v) == "" {
		return dflt, false
	}
	given := JSNumberParse(jsTrim(v))
	n := math.Trunc(given)
	if math.IsNaN(n) || math.IsInf(n, 0) || (whole && n != given) {
		Fail(400, fmt.Sprintf("'%s' must be a whole number.", name), "received", v)
	}
	if n == 0 {
		n = 0 // -0 prints as 0 in JSON
	}
	return n, true
}

// BodyBytes is req.body_bytes().
func (r *Req) BodyBytes() []byte {
	if r.Event.Body == nil {
		return []byte{}
	}
	return r.Event.Body
}

// ---------------------------------------------------------------- number parsing

// PyFloatParse parses like Python's float(str) (already stripped).
func PyFloatParse(s string) (float64, error) {
	t := strings.ToLower(s)
	sign := 1.0
	body := t
	if strings.HasPrefix(body, "+") || strings.HasPrefix(body, "-") {
		if body[0] == '-' {
			sign = -1
		}
		body = body[1:]
	}
	switch body {
	case "inf", "infinity":
		return sign * math.Inf(1), nil
	case "nan":
		return math.NaN(), nil
	}
	// underscores are allowed only between digits
	if strings.Contains(body, "_") {
		for i := 0; i < len(body); i++ {
			if body[i] == '_' {
				if i == 0 || i == len(body)-1 || !isDigit(body[i-1]) || !isDigit(body[i+1]) {
					return 0, fmt.Errorf("could not convert string to float: %q", s)
				}
			}
		}
		body = strings.ReplaceAll(body, "_", "")
	}
	if body == "" {
		return 0, fmt.Errorf("could not convert string to float: %q", s)
	}
	for i := 0; i < len(body); i++ {
		c := body[i]
		if !(isDigit(c) || c == '.' || c == 'e' || c == '+' || c == '-') {
			return 0, fmt.Errorf("could not convert string to float: %q", s)
		}
	}
	if strings.HasPrefix(body, "e") || strings.Contains(body, "x") {
		return 0, fmt.Errorf("could not convert string to float: %q", s)
	}
	f, err := strconv.ParseFloat(body, 64)
	if err != nil {
		if ne, ok := err.(*strconv.NumError); ok && ne.Err == strconv.ErrRange {
			return sign * f, nil
		}
		return 0, fmt.Errorf("could not convert string to float: %q", s)
	}
	return sign * f, nil
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

// JSNumberParse is Number(string) for an already-trimmed string.
func JSNumberParse(s string) float64 {
	if s == "" {
		return 0
	}
	switch s {
	case "Infinity", "+Infinity":
		return math.Inf(1)
	case "-Infinity":
		return math.Inf(-1)
	}
	if len(s) > 2 && s[0] == '0' {
		base := 0
		switch s[1] {
		case 'x', 'X':
			base = 16
		case 'o', 'O':
			base = 8
		case 'b', 'B':
			base = 2
		}
		if base != 0 {
			n, err := strconv.ParseUint(s[2:], base, 64)
			if err != nil {
				return math.NaN()
			}
			return float64(n)
		}
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(isDigit(c) || c == '.' || c == 'e' || c == 'E' || c == '+' || c == '-') {
			return math.NaN()
		}
	}
	body := strings.TrimLeft(s, "+-")
	if body == "" || body == "." || strings.HasPrefix(strings.ToLower(body), "e") {
		return math.NaN()
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		if ne, ok := err.(*strconv.NumError); ok && ne.Err == strconv.ErrRange {
			return f
		}
		return math.NaN()
	}
	return f
}

// ---------------------------------------------------------------- base64

// B64Decode is common.b64decode(): standard or URL-safe, padding optional,
// characters outside the alphabet ignored (Python's non-strict decoder).
func B64Decode(s string) []byte {
	b, err := B64DecodeErr(s)
	if err != nil {
		Fail(400, "Value is not valid base64.")
	}
	return b
}

// B64DecodeErr decodes without raising.
func B64DecodeErr(s string) ([]byte, error) {
	t := strings.ReplaceAll(pyStrip(s), " ", "+")
	for i := 0; i < len(t); i++ {
		if t[i] >= 0x80 {
			return nil, fmt.Errorf("string argument should contain only ASCII characters")
		}
	}
	t += strings.Repeat("=", (4-len(t)%4)%4)
	return PyA2B(strings.NewReplacer("-", "+", "_", "/").Replace(t))
}

// PyA2B is binascii.a2b_base64(s) in its default (non-strict) mode: characters
// outside the alphabet are skipped, and enough '=' after two or three data
// characters ends the input.
func PyA2B(s string) ([]byte, error) {
	var out []byte
	quad, pads := 0, 0
	var left uint32
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '=' {
			if quad >= 2 {
				pads++
				if quad+pads >= 4 {
					return out, nil
				}
			}
			continue
		}
		var v uint32
		switch {
		case c >= 'A' && c <= 'Z':
			v = uint32(c - 'A')
		case c >= 'a' && c <= 'z':
			v = uint32(c-'a') + 26
		case c >= '0' && c <= '9':
			v = uint32(c-'0') + 52
		case c == '+':
			v = 62
		case c == '/':
			v = 63
		default:
			continue
		}
		pads = 0
		switch quad {
		case 0:
			left = v
			quad = 1
		case 1:
			out = append(out, byte(left<<2|v>>4))
			left = v & 0x0f
			quad = 2
		case 2:
			out = append(out, byte(left<<4|v>>2))
			left = v & 0x03
			quad = 3
		case 3:
			out = append(out, byte(left<<6|v))
			quad = 0
		}
	}
	if quad == 1 {
		return nil, fmt.Errorf("Invalid base64-encoded string: number of data characters (%d) cannot be 1 more than a multiple of 4", len(out)/3*4+1)
	}
	if quad != 0 {
		return nil, fmt.Errorf("Incorrect padding")
	}
	return out, nil
}

// B64Std is base64.b64encode().decode().
func B64Std(b []byte) string { return base64.StdEncoding.EncodeToString(b) }

// PyQuote is urllib.parse.quote(s, safe=safe).
func PyQuote(s, safe string) string {
	const hexd = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' ||
			c == '_' || c == '.' || c == '-' || c == '~' || (c < 0x80 && strings.IndexByte(safe, c) >= 0) {
			b.WriteByte(c)
			continue
		}
		b.WriteByte('%')
		b.WriteByte(hexd[c>>4])
		b.WriteByte(hexd[c&15])
	}
	return b.String()
}

// TokenHex is secrets.token_hex(n).
func TokenHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

// BoolOpt is req.boolean(name, None): set=false when absent or blank.
func (r *Req) BoolOpt(name string) (val bool, set bool) {
	v, ok := r.QS.Get(name)
	if !ok {
		return false, false
	}
	s := strings.ToLower(r.Strip(v))
	if trueSet[s] {
		return true, true
	}
	if falseSet[s] {
		return false, s != ""
	}
	Fail(400, fmt.Sprintf("'%s' must be true or false.", name), "received", v)
	return false, false
}

// JSTrim is String.prototype.trim.
func JSTrim(s string) string { return jsTrim(s) }
