// Package lists ports the Node.js lists service (lists.js, lists_vars.js,
// lists_register.js, lists_import.js, lists_page.js, lists_store.js).
package lists

import (
	"crypto/rand"
	"fmt"
	"math"
	"math/big"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf16"

	"helperapi/internal/api"
	"helperapi/internal/ddb"
	"helperapi/internal/env"
	"helperapi/internal/jsonx"
)

var reserved = []string{"key", "index", "createdTime"}

type service struct {
	e      *env.Env
	secret string // signs the local presigned POST policies
}

// ------------------------------------------------------------------ JS values <-> DynamoDB

// toAV is the DocumentClient marshaller (removeUndefinedValues, allowImpreciseNumbers).
func toAV(v any) *ddb.AV {
	switch x := v.(type) {
	case nil:
		return ddb.Null()
	case string:
		return ddb.S(x)
	case bool:
		return ddb.Bool(x)
	case float64:
		return ddb.N(jsonx.JSNumber(x))
	case int64:
		return ddb.Int(x)
	case int:
		return ddb.Int(int64(x))
	case []any:
		items := make([]*ddb.AV, len(x))
		for i, e := range x {
			items[i] = toAV(e)
		}
		return ddb.L(items...)
	case *jsonx.Obj:
		m := ddb.NewMap()
		for _, k := range jsonx.JSKeyOrder(x.Keys()) {
			m.Set(k, toAV(x.V(k)))
		}
		return ddb.M(m)
	}
	panic(fmt.Sprintf("lists: cannot marshal %T", v))
}

// fromAV is the unmarshaller with wrapNumbers: Number.
func fromAV(a *ddb.AV) any {
	if a == nil {
		return nil
	}
	switch a.K {
	case ddb.KS:
		return a.S
	case ddb.KN:
		return a.Float()
	case ddb.KBOOL:
		return a.Bool
	case ddb.KNULL:
		return nil
	case ddb.KL:
		out := make([]any, len(a.L))
		for i, e := range a.L {
			out[i] = fromAV(e)
		}
		return out
	case ddb.KM:
		return mapObj(a.M)
	case ddb.KSS:
		out := make([]any, len(a.SS))
		for i, s := range a.SS {
			out[i] = s
		}
		return out
	case ddb.KNS:
		out := make([]any, len(a.SS))
		for i, s := range a.SS {
			out[i] = ddb.N(s).Float()
		}
		return out
	}
	return nil
}

func mapObj(m *ddb.Map) *jsonx.Obj {
	o := jsonx.O()
	if m == nil {
		return o
	}
	for _, k := range jsonx.JSKeyOrder(m.Keys()) {
		o.Set(k, fromAV(m.Get(k)))
	}
	return o
}

// num is Number(x): undefined -> NaN.
func num(m *ddb.Map, name string) float64 {
	if m == nil {
		return math.NaN()
	}
	a := m.Get(name)
	if a == nil {
		return math.NaN()
	}
	switch a.K {
	case ddb.KN:
		return a.Float()
	case ddb.KS:
		return api.JSNumberParse(api.JSTrim(a.S))
	case ddb.KNULL:
		return 0
	case ddb.KBOOL:
		if a.Bool {
			return 1
		}
		return 0
	}
	return math.NaN()
}

// numOr is Number(x ?? d).
func numOr(m *ddb.Map, name string, d float64) float64 {
	if m == nil {
		return d
	}
	a := m.Get(name)
	if a == nil || a.K == ddb.KNULL {
		return d
	}
	return num(m, name)
}

// numOrNull is x === undefined ? null : Number(x).
func numOrNull(m *ddb.Map, name string) any {
	if m == nil || m.Get(name) == nil {
		return nil
	}
	return num(m, name)
}

func attrOrNull(m *ddb.Map, name string) any {
	if m == nil {
		return nil
	}
	a := m.Get(name)
	if a == nil || a.K == ddb.KNULL {
		return nil
	}
	return fromAV(a)
}

func truthy(m *ddb.Map, name string) bool {
	if m == nil {
		return false
	}
	a := m.Get(name)
	if a == nil {
		return false
	}
	switch a.K {
	case ddb.KN:
		f := a.Float()
		return f != 0 && !math.IsNaN(f)
	case ddb.KS:
		return a.S != ""
	case ddb.KBOOL:
		return a.Bool
	case ddb.KNULL:
		return false
	}
	return true
}

func str(m *ddb.Map, name string) string {
	if m == nil {
		return ""
	}
	if a := m.Get(name); a != nil {
		if a.K == ddb.KS {
			return a.S
		}
		if a.K == ddb.KN {
			return jsonx.JSNumber(a.Float())
		}
	}
	return ""
}

func nowS(e *env.Env) int64 { return e.NowS() }

func utf16Len(s string) int { return len(utf16.Encode([]rune(s))) }

// jsSlice is s.slice(0, n) in UTF-16 units (a split pair becomes U+FFFD).
func jsSlice(s string, n int) string {
	u := utf16.Encode([]rune(s))
	if len(u) <= n {
		return s
	}
	return string(utf16.Decode(u[:n]))
}

func pkFor(key string, meta *ddb.Map, index float64) string {
	if truthy(meta, "shards") {
		shards := num(meta, "shards")
		return fmt.Sprintf("%s#%s#%s", key, str(meta, "gen"), jsonx.JSNumber(math.Mod(index, shards)))
	}
	return key
}

func present(key string, row *ddb.Map) any {
	if row == nil {
		return nil
	}
	out := jsonx.O()
	if d := row.Get("data"); d != nil && d.K == ddb.KM {
		out.Update(mapObj(d.M))
	}
	out.Set("key", key)
	out.Set("index", num(row, "index"))
	out.Set("createdTime", numOrNull(row, "createdTime"))
	return out
}

func isCondFail(err error) bool { return err != nil && ddb.IsConditionFailed(err) }

func must(err error) { env.MustNode(err) }

func respond(status int, obj any, extra ...api.Header) *api.Response {
	return api.RespondJS(status, obj, extra...)
}

func names(kv ...string) map[string]string {
	m := map[string]string{}
	for i := 0; i < len(kv); i += 2 {
		m[kv[i]] = kv[i+1]
	}
	return m
}

func vals(kv ...any) map[string]*ddb.AV {
	m := map[string]*ddb.AV{}
	for i := 0; i < len(kv); i += 2 {
		m[kv[i].(string)] = toAV(kv[i+1])
	}
	return m
}

func recKey(key string, index any) *ddb.Map {
	return ddb.NewMap("key", ddb.S(key), "index", toAV(index))
}

// ------------------------------------------------------------------ codes

const codeChars = "ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"

func randString(n int) string {
	var out []byte
	for len(out) < n {
		buf := make([]byte, n+8)
		rand.Read(buf)
		for _, b := range buf {
			if b < 252 {
				out = append(out, codeChars[int(b)%36])
				if len(out) == n {
					break
				}
			}
		}
	}
	return string(out)
}

func (s *service) codes(req *api.Req) *api.Response {
	return respond(200, jsonx.O("rand3", randString(3), "rand4", randString(4), "rand6", randString(6),
		"rand8", randString(8), "rand10", randString(10)))
}

// ------------------------------------------------------------------ push / pop

func (s *service) push(req *api.Req) *api.Response {
	key := req.Key("key")
	data := jsonx.O()
	q := req.Event.Query
	for _, k := range q.Keys() {
		lk := strings.ToLower(k)
		if lk == "key" {
			continue
		}
		for _, r := range reserved {
			if strings.ToLower(r) == lk {
				api.Fail(400, fmt.Sprintf("'%s' cannot be a record field: every record already has %s.", k, strings.Join(reserved, ", ")),
					"reserved", []any{"key", "index", "createdTime"}, "received", k)
			}
		}
		v, _ := q.Get(k)
		data.Set(k, v)
	}
	meta, err := s.e.DB.UpdateItem(ddb.UpdateInput{Table: env.ListsTable, Key: recKey(key, 0),
		Update:       "ADD #c :one SET #n = if_not_exists(#n, :one)",
		Expr:         ddb.Expr{Names: names("#c", "count", "#n", "nextPop"), Values: vals(":one", 1)},
		ReturnValues: "ALL_NEW"})
	must(err)
	index := num(meta, "count")
	created := nowS(s.e)
	row := ddb.NewMap("key", ddb.S(pkFor(key, meta, index)), "index", toAV(index), "data", toAV(data), "createdTime", ddb.Int(created))
	_, err = s.e.DB.PutItem(ddb.PutInput{Table: env.ListsTable, Item: row})
	must(err)
	return respond(200, jsonx.O("key", key, "index", index, "createdTime", created, "count", index, "record", present(key, row)))
}

func (s *service) getRecord(key string, meta *ddb.Map, index float64) *ddb.Map {
	for attempt := 0; attempt < 8; attempt++ {
		if attempt > 0 {
			time.Sleep(time.Duration(100*attempt) * time.Millisecond)
		}
		it, err := s.e.DB.GetItem(ddb.GetInput{Table: env.ListsTable, Key: recKey(pkFor(key, meta, index), index), ConsistentRead: true})
		must(err)
		if it != nil {
			return it
		}
	}
	return nil
}

func (s *service) pop(req *api.Req) *api.Response {
	key := req.Key("key")
	meta, err := s.e.DB.UpdateItem(ddb.UpdateInput{Table: env.ListsTable, Key: recKey(key, 0),
		Update: "ADD #n :one", Condition: "attribute_exists(#n) AND #n <= #c",
		Expr:         ddb.Expr{Names: names("#n", "nextPop", "#c", "count"), Values: vals(":one", 1)},
		ReturnValues: "ALL_OLD"})
	if isCondFail(err) {
		return respond(200, jsonx.O("key", key, "exhausted", true, "index", nil, "record", nil,
			"message", "No more records to pop. Use lists/reset to start over."))
	}
	must(err)
	index := num(meta, "nextPop")
	count := num(meta, "count")
	item := s.getRecord(key, meta, index)
	out := jsonx.O("key", key, "exhausted", false, "index", index, "count", count, "remaining", count-index, "record", present(key, item))
	if item == nil {
		out.Set("missing", true)
		out.Set("message", "Record "+jsonx.JSNumber(index)+" was claimed but never written (its push failed). Call pop again.")
	}
	return respond(200, out)
}

func (s *service) cyclepop(req *api.Req) *api.Response {
	key := req.Key("key")
	meta, err := s.e.DB.UpdateItem(ddb.UpdateInput{Table: env.ListsTable, Key: recKey(key, 0),
		Update: "ADD #n :one", Condition: "attribute_exists(#n) AND #c > :zero",
		Expr:         ddb.Expr{Names: names("#n", "nextPop", "#c", "count"), Values: vals(":one", 1, ":zero", 0)},
		ReturnValues: "ALL_OLD"})
	if isCondFail(err) {
		return respond(200, jsonx.O("key", key, "exhausted", true, "empty", true, "index", nil, "count", 0, "pass", nil, "record", nil,
			"message", "No records for this key. Push or import some first; cyclepop never runs out after that."))
	}
	must(err)
	n := math.Max(1, num(meta, "nextPop"))
	count := num(meta, "count")
	index := math.Mod(n-1, count) + 1
	pass := math.Floor((n-1)/count) + 1
	item := s.getRecord(key, meta, index)
	out := jsonx.O("key", key, "exhausted", false, "index", index, "count", count, "pass", pass,
		"wrapped", pass > 1 && index == 1, "remaining", count-index, "record", present(key, item))
	if item == nil {
		out.Set("missing", true)
		out.Set("message", "Record "+jsonx.JSNumber(index)+" was claimed but never written (its push failed). Call cyclepop again.")
	}
	return respond(200, out)
}

func (s *service) meta(key string) *ddb.Map {
	it, err := s.e.DB.GetItem(ddb.GetInput{Table: env.ListsTable, Key: recKey(key, 0)})
	must(err)
	return it
}

func randomInt(lo, hi int64) int64 { // [lo, hi)
	n, _ := rand.Int(rand.Reader, big.NewInt(hi-lo))
	return lo + n.Int64()
}

func (s *service) random(req *api.Req) *api.Response {
	key := req.Key("key")
	meta := s.meta(key)
	count := numOr(meta, "count", 0)
	if !(count >= 1) {
		return respond(200, jsonx.O("key", key, "empty", true, "count", 0, "index", nil, "record", nil, "message", "No records for this key."))
	}
	if count >= 1<<48 {
		panic(&api.Internal{Type: "RangeError", Err: fmt.Errorf("The value of \"max\" is out of range")})
	}
	index := float64(randomInt(1, int64(count)+1))
	item := s.getRecord(key, meta, index)
	return respond(200, jsonx.O("key", key, "empty", false, "count", count, "index", index, "record", present(key, item)))
}

// ------------------------------------------------------------------ list

const listBudget = 4 * 1024 * 1024
const listWindow = 1000

func (s *service) queryRange(pk string, lo, hi float64) []*ddb.Map {
	var items []*ddb.Map
	in := ddb.QueryInput{Table: env.ListsTable, KeyCondition: "#k = :k AND #i BETWEEN :lo AND :hi",
		Expr: ddb.Expr{Names: names("#k", "key", "#i", "index"), Values: vals(":k", pk, ":lo", lo, ":hi", hi)}}
	for {
		page, err := s.e.DB.Query(in)
		must(err)
		items = append(items, page.Items...)
		if page.LastEvaluatedKey == nil {
			return items
		}
		in.ExclusiveStartKey = page.LastEvaluatedKey
	}
}

// jsInteger is common.js Req.integer() keeping JS number semantics (Infinity defaults).
func jsInteger(req *api.Req, name string, dflt float64, lo float64, whole ...bool) float64 {
	n, ok := req.JSInt(name, dflt, len(whole) > 0 && whole[0])
	if !ok {
		return dflt
	}
	if n < lo {
		return lo
	}
	return n
}

func (s *service) list(req *api.Req) *api.Response {
	key := req.Key("key")
	start := jsInteger(req, "start", 1, 1, true)
	limit := jsInteger(req, "limit", math.Inf(1), 1)
	meta := s.meta(key)
	count := numOr(meta, "count", 0)
	var nextPop any
	if meta != nil {
		nextPop = numOr(meta, "nextPop", 1)
	}
	last := math.Min(count, start+limit-1)
	records := []any{}
	used := 0
	truncated := false
	var nextStart any
	for lo := start; lo <= last && !truncated; lo += listWindow {
		hi := math.Min(last, lo+listWindow-1)
		var items []*ddb.Map
		if truthy(meta, "shards") {
			shards := int(num(meta, "shards"))
			for sh := 0; sh < shards; sh++ {
				items = append(items, s.queryRange(fmt.Sprintf("%s#%s#%d", key, str(meta, "gen"), sh), lo, hi)...)
			}
			sort.SliceStable(items, func(i, j int) bool { return num(items[i], "index") < num(items[j], "index") })
		} else {
			for _, it := range s.queryRange(key, lo, hi) {
				if num(it, "index") > 0 {
					items = append(items, it)
				}
			}
		}
		for _, it := range items {
			out := present(key, it)
			size := utf16Len(jsonx.JS(out)) + 64
			if used+size > listBudget && len(records) > 0 {
				truncated = true
				nextStart = num(it, "index")
				break
			}
			used += size
			records = append(records, out)
		}
	}
	if !truncated && last < count {
		nextStart = last + 1
	}
	var importRef any
	if r := attrOrNull(meta, "importRef"); r != nil && r != "" {
		importRef = r
	}
	return respond(200, jsonx.O("key", key, "count", count, "nextPop", nextPop, "start", start, "returned", len(records),
		"truncated", truncated, "nextStart", nextStart, "importRef", importRef, "records", records))
}

// ------------------------------------------------------------------ reset / clear

func (s *service) reset(req *api.Req) *api.Response {
	key := req.Key("key")
	upd, err := s.e.DB.UpdateItem(ddb.UpdateInput{Table: env.ListsTable, Key: recKey(key, 0),
		Update: "SET #n = :one", Condition: "attribute_exists(#c)",
		Expr:         ddb.Expr{Names: names("#n", "nextPop", "#c", "count"), Values: vals(":one", 1)},
		ReturnValues: "ALL_NEW"})
	if isCondFail(err) {
		return respond(200, jsonx.O("key", key, "reset", false, "count", 0, "nextPop", nil, "message", "Nothing to reset; the key has no records."))
	}
	must(err)
	return respond(200, jsonx.O("key", key, "reset", true, "count", num(upd, "count"), "nextPop", 1,
		"message", "Pointer reset; the next pop returns index 1."))
}

func (s *service) clear(req *api.Req) *api.Response {
	key := req.Key("key")
	meta := s.meta(key)
	var keys []*ddb.Map
	in := ddb.QueryInput{Table: env.ListsTable, KeyCondition: "#k = :key", Projection: "#k, #i",
		Expr: ddb.Expr{Names: names("#k", "key", "#i", "index"), Values: vals(":key", key)}}
	for {
		page, err := s.e.DB.Query(in)
		must(err)
		for _, it := range page.Items {
			keys = append(keys, ddb.NewMap("key", it.Get("key"), "index", it.Get("index")))
		}
		if page.LastEvaluatedKey == nil {
			break
		}
		in.ExclusiveStartKey = page.LastEvaluatedKey
	}
	sort.SliceStable(keys, func(i, j int) bool { return num(keys[i], "index") < num(keys[j], "index") })
	deleted := 0
	for i := 0; i < len(keys); i += 25 {
		group := keys[i:min(i+25, len(keys))]
		reqs := make([]ddb.WriteRequest, len(group))
		for j, k := range group {
			reqs[j] = ddb.WriteRequest{Delete: k}
			if num(k, "index") > 0 {
				deleted++
			}
		}
		must(s.e.DB.BatchWriteItem(env.ListsTable, reqs))
	}
	msg := "Nothing to clear; the key has no records."
	if meta != nil {
		msg = "All records for this key removed."
	}
	out := jsonx.O("key", key, "cleared", meta != nil, "deleted", deleted, "backgroundDelete", 0, "message", msg)
	if truthy(meta, "shards") {
		gen, shards := str(meta, "gen"), int(num(meta, "shards"))
		s.background(func() { s.deleteGeneration(key, gen, shards, graceMs) })
		out.Set("backgroundDelete", numOr(meta, "count", 0)-float64(deleted))
		out.Set("message", "Key cleared: it reads as empty now. Its imported records are being deleted in the background.")
	}
	return respond(200, out)
}

// ------------------------------------------------------------------ vars

const maxName = 256
const maxWaitVars = 20

var pollMs = []int{250, 250, 500, 500, 1000}

func varName(req *api.Req) string {
	name := req.Required("name")
	if utf16Len(name) > maxName {
		api.Fail(400, fmt.Sprintf("'name' must be %d characters or fewer.", maxName))
	}
	return name
}

func (s *service) varsSet(req *api.Req) *api.Response {
	key := req.Key("key")
	name := varName(req)
	value, ok := req.QS.Get("value")
	if !ok {
		api.Fail(400, "Missing required query parameter 'value'.")
	}
	saved := nowS(s.e)
	_, err := s.e.DB.PutItem(ddb.PutInput{Table: env.VarsTable, Item: ddb.NewMap("key", ddb.S(key), "name", ddb.S(name),
		"value", ddb.S(value), "savedTime", ddb.Int(saved))})
	must(err)
	return respond(200, jsonx.O("key", key, "name", name, "value", value, "savedTime", saved))
}

func (s *service) readVar(key, name string) *ddb.Map {
	it, err := s.e.DB.GetItem(ddb.GetInput{Table: env.VarsTable, Key: ddb.NewMap("key", ddb.S(key), "name", ddb.S(name)), ConsistentRead: true})
	must(err)
	return it
}

func shape(key, name string, item *ddb.Map) *jsonx.Obj {
	var v any
	if item != nil {
		v = attrOrNull(item, "value")
		if item.Get("value") == nil {
			v = nil
		}
	}
	return jsonx.O("key", key, "name", name, "value", v, "savedTime", numOrNull(item, "savedTime"))
}

func varValue(it *ddb.Map) (string, bool) {
	if it == nil {
		return "", false
	}
	a := it.Get("value")
	if a == nil || a.K != ddb.KS {
		return "", false
	}
	return a.S, true
}

func (s *service) varsGet(req *api.Req) *api.Response {
	key := req.Key("key")
	name := varName(req)
	equals, hasEquals := req.QS.Get("equals")
	w, waitGiven := req.QS.Get("wait")
	waitGiven = waitGiven && api.JSTrim(w) != ""
	wait, _ := req.Integer("wait", api.IntOpts{Default: int64(0), Lo: api.I64(0), Hi: api.I64(maxWaitVars)})

	item := s.readVar(key, name)
	if !hasEquals && !waitGiven {
		if item == nil {
			api.Fail(404, "Variable not found.", "key", key, "name", name)
		}
		return respond(200, shape(key, name, item))
	}
	started := time.Now()
	deadline := started.Add(time.Duration(wait) * time.Second)
	startVal, startHas := varValue(item)
	done := func(it *ddb.Map) bool {
		if hasEquals {
			v, has := varValue(it)
			if it != nil && has && v == equals {
				return true
			}
			// (it ? it.value : null) !== startValue
			return has != startHas || v != startVal
		}
		return it != nil
	}
	for i := 0; !done(item) && time.Now().Before(deadline); i++ {
		d := time.Duration(pollMs[min(i, len(pollMs)-1)]) * time.Millisecond
		if left := time.Until(deadline); left < d {
			d = max(0, left)
		}
		time.Sleep(d)
		item = s.readVar(key, name)
	}
	out := shape(key, name, item)
	out.Set("exists", item != nil)
	if hasEquals {
		v, has := varValue(item)
		out.Set("equals", equals)
		out.Set("matched", item != nil && has && v == equals)
	}
	out.Set("waitedMs", time.Since(started).Milliseconds())
	return respond(200, out)
}

func (s *service) varsList(req *api.Req) *api.Response {
	key := req.Key("key")
	variables := []any{}
	in := ddb.QueryInput{Table: env.VarsTable, KeyCondition: "#k = :key",
		Expr: ddb.Expr{Names: names("#k", "key"), Values: vals(":key", key)}}
	for {
		page, err := s.e.DB.Query(in)
		must(err)
		for _, v := range page.Items {
			variables = append(variables, jsonx.O("name", attrOrNull(v, "name"), "value", attrOrNull(v, "value"),
				"savedTime", numOrNull(v, "savedTime")))
		}
		if page.LastEvaluatedKey == nil {
			break
		}
		in.ExclusiveStartKey = page.LastEvaluatedKey
	}
	return respond(200, jsonx.O("key", key, "count", len(variables), "variables", variables))
}

// ------------------------------------------------------------------ counters

var nameRe = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
var intRe = regexp.MustCompile(`^[+-]?[0-9]+$`)

const maxStep = 1000000000000000

func counterName(req *api.Req) string {
	name := req.TextOr("name", "default")
	if !nameRe.MatchString(name) {
		api.Fail(400, "'name' must be 1-64 characters of letters, digits, '.', '_' or '-'.", "received", name)
	}
	return name
}

func (s *service) countersAdd(req *api.Req) *api.Response {
	key := req.Key("key")
	name := counterName(req)
	raw := req.TextOr("increment", "1")
	if !intRe.MatchString(raw) {
		api.Fail(400, "'increment' must be a whole number. Negative values are allowed; fractions are not.", "received", raw)
	}
	inc := api.JSNumberParse(raw)
	if math.Abs(inc) > 9007199254740991 || math.Abs(inc) > maxStep {
		api.Fail(400, fmt.Sprintf("'increment' must be between -%d and %d.", maxStep, maxStep), "received", raw)
	}
	if inc == 0 {
		inc = 0 // -0
	}
	upd, err := s.e.DB.UpdateItem(ddb.UpdateInput{Table: env.CountersTable, Key: ddb.NewMap("key", ddb.S(key), "name", ddb.S(name)),
		Update:       "ADD #v :inc SET #u = :now",
		Expr:         ddb.Expr{Names: names("#v", "value", "#u", "updatedTime"), Values: vals(":inc", inc, ":now", nowS(s.e))},
		ReturnValues: "ALL_NEW"})
	must(err)
	return respond(200, jsonx.O("key", key, "name", name, "increment", inc, "value", num(upd, "value"), "updatedTime", num(upd, "updatedTime")))
}

func (s *service) countersGet(req *api.Req) *api.Response {
	key := req.Key("key")
	name := counterName(req)
	it, err := s.e.DB.GetItem(ddb.GetInput{Table: env.CountersTable, Key: ddb.NewMap("key", ddb.S(key), "name", ddb.S(name))})
	must(err)
	if it == nil {
		return respond(200, jsonx.O("key", key, "name", name, "value", 0, "exists", false, "updatedTime", nil))
	}
	return respond(200, jsonx.O("key", key, "name", name, "value", numOr(it, "value", 0), "exists", true,
		"updatedTime", numOrNull(it, "updatedTime")))
}

// ------------------------------------------------------------------ cleanup register

const maxValueLen = 1024
const maxNoteLen = 1024
const listCap = 5000

func (s *service) cleanupPush(req *api.Req) *api.Response {
	key := req.Key("key")
	value, ok := req.QS.Get("value")
	if !ok || value == "" {
		api.Fail(400, "Missing required query parameter 'value' - the identifier of the record that will need removing.")
	}
	if utf16Len(value) > maxValueLen {
		api.Fail(400, fmt.Sprintf("'value' must be %d characters or fewer.", maxValueLen))
	}
	upd, err := s.e.DB.UpdateItem(ddb.UpdateInput{Table: env.CleanupTable, Key: recKey(key, 0),
		Update:       "ADD #c :one SET #n = if_not_exists(#n, :one)",
		Expr:         ddb.Expr{Names: names("#c", "count", "#n", "nextClean"), Values: vals(":one", 1)},
		ReturnValues: "ALL_NEW"})
	must(err)
	index := num(upd, "count")
	saved := nowS(s.e)
	item := ddb.NewMap("key", ddb.S(key), "index", toAV(index), "value", ddb.S(value), "savedTime", ddb.Int(saved))
	var note any
	if n, ok := req.QS.Get("note"); ok && n != "" {
		note = jsSlice(n, maxNoteLen)
		item.Set("note", ddb.S(note.(string)))
	}
	_, err = s.e.DB.PutItem(ddb.PutInput{Table: env.CleanupTable, Item: item})
	must(err)
	return respond(200, jsonx.O("key", key, "index", index, "value", value, "note", note, "savedTime", saved, "registered", true))
}

func (s *service) cleanupPop(req *api.Req) *api.Response {
	key := req.Key("key")
	upd, err := s.e.DB.UpdateItem(ddb.UpdateInput{Table: env.CleanupTable, Key: recKey(key, 0),
		Update: "ADD #n :one", Condition: "attribute_exists(#n) AND #n <= #c",
		Expr:         ddb.Expr{Names: names("#n", "nextClean", "#c", "count"), Values: vals(":one", 1)},
		ReturnValues: "UPDATED_OLD"})
	if isCondFail(err) {
		return respond(200, jsonx.O("key", key, "exhausted", true, "index", nil, "value", nil, "message", "Nothing left to clean up for this key."))
	}
	must(err)
	claimed := num(upd, "nextClean")
	removed := nowS(s.e)
	var rec *ddb.Map
	for attempt := 0; attempt < 8 && rec == nil; attempt++ {
		if attempt > 0 {
			time.Sleep(time.Duration(100*attempt) * time.Millisecond)
		}
		r, err := s.e.DB.UpdateItem(ddb.UpdateInput{Table: env.CleanupTable, Key: recKey(key, claimed),
			Update: "SET #r = :now", Condition: "attribute_exists(#i)",
			Expr:         ddb.Expr{Names: names("#r", "removedTime", "#i", "index"), Values: vals(":now", removed)},
			ReturnValues: "ALL_NEW"})
		if isCondFail(err) {
			continue
		}
		must(err)
		rec = r
	}
	if rec == nil {
		return respond(200, jsonx.O("key", key, "exhausted", false, "index", claimed, "value", nil,
			"message", "Register entry missing; call again for the next one."))
	}
	return respond(200, jsonx.O("key", key, "exhausted", false, "index", claimed, "value", fromAV(rec.Get("value")),
		"note", attrOrNull(rec, "note"), "savedTime", num(rec, "savedTime"), "removedTime", removed))
}

func (s *service) cleanupList(req *api.Req) *api.Response {
	key := req.Key("key")
	wanted := strings.ToLower(req.TextOr("status", "all"))
	if wanted != "all" && wanted != "pending" && wanted != "removed" {
		api.Fail(400, "'status' must be all, pending or removed.", "allowed", []any{"all", "pending", "removed"}, "received", wanted)
	}
	var meta *ddb.Map
	type rec struct {
		index float64
		o     *jsonx.Obj
		gone  bool
	}
	var records []rec
	truncated := false
	in := ddb.QueryInput{Table: env.CleanupTable, KeyCondition: "#k = :k",
		Expr: ddb.Expr{Names: names("#k", "key"), Values: vals(":k", key)}}
	for {
		page, err := s.e.DB.Query(in)
		must(err)
		for _, it := range page.Items {
			if num(it, "index") == 0 {
				meta = it
				continue
			}
			rt := numOrNull(it, "removedTime")
			records = append(records, rec{num(it, "index"), jsonx.O("index", num(it, "index"), "value", attrOrNull(it, "value"),
				"note", attrOrNull(it, "note"), "savedTime", numOrNull(it, "savedTime"), "removedTime", rt), rt != nil})
		}
		in.ExclusiveStartKey = page.LastEvaluatedKey
		if in.ExclusiveStartKey != nil && len(records) >= listCap {
			truncated = true
			break
		}
		if in.ExclusiveStartKey == nil {
			break
		}
	}
	sort.SliceStable(records, func(i, j int) bool { return records[i].index < records[j].index })
	removed := 0
	filtered := []any{}
	for _, r := range records {
		if r.gone {
			removed++
		}
		if wanted == "all" || (wanted == "removed") == r.gone {
			filtered = append(filtered, r.o)
		}
	}
	saved, nextPop := 0.0, 1.0
	if meta != nil {
		saved = numOr(meta, "count", 0)
		nextPop = numOr(meta, "nextClean", 1)
	}
	return respond(200, jsonx.O("key", key, "saved", saved, "removed", removed, "pending", len(records)-removed,
		"nextPop", nextPop, "filter", wanted, "returned", len(filtered), "truncated", truncated, "records", filtered))
}

// ------------------------------------------------------------------ service

// New is the lists service.
func New(e *env.Env) *api.Service {
	b := make([]byte, 20)
	rand.Read(b)
	s := &service{e: e, secret: fmt.Sprintf("%x", b)}
	theService = s
	routes := map[string]api.Handler{
		"push": s.push, "pop": s.pop, "cyclepop": s.cyclepop, "random": s.random, "list": s.list,
		"reset": s.reset, "clear": s.clear, "codes": s.codes,
		"vars/set": s.varsSet, "vars/get": s.varsGet, "vars/list": s.varsList,
		"counters/add": s.countersAdd, "counters/get": s.countersGet,
		"cleanup/push": s.cleanupPush, "cleanup/pop": s.cleanupPop, "cleanup/list": s.cleanupList,
		"upload": s.uploadPage, "upload/url": s.uploadURL, "import": s.doImport, "import/status": s.importStatus,
	}
	return &api.Service{Name: "lists", Flavor: api.Node, Routes: routes, Index: func() *jsonx.Obj {
		return jsonx.O("description", "Keyed test-data queues (push/pop/random), run variables, atomic counters, "+
			"a cleanup register, and bulk CSV/JSON import.")
	}}
}

var theService *service
