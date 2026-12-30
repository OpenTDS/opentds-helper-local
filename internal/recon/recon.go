// Package recon ports src/recon.py: count-matched reconciliation of expected
// and confirmed records.
package recon

import (
	"fmt"
	"hash/crc32"
	"math/rand"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"helperapi/internal/api"
	"helperapi/internal/ddb"
	"helperapi/internal/env"
	"helperapi/internal/jsonx"
	"helperapi/internal/perf"
	"helperapi/internal/pyx"
)

const (
	schema        = 2
	shards        = 16
	retentionDays = 30
	maxValueBytes = 1000
	maxSuffix     = 64
	maxCandidates = 100
	maxRecords    = 20 // records kept one by one per side per group (counts are never capped)
	maxFields     = 50 // fields and info together
	maxFieldName  = 64
	maxFieldChars = 2000
	maxBatch      = 5000
	maxScan       = 250000 // groups read for fields= (an exact recount) and slower=
	maxLimit      = 1000
	maxWindow     = 10000
	maxClear      = 10000
	maxWait       = 20
	pollS         = 1.0
)

var states = []string{"matched", "mismatched", "reconciledByCount", "short", "over"}
var unreconciled = []string{"short", "over", "mismatched"}
var listStatuses = append(append([]string{}, states...), "unreconciled", "all")
var renamedStatus = map[string]string{"outstanding": "short", "unexpected": "over"}
var groupCounter = map[string]string{"matched": "gm", "mismatched": "gx", "reconciledByCount": "gr", "short": "gs", "over": "go"}

var writeParams = map[string]bool{"key": true, "value": true, "value64": true, "ignorecase": true, "suffix": true, "perfkey": true, "format": true, "info": true}
var otherParams = map[string]bool{"wait": true, "strict": true, "grace": true, "sla": true, "fields": true, "status": true, "start": true, "limit": true, "slower": true}

var counterNames = []string{"e", "c", "m", "o", "u", "x", "a", "gm", "gx", "gr", "gs", "go", "ln", "ls"}

func reservedList() []any {
	var all []string
	for k := range writeParams {
		all = append(all, k)
	}
	for k := range otherParams {
		all = append(all, k)
	}
	sort.Strings(all)
	out := make([]any, len(all))
	for i, s := range all {
		out[i] = s
	}
	return out
}

// Service is the recon service.
type Service struct {
	e    *env.Env
	perf *perf.Service

	// (group, side, key's creation time) whose record list is known to be
	// full, so a hot group is not sent a conditional write that must fail
	// (_full in recon.py; only an optimisation).
	mu   sync.Mutex
	full map[string]bool
}

// New builds recon; perf receives processing lag for perfkey=.
func New(e *env.Env, p *perf.Service) *Service {
	return &Service{e: e, perf: p, full: map[string]bool{}}
}

func (s *Service) nowMs() int64 { return s.e.NowMs() }

// ------------------------------------------------------------------ keys and values

func gpk(key string, shard int) string { return fmt.Sprintf("%s#G%d", key, shard) }
func spk(key string, shard int) string { return fmt.Sprintf("%s#S%d", key, shard) }
func mpk(key string) string            { return key + "#M" }
func gk(key, state string, shard int) string {
	return fmt.Sprintf("%s#%s#%d", key, state, shard)
}

func shardOf(match string) int { return int(crc32.ChecksumIEEE([]byte(match)) % shards) }

type config struct {
	ignorecase bool
	suffix     int
	expires    int64
	created    int64
}

func matchKey(value string, cfg *config) string {
	v := pyx.Strip(value)
	if cfg.ignorecase {
		v = pyx.Lower(v)
	}
	n := cfg.suffix
	if n > 0 && pyx.RuneLen(v) > n {
		return pyx.Tail(v, n)
	}
	return v
}

func at(where string) string {
	if where == "" {
		return ""
	}
	return " (" + where + ")"
}

func checkValue(value, where string) string {
	v := pyx.Strip(value)
	if v == "" {
		api.Fail(400, "value is empty"+at(where)+".",
			"hint", "value is the thing being reconciled, e.g. value=jane.doe@example.com")
	}
	if len(v) > maxValueBytes {
		api.Fail(400, fmt.Sprintf("value is longer than %d bytes%s.", maxValueBytes, at(where)))
	}
	return v
}

var tightASCII = jsonx.Style{ItemSep: ",", KeySep: ":", SortKeys: true, ASCII: true}

func fieldText(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case bool:
		if x {
			return "true"
		}
		return "false"
	case *jsonx.Obj, []any:
		return jsonx.Marshal(x, tightASCII)
	}
	return pyx.Strip(pyx.Str(v))
}

type pair struct {
	name string
	val  any
}

// fields is an ordered {name: text}.
type fields struct {
	keys []string
	vals map[string]string
}

func (f *fields) set(k, v string) {
	if f.vals == nil {
		f.vals = map[string]string{}
	}
	if _, ok := f.vals[k]; !ok {
		f.keys = append(f.keys, k)
	}
	f.vals[k] = v
}

func (f *fields) len() int { return len(f.keys) }

func cleanFields(pairs []pair, where string) *fields {
	out := &fields{}
	for _, p := range pairs {
		n := pyx.Lower(pyx.Strip(p.name))
		if n == "" {
			continue
		}
		if writeParams[n] || otherParams[n] {
			api.Fail(400, fmt.Sprintf("'%s' cannot be a field name%s.", n, at(where)), "reserved", reservedList())
		}
		if pyx.RuneLen(n) > maxFieldName {
			api.Fail(400, fmt.Sprintf("field name longer than %d characters%s.", maxFieldName, at(where)), "received", n)
		}
		t := fieldText(p.val)
		if t == "" {
			continue
		}
		if pyx.RuneLen(t) > maxFieldChars {
			api.Fail(400, fmt.Sprintf("field '%s' is longer than %d characters%s.", n, maxFieldChars, at(where)))
		}
		out.set(n, t)
	}
	if out.len() > maxFields {
		api.Fail(400, fmt.Sprintf("more than %d fields on one record%s.", maxFields, at(where)))
	}
	return out
}

// namesParam is a comma-separated list of field names, lower-cased; nil when not given.
func namesParam(req *api.Req, name string) []string {
	raw, ok := req.Text(name)
	if !ok {
		return nil
	}
	names := []string{}
	for _, part := range strings.Split(raw, ",") {
		n := pyx.Lower(pyx.Strip(part))
		if n != "" && !contains(names, n) {
			names = append(names, n)
		}
	}
	if len(names) == 0 {
		api.Fail(400, fmt.Sprintf("'%s' must name one or more fields, comma-separated.", name), "received", raw)
	}
	return names
}

// infoParam names the parameters (or body columns) kept and shown but never compared.
func infoParam(req *api.Req) []string {
	names := namesParam(req, "info")
	for _, n := range names {
		if writeParams[n] || otherParams[n] {
			api.Fail(400, fmt.Sprintf("info= cannot name '%s': it is not a field.", n), "reserved", reservedList(),
				"hint", "info= takes the NAMES of other parameters: &correlationid=abc123&info=correlationid")
		}
	}
	return names
}

// splitInfo is (fields to compare, information only).
func splitInfo(given *fields, info []string) (*fields, *fields) {
	f, i := &fields{}, &fields{}
	for _, k := range given.keys {
		if contains(info, k) {
			i.set(k, given.vals[k])
		} else {
			f.set(k, given.vals[k])
		}
	}
	return f, i
}

func (f *fields) av() *ddb.AV {
	m := ddb.NewMap()
	for _, k := range f.keys {
		m.Set(k, ddb.S(f.vals[k]))
	}
	return ddb.M(m)
}

// ------------------------------------------------------------------ comparison and state

func same(a, b string) bool {
	if a == b {
		return true
	}
	da, _, fa, oka := ddb.PyDecimal(a)
	db, _, fb, okb := ddb.PyDecimal(b)
	if !oka || !okb {
		return false
	}
	return fa && fb && da.Cmp(db) == 0
}

// fieldMap reads an 'ef'/'cf' attribute: nil when absent.
func fieldMap(it *ddb.Map, name string) map[string]string {
	if it == nil {
		return nil
	}
	a := it.Get(name)
	if a == nil || a.K != ddb.KM {
		return nil
	}
	out := map[string]string{}
	for _, k := range a.M.Keys() {
		out[k] = a.M.Get(k).S
	}
	return out
}

func differences(ef, cf map[string]string, names []string) []any {
	if names == nil {
		for k := range ef {
			if _, ok := cf[k]; ok {
				names = append(names, k)
			}
		}
		sort.Strings(names)
	}
	out := []any{}
	for _, n := range names {
		a, aok := ef[n]
		b, bok := cf[n]
		if !aok || !bok || !same(a, b) {
			var av, bv any
			if aok {
				av = a
			}
			if bok {
				bv = b
			}
			out = append(out, jsonx.O("field", n, "expected", av, "confirmed", bv))
		}
	}
	return out
}

func counts(it *ddb.Map) (int64, int64) {
	return env.Int(it, "e", 0), env.Int(it, "c", 0)
}

func stateFor(e, c int64, ef, cf map[string]string, flds []string) string {
	if e == 0 && c == 0 {
		return ""
	}
	if c < e {
		return "short"
	}
	if c > e {
		return "over"
	}
	if e == 1 {
		if len(differences(ef, cf, flds)) > 0 {
			return "mismatched"
		}
		return "matched"
	}
	return "reconciledByCount"
}

// sides are the two sides to compare. Naming fields explicitly also reaches info values.
func sides(it *ddb.Map, flds []string) (map[string]string, map[string]string) {
	ef, cf := fieldMap(it, "ef"), fieldMap(it, "cf")
	if flds == nil {
		return ef, cf
	}
	merge := func(info, f map[string]string) map[string]string {
		out := map[string]string{}
		for k, v := range info {
			out[k] = v
		}
		for k, v := range f {
			out[k] = v
		}
		return out
	}
	return merge(fieldMap(it, "ei"), ef), merge(fieldMap(it, "ci"), cf)
}

func stateOf(it *ddb.Map, flds []string) string {
	if it == nil || it.Len() == 0 {
		return ""
	}
	e, c := counts(it)
	ef, cf := sides(it, flds)
	return stateFor(e, c, ef, cf, flds)
}

// maxLatency is the slowest pairing in a group, ms from its first expectation;
// nil when nothing is paired. The first pairing is ct - et; lm holds a later
// one that was slower.
func maxLatency(it *ddb.Map) *int64 {
	if !it.Has("et") || !it.Has("ct") {
		return nil
	}
	v := env.Int(it, "ct", 0) - env.Int(it, "et", 0)
	if it.Has("lm") {
		v = max(v, env.Int(it, "lm", 0))
	}
	return &v
}

func outRecords(a *ddb.AV) []any {
	out := []any{}
	if a == nil || a.K != ddb.KL {
		return out
	}
	for _, x := range a.L {
		if x.K != ddb.KM {
			continue
		}
		r := jsonx.O("value", x.M.Get("v").S, "timestampMs", x.M.Get("t").Int64())
		for _, pr := range [][2]string{{"f", "fields"}, {"i", "info"}} {
			if m := x.M.Get(pr[0]); m != nil && m.K == ddb.KM && m.M.Len() > 0 {
				o := jsonx.O()
				for _, k := range m.M.Keys() {
					o.Set(k, m.M.Get(k).S)
				}
				r.Set(pr[1], o)
			}
		}
		out = append(out, r)
	}
	return out
}

func listLen(it *ddb.Map, name string) int {
	a := it.Get(name)
	if a == nil || a.K != ddb.KL {
		return 0
	}
	return len(a.L)
}

// outGiven is what each side was given beside the value: the first record's
// fields and info, and the records one by one when a side has more than one.
func outGiven(it *ddb.Map) *jsonx.Obj {
	e, c := counts(it)
	out := jsonx.O()
	for _, pr := range [][2]string{{"expectedFields", "ef"}, {"confirmedFields", "cf"}, {"expectedInfo", "ei"}, {"confirmedInfo", "ci"}} {
		if o := fieldsObj(it, pr[1]); o != nil {
			out.Set(pr[0], o)
		}
	}
	if e > 1 && listLen(it, "er") > 0 {
		out.Set("expectedRecords", outRecords(it.Get("er")))
	}
	if c > 1 && listLen(it, "cr") > 0 {
		out.Set("confirmedRecords", outRecords(it.Get("cr")))
	}
	return out
}

func tally(e, c int64, st string) map[string]int64 {
	out := map[string]int64{"m": min(e, c), "o": max(0, e-c), "u": max(0, c-e), "x": 0, "a": 0}
	if st == "mismatched" {
		out["x"] = 1
	}
	if max(e, c) > 1 {
		out["a"] = 1
	}
	if st != "" {
		out[groupCounter[st]] = 1
	}
	return out
}

func sortedValues(it *ddb.Map, name string) []string {
	a := it.Get(name)
	if a == nil || a.K != ddb.KSS {
		return []string{}
	}
	out := append([]string{}, a.SS...)
	sort.Strings(out)
	return out
}

func strsAny(a []string) []any {
	out := make([]any, len(a))
	for i, s := range a {
		out[i] = s
	}
	return out
}

func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func fieldsObj(it *ddb.Map, name string) *jsonx.Obj {
	a := it.Get(name)
	if a == nil || a.K != ddb.KM || a.M.Len() == 0 {
		return nil
	}
	o := jsonx.O()
	for _, k := range a.M.Keys() {
		o.Set(k, a.M.Get(k).S)
	}
	return o
}

func outGroup(it *ddb.Map, flds []string) *jsonx.Obj {
	e, c := counts(it)
	st := stateOf(it, flds)
	g := jsonx.O("value", env.Str(it, "SK", ""), "status", nullable(st), "expected", e, "confirmed", c)
	if st == "short" {
		g.Set("shortBy", e-c)
	}
	if st == "over" {
		g.Set("overBy", c-e)
	}
	ev, cv := sortedValues(it, "ev"), sortedValues(it, "cv")
	g.Set("candidates", strsAny(ev))
	if len(cv) > 0 {
		in := map[string]bool{}
		for _, v := range ev {
			in[v] = true
		}
		subset := true
		for _, v := range cv {
			if !in[v] {
				subset = false
			}
		}
		if !subset {
			g.Set("confirmedValues", strsAny(cv))
		}
	}
	if it.Has("et") {
		g.Set("expectedTime", pyFloorDiv(env.Int(it, "et", 0), 1000))
	}
	if it.Has("ct") {
		g.Set("confirmedTime", pyFloorDiv(env.Int(it, "ct", 0), 1000))
	}
	if it.Has("et") && it.Has("ct") {
		g.Set("latencyMs", env.Int(it, "ct", 0)-env.Int(it, "et", 0))
		g.Set("maxLatencyMs", *maxLatency(it))
	}
	g.Update(outGiven(it))
	if st == "mismatched" {
		ef, cf := sides(it, flds)
		g.Set("differences", differences(ef, cf, flds))
	}
	if k := env.Int(it, "k", 0); k != 0 {
		g.Set("checks", k)
	}
	return g
}

func pyFloorDiv(a, b int64) int64 {
	q := a / b
	if (a%b != 0) && ((a < 0) != (b < 0)) {
		q--
	}
	return q
}

// ------------------------------------------------------------------ key settings

func (s *Service) getItem(key *ddb.Map, consistent bool) *ddb.Map {
	it, err := s.e.DB.GetItem(ddb.GetInput{Table: env.ReconTable, Key: key, ConsistentRead: consistent})
	env.Must(err)
	return it
}

func mkey(key string) *ddb.Map { return ddb.NewMap("PK", ddb.S(mpk(key)), "SK", ddb.S("M")) }

type tri struct {
	set bool
	v   bool
}

func (s *Service) settings(key string, wantIC tri, wantSfx *int64, create bool) *config {
	it := s.getItem(mkey(key), true)
	if it == nil {
		if !create {
			return nil
		}
		now := s.e.NowS()
		sfx := int64(0)
		if wantSfx != nil {
			sfx = *wantSfx
		}
		exp := now + retentionDays*86400
		it = ddb.NewMap("PK", ddb.S(mpk(key)), "SK", ddb.S("M"), "ic", ddb.Bool(wantIC.set && wantIC.v),
			"sfx", ddb.Int(sfx), "schema", ddb.Int(schema), "created", ddb.Int(now), "exp", ddb.Int(exp), "ttl", ddb.Int(exp))
		_, err := s.e.DB.PutItem(ddb.PutInput{Table: env.ReconTable, Item: it, Condition: "attribute_not_exists(PK)"})
		if err != nil {
			if !ddb.IsConditionFailed(err) {
				env.Must(err)
			}
			it = s.getItem(mkey(key), true)
		}
	}
	if env.Int(it, "schema", 1) != schema {
		api.Fail(400, fmt.Sprintf("key '%s' was written by an earlier version of recon, which matched values one record each.", key),
			"hint", "use a new key (lists/codes gives you a random one), or recon/clear this one")
	}
	ic := false
	if a := it.Get("ic"); a != nil {
		ic = truthy(a)
	}
	cfg := &config{ignorecase: ic, suffix: int(env.Int(it, "sfx", 0)), expires: env.Int(it, "exp", 0), created: env.Int(it, "created", 0)}
	if wantIC.set && wantIC.v != cfg.ignorecase {
		v := "false"
		if cfg.ignorecase {
			v = "true"
		}
		api.Fail(400, fmt.Sprintf("key '%s' already matches values with ignorecase=%s.", key, v),
			"hint", "the first write to a key fixes ignorecase; recon/clear the key or use a new key to change it")
	}
	if wantSfx != nil && int(*wantSfx) != cfg.suffix {
		on := "whole values"
		if cfg.suffix != 0 {
			on = fmt.Sprintf("the last %d characters", cfg.suffix)
		}
		api.Fail(400, fmt.Sprintf("key '%s' already matches on %s.", key, on),
			"hint", "the first write to a key fixes suffix; recon/clear the key or use a new key")
	}
	if create && cfg.expires != 0 && float64(cfg.expires) < s.e.NowF() {
		api.Fail(400, fmt.Sprintf("key '%s' expired %d days after its first write.", key, retentionDays),
			"hint", "use a new key for this run (lists/codes gives you a random one)")
	}
	return cfg
}

func truthy(a *ddb.AV) bool {
	switch a.K {
	case ddb.KBOOL:
		return a.Bool
	case ddb.KNULL:
		return false
	case ddb.KS:
		return a.S != ""
	case ddb.KN:
		return !a.Dec().IsZero()
	}
	return true
}

// ------------------------------------------------------------------ writes

func (s *Service) updateGroup(key, match, side, value string, f, info *fields, ms, ttl int64, withValues, withRecord bool) (*ddb.Map, error) {
	shard := shardOf(match)
	mine, other := "e", "c"
	tkey, fkey, vkey, ikey, rkey := "et", "ef", "ev", "ei", "er"
	if side != "expect" {
		mine, other = "c", "e"
		tkey, fkey, vkey, ikey, rkey = "ct", "cf", "cv", "ci", "cr"
	}
	names := map[string]string{"#mine": mine, "#other": other, "#t": tkey, "#ttl": "ttl"}
	vals := map[string]*ddb.AV{":one": ddb.Int(1), ":zero": ddb.Int(0), ":ms": ddb.Int(ms), ":ttl": ddb.Int(ttl)}
	sets := []string{"#t = if_not_exists(#t, :ms)", "#ttl = :ttl"}
	adds := []string{"#mine :one", "#other :zero"}
	if f.len() > 0 {
		names["#f"] = fkey
		m := ddb.NewMap()
		for _, k := range f.keys {
			m.Set(k, ddb.S(f.vals[k]))
		}
		vals[":f"] = ddb.M(m)
		sets = append(sets, "#f = if_not_exists(#f, :f)")
	}
	if info.len() > 0 {
		names["#i"] = ikey
		vals[":i"] = info.av()
		sets = append(sets, "#i = if_not_exists(#i, :i)")
	}
	var conds []string
	if withRecord {
		rec := ddb.NewMap("v", ddb.S(value), "t", ddb.Int(ms))
		if f.len() > 0 {
			rec.Set("f", f.av())
		}
		if info.len() > 0 {
			rec.Set("i", info.av())
		}
		names["#r"] = rkey
		vals[":r"] = ddb.L(ddb.M(rec))
		vals[":none"] = ddb.L()
		vals[":rcap"] = ddb.Int(maxRecords)
		sets = append(sets, "#r = list_append(if_not_exists(#r, :none), :r)")
		conds = append(conds, "(attribute_not_exists(#r) OR size(#r) < :rcap)")
	}
	if withValues {
		names["#v"] = vkey
		vals[":v"] = ddb.SS(value)
		vals[":cap"] = ddb.Int(maxCandidates)
		adds = append(adds, "#v :v")
		conds = append(conds, "(attribute_not_exists(#v) OR size(#v) < :cap OR contains(#v, :val))")
		vals[":val"] = ddb.S(value)
	}
	cond := strings.Join(conds, " AND ")
	return s.e.DB.UpdateItem(ddb.UpdateInput{Table: env.ReconTable,
		Key:          ddb.NewMap("PK", ddb.S(gpk(key, shard)), "SK", ddb.S(match)),
		Update:       "SET " + strings.Join(sets, ", ") + " ADD " + strings.Join(adds, ", "),
		Condition:    cond,
		Expr:         ddb.Expr{Names: names, Values: vals},
		ReturnValues: "ALL_NEW"})
}

func isValidation(err error) bool {
	de, ok := err.(*ddb.Error)
	return ok && de.Code == "ValidationException"
}

type writeResult struct {
	res   *jsonx.Obj
	match string
	delta map[string]int64
	lat   *int64
}

// addRecord counts the record, keeping as much of it as fits: itself and its
// value, then only its value, then neither. A refused update wrote nothing, so
// it is counted once.
func (s *Service) addRecord(key string, cfg *config, match, side, value string, f, info *fields, ms int64) *ddb.Map {
	full := fmt.Sprintf("%s\x00%s\x00%s\x00%d", key, match, side, cfg.created)
	tries := [][2]bool{{true, false}, {false, false}}
	s.mu.Lock()
	known := s.full[full]
	s.mu.Unlock()
	if !known {
		tries = append([][2]bool{{true, true}}, tries...)
	}
	rkey := "er"
	if side != "expect" {
		rkey = "cr"
	}
	for _, t := range tries {
		nw, err := s.updateGroup(key, match, side, value, f, info, ms, cfg.expires, t[0], t[1])
		if err != nil {
			// A list is full, or the item would grow past DynamoDB's 400 KB.
			if !t[0] || (!ddb.IsConditionFailed(err) && !isValidation(err)) {
				env.Must(err)
			}
			continue
		}
		if listLen(nw, rkey) >= maxRecords {
			s.mu.Lock()
			if len(s.full) > 10000 {
				s.full = map[string]bool{}
			}
			s.full[full] = true
			s.mu.Unlock()
		}
		return nw
	}
	return nil
}

func (s *Service) groupMax(key string, shard int, match string, lat int64) {
	_, err := s.e.DB.UpdateItem(ddb.UpdateInput{Table: env.ReconTable,
		Key:       ddb.NewMap("PK", ddb.S(gpk(key, shard)), "SK", ddb.S(match)),
		Update:    "SET #lm = :v",
		Condition: "attribute_exists(PK) AND (attribute_not_exists(#lm) OR #lm < :v)",
		Expr:      ddb.Expr{Names: map[string]string{"#lm": "lm"}, Values: map[string]*ddb.AV{":v": ddb.Int(lat)}}})
	if err != nil && !ddb.IsConditionFailed(err) {
		env.Must(err)
	}
}

func (s *Service) writeOne(key string, cfg *config, side, value string, f, info *fields, ms int64) writeResult {
	match := matchKey(value, cfg)
	shard := shardOf(match)
	nw := s.addRecord(key, cfg, match, side, value, f, info, ms)
	e1, c1 := counts(nw)
	e0, c0 := e1, c1-1
	if side == "expect" {
		e0, c0 = e1-1, c1
	}
	ef1, cf1 := fieldMap(nw, "ef"), fieldMap(nw, "cf")
	ef0, cf0 := ef1, cf1
	if side == "expect" && e0 == 0 {
		ef0 = nil
	}
	if side == "confirm" && c0 == 0 {
		cf0 = nil
	}
	st0, st1 := stateFor(e0, c0, ef0, cf0, nil), stateFor(e1, c1, ef1, cf1, nil)

	delta := map[string]int64{}
	if side == "expect" {
		delta["e"] = 1
	} else {
		delta["c"] = 1
	}
	before, after := tally(e0, c0, st0), tally(e1, c1, st1)
	keys := map[string]bool{}
	for k := range before {
		keys[k] = true
	}
	for k := range after {
		keys[k] = true
	}
	for k := range keys {
		if d := after[k] - before[k]; d != 0 {
			delta[k] += d
		}
	}

	if env.Str(nw, "st", "\x00") != st1 {
		_, err := s.e.DB.UpdateItem(ddb.UpdateInput{Table: env.ReconTable,
			Key:       ddb.NewMap("PK", ddb.S(gpk(key, shard)), "SK", ddb.S(match)),
			Update:    "SET #st = :st, #gk = :gk, #gt = :ms",
			Condition: "#e = :e AND #c = :c",
			Expr: ddb.Expr{Names: map[string]string{"#st": "st", "#gk": "gk", "#gt": "gt", "#e": "e", "#c": "c"},
				Values: map[string]*ddb.AV{":st": ddb.S(st1), ":gk": ddb.S(gk(key, st1, shard)), ":ms": ddb.Int(ms),
					":e": ddb.Int(e1), ":c": ddb.Int(c1)}}})
		if err != nil && !ddb.IsConditionFailed(err) {
			env.Must(err)
		}
	}

	var lat *int64
	if min(e1, c1) > min(e0, c0) && nw.Has("et") && nw.Has("ct") {
		var l int64
		if side == "confirm" {
			l = ms - env.Int(nw, "et", 0)
		} else {
			l = env.Int(nw, "ct", 0) - ms
		}
		lat = &l
		// A later pairing under a shared key can be slower than the first,
		// which is all ct - et shows.
		if l > *maxLatency(nw) {
			s.groupMax(key, shard, match, l)
		}
	}
	res := jsonx.O("value", value, "match", match, "status", nullable(st1), "previousStatus", nullable(st0),
		"expected", e1, "confirmed", c1)
	if lat != nil {
		res.Set("latencyMs", *lat)
	}
	if st1 == "mismatched" {
		res.Set("differences", differences(ef1, cf1, nil))
	}
	res.Update(outGiven(nw))
	return writeResult{res, match, delta, lat}
}

func (s *Service) boundS(pkv, attr string, v int64, op string) {
	_, err := s.e.DB.UpdateItem(ddb.UpdateInput{Table: env.ReconTable,
		Key: ddb.NewMap("PK", ddb.S(pkv), "SK", ddb.S("S")), Update: "SET #a = :v",
		Condition: "attribute_not_exists(#a) OR #a " + op + " :v",
		Expr:      ddb.Expr{Names: map[string]string{"#a": attr}, Values: map[string]*ddb.AV{":v": ddb.Int(v)}}})
	if err != nil && !ddb.IsConditionFailed(err) {
		env.Must(err)
	}
}

var deltaOrder = []string{"e", "c", "m", "o", "u", "x", "a", "gm", "gx", "gr", "gs", "go"}

func (s *Service) applyCounters(key string, cfg *config, delta map[string]int64, lats []int64) {
	d := map[string]int64{}
	for k, v := range delta {
		if v != 0 {
			d[k] = v
		}
	}
	if len(lats) > 0 {
		d["ln"] = int64(len(lats))
		sum := int64(0)
		for _, l := range lats {
			sum += l
		}
		d["ls"] = sum
	}
	if len(d) == 0 {
		return
	}
	pkv := spk(key, rand.Intn(shards))
	names := map[string]string{"#ttl": "ttl"}
	vals := map[string]*ddb.AV{":ttl": ddb.Int(cfg.expires)}
	var adds []string
	for _, k := range append(append([]string{}, deltaOrder...), "ln", "ls") {
		v, ok := d[k]
		if !ok {
			continue
		}
		names["#"+k] = k
		vals[":"+k] = ddb.Int(v)
		adds = append(adds, "#"+k+" :"+k)
	}
	_, err := s.e.DB.UpdateItem(ddb.UpdateInput{Table: env.ReconTable,
		Key:    ddb.NewMap("PK", ddb.S(pkv), "SK", ddb.S("S")),
		Update: "SET #ttl = :ttl ADD " + strings.Join(adds, ", "),
		Expr:   ddb.Expr{Names: names, Values: vals}})
	env.Must(err)
	if len(lats) > 0 {
		mn, mx := lats[0], lats[0]
		for _, l := range lats {
			mn, mx = min(mn, l), max(mx, l)
		}
		s.boundS(pkv, "lmn", mn, ">")
		s.boundS(pkv, "lmx", mx, "<")
	}
}

func (s *Service) feedPerf(perfkey string, lats []int64) {
	if perfkey == "" || len(lats) == 0 {
		return
	}
	vals := make([]ddb.Dec, len(lats))
	for i, l := range lats {
		vals[i] = ddb.DecFromInt(max(0, l))
	}
	s.perf.Record(perfkey, vals, true, nil, false)
}

func suffixParam(req *api.Req) *int64 {
	if !req.Has("suffix") {
		return nil
	}
	n, ok := req.Integer("suffix", api.IntOpts{NoClamp: true})
	if !ok || n < 0 || n > maxSuffix {
		raw, _ := req.Get("suffix")
		api.Fail(400, fmt.Sprintf("'suffix' must be a whole number from 0 to %d.", maxSuffix), "received", raw,
			"hint", "suffix=4 matches on the last 4 characters; 0 (the default) on whole values")
	}
	return &n
}

type row struct {
	item  int
	value string
	pairs []pair
}

func (s *Service) parseBatch(req *api.Req) ([]row, string) {
	data := req.BodyBytes()
	text, ok := pyx.DecodeUTF8Sig(data)
	if !ok {
		text = pyx.CP1252(data)
	}
	format := pyx.Lower(req.TextOr("format", ""))
	stripped := pyx.LStrip(text)
	if format == "" {
		ctype := pyx.Lower(req.Header("content-type"))
		first, _, _ := strings.Cut(stripped, "\n")
		switch {
		case strings.HasPrefix(stripped, "[") || strings.HasPrefix(stripped, "{"):
			format = "json"
		case strings.Contains(ctype, "csv") || strings.ContainsAny(first, ",;\t|"):
			format = "csv"
		default:
			format = "text"
		}
	}
	if format != "json" && format != "csv" && format != "text" {
		api.Fail(400, "'format' must be json, csv or text.", "received", format, "allowed", []any{"json", "csv", "text"})
	}
	var rows []row
	switch format {
	case "json":
		doc, err := jsonx.ParsePy(text)
		if err != nil {
			api.Fail(400, "The body is not valid JSON: "+err.Error())
		}
		if o, ok := doc.(*jsonx.Obj); ok {
			if v, ok := o.Get("values"); ok {
				doc = v
			} else {
				doc, _ = o.Get("records")
			}
		}
		list, ok := doc.([]any)
		if !ok {
			api.Fail(400, `A JSON body must be an array of values, an array of objects with a "value", or {"values": [...]}.`)
		}
		for i, item := range list {
			if o, ok := item.(*jsonx.Obj); ok {
				low := jsonx.O()
				for _, k := range o.Keys() {
					low.Set(pyx.Lower(pyx.Strip(k)), o.V(k))
				}
				v, _ := low.Get("value")
				low.Delete("value")
				var pairs []pair
				for _, k := range low.Keys() {
					pairs = append(pairs, pair{k, low.V(k)})
				}
				rows = append(rows, row{i + 1, fieldText(v), pairs})
			} else {
				rows = append(rows, row{i + 1, fieldText(item), nil})
			}
		}
	case "csv":
		first, _, _ := strings.Cut(pyx.LStrip(text), "\n")
		delim := ','
		if strings.ContainsAny(first, ",;\t|") {
			best := -1
			for _, d := range ",;\t|" {
				if n := strings.Count(first, string(d)); n > best {
					best, delim = n, d
				}
			}
		}
		recs, err := pyx.CSVRead(text, delim)
		if err != nil {
			panic(&api.Internal{Type: "Error", Err: err})
		}
		var header []string
		vi := 0
		for n, cells := range recs {
			blank := true
			for _, c := range cells {
				if pyx.Strip(c) != "" {
					blank = false
				}
			}
			if blank {
				continue
			}
			if header == nil {
				for _, c := range cells {
					header = append(header, pyx.Lower(pyx.Strip(c)))
				}
				vi = -1
				for j, h := range header {
					if h == "value" {
						vi = j
						break
					}
				}
				if vi < 0 {
					h := header
					if len(h) > 20 {
						h = h[:20]
					}
					api.Fail(400, "A CSV body needs a header row with a column named 'value'.", "received", strsAny(h))
				}
				continue
			}
			v := ""
			if vi < len(cells) {
				v = cells[vi]
			}
			var pairs []pair
			for j, h := range header {
				if j != vi && j < len(cells) && h != "" {
					pairs = append(pairs, pair{h, cells[j]})
				}
			}
			rows = append(rows, row{n + 1, v, pairs})
		}
	default:
		for n, line := range pyx.SplitLines(text) {
			t := pyx.Strip(line)
			if t != "" && !strings.HasPrefix(t, "#") {
				rows = append(rows, row{n + 1, t, nil})
			}
		}
	}
	if len(rows) == 0 {
		api.Fail(400, "The body holds no values.", "hint", "send a JSON array, a CSV with a value column, or one value per line")
	}
	if len(rows) > maxBatch {
		api.Fail(400, "Too many values in one call.", "maximum", maxBatch, "received", len(rows))
	}
	return rows, format
}

// tryAPI runs fn and returns the ApiError it raised, if any.
func tryAPI(fn func()) (e *api.ApiError) {
	defer func() {
		if rec := recover(); rec != nil {
			if ae, ok := rec.(*api.ApiError); ok {
				e = ae
				return
			}
			panic(rec)
		}
	}()
	fn()
	return nil
}

func (s *Service) write(req *api.Req, side string) *api.Response {
	key := req.Key("key")
	var ic tri
	if req.Has("ignorecase") {
		ic.v, ic.set = req.BoolOpt("ignorecase")
	}
	sfx := suffixParam(req)
	perfkey, _ := req.KeyOpt("perfkey", false)
	infoNames := infoParam(req)
	hasBody := req.Method == "POST" && req.Event.HasBody()
	valueQ, _, hasValue := req.TextOr64("value", false)
	for _, name := range req.QS.Keys() {
		if otherParams[name] {
			api.Fail(400, fmt.Sprintf("'%s' is not a parameter of recon/%s and cannot be a field name.", name, side),
				"reserved", reservedList())
		}
	}
	if hasBody && hasValue {
		api.Fail(400, "Send values as the request body OR one value= parameter, not both.")
	}
	ms := s.nowMs()

	if !hasBody {
		if !hasValue {
			api.Fail(400, "Missing required query parameter 'value' (or 'value64').", "hint", "or POST several values as the body")
		}
		value := checkValue(valueQ, "")
		var pairs []pair
		for _, n := range req.QS.Keys() {
			if !writeParams[n] {
				v, _ := req.QS.Get(n)
				pairs = append(pairs, pair{n, v})
			}
		}
		f, info := splitInfo(cleanFields(pairs, ""), infoNames)
		cfg := s.settings(key, ic, sfx, true)
		r := s.writeOne(key, cfg, side, value, f, info, ms)
		var lats []int64
		if r.lat != nil {
			lats = append(lats, *r.lat)
		}
		s.applyCounters(key, cfg, r.delta, lats)
		s.feedPerf(perfkey, lats)
		body := jsonx.O("key", key, "ignorecase", cfg.ignorecase, "suffix", cfg.suffix)
		body.Update(r.res)
		return api.RespondPy(200, body)
	}

	var extra []string
	for _, n := range req.QS.Keys() {
		if !writeParams[n] {
			extra = append(extra, n)
		}
	}
	if len(extra) > 0 {
		sort.Strings(extra)
		api.Fail(400, "With a POST body, fields go in the body, not the query string.", "received", strsAny(extra))
	}
	rows, format := s.parseBatch(req)
	type job struct {
		value string
		f     *fields
	}
	var jobs []job
	var warnings []any
	for _, r := range rows {
		var j job
		where := fmt.Sprintf("item %d", r.item)
		if e := tryAPI(func() { j = job{checkValue(r.value, where), cleanFields(r.pairs, where)} }); e != nil {
			warnings = append(warnings, jsonx.O("item", r.item, "error", e.Message))
			continue
		}
		jobs = append(jobs, j)
	}
	if len(jobs) == 0 {
		w := warnings
		if len(w) > 20 {
			w = w[:20]
		}
		api.Fail(400, "None of the values in the body could be used.", "warnings", w)
	}
	cfg := s.settings(key, ic, sfx, true)
	delta := map[string]int64{}
	var lats []int64
	groups := map[string]bool{}
	for _, j := range jobs {
		f, info := splitInfo(j.f, infoNames)
		r := s.writeOne(key, cfg, side, j.value, f, info, ms)
		for k, v := range r.delta {
			delta[k] += v
		}
		if r.lat != nil {
			lats = append(lats, *r.lat)
		}
		groups[r.match] = true
	}
	s.applyCounters(key, cfg, delta, lats)
	s.feedPerf(perfkey, lats)
	body := jsonx.O("key", key, "ignorecase", cfg.ignorecase, "suffix", cfg.suffix, "format", format,
		"received", len(rows), "recorded", len(jobs), "skipped", len(warnings),
		"groups", len(groups), "paired", len(lats))
	if len(warnings) > 0 {
		w := warnings
		if len(w) > 20 {
			w = w[:20]
		}
		body.Set("warnings", w)
	}
	return api.RespondPy(200, body)
}

// ------------------------------------------------------------------ reads

type counters struct {
	c        map[string]int64
	lmn, lmx *int64
	complete bool // false: a shard could not be read (never, in memory)
}

func (s *Service) readCounters(key string) counters {
	keys := make([]*ddb.Map, shards)
	for i := range keys {
		keys[i] = ddb.NewMap("PK", ddb.S(spk(key, i)), "SK", ddb.S("S"))
	}
	items, err := s.e.DB.BatchGetItem(env.ReconTable, keys)
	env.Must(err)
	out := counters{c: map[string]int64{}, complete: true}
	for _, it := range items {
		for _, k := range counterNames {
			out.c[k] += env.Int(it, k, 0)
		}
		if it.Has("lmn") {
			v := env.Int(it, "lmn", 0)
			if out.lmn == nil || v < *out.lmn {
				out.lmn = &v
			}
		}
		if it.Has("lmx") {
			v := env.Int(it, "lmx", 0)
			if out.lmx == nil || v > *out.lmx {
				out.lmx = &v
			}
		}
	}
	return out
}

func (s *Service) query(in ddb.QueryInput) *ddb.QueryOutput {
	in.Table = env.ReconTable
	out, err := s.e.DB.Query(in)
	env.Must(err)
	return out
}

func (s *Service) queryState(key, state string, gtFrom, gtTo *int64, limit int) []*ddb.Map {
	var all []*ddb.Map
	t := true
	for shard := 0; shard < shards; shard++ {
		kc := "gk = :gk"
		vals := map[string]*ddb.AV{":gk": ddb.S(gk(key, state, shard))}
		switch {
		case gtFrom != nil && gtTo != nil:
			kc += " AND gt BETWEEN :a AND :b"
			vals[":a"], vals[":b"] = ddb.Int(*gtFrom), ddb.Int(*gtTo)
		case gtFrom != nil:
			kc += " AND gt >= :a"
			vals[":a"] = ddb.Int(*gtFrom)
		case gtTo != nil:
			kc += " AND gt <= :b"
			vals[":b"] = ddb.Int(*gtTo)
		}
		in := ddb.QueryInput{Index: "ByState", KeyCondition: kc, Expr: ddb.Expr{Values: vals}, ScanForward: &t, Limit: limit}
		var got []*ddb.Map
		for {
			resp := s.query(in)
			for _, it := range resp.Items {
				if env.Str(it, "st", "") == state {
					got = append(got, it)
				}
			}
			lek := resp.LastEvaluatedKey
			if lek == nil || (limit > 0 && len(got) >= limit) {
				if limit > 0 && len(got) > limit {
					got = got[:limit]
				}
				break
			}
			in.ExclusiveStartKey = lek
		}
		all = append(all, got...)
	}
	return all
}

// nothingSlower is true when the summary's slowest pairing shows that no group
// can be over the limit, so there is nothing to scan for.
func (s *Service) nothingSlower(key string, slower int64) bool {
	c := s.readCounters(key)
	if !c.complete || (c.c["ln"] != 0 && c.lmx == nil) {
		return false
	}
	return c.lmx == nil || *c.lmx <= slower
}

// scannedState is the state of a scanned group. Without fields= the scan has
// no fields to compare, so whether a 1-vs-1 group agrees is taken from the
// stored state, as the ByState index does.
func scannedState(it *ddb.Map, flds []string) string {
	if e, c := counts(it); flds == nil && e == 1 && c == 1 {
		if env.Str(it, "st", "") == "mismatched" {
			return "mismatched"
		}
		return "matched"
	}
	return stateOf(it, flds)
}

func (s *Service) scanGroups(key string, cp int) ([]*ddb.Map, bool) {
	per := cp*11/(10*shards) + 1 // shards are not quite even; the total is cut below
	var items []*ddb.Map
	more := false
	for shard := 0; shard < shards; shard++ {
		in := ddb.QueryInput{KeyCondition: "PK = :pk", Expr: ddb.Expr{Values: map[string]*ddb.AV{":pk": ddb.S(gpk(key, shard))}}, ConsistentRead: true}
		var got []*ddb.Map
		for {
			resp := s.query(in)
			got = append(got, resp.Items...)
			if resp.LastEvaluatedKey == nil {
				break
			}
			if len(got) >= per {
				more = true
				break
			}
			in.ExclusiveStartKey = resp.LastEvaluatedKey
		}
		items = append(items, got...)
	}
	if len(items) > cp {
		return items[:cp], true
	}
	return items, more
}

func fieldsParam(req *api.Req) []string { return namesParam(req, "fields") }

func pct(vals []int64, p int64) int64 {
	n := int64(len(vals))
	rank := -pyFloorDiv(-p*n, 100)
	rank = max(1, min(n, rank))
	return vals[rank-1]
}

func iptr(p *int64) any {
	if p == nil {
		return nil
	}
	return *p
}

func summary(c counters) *jsonx.Obj {
	g := jsonx.O()
	for _, st := range states {
		g.Set(st, c.c[groupCounter[st]])
	}
	out := jsonx.O("expected", c.c["e"], "confirmed", c.c["c"], "matched", c.c["m"],
		"outstanding", c.c["o"], "unexpected", c.c["u"], "mismatched", c.c["x"],
		"ambiguousGroups", c.c["a"], "groups", g)
	lat := jsonx.O("count", c.c["ln"])
	if c.c["ln"] != 0 {
		lat.Set("mean", jsonx.PyRound(float64(c.c["ls"])/float64(c.c["ln"]), 1))
		lat.Set("min", iptr(c.lmn))
		lat.Set("max", iptr(c.lmx))
	}
	out.Set("latencyMs", lat)
	return out
}

func summaryFromScan(items []*ddb.Map, flds []string) *jsonx.Obj {
	c := counters{c: map[string]int64{}}
	var lats []int64
	for _, it := range items {
		e, cc := counts(it)
		st := stateOf(it, flds)
		c.c["e"] += e
		c.c["c"] += cc
		for k, v := range tally(e, cc, st) {
			c.c[k] += v
		}
		if it.Has("et") && it.Has("ct") && min(e, cc) != 0 {
			lats = append(lats, env.Int(it, "ct", 0)-env.Int(it, "et", 0))
		}
	}
	sort.Slice(lats, func(i, j int) bool { return lats[i] < lats[j] })
	c.c["ln"] = int64(len(lats))
	for _, l := range lats {
		c.c["ls"] += l
	}
	if len(lats) > 0 {
		c.lmn, c.lmx = &lats[0], &lats[len(lats)-1]
	}
	out := summary(c)
	if len(lats) > 0 {
		lat := out.V("latencyMs").(*jsonx.Obj)
		lat.Set("p50", pct(lats, 50))
		lat.Set("p90", pct(lats, 90))
		lat.Set("p95", pct(lats, 95))
		lat.Set("p99", pct(lats, 99))
		lat.Set("comment", "first confirmation minus first expectation, per group")
	}
	return out
}

func (s *Service) getGroup(key string, cfg *config, value string) (string, *ddb.Map) {
	match := matchKey(value, cfg)
	return match, s.getItem(ddb.NewMap("PK", ddb.S(gpk(key, shardOf(match))), "SK", ddb.S(match)), true)
}

func sleepS(d float64) { time.Sleep(time.Duration(d * float64(time.Second))) }

func status(strict, ok bool) int {
	if strict && !ok {
		return 412
	}
	return 200
}

func (s *Service) getOne(key, value string, wait int64, strict bool, flds []string, started float64) *api.Response {
	deadline := started + float64(wait)
	cfg := s.settings(key, tri{}, nil, false)
	var match string
	var it *ddb.Map
	for {
		if cfg != nil {
			match, it = s.getGroup(key, cfg, value)
		} else {
			match, it = value, nil
		}
		st := stateOf(it, flds)
		if (st != "" && st != "short") || s.e.NowF()+pollS > deadline {
			break
		}
		sleepS(pollS)
		if cfg == nil {
			cfg = s.settings(key, tri{}, nil, false)
		}
	}
	waited := int64((s.e.NowF() - started) * 1000)
	if it == nil {
		if wait == 0 {
			api.Fail(404, fmt.Sprintf("Nothing has been expected or confirmed for value %s under key '%s'.", pyx.Repr(value), key),
				"hint", "check the key, the value, ignorecase and suffix; or add wait= to wait for it to arrive")
		}
		body := jsonx.O("key", key, "value", value, "match", match, "exists", false, "status", nil,
			"group", nil, "reconciled", false, "waitedMs", waited)
		return api.RespondPy(status(strict, false), body)
	}
	g := outGroup(it, flds)
	st, _ := g.Get("status")
	ok := st == "matched" || st == "reconciledByCount"
	body := jsonx.O("key", key, "value", value, "match", match, "exists", true, "status", st,
		"group", g, "reconciled", ok, "waitedMs", waited)
	return api.RespondPy(status(strict, ok), body)
}

func num(o *jsonx.Obj, k string) int64 {
	v, _ := o.Get(k)
	switch x := v.(type) {
	case int64:
		return x
	case int:
		return int64(x)
	}
	return 0
}

func (s *Service) get(req *api.Req) *api.Response {
	key := req.Key("key")
	valueQ, _, hasValue := req.TextOr64("value", false)
	wait, _ := req.Integer("wait", api.IntOpts{Default: 0, Lo: api.I64(0), Hi: api.I64(maxWait)})
	strict := req.Boolean("strict", false)
	grace, _ := req.Integer("grace", api.IntOpts{Default: 0, Lo: api.I64(0), Hi: api.I64(86400 * retentionDays)})
	slaV, hasSla := req.Integer("sla", api.IntOpts{Lo: api.I64(1), Hi: api.I64(86400 * retentionDays)})
	flds := fieldsParam(req)
	started := s.e.NowF()
	if hasValue {
		return s.getOne(key, checkValue(valueQ, ""), wait, strict, flds, started)
	}
	deadline := started + float64(wait)
	cfg := s.settings(key, tri{}, nil, false)
	truncated := false
	var out *jsonx.Obj
	for {
		began := s.e.NowF()
		switch {
		case cfg == nil:
			out = summaryFromScan(nil, nil)
		case flds != nil:
			var items []*ddb.Map
			items, truncated = s.scanGroups(key, maxScan)
			out = summaryFromScan(items, flds)
		default:
			out = summary(s.readCounters(key))
		}
		// Look again only if there is time for it: a scan of a large key takes seconds.
		now := s.e.NowF()
		if (num(out, "expected") != 0 && num(out, "outstanding") == 0) || now+pollS+(now-began) > deadline {
			break
		}
		sleepS(pollS)
		if cfg == nil {
			cfg = s.settings(key, tri{}, nil, false)
		}
	}
	source := "counters"
	if flds != nil {
		source = "scan"
	}
	body := jsonx.O("key", key, "source", source)
	body.Update(out)
	late := int64(0)
	if grace != 0 {
		if cfg != nil && num(out, "unexpected") != 0 {
			from := s.nowMs() - grace*1000
			for _, it := range s.queryState(key, "over", &from, nil, 0) {
				e, c := counts(it)
				late += max(0, c-e)
			}
		}
		body.Set("graceSeconds", grace)
		body.Set("withinGrace", late)
	}
	if hasSla {
		overdue := int64(0)
		if cfg != nil && num(out, "outstanding") != 0 {
			cutoff := s.nowMs() - slaV*1000
			for _, it := range s.queryState(key, "short", nil, nil, 0) {
				if env.Int(it, "et", 0) < cutoff {
					e, c := counts(it)
					overdue += max(0, e-c)
				}
			}
		}
		body.Set("slaSeconds", slaV)
		body.Set("overdue", overdue)
	}
	if flds != nil {
		body.Set("fields", strsAny(flds))
		if truncated {
			body.Set("truncated", true)
			body.Set("comment", fmt.Sprintf("more than %d groups: counted the first %d", maxScan, maxScan))
		}
	}
	reconciled := num(out, "expected") != 0 && num(out, "outstanding") == 0 && num(out, "mismatched") == 0 &&
		num(out, "unexpected")-late <= 0
	body.Set("reconciled", reconciled)
	if cfg != nil {
		body.Set("ignorecase", cfg.ignorecase)
		body.Set("suffix", cfg.suffix)
		body.Set("expiresTime", cfg.expires)
	} else {
		body.Set("comment", "nothing has been expected or confirmed under this key")
	}
	body.Set("waitedMs", int64((s.e.NowF()-started)*1000))
	return api.RespondPy(status(strict, reconciled), body)
}

func sortGroups(items []*ddb.Map) {
	sort.SliceStable(items, func(i, j int) bool {
		a, b := env.Int(items[i], "gt", 0), env.Int(items[j], "gt", 0)
		if a != b {
			return a < b
		}
		return env.Str(items[i], "SK", "") < env.Str(items[j], "SK", "")
	})
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func (s *Service) list(req *api.Req) *api.Response {
	key := req.Key("key")
	st := req.TextOr("status", "all")
	for _, ls := range listStatuses {
		if pyx.Lower(ls) == pyx.Lower(st) {
			st = ls
			break
		}
	}
	if to, ok := renamedStatus[pyx.Lower(st)]; ok {
		api.Fail(400, fmt.Sprintf("status '%s' is now '%s': recon matches by count, so a group is short "+
			"(confirmed < expected) or over (confirmed > expected).", st, to), "allowed", strsAny(listStatuses))
	}
	if !contains(listStatuses, st) {
		api.Fail(400, fmt.Sprintf("'status' must be one of %s.", strings.Join(listStatuses, ", ")),
			"received", st, "allowed", strsAny(listStatuses))
	}
	start, _ := req.Integer("start", api.IntOpts{Default: 1, Lo: api.I64(1), Hi: api.I64(maxWindow)})
	limit, _ := req.Integer("limit", api.IntOpts{Default: 100, Lo: api.I64(1), Hi: api.I64(maxLimit)})
	if start-1+limit > maxWindow {
		api.Fail(400, fmt.Sprintf("start + limit may reach at most %d groups.", maxWindow),
			"hint", "narrow status=, or count the whole key with recon/get")
	}
	format := pyx.Lower(req.TextOr("format", "json"))
	if format != "json" && format != "csv" {
		api.Fail(400, "'format' must be json or csv.", "received", format, "allowed", []any{"json", "csv"})
	}
	flds := fieldsParam(req)
	var slower *int64
	if req.Has("slower") {
		v, ok := req.Integer("slower", api.IntOpts{Lo: api.I64(0), NoClamp: true})
		if !ok {
			raw, _ := req.Get("slower")
			api.Fail(400, "'slower' must be a whole number of milliseconds.", "received", raw,
				"hint", "slower=5000 lists what took more than 5 seconds")
		}
		slower = &v
	}
	window := int(start - 1 + limit)
	var wanted []string
	switch st {
	case "all":
		wanted = states
	case "unreconciled":
		wanted = unreconciled
	default:
		wanted = []string{st}
	}
	cfg := s.settings(key, tri{}, nil, false)
	truncated := false
	var items []*ddb.Map
	total := int64(0)
	switch {
	case cfg == nil || (slower != nil && s.nothingSlower(key, *slower)):
	case flds != nil || slower != nil:
		// Judged again with the named fields, or filtered on a lag that no
		// index holds: either way every group is read.
		var found []*ddb.Map
		found, truncated = s.scanGroups(key, maxScan)
		for _, it := range found {
			if !contains(wanted, scannedState(it, flds)) {
				continue
			}
			if slower != nil {
				ml := maxLatency(it)
				if ml == nil || *ml <= *slower {
					continue
				}
			}
			items = append(items, it)
		}
		if slower != nil {
			sort.SliceStable(items, func(i, j int) bool {
				a, b := *maxLatency(items[i]), *maxLatency(items[j])
				if a != b {
					return a > b
				}
				return env.Str(items[i], "SK", "") < env.Str(items[j], "SK", "")
			})
		} else {
			sortGroups(items)
		}
		total = int64(len(items))
	default:
		t := true
		for _, w := range wanted {
			for shard := 0; shard < shards; shard++ {
				in := ddb.QueryInput{Index: "ByState", KeyCondition: "gk = :gk",
					Expr:        ddb.Expr{Values: map[string]*ddb.AV{":gk": ddb.S(gk(key, w, shard))}},
					ScanForward: &t, Limit: window}
				var got []*ddb.Map
				for len(got) < window {
					resp := s.query(in)
					for _, it := range resp.Items {
						if env.Str(it, "st", "") == w {
							got = append(got, it)
						}
					}
					if resp.LastEvaluatedKey == nil {
						break
					}
					in.ExclusiveStartKey = resp.LastEvaluatedKey
				}
				if len(got) > window {
					got = got[:window]
				}
				items = append(items, got...)
			}
		}
		sortGroups(items)
		c := s.readCounters(key)
		for _, w := range wanted {
			total += c.c[groupCounter[w]]
		}
	}
	var groups []*jsonx.Obj
	lo := int(start - 1)
	hi := min(len(items), lo+int(limit))
	for i := lo; i < hi; i++ {
		groups = append(groups, outGroup(items[i], flds))
	}
	if format == "csv" {
		efSet, cfSet := map[string]bool{}, map[string]bool{}
		for _, g := range groups {
			if o, ok := g.Get("expectedFields"); ok {
				for _, k := range o.(*jsonx.Obj).Keys() {
					efSet[k] = true
				}
			}
			if o, ok := g.Get("confirmedFields"); ok {
				for _, k := range o.(*jsonx.Obj).Keys() {
					cfSet[k] = true
				}
			}
		}
		ef, cf := sortedKeys(efSet), sortedKeys(cfSet)
		// Every record's info: a side with one record has only the first's.
		infos := func(g *jsonx.Obj, side string) []*jsonx.Obj {
			var out []*jsonx.Obj
			if recs, ok := g.Get(side + "Records"); ok {
				for _, r := range recs.([]any) {
					if i, ok := r.(*jsonx.Obj).Get("info"); ok {
						out = append(out, i.(*jsonx.Obj))
					} else {
						out = append(out, jsonx.O())
					}
				}
			}
			if len(out) == 0 {
				if i, ok := g.Get(side + "Info"); ok {
					out = append(out, i.(*jsonx.Obj))
				} else {
					out = append(out, jsonx.O())
				}
			}
			return out
		}
		eiSet, ciSet := map[string]bool{}, map[string]bool{}
		for _, g := range groups {
			for _, i := range infos(g, "expected") {
				for _, k := range i.Keys() {
					eiSet[k] = true
				}
			}
			for _, i := range infos(g, "confirmed") {
				for _, k := range i.Keys() {
					ciSet[k] = true
				}
			}
		}
		ei, ci := sortedKeys(eiSet), sortedKeys(ciSet)
		joinInfo := func(g *jsonx.Obj, side, n string) string {
			var parts []string
			for _, i := range infos(g, side) {
				if v, ok := i.Get(n); ok {
					parts = append(parts, v.(string))
				}
			}
			return strings.Join(parts, " ")
		}
		var b strings.Builder
		hdr := []string{"value", "status", "expected", "confirmed", "shortBy", "overBy", "candidates",
			"confirmedValues", "expectedTime", "confirmedTime", "latencyMs", "differences", "maxLatencyMs"}
		for _, n := range ef {
			hdr = append(hdr, "expected."+n)
		}
		for _, n := range cf {
			hdr = append(hdr, "confirmed."+n)
		}
		for _, n := range ei {
			hdr = append(hdr, "expectedInfo."+n)
		}
		for _, n := range ci {
			hdr = append(hdr, "confirmedInfo."+n)
		}
		pyx.CSVWriteRow(&b, hdr)
		for _, g := range groups {
			var diffs []string
			if d, ok := g.Get("differences"); ok {
				for _, x := range d.([]any) {
					diffs = append(diffs, x.(*jsonx.Obj).V("field").(string))
				}
			}
			r := []string{cell(g, "value"), cell(g, "status"), cell(g, "expected"), cell(g, "confirmed"),
				cell(g, "shortBy"), cell(g, "overBy"), joinList(g, "candidates"), joinList(g, "confirmedValues"),
				cell(g, "expectedTime"), cell(g, "confirmedTime"), cell(g, "latencyMs"), strings.Join(diffs, ";"),
				cell(g, "maxLatencyMs")}
			for _, n := range ef {
				r = append(r, subCell(g, "expectedFields", n))
			}
			for _, n := range cf {
				r = append(r, subCell(g, "confirmedFields", n))
			}
			for _, n := range ei {
				r = append(r, joinInfo(g, "expected", n))
			}
			for _, n := range ci {
				r = append(r, joinInfo(g, "confirmed", n))
			}
			pyx.CSVWriteRow(&b, r)
		}
		return api.Raw(200, []byte(b.String()), "text/csv; charset=utf-8",
			api.Header{Name: "Content-Disposition", Value: fmt.Sprintf(`inline; filename="%s-%s.csv"`, key, st)})
	}
	ga := make([]any, len(groups))
	for i, g := range groups {
		ga[i] = g
	}
	body := jsonx.O("key", key, "status", st, "total", total, "start", start, "returned", len(groups), "groups", ga)
	if flds != nil {
		body.Set("fields", strsAny(flds))
	}
	if slower != nil {
		body.Set("slowerMs", *slower)
	}
	if truncated {
		body.Set("truncated", true)
		body.Set("comment", fmt.Sprintf("more than %d groups: only the first %d were read, so some may be missing. "+
			"For a run this large, have the test script store slow records as it confirms "+
			"them (recon/confirm returns latencyMs).", maxScan, maxScan))
	} else if len(groups) == 0 {
		switch {
		case cfg == nil:
			body.Set("comment", "nothing has been expected or confirmed under this key")
		case slower != nil && start == 1:
			body.Set("comment", fmt.Sprintf("no groups with this status took longer than %d ms", *slower))
		case start == 1:
			body.Set("comment", "no groups with this status")
		default:
			body.Set("comment", "start is past the end")
		}
	}
	return api.RespondPy(200, body)
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func cell(g *jsonx.Obj, k string) string {
	v, ok := g.Get(k)
	if !ok {
		return ""
	}
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	}
	return pyx.Str(v)
}

func joinList(g *jsonx.Obj, k string) string {
	v, ok := g.Get(k)
	if !ok {
		return ""
	}
	var parts []string
	for _, x := range v.([]any) {
		parts = append(parts, x.(string))
	}
	return strings.Join(parts, " ")
}

func subCell(g *jsonx.Obj, k, n string) string {
	v, ok := g.Get(k)
	if !ok {
		return ""
	}
	if x, ok := v.(*jsonx.Obj).Get(n); ok {
		return x.(string)
	}
	return ""
}

func (s *Service) cyclepop(req *api.Req) *api.Response {
	key := req.Key("key")
	if s.settings(key, tri{}, nil, false) == nil {
		return api.RespondPy(200, jsonx.O("key", key, "exhausted", true, "group", nil, "value", nil,
			"comment", "nothing has been expected under this key"))
	}
	for attempt := 0; attempt < 4; attempt++ {
		cands := s.queryState(key, "short", nil, nil, 5)
		sortGroups(cands)
		if len(cands) == 0 {
			return api.RespondPy(200, jsonx.O("key", key, "exhausted", true, "group", nil, "value", nil))
		}
		if len(cands) > 8 {
			cands = cands[:8]
		}
		for _, it := range cands {
			res, err := s.e.DB.UpdateItem(ddb.UpdateInput{Table: env.ReconTable,
				Key:       ddb.NewMap("PK", it.Get("PK"), "SK", it.Get("SK")),
				Update:    "SET #gt = :now ADD #k :one",
				Condition: "#st = :s AND #gt = :old",
				Expr: ddb.Expr{Names: map[string]string{"#gt": "gt", "#st": "st", "#k": "k"},
					Values: map[string]*ddb.AV{":now": ddb.Int(s.nowMs()), ":old": it.Get("gt"), ":s": ddb.S("short"), ":one": ddb.Int(1)}},
				ReturnValues: "ALL_NEW"})
			if err != nil {
				if !ddb.IsConditionFailed(err) {
					env.Must(err)
				}
				continue
			}
			g := outGroup(res, nil)
			checks, ok := g.Get("checks")
			if !ok {
				checks = 1
			}
			return api.RespondPy(200, jsonx.O("key", key, "exhausted", false, "group", g, "value", g.V("value"), "checks", checks))
		}
		sleepS(0.02 * float64(attempt+1))
	}
	return api.RespondPy(200, jsonx.O("key", key, "exhausted", false, "group", nil, "value", nil,
		"comment", "every candidate was taken by other callers; call again"))
}

func (s *Service) clear(req *api.Req) *api.Response {
	key := req.Key("key")
	budget := maxClear
	deleted := 0
	more := false
	for i := 0; i < shards; i++ {
		for _, p := range []string{"%s#G%d", "%s#S%d", "%s#R%d", "%s#C%d"} {
			pkv := fmt.Sprintf(p, key, i)
			in := ddb.QueryInput{KeyCondition: "PK = :pk", Projection: "PK, SK",
				Expr: ddb.Expr{Values: map[string]*ddb.AV{":pk": ddb.S(pkv)}}}
			var dels []ddb.WriteRequest
			stop := false
			for !stop {
				resp := s.query(in)
				for _, it := range resp.Items {
					if budget <= 0 {
						more = true
						stop = true
						break
					}
					budget--
					dels = append(dels, ddb.WriteRequest{Delete: ddb.NewMap("PK", it.Get("PK"), "SK", it.Get("SK"))})
					deleted++
				}
				if stop || resp.LastEvaluatedKey == nil {
					break
				}
				in.ExclusiveStartKey = resp.LastEvaluatedKey
			}
			for len(dels) > 0 {
				n := min(25, len(dels))
				env.Must(s.e.DB.BatchWriteItem(env.ReconTable, dels[:n]))
				dels = dels[n:]
			}
		}
	}
	existed := deleted > 0
	if !more {
		existed = existed || s.getItem(mkey(key), false) != nil
		_, err := s.e.DB.DeleteItem(ddb.DeleteInput{Table: env.ReconTable, Key: mkey(key)})
		env.Must(err)
	}
	comment := "nothing to clear"
	switch {
	case more:
		comment = "partially cleared - call again until more is false"
	case existed:
		comment = "cleared"
	}
	return api.RespondPy(200, jsonx.O("key", key, "deleted", deleted, "cleared", existed && !more, "more", more, "comment", comment))
}

// API is the HTTP side of the service.
func (s *Service) API() *api.Service {
	return &api.Service{Name: "recon", Flavor: api.Python,
		Routes: map[string]api.Handler{
			"expect":   func(r *api.Req) *api.Response { return s.write(r, "expect") },
			"confirm":  func(r *api.Req) *api.Response { return s.write(r, "confirm") },
			"get":      s.get,
			"list":     s.list,
			"cyclepop": s.cyclepop,
			"clear":    s.clear,
		},
		Index: func() *jsonx.Obj {
			return jsonx.O("description", "Reconcile what a test submitted (expect) with what it saw processed "+
				"(confirm), matched by count per key - optionally on the last N characters "+
				"(suffix=) so full values can meet masked ones: records outstanding and "+
				"unexpected, groups short, over or reconciled by count with their "+
				"candidates, processing lag, and a pass/fail gate.")
		}}
}

var _ = strconv.Itoa
