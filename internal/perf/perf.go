// Package perf ports src/perf.py: performance points, statistics, series and gates.
package perf

import (
	"fmt"
	"math"
	"math/rand"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"

	"helperapi/internal/api"
	"helperapi/internal/ddb"
	"helperapi/internal/env"
	"helperapi/internal/jsonx"
)

const (
	writeShards        = 16
	readShards         = 16
	ratio              = 1.04
	lo                 = 1e-3
	hi                 = 1e9
	bucketSeconds      = 60
	retentionDays      = 7
	maxDecimals        = 6
	maxBatchValues     = 100
	maxSeriesIntervals = 500
	maxSeriesItems     = 20000
	maxExport          = 50000
	maxClear           = 5000
	maxKeys            = 2000
	registry           = "__KEYS__"
	maxEpochS          = 99999999999
	registryRefreshS   = 60
)

var logRatio = math.Log(ratio)
var nBuckets = int(math.Ceil(math.Log(hi/lo)/logRatio)) + 1
var maxValue, _, _, _ = ddb.PyDecimal("1e12")

var standardPcts = []float64{50, 75, 90, 95, 99, 99.9}
var renamed = [][2]string{{"from", "since"}, {"to", "until"}, {"ts", "time"}}

// Service is the perf service; Record is shared with recon.
type Service struct {
	e          *env.Env
	mu         sync.Mutex
	registered map[string]int64
}

func (s *Service) tableName() string { return env.PerfTable }

// ------------------------------------------------------------- histogram

func bucketIndex(v float64) int {
	if v <= lo {
		return 0
	}
	i := int(math.Floor(math.Log(v/lo) / logRatio))
	if i >= nBuckets {
		return nBuckets - 1
	}
	return i
}

func bucketMid(i int) float64 { return lo * math.Pow(ratio, float64(i)) * math.Sqrt(ratio) }

func bucketName(i int) string { return fmt.Sprintf("b%03d", i) }

type acc struct {
	n, e, z int64
	sum, q  ddb.Dec
	mn, mx  *float64
	t0, t1  *int64
	b       map[int]int64
}

func decOf(a *ddb.AV) ddb.Dec {
	if a == nil || a.K != ddb.KN {
		return ddb.DecFromInt(0)
	}
	return a.Dec()
}

func floatOf(a *ddb.AV) float64 {
	f, _ := strconv.ParseFloat(a.Dec().String(), 64)
	return f
}

func merge(items []*ddb.Map) *acc {
	out := &acc{sum: ddb.DecFromInt(0), q: ddb.DecFromInt(0), b: map[int]int64{}}
	for _, it := range items {
		if it == nil || it.Len() == 0 {
			continue
		}
		out.n += env.Int(it, "n", 0)
		out.sum = out.sum.AddCtx(decOf(it.Get("s")))
		out.q = out.q.AddCtx(decOf(it.Get("q")))
		out.e += env.Int(it, "e", 0)
		out.z += env.Int(it, "z", 0)
		for _, k := range it.Keys() {
			if len(k) == 4 && k[0] == 'b' && isDigits(k[1:]) {
				i, _ := strconv.Atoi(k[1:])
				out.b[i] += it.Get(k).Dec().Int64()
			}
		}
		if a := it.Get("mn"); a != nil {
			v := floatOf(a)
			if out.mn == nil || v < *out.mn {
				out.mn = &v
			}
		}
		if a := it.Get("mx"); a != nil {
			v := floatOf(a)
			if out.mx == nil || v > *out.mx {
				out.mx = &v
			}
		}
		if a := it.Get("t0"); a != nil {
			v := a.Dec().Int64()
			if out.t0 == nil || v < *out.t0 {
				out.t0 = &v
			}
		}
		if a := it.Get("t1"); a != nil {
			v := a.Dec().Int64()
			if out.t1 == nil || v > *out.t1 {
				out.t1 = &v
			}
		}
	}
	return out
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

func fptr(p *float64) any {
	if p == nil {
		return nil
	}
	return *p
}

func percentile(a *acc, p float64) any {
	n := a.n
	if n == 0 {
		return nil
	}
	if p <= 0 {
		return fptr(a.mn)
	}
	if p >= 100 {
		return fptr(a.mx)
	}
	target := int64(math.Ceil(p / 100.0 * float64(n)))
	if target < 1 {
		target = 1
	}
	cum := a.z
	if cum >= target {
		return 0.0
	}
	keys := make([]int, 0, len(a.b))
	for k := range a.b {
		keys = append(keys, k)
	}
	sort.Ints(keys)
	for _, i := range keys {
		cum += a.b[i]
		if cum >= target {
			v := bucketMid(i)
			if a.mn != nil && v < *a.mn {
				v = *a.mn
			}
			if a.mx != nil && v > *a.mx {
				v = *a.mx
			}
			return jsonx.PyRound(v, 4)
		}
	}
	return fptr(a.mx)
}

func pname(p float64) string {
	return "p" + strings.ReplaceAll(pyG(p), ".", "_")
}

// pyG is '%g' % p.
func pyG(p float64) string {
	if p == math.Trunc(p) && math.Abs(p) < 1e6 {
		return strconv.FormatInt(int64(p), 10)
	}
	s := strconv.FormatFloat(p, 'g', 6, 64)
	if i := strings.Index(s, "e"); i >= 0 {
		mant, ex := s[:i], s[i+1:]
		sign := ex[0]
		digits := strings.TrimLeft(ex[1:], "0")
		for len(digits) < 2 {
			digits = "0" + digits
		}
		return mant + "e" + string(sign) + digits
	}
	return s
}

func decFloat(d ddb.Dec) float64 {
	f, _ := strconv.ParseFloat(d.String(), 64)
	return f
}

func summarise(a *acc, extra []float64) *jsonx.Obj {
	n := a.n
	if n == 0 {
		return jsonx.O("count", 0, "comment", "no data points for this key")
	}
	dn := ddb.DecFromInt(n)
	mean := a.sum.QuoCtx(dn)
	variance := a.q.QuoCtx(dn).SubCtx(mean.MulCtx(mean))
	if variance.Sign() < 0 {
		variance = ddb.DecFromInt(0)
	}
	out := jsonx.O("count", n, "errors", a.e,
		"errorRate", jsonx.PyRound(float64(a.e)/float64(n), 6),
		"min", fptr(a.mn), "max", fptr(a.mx),
		"mean", jsonx.PyRound(decFloat(mean), 4),
		"stdDev", jsonx.PyRound(math.Sqrt(decFloat(variance)), 4),
		"sum", jsonx.PyRound(decFloat(a.sum), 4))
	for _, p := range standardPcts {
		out.Set(pname(p), percentile(a, p))
	}
	for _, p := range extra {
		out.Set(pname(p), percentile(a, p))
	}
	if a.t0 != nil {
		t1 := int64(0)
		if a.t1 != nil {
			t1 = *a.t1
		}
		dur := t1 - *a.t0
		out.Set("firstTime", *a.t0)
		out.Set("lastTime", fiptr(a.t1))
		out.Set("durationSeconds", dur)
		if dur > 0 {
			out.Set("throughput", jsonx.PyRound(float64(n)/float64(dur), 4))
		} else {
			out.Set("throughput", nil)
		}
	}
	return out
}

func fiptr(p *int64) any {
	if p == nil {
		return nil
	}
	return *p
}

// ------------------------------------------------------------ parameters

func pk(key string, shard int) string { return fmt.Sprintf("%s#%d", key, shard) }

func rejectRenamed(req *api.Req) {
	for _, r := range renamed {
		if req.Has(r[0]) {
			api.Fail(400, fmt.Sprintf("'%s' was renamed to '%s' in v1.", r[0], r[1]),
				"hint", "since/until/time are UTC epoch seconds")
		}
	}
}

func epoch(req *api.Req, name string) *int64 {
	v, ok := req.Integer(name, api.IntOpts{})
	if !ok {
		return nil
	}
	if v < 0 || v > maxEpochS {
		raw, _ := req.Get(name)
		api.Fail(400, fmt.Sprintf("'%s' must be UTC epoch SECONDS.", name), "received", raw,
			"hint", "a 13-digit value is milliseconds - divide by 1000")
	}
	return &v
}

func window(req *api.Req) (*int64, *int64) {
	since, until := epoch(req, "since"), epoch(req, "until")
	if since != nil && until != nil && *since > *until {
		api.Fail(400, "'since' must not be after 'until'.", "since", *since, "until", *until)
	}
	return since, until
}

func wantPcts(req *api.Req) []float64 {
	raw := req.TextOr("p", "")
	var out []float64
	for _, part := range strings.Split(strings.ReplaceAll(raw, " ", ""), ",") {
		if part == "" {
			continue
		}
		v, err := api.PyFloatParse(pyStrip(part))
		if err != nil {
			api.Fail(400, "'p' must be a comma-separated list of percentiles, e.g. p=99.5,99.99.", "received", raw)
		}
		if !(v >= 0 && v <= 100) || math.IsNaN(v) {
			api.Fail(400, "percentiles in 'p' must be between 0 and 100.", "received", raw)
		}
		dup := false
		for _, o := range out {
			if o == v {
				dup = true
			}
		}
		if !dup {
			out = append(out, v)
		}
	}
	return out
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

// ParseValue is parse_value(): a Decimal, or a 400.
func ParseValue(raw string) ddb.Dec {
	v, exp, finite, ok := ddb.PyDecimal(pyStrip(raw))
	if !ok {
		api.Fail(400, "value is not a number.", "received", raw)
	}
	if !finite {
		api.Fail(400, "value must be finite.", "received", raw)
	}
	if v.Sign() < 0 {
		api.Fail(400, "negative values are not supported - the histogram is log-spaced; "+
			"record the magnitude and the sign separately.", "received", raw)
	}
	if v.Cmp(maxValue) > 0 {
		api.Fail(400, "value exceeds the maximum of 1e12.", "received", raw)
	}
	if -exp > maxDecimals {
		v = v.Quantize(-maxDecimals, true)
	}
	return v
}

// ---------------------------------------------------------------- writes

func (s *Service) bump(pkv, sk string, v, vv ddb.Dec, oneErr bool, now int64, ttl int64) *ddb.Map {
	names := map[string]string{"#n": "n", "#s": "s", "#q": "q", "#t0": "t0", "#t1": "t1", "#mn": "mn", "#mx": "mx"}
	vals := map[string]*ddb.AV{":o": ddb.Int(1), ":v": ddb.NDec(v), ":q": ddb.NDec(vv), ":now": ddb.Int(now)}
	add := []string{"#n :o", "#s :v", "#q :q"}
	setc := []string{"#t0 = if_not_exists(#t0, :now)", "#t1 = if_not_exists(#t1, :now)",
		"#mn = if_not_exists(#mn, :v)", "#mx = if_not_exists(#mx, :v)"}
	if v.IsZero() {
		names["#z"] = "z"
		add = append(add, "#z :o")
	} else {
		names["#b"] = bucketName(bucketIndex(decFloat(v)))
		add = append(add, "#b :o")
	}
	if oneErr {
		names["#e"] = "e"
		add = append(add, "#e :o")
	}
	if ttl != 0 {
		names["#ttl"] = "ttl"
		vals[":ttl"] = ddb.Int(ttl)
		setc = append(setc, "#ttl = :ttl")
	}
	res, err := s.e.DB.UpdateItem(ddb.UpdateInput{Table: s.tableName(),
		Key:          ddb.NewMap("PK", ddb.S(pkv), "SK", ddb.S(sk)),
		Update:       "SET " + strings.Join(setc, ", ") + " ADD " + strings.Join(add, ", "),
		Expr:         ddb.Expr{Names: names, Values: vals},
		ReturnValues: "ALL_NEW"})
	env.Must(err)
	if res == nil {
		return ddb.NewMap()
	}
	return res
}

func (s *Service) bound(pkv, sk, attr string, v *ddb.AV, op string) {
	_, err := s.e.DB.UpdateItem(ddb.UpdateInput{Table: s.tableName(),
		Key:       ddb.NewMap("PK", ddb.S(pkv), "SK", ddb.S(sk)),
		Update:    "SET #a = :v",
		Condition: "attribute_not_exists(#a) OR #a " + op + " :v",
		Expr:      ddb.Expr{Names: map[string]string{"#a": attr}, Values: map[string]*ddb.AV{":v": v}}})
	if err != nil && !ddb.IsConditionFailed(err) {
		env.Must(err)
	}
}

func (s *Service) fold(pkv, sk string, v ddb.Dec, ok bool, now, ttl int64) *ddb.Map {
	got := s.bump(pkv, sk, v, v.MulCtx(v), !ok, now, ttl)
	nd := ddb.DecFromInt(now)
	if a := got.Get("t0"); a != nil && nd.Cmp(a.Dec()) < 0 {
		s.bound(pkv, sk, "t0", ddb.Int(now), ">")
	}
	if a := got.Get("t1"); a != nil && nd.Cmp(a.Dec()) > 0 {
		s.bound(pkv, sk, "t1", ddb.Int(now), "<")
	}
	if a := got.Get("mn"); a != nil && v.Cmp(a.Dec()) < 0 {
		s.bound(pkv, sk, "mn", ddb.NDec(v), ">")
	}
	if a := got.Get("mx"); a != nil && v.Cmp(a.Dec()) > 0 {
		s.bound(pkv, sk, "mx", ddb.NDec(v), "<")
	}
	return got
}

// Record folds values into key's accumulators and returns the point time used.
func (s *Service) Record(key string, values []ddb.Dec, ok bool, given *int64, keepRaw bool) int64 {
	wall := s.e.NowS()
	now := wall
	if given != nil {
		now = *given
	}
	minute := now - now%bucketSeconds
	ttl := wall + retentionDays*86400
	pkv := pk(key, rand.Intn(writeShards))
	fresh := false
	for _, v := range values {
		agg := s.fold(pkv, "AGG", v, ok, now, 0)
		if env.Int(agg, "n", 0) == 1 {
			fresh = true
		}
		s.fold(pkv, fmt.Sprintf("BKT#%013d", minute), v, ok, now, ttl)
		if keepRaw {
			ms := s.e.NowMs()
			if given != nil {
				ms = now * 1000
			}
			_, err := s.e.DB.PutItem(ddb.PutInput{Table: s.tableName(), Item: ddb.NewMap(
				"PK", ddb.S(pkv), "SK", ddb.S(fmt.Sprintf("RAW#%015d#%04d", ms, rand.Intn(10000))),
				"v", ddb.NDec(v), "ok", ddb.Bool(ok), "ttl", ddb.Int(ttl))})
			env.Must(err)
		}
	}
	s.mu.Lock()
	last, seen := s.registered[key]
	refresh := fresh || given != nil || !seen || wall-last >= registryRefreshS
	if refresh {
		if len(s.registered) > 5000 {
			s.registered = map[string]int64{}
		}
		s.registered[key] = wall
	}
	s.mu.Unlock()
	if refresh {
		func() {
			defer func() {
				if rec := recover(); rec != nil {
					if in, ok := rec.(*api.Internal); !ok || in.Type != "ClientError" {
						panic(rec)
					}
				}
			}()
			_, err := s.e.DB.UpdateItem(ddb.UpdateInput{Table: s.tableName(),
				Key:    ddb.NewMap("PK", ddb.S(registry), "SK", ddb.S(key)),
				Update: "SET #t0 = if_not_exists(#t0, :now), #t1 = if_not_exists(#t1, :now)",
				Expr: ddb.Expr{Names: map[string]string{"#t0": "t0", "#t1": "t1"},
					Values: map[string]*ddb.AV{":now": ddb.Int(now)}}})
			env.Must(err)
			s.bound(registry, key, "t0", ddb.Int(now), ">")
			s.bound(registry, key, "t1", ddb.Int(now), "<")
		}()
	}
	return now
}

func (s *Service) add(req *api.Req) *api.Response {
	rejectRenamed(req)
	key := req.Key("key")
	raw, ok := req.Text("value")
	if !ok {
		api.Fail(400, "Missing required query parameter 'value'.",
			"hint", "value=248.5, or value=248.5,301,199 for several points")
	}
	var parts []string
	for _, p := range strings.Split(raw, ",") {
		if pyStrip(p) != "" {
			parts = append(parts, p)
		}
	}
	if len(parts) > maxBatchValues {
		api.Fail(400, "Too many values in one call.", "maximum", maxBatchValues, "received", len(parts))
	}
	values := make([]ddb.Dec, len(parts))
	for i, p := range parts {
		values[i] = ParseValue(p)
	}
	if len(values) == 0 {
		api.Fail(400, "Missing required query parameter 'value'.")
	}
	okv := req.Boolean("ok", true)
	keepRaw := req.Boolean("raw", false)
	now := s.Record(key, values, okv, epoch(req, "time"), keepRaw)
	return api.RespondPy(200, jsonx.O("key", key, "recorded", len(values), "time", now, "ok", okv, "raw", keepRaw))
}

// ----------------------------------------------------------------- reads

func (s *Service) readAgg(key string) []*ddb.Map {
	keys := make([]*ddb.Map, readShards)
	for i := range keys {
		keys[i] = ddb.NewMap("PK", ddb.S(pk(key, i)), "SK", ddb.S("AGG"))
	}
	items, err := s.e.DB.BatchGetItem(s.tableName(), keys)
	env.Must(err)
	return items
}

func (s *Service) query(in ddb.QueryInput) *ddb.QueryOutput {
	in.Table = s.tableName()
	out, err := s.e.DB.Query(in)
	env.Must(err)
	return out
}

func pkEq(pkv string) (string, map[string]*ddb.AV) {
	return "PK = :pk", map[string]*ddb.AV{":pk": ddb.S(pkv)}
}

func (s *Service) readBuckets(key string, since, until *int64) ([]*ddb.Map, bool) {
	l, h := int64(0), int64(9999999999)
	if since != nil {
		l = *since
	}
	if until != nil {
		h = *until
	}
	los, his := fmt.Sprintf("BKT#%013d", l), fmt.Sprintf("BKT#%013d", h)
	var out []*ddb.Map
	truncated := false
	for i := 0; i < readShards; i++ {
		kc, vals := pkEq(pk(key, i))
		vals[":lo"], vals[":hi"] = ddb.S(los), ddb.S(his)
		in := ddb.QueryInput{KeyCondition: kc + " AND SK BETWEEN :lo AND :hi", Expr: ddb.Expr{Values: vals}}
		for {
			resp := s.query(in)
			out = append(out, resp.Items...)
			if len(out) >= maxSeriesItems {
				truncated = true
				break
			}
			if resp.LastEvaluatedKey == nil {
				break
			}
			in.ExclusiveStartKey = resp.LastEvaluatedKey
		}
		if truncated {
			break
		}
	}
	return out, truncated
}

func (s *Service) aggregate(key string, since, until *int64) (*acc, string, bool) {
	if since == nil && until == nil {
		return merge(s.readAgg(key)), "lifetime", false
	}
	items, trunc := s.readBuckets(key, since, until)
	return merge(items), "window", trunc
}

func iptr(p *int64) any {
	if p == nil {
		return nil
	}
	return *p
}

func (s *Service) stats(req *api.Req) *api.Response {
	rejectRenamed(req)
	key := req.Key("key")
	since, until := window(req)
	pcts := wantPcts(req)
	a, src, trunc := s.aggregate(key, since, until)
	out := jsonx.O("key", key, "source", src)
	if src == "window" {
		out.Set("since", iptr(since))
		out.Set("until", iptr(until))
	}
	out.Update(summarise(a, pcts))
	if trunc {
		out.Set("truncated", true)
		out.Set("comment", "too many interval buckets in this window; narrow since/until. "+
			"Lifetime figures (no since/until) are never truncated.")
	}
	if src == "window" {
		c, _ := out.Get("comment")
		if cs, _ := c.(string); cs == "" {
			out.Set("comment", fmt.Sprintf("windowed figures come from %ds interval buckets, which are kept for %d days",
				bucketSeconds, retentionDays))
		}
	}
	return api.RespondPy(200, out)
}

func (s *Service) series(req *api.Req) *api.Response {
	rejectRenamed(req)
	key := req.Key("key")
	interval, _ := req.Integer("interval", api.IntOpts{Default: bucketSeconds})
	if interval < bucketSeconds || interval%bucketSeconds != 0 {
		raw, _ := req.Get("interval")
		api.Fail(400, fmt.Sprintf("'interval' must be a multiple of %d seconds.", bucketSeconds), "received", raw)
	}
	since, until := window(req)
	pcts := wantPcts(req)
	if len(pcts) == 0 {
		pcts = []float64{90.0}
	}
	items, trunc := s.readBuckets(key, since, until)
	if len(items) == 0 {
		return api.RespondPy(200, jsonx.O("key", key, "intervalSeconds", interval, "buckets", 0,
			"series", []any{}, "comment", fmt.Sprintf("no interval data - either nothing recorded, or older "+
				"than the %d-day retention on interval buckets", retentionDays)))
	}
	groups := map[int64][]*ddb.Map{}
	for _, it := range items {
		sk := env.Str(it, "SK", "")
		parts := strings.Split(sk, "#")
		start, _ := strconv.ParseInt(parts[1], 10, 64)
		g := start - pyMod(start, interval)
		groups[g] = append(groups[g], it)
	}
	starts := make([]int64, 0, len(groups))
	for k := range groups {
		starts = append(starts, k)
	}
	sort.Slice(starts, func(i, j int) bool { return starts[i] < starts[j] })
	var rows []any
	for _, start := range starts {
		a := merge(groups[start])
		row := jsonx.O("startTime", start, "count", a.n, "errors", a.e)
		if a.n != 0 {
			row.Set("errorRate", jsonx.PyRound(float64(a.e)/float64(a.n), 6))
		} else {
			row.Set("errorRate", 0)
		}
		row.Set("min", fptr(a.mn))
		row.Set("max", fptr(a.mx))
		if a.n != 0 {
			row.Set("mean", jsonx.PyRound(decFloat(a.sum.QuoCtx(ddb.DecFromInt(a.n))), 4))
		} else {
			row.Set("mean", nil)
		}
		row.Set("throughput", jsonx.PyRound(float64(a.n)/float64(interval), 4))
		for _, p := range pcts {
			row.Set(pname(p), percentile(a, p))
		}
		rows = append(rows, row)
	}
	if len(rows) > maxSeriesIntervals {
		rows = rows[len(rows)-maxSeriesIntervals:]
		trunc = true
	}
	out := jsonx.O("key", key, "intervalSeconds", interval, "buckets", len(rows), "series", rows)
	if trunc {
		out.Set("truncated", true)
		out.Set("comment", fmt.Sprintf("capped at %d intervals / %d interval items; widen interval= or narrow since/until",
			maxSeriesIntervals, maxSeriesItems))
	}
	return api.RespondPy(200, out)
}

func pyMod(a, b int64) int64 {
	m := a % b
	if m != 0 && (m < 0) != (b < 0) {
		m += b
	}
	return m
}

// ---------------------------------------------------------------- assert

var checkRe = regexp.MustCompile(`^(count|errors|errorrate|mean|min|max|stddev|sum|throughput|p\d+(?:[._]\d+)?)(lt|le|gt|ge|eq)$`)

var opSym = map[string]string{"lt": "<", "le": "<=", "gt": ">", "ge": ">=", "eq": "=="}
var statField = map[string]string{"count": "count", "errors": "errors", "errorrate": "errorRate",
	"mean": "mean", "min": "min", "max": "max", "stddev": "stdDev", "sum": "sum", "throughput": "throughput"}
var reserved = map[string]bool{"key": true, "p": true, "since": true, "until": true, "interval": true,
	"strict": true, "value": true, "ok": true, "raw": true, "time": true, "prefix": true, "format": true, "limit": true}

const checkHint = "use <statistic><operator>=<number>, e.g. p90lt=800, errorratelt=0.01, " +
	"countgt=1000. Statistics: count, errors, errorrate, mean, min, max, stddev, " +
	"sum, throughput, or any percentile such as p99 or p99.9. " +
	"Operators: lt, le, gt, ge, eq."

func pctOf(stat string) float64 {
	f, _ := strconv.ParseFloat(strings.ReplaceAll(stat[1:], "_", "."), 64)
	return f
}

func compare(op string, a, b float64) bool {
	switch op {
	case "lt":
		return a < b
	case "le":
		return a <= b
	case "gt":
		return a > b
	case "ge":
		return a >= b
	}
	return a == b
}

func toFloat(v any) (float64, bool) {
	switch x := v.(type) {
	case int64:
		return float64(x), true
	case int:
		return float64(x), true
	case float64:
		return x, true
	}
	return 0, false
}

type check struct {
	name, stat, op string
	threshold      float64
}

func (s *Service) assert(req *api.Req) *api.Response {
	rejectRenamed(req)
	key := req.Key("key")
	var checks []check
	for _, name := range req.QS.Keys() {
		if reserved[name] {
			continue
		}
		mname := name
		if strings.HasSuffix(mname, "\n") && !checkRe.MatchString(mname) {
			mname = mname[:len(mname)-1]
		}
		m := checkRe.FindStringSubmatch(mname)
		if m == nil {
			api.Fail(400, "Unrecognised check: "+name, "hint", checkHint)
		}
		raw, _ := req.QS.Get(name)
		th, err := api.PyFloatParse(pyStrip(raw))
		if err != nil {
			api.Fail(400, fmt.Sprintf("Threshold for %s is not a number.", name), "received", raw)
		}
		if strings.HasPrefix(m[1], "p") {
			if p := pctOf(m[1]); !(p >= 0 && p <= 100) {
				api.Fail(400, fmt.Sprintf("Percentile in %s must be between 0 and 100.", name))
			}
		}
		checks = append(checks, check{name, m[1], m[2], th})
	}
	if len(checks) == 0 {
		api.Fail(400, "No checks supplied.", "hint", "e.g. perf/assert?key=K&p90lt=800&errorratelt=0.01")
	}
	since, until := window(req)
	a, src, _ := s.aggregate(key, since, until)
	var extra []float64
	for _, c := range checks {
		if strings.HasPrefix(c.stat, "p") {
			extra = append(extra, pctOf(c.stat))
		}
	}
	summary := summarise(a, extra)
	var out *jsonx.Obj
	if cnt, _ := summary.Get("count"); cnt == 0 || cnt == int64(0) {
		var cl []any
		for _, c := range checks {
			cl = append(cl, jsonx.O("check", c.name, "pass", false, "comment", "no data points for this key"))
		}
		out = jsonx.O("key", key, "source", src, "pass", false, "failed", len(checks), "checks", cl, "summary", summary)
	} else {
		var results []any
		failed := 0
		for _, c := range checks {
			field := statField[c.stat]
			if field == "" {
				field = pname(pctOf(c.stat))
			}
			actual, _ := summary.Get(field)
			af, isNum := toFloat(actual)
			passed := isNum && compare(c.op, af, c.threshold)
			if !passed {
				failed++
			}
			results = append(results, jsonx.O("check", c.name, "statistic", field, "actual", actual,
				"operator", opSym[c.op], "threshold", c.threshold, "pass", passed))
		}
		out = jsonx.O("key", key, "source", src, "pass", failed == 0, "failed", failed, "checks", results, "summary", summary)
	}
	strict := req.Boolean("strict", false)
	status := 200
	if p, _ := out.Get("pass"); strict && p == false {
		status = 412
	}
	return api.RespondPy(status, out)
}

// ------------------------------------------------------------ keys / clear

func (s *Service) keys(req *api.Req) *api.Response {
	prefix := req.TextOr("prefix", "")
	vals := map[string]*ddb.AV{":pk": ddb.S(registry)}
	kc := "PK = :pk"
	if prefix != "" {
		kc += " AND begins_with(SK, :p)"
		vals[":p"] = ddb.S(prefix)
	}
	in := ddb.QueryInput{KeyCondition: kc, Expr: ddb.Expr{Values: vals}}
	var out []any
	truncated := false
	for {
		resp := s.query(in)
		for _, it := range resp.Items {
			out = append(out, jsonx.O("key", env.Str(it, "SK", ""), "firstTime", env.Int(it, "t0", 0),
				"lastTime", env.Int(it, "t1", 0)))
		}
		if len(out) >= maxKeys {
			truncated = len(out) > maxKeys || resp.LastEvaluatedKey != nil
			out = out[:maxKeys]
			break
		}
		if resp.LastEvaluatedKey == nil {
			break
		}
		in.ExclusiveStartKey = resp.LastEvaluatedKey
	}
	if out == nil {
		out = []any{}
	}
	var pv any
	if prefix != "" {
		pv = prefix
	}
	body := jsonx.O("count", len(out), "prefix", pv, "keys", out)
	if truncated {
		body.Set("truncated", true)
	}
	return api.RespondPy(200, body)
}

func (s *Service) batchDelete(keys []*ddb.Map) {
	for len(keys) > 0 {
		n := min(25, len(keys))
		reqs := make([]ddb.WriteRequest, n)
		for i := 0; i < n; i++ {
			reqs[i] = ddb.WriteRequest{Delete: keys[i]}
		}
		env.Must(s.e.DB.BatchWriteItem(s.tableName(), reqs))
		keys = keys[n:]
	}
}

func (s *Service) clear(req *api.Req) *api.Response {
	key := req.Key("key")
	deleted, more := 0, false
	for i := 0; i < readShards; i++ {
		kc, vals := pkEq(pk(key, i))
		in := ddb.QueryInput{KeyCondition: kc, Projection: "PK, SK", Expr: ddb.Expr{Values: vals}}
		var dels []*ddb.Map
		for {
			resp := s.query(in)
			for _, it := range resp.Items {
				dels = append(dels, ddb.NewMap("PK", it.Get("PK"), "SK", it.Get("SK")))
				deleted++
			}
			lek := resp.LastEvaluatedKey
			if lek == nil || deleted >= maxClear {
				more = lek != nil
				break
			}
			in.ExclusiveStartKey = lek
		}
		s.batchDelete(dels)
		if deleted >= maxClear {
			more = true
			break
		}
	}
	s.mu.Lock()
	delete(s.registered, key)
	s.mu.Unlock()
	if !more {
		_, err := s.e.DB.DeleteItem(ddb.DeleteInput{Table: s.tableName(), Key: ddb.NewMap("PK", ddb.S(registry), "SK", ddb.S(key))})
		env.Must(err)
	}
	comment := "cleared"
	if more {
		comment = "partially cleared - call again to continue"
	}
	return api.RespondPy(200, jsonx.O("key", key, "deleted", deleted, "more", more, "comment", comment))
}

type point struct {
	ms  int64
	val ddb.Dec
	ok  bool
}

// num is num(): an int when whole, else a float.
func num(d ddb.Dec) any {
	if d.IsInt() {
		r := d.Rat()
		if r.Num().IsInt64() {
			return r.Num().Int64()
		}
		return r.Num()
	}
	return decFloat(d)
}

func (s *Service) export(req *api.Req) *api.Response {
	rejectRenamed(req)
	key := req.Key("key")
	format := strings.ToLower(req.TextOr("format", "csv"))
	if format != "csv" && format != "json" {
		api.Fail(400, "'format' must be csv or json.", "received", format, "allowed", []any{"csv", "json"})
	}
	since, until := window(req)
	limit, _ := req.Integer("limit", api.IntOpts{Default: 10000, Lo: api.I64(1), Hi: api.I64(maxExport)})
	sv := int64(0)
	if since != nil {
		sv = *since
	}
	uv := int64(9999999999)
	if until != nil {
		uv = *until
	}
	los := fmt.Sprintf("RAW#%015d", sv*1000)
	his := fmt.Sprintf("RAW#%015d~", uv*1000+999)
	var rows []point
	for i := 0; i < readShards; i++ {
		kc, vals := pkEq(pk(key, i))
		vals[":lo"], vals[":hi"] = ddb.S(los), ddb.S(his)
		in := ddb.QueryInput{KeyCondition: kc + " AND SK BETWEEN :lo AND :hi", Expr: ddb.Expr{Values: vals}}
		var got []point
		for int64(len(got)) <= limit {
			resp := s.query(in)
			for _, it := range resp.Items {
				ms, _ := strconv.ParseInt(strings.Split(env.Str(it, "SK", ""), "#")[1], 10, 64)
				okv := true
				if a := it.Get("ok"); a != nil {
					okv = pyTruthy(a)
				}
				got = append(got, point{ms, decOf(it.Get("v")), okv})
			}
			if resp.LastEvaluatedKey == nil {
				break
			}
			in.ExclusiveStartKey = resp.LastEvaluatedKey
		}
		rows = append(rows, got...)
		sort.SliceStable(rows, func(a, b int) bool {
			if rows[a].ms != rows[b].ms {
				return rows[a].ms < rows[b].ms
			}
			if c := rows[a].val.Cmp(rows[b].val); c != 0 {
				return c < 0
			}
			return !rows[a].ok && rows[b].ok
		})
		if int64(len(rows)) > limit+1 {
			rows = rows[:limit+1]
		}
	}
	truncated := int64(len(rows)) > limit
	if truncated {
		rows = rows[:limit]
	}
	if format == "json" {
		pts := make([]any, len(rows))
		for i, r := range rows {
			pts[i] = jsonx.O("timestampMs", r.ms, "value", num(r.val), "ok", r.ok)
		}
		body := jsonx.O("key", key, "count", len(rows), "truncated", truncated, "points", pts)
		if len(rows) == 0 {
			body.Set("comment", fmt.Sprintf("no raw points - record them with raw=true; they are kept for %d days", retentionDays))
		}
		return api.RespondPy(200, body)
	}
	lines := []string{"timestampMs,value,ok"}
	for _, r := range rows {
		var vs string
		switch x := num(r.val).(type) {
		case float64:
			vs = jsonx.PyFloat(x)
		default:
			vs = fmt.Sprint(x)
		}
		okS := "false"
		if r.ok {
			okS = "true"
		}
		lines = append(lines, fmt.Sprintf("%d,%s,%s", r.ms, vs, okS))
	}
	if truncated {
		lines = append(lines, fmt.Sprintf("# truncated at limit=%d", limit))
	}
	if len(rows) == 0 {
		lines = append(lines, fmt.Sprintf("# no raw points - record them with raw=true, kept for %d days", retentionDays))
	}
	return api.Raw(200, []byte(strings.Join(lines, "\n")+"\n"), "text/csv; charset=utf-8",
		api.Header{Name: "Content-Disposition", Value: fmt.Sprintf(`inline; filename="%s.csv"`, key)})
}

func pyTruthy(a *ddb.AV) bool {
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

// New is the perf service.
func New(e *env.Env) *Service { return &Service{e: e, registered: map[string]int64{}} }

// API is the HTTP side of the service.
func (s *Service) API() *api.Service {
	return &api.Service{Name: "perf", Flavor: api.Python,
		Routes: map[string]api.Handler{"add": s.add, "stats": s.stats, "series": s.series,
			"assert": s.assert, "keys": s.keys, "clear": s.clear, "export": s.export},
		Index: func() *jsonx.Obj {
			return jsonx.O("description", "Record performance data points and read back exact counts, "+
				"means and bounds, histogram percentiles, time series and pass/fail gates.")
		}}
}
