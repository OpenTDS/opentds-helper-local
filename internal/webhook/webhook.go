// Package webhook ports src/webhook.py: capture inbound requests, read them back.
package webhook

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"math"
	"math/big"
	"strings"
	"time"
	"unicode/utf8"

	"helperapi/internal/api"
	"helperapi/internal/ddb"
	"helperapi/internal/env"
	"helperapi/internal/jsonx"
)

const (
	maxBodyBytes   = 300 * 1024
	waitMaxS       = 20
	listDefault    = 50
	listMax        = 500
	cursorSeq      = "!cursor"
	eventFloor     = "0"
	settleDefaultS = 2
	settleMaxS     = 10
	remainingCap   = 100
)

type service struct{ e *env.Env }

func (s *service) retentionS() int64 {
	d := s.e.Cfg.WebhookRetentionDays
	if d == 0 {
		d = 30
	}
	return int64(d) * 86400
}

func seq(nowMs int64) string {
	n, _ := rand.Int(rand.Reader, big.NewInt(10_000_000))
	return fmt.Sprintf("%015d-%07d", nowMs, n.Int64())
}

// asciiJSONLen is len(json.dumps(obj)) (ensure_ascii=True, default separators).
func asciiJSONLen(o *jsonx.Obj) int {
	s := jsonx.Marshal(o, jsonx.Style{ItemSep: ", ", KeySep: ": "})
	n := 0
	for _, r := range s {
		switch {
		case r < 0x80:
			n++
		case r > 0xFFFF:
			n += 12
		default:
			n += 6
		}
	}
	return n
}

func strMap(o *jsonx.Obj) *ddb.Map {
	m := ddb.NewMap()
	for _, k := range o.Keys() {
		m.Set(k, ddb.S(o.V(k).(string)))
	}
	return m
}

func (s *service) receive(req *api.Req) *api.Response {
	key := req.Key("key")
	status, _ := req.Integer("status", api.IntOpts{Default: 200, Lo: api.I64(200), Hi: api.I64(599)})
	nowMs := s.e.NowMs()
	body := req.BodyBytes()

	query := jsonx.O()
	for _, k := range req.Event.Query.Keys() {
		lk := strings.ToLower(k)
		if lk == "key" || lk == "status" {
			continue
		}
		v, _ := req.Event.Query.Get(k)
		query.Set(k, v)
	}
	headers := jsonx.O()
	for _, k := range req.Headers.Keys() {
		v, _ := req.Headers.Get(k)
		headers.Set(k, v)
	}
	item := ddb.NewMap(
		"key", ddb.S(key),
		"seq", ddb.S(seq(nowMs)),
		"receivedTime", ddb.Int(nowMs/1000),
		"receivedTimeMs", ddb.Int(nowMs),
		"method", ddb.S(req.Method),
		"query", ddb.M(strMap(query)),
		"headers", ddb.M(strMap(headers)),
		"sourceIp", ddb.S(req.Event.SourceIP),
		"contentType", ddb.S(req.Header("content-type")),
		"bytes", ddb.Int(int64(len(body))),
		"ttl", ddb.Int(nowMs/1000+s.retentionS()),
	)
	budget := maxBodyBytes - asciiJSONLen(headers) - asciiJSONLen(query)
	if budget < 4096 {
		budget = 4096
	}
	if utf8.Valid(body) {
		text := string(body)
		if len(body) > budget {
			item.Set("body", ddb.S(strings.ToValidUTF8(string(body[:budget]), "")))
			item.Set("bodyTruncated", ddb.Bool(true))
		} else {
			item.Set("body", ddb.S(text))
			t := pyStrip(text)
			if strings.HasPrefix(t, "{") || strings.HasPrefix(t, "[") {
				if _, err := jsonx.ParsePy(text); err == nil {
					item.Set("isJson", ddb.Bool(true))
				}
			}
		}
	} else {
		lim := budget * 3 / 4
		cut := body
		if len(cut) > lim {
			cut = cut[:lim]
		}
		item.Set("bodyBase64", ddb.S(base64.StdEncoding.EncodeToString(cut)))
		if len(body) > lim {
			item.Set("bodyTruncated", ddb.Bool(true))
		}
	}
	_, err := s.e.DB.PutItem(ddb.PutInput{Table: env.WebhookTable, Item: item})
	env.Must(err)
	if status == 204 || status == 304 {
		return api.Raw(int(status), []byte{}, "text/plain")
	}
	return api.RespondPy(int(status), jsonx.O("received", true, "key", key, "seq", item.Get("seq").S,
		"receivedTime", nowMs/1000, "status", status))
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

func present(it *ddb.Map) *jsonx.Obj {
	out := jsonx.O()
	for _, k := range it.Keys() {
		if k == "ttl" || k == "isJson" {
			continue
		}
		out.Set(k, env.Py(it.Get(k)))
	}
	if a := it.Get("isJson"); a != nil && a.K == ddb.KBOOL && a.Bool {
		if v, err := jsonx.ParsePy(env.Str(it, "body", "")); err == nil {
			out.Set("json", v)
		}
	}
	return out
}

func (s *service) query(key string, sinceMs *int64, limit int) ([]*ddb.Map, bool) {
	lo := eventFloor
	if sinceMs != nil {
		lo = fmt.Sprintf("%015d", *sinceMs)
	}
	f := false
	var items []*ddb.Map
	var lek *ddb.Map
	for {
		out, err := s.e.DB.Query(ddb.QueryInput{Table: env.WebhookTable,
			KeyCondition: "#k = :k AND #s >= :s",
			Expr: ddb.Expr{Names: map[string]string{"#k": "key", "#s": "seq"},
				Values: map[string]*ddb.AV{":k": ddb.S(key), ":s": ddb.S(lo)}},
			ScanForward: &f, Limit: limit + 1 - len(items), ExclusiveStartKey: lek})
		env.Must(err)
		items = append(items, out.Items...)
		lek = out.LastEvaluatedKey
		if lek == nil || len(items) > limit {
			break
		}
	}
	if len(items) > limit {
		return items[:limit], true
	}
	return items, false
}

func sinceMs(req *api.Req) *int64 {
	since, ok := req.Number("since")
	if !ok {
		return nil
	}
	if math.IsInf(since, 0) {
		panic(&api.Internal{Type: "OverflowError", Err: errors.New("cannot convert float infinity to integer")})
	}
	if math.IsNaN(since) {
		panic(&api.Internal{Type: "ValueError", Err: errors.New("cannot convert float NaN to integer")})
	}
	v := since
	if !(since > 1e11) {
		v = since * 1000
	}
	if math.IsInf(v, 0) {
		panic(&api.Internal{Type: "OverflowError", Err: errors.New("cannot convert float infinity to integer")})
	}
	n := int64(math.Trunc(v))
	if math.Trunc(v) > 9.2e18 {
		n = math.MaxInt64
	}
	if n < 0 {
		n = 0
	}
	return &n
}

func monotonic(start time.Time) float64 { return time.Since(start).Seconds() }

func sleepS(d float64) { time.Sleep(time.Duration(d * float64(time.Second))) }

func (s *service) list(req *api.Req) *api.Response {
	key := req.Key("key")
	limit, _ := req.Integer("limit", api.IntOpts{Default: listDefault, Lo: api.I64(1), Hi: api.I64(listMax)})
	wait, _ := req.Integer("wait", api.IntOpts{Default: 0, Lo: api.I64(0), Hi: api.I64(waitMaxS)})
	since := sinceMs(req)
	start := time.Now()
	delay := 0.25
	var items []*ddb.Map
	var more bool
	for {
		items, more = s.query(key, since, int(limit))
		left := float64(wait) - monotonic(start)
		if len(items) > 0 || left <= 0 {
			break
		}
		sleepS(math.Min(delay, left))
		delay = math.Min(1.0, delay*1.5)
	}
	events := make([]any, len(items))
	for i, it := range items {
		events[i] = present(it)
	}
	return api.RespondPy(200, jsonx.O("key", key, "count", len(items), "more", more,
		"waitedMs", int64(monotonic(start)*1000), "events", events))
}

func (s *service) cursor(key string) *ddb.Map {
	it, err := s.e.DB.GetItem(ddb.GetInput{Table: env.WebhookTable,
		Key: ddb.NewMap("key", ddb.S(key), "seq", ddb.S(cursorSeq)), ConsistentRead: true})
	env.Must(err)
	return it
}

func afterCond(key, after string) (string, ddb.Expr) {
	x := ddb.Expr{Names: map[string]string{"#k": "key", "#s": "seq"},
		Values: map[string]*ddb.AV{":k": ddb.S(key)}}
	if after != "" {
		x.Values[":s"] = ddb.S(after)
		return "#k = :k AND #s > :s", x
	}
	x.Values[":s"] = ddb.S(eventFloor)
	return "#k = :k AND #s >= :s", x
}

func (s *service) oldestUnread(key, after string) *ddb.Map {
	kc, x := afterCond(key, after)
	t := true
	out, err := s.e.DB.Query(ddb.QueryInput{Table: env.WebhookTable, KeyCondition: kc, Expr: x,
		ScanForward: &t, Limit: 1, ConsistentRead: true})
	env.Must(err)
	if len(out.Items) == 0 {
		return nil
	}
	return out.Items[0]
}

func (s *service) countAfter(key, after string) (int, bool) {
	n := 0
	var lek *ddb.Map
	for {
		kc, x := afterCond(key, after)
		out, err := s.e.DB.Query(ddb.QueryInput{Table: env.WebhookTable, KeyCondition: kc, Expr: x,
			Select: "COUNT", Limit: remainingCap + 1 - n, ExclusiveStartKey: lek})
		env.Must(err)
		n += out.Count
		lek = out.LastEvaluatedKey
		if lek == nil || n > remainingCap {
			break
		}
	}
	if n > remainingCap {
		return remainingCap, true
	}
	return n, false
}

func (s *service) take(key, prev, sq string, nowS int64) bool {
	vals := map[string]*ddb.AV{":s": ddb.S(sq), ":t": ddb.Int(nowS + s.retentionS())}
	cond := "attribute_not_exists(PopAfter)"
	if prev != "" {
		cond = "PopAfter = :p"
		vals[":p"] = ddb.S(prev)
	}
	_, err := s.e.DB.UpdateItem(ddb.UpdateInput{Table: env.WebhookTable,
		Key:       ddb.NewMap("key", ddb.S(key), "seq", ddb.S(cursorSeq)),
		Update:    "SET PopAfter = :s, #ttl = :t",
		Condition: cond,
		Expr:      ddb.Expr{Names: map[string]string{"#ttl": "ttl"}, Values: vals}})
	if ddb.IsConditionFailed(err) {
		return false
	}
	env.Must(err)
	return true
}

func empty(key string, waited int64, comment string, pending bool) *api.Response {
	out := jsonx.O("key", key, "exhausted", true, "body", nil, "remaining", 0,
		"waitedMs", waited, "comment", comment)
	if pending {
		out.Set("pending", true)
	}
	return api.RespondPy(200, out)
}

func (s *service) pop(req *api.Req) *api.Response {
	key := req.Key("key")
	wait, _ := req.Integer("wait", api.IntOpts{Default: 0, Lo: api.I64(0), Hi: api.I64(waitMaxS)})
	settle, _ := req.Integer("settle", api.IntOpts{Default: settleDefaultS, Lo: api.I64(0), Hi: api.I64(settleMaxS)})
	settleMs := settle * 1000
	start := time.Now()
	delay := 0.25
	pending := false
	var cur *ddb.Map
	for i := 0; i < 10000; i++ {
		cur = s.cursor(key)
		after := env.Str(cur, "PopAfter", "")
		it := s.oldestUnread(key, after)
		pending = false
		sleepFor := delay
		if it != nil {
			nowMs := s.e.NowMs()
			young := settleMs - (nowMs - env.Int(it, "receivedTimeMs", 0))
			if young <= 0 {
				sq := env.Str(it, "seq", "")
				if s.take(key, after, sq, nowMs/1000) {
					remaining, capped := s.countAfter(key, sq)
					age := nowMs/1000 - env.Int(it, "receivedTime", 0)
					if age < 0 {
						age = 0
					}
					out := jsonx.O("key", key, "exhausted", false, "remaining", remaining,
						"remainingCapped", capped, "waitedMs", int64(monotonic(start)*1000),
						"ageSeconds", age)
					out.Update(present(it))
					return api.RespondPy(200, out)
				}
				continue
			}
			pending = true
			sleepFor = float64(young) / 1000.0
		}
		left := float64(wait) - monotonic(start)
		if left <= 0 {
			break
		}
		sleepS(math.Max(0.05, math.Min(sleepFor, left)))
		delay = math.Min(1.0, delay*1.5)
	}
	waited := int64(monotonic(start) * 1000)
	if pending {
		return empty(key, waited, fmt.Sprintf("an event arrived less than %d s ago and is not handed out yet; "+
			"call again (use wait) - it has NOT been consumed", settleMs/1000), true)
	}
	if cur == nil {
		return empty(key, waited, "no events for this key", false)
	}
	return empty(key, waited, "no more events", false)
}

func (s *service) reset(req *api.Req) *api.Response {
	key := req.Key("key")
	since := sinceMs(req)
	nowS := s.e.NowS()
	in := ddb.UpdateInput{Table: env.WebhookTable,
		Key:  ddb.NewMap("key", ddb.S(key), "seq", ddb.S(cursorSeq)),
		Expr: ddb.Expr{Names: map[string]string{"#ttl": "ttl"}}}
	ttl := ddb.Int(nowS + s.retentionS())
	after := ""
	var comment string
	if since == nil {
		in.Update = "SET #ttl = :t REMOVE PopAfter"
		in.Values = map[string]*ddb.AV{":t": ttl}
		comment = "pointer reset to the first event"
	} else {
		if *since > 0 {
			after = fmt.Sprintf("%015d-9999999", *since-1)
			in.Update = "SET PopAfter = :a, #ttl = :t"
			in.Values = map[string]*ddb.AV{":a": ddb.S(after), ":t": ttl}
		} else {
			in.Update = "SET #ttl = :t REMOVE PopAfter"
			in.Values = map[string]*ddb.AV{":t": ttl}
		}
		comment = "pointer set to the first event received at or after since"
	}
	_, err := s.e.DB.UpdateItem(in)
	env.Must(err)
	remaining, capped := s.countAfter(key, after)
	out := jsonx.O("key", key, "reset", true, "remaining", remaining, "remainingCapped", capped, "comment", comment)
	if since != nil {
		out.Set("sinceMs", *since)
	}
	return api.RespondPy(200, out)
}

func (s *service) clear(req *api.Req) *api.Response {
	key := req.Key("key")
	deleted := 0
	var lek *ddb.Map
	var reqs []ddb.WriteRequest
	for {
		out, err := s.e.DB.Query(ddb.QueryInput{Table: env.WebhookTable, KeyCondition: "#k = :k",
			Projection: "#k, seq",
			Expr: ddb.Expr{Names: map[string]string{"#k": "key"},
				Values: map[string]*ddb.AV{":k": ddb.S(key)}},
			ExclusiveStartKey: lek})
		env.Must(err)
		for _, it := range out.Items {
			reqs = append(reqs, ddb.WriteRequest{Delete: ddb.NewMap("key", it.Get("key"), "seq", it.Get("seq"))})
			if env.Str(it, "seq", "") != cursorSeq {
				deleted++
			}
		}
		lek = out.LastEvaluatedKey
		if lek == nil {
			break
		}
	}
	for len(reqs) > 0 {
		n := len(reqs)
		if n > 25 {
			n = 25
		}
		env.Must(s.e.DB.BatchWriteItem(env.WebhookTable, reqs[:n]))
		reqs = reqs[n:]
	}
	return api.RespondPy(200, jsonx.O("key", key, "deleted", deleted))
}

// New is the webhook service.
func New(e *env.Env) *api.Service {
	s := &service{e}
	return &api.Service{Name: "webhook", Flavor: api.Python,
		Routes: map[string]api.Handler{"receive": s.receive, "list": s.list, "pop": s.pop, "reset": s.reset, "clear": s.clear},
		Index: func() *jsonx.Obj {
			return jsonx.O("description", "Capture inbound webhooks and read them back: all at once (list, newest first) or one at a time (pop, oldest first).")
		}}
}
