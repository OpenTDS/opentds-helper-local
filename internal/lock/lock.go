// Package lock ports src/lock.py: 60-second leases on a caller-chosen key.
package lock

import (
	"fmt"
	"math/rand"
	"strings"
	"time"

	"helperapi/internal/api"
	"helperapi/internal/ddb"
	"helperapi/internal/env"
	"helperapi/internal/jsonx"
)

const (
	maxHoldS = 60
	waitMaxS = 20
	pollMinS = 0.20
	pollMaxS = 0.35
	gcAfterS = 86400
	sep      = ":"
)

type service struct{ e *env.Env }

func (s *service) tryClaim(key string) (string, int64, bool) {
	now := s.e.NowS()
	ref := key + sep + api.TokenHex(4)
	expires := now + maxHoldS
	_, err := s.e.DB.UpdateItem(ddb.UpdateInput{
		Table:     env.LockTable,
		Key:       ddb.NewMap("LockKey", ddb.S(key)),
		Update:    "SET LockId = :id, ExpiresAt = :exp, ClaimedAt = :now, GcAt = :gc",
		Condition: "attribute_not_exists(LockKey) OR ExpiresAt <= :now",
		Expr: ddb.Expr{Values: map[string]*ddb.AV{":id": ddb.S(ref), ":exp": ddb.Int(expires),
			":now": ddb.Int(now), ":gc": ddb.Int(now + gcAfterS)}},
	})
	if ddb.IsConditionFailed(err) {
		return "", 0, false
	}
	env.Must(err)
	return ref, expires, true
}

func (s *service) read(key string) *ddb.Map {
	it, err := s.e.DB.GetItem(ddb.GetInput{Table: env.LockTable, Key: ddb.NewMap("LockKey", ddb.S(key)), ConsistentRead: true})
	env.Must(err)
	if it == nil {
		return ddb.NewMap()
	}
	return it
}

func releaseURL(req *api.Req, ref string) string {
	return req.Event.BaseURL + "/lock/release?ref=" + api.PyQuote(ref, "")
}

func (s *service) acquire(req *api.Req) *api.Response {
	if _, ok := req.Text("key"); !ok {
		api.Fail(400, "Missing required query parameter 'key'.",
			"hint", "the key is whatever the scripts agree to contend on - usually an identifier of the shared resource, e.g. key=test-account-07")
	}
	key := req.Key("key")
	waitS, _ := req.Integer("wait", api.IntOpts{Default: 0, Lo: api.I64(0), Hi: api.I64(waitMaxS)})

	started := s.e.NowF()
	deadline := started + float64(waitS)
	for {
		if ref, expires, ok := s.tryClaim(key); ok {
			url := releaseURL(req, ref)
			return api.RespondPy(200, jsonx.O("locked", true, "key", key, "ref", ref,
				"maxSeconds", maxHoldS, "expiresTime", expires,
				"waitedMs", int64((s.e.NowF()-started)*1000),
				"releaseUrl", url, "comment", "release it with "+url))
		}
		now := s.e.NowF()
		if now >= deadline {
			held := s.read(key)
			freeIn := env.Int(held, "ExpiresAt", 0) - int64(now)
			if freeIn < 0 {
				freeIn = 0
			}
			return api.RespondPy(200, jsonx.O("locked", false, "key", key, "ref", nil,
				"freeInSeconds", freeIn, "waitedMs", int64((now-started)*1000),
				"comment", fmt.Sprintf("another script holds this lock; it frees in at most %d seconds. "+
					"Call again, or pass wait=SECONDS (max %d) to hold the request open until it frees.", freeIn, waitMaxS)))
		}
		d := pollMinS + rand.Float64()*(pollMaxS-pollMinS)
		if rem := deadline - now; rem < d {
			d = rem
		}
		time.Sleep(time.Duration(d * float64(time.Second)))
	}
}

func (s *service) release(req *api.Req) *api.Response {
	ref, ok := req.Text("ref")
	if !ok {
		api.Fail(400, "Missing required query parameter 'ref'.", "hint", "pass the ref that lock/acquire returned")
	}
	if !strings.Contains(ref, sep) {
		api.Fail(400, "'ref' is not in the expected form key"+sep+"code.", "received", ref,
			"hint", "pass the ref exactly as lock/acquire returned it, URL-encoded")
	}
	key := ref[:strings.LastIndex(ref, sep)]
	if !api.KeyRe.MatchString(key) && !pyMatchTrailingNL(key) {
		api.Fail(400, "'ref' does not carry a usable key.", "received", ref, "hint", "a '+' in a ref must be sent as %2B")
	}
	now := s.e.NowS()
	old, err := s.e.DB.UpdateItem(ddb.UpdateInput{
		Table:        env.LockTable,
		Key:          ddb.NewMap("LockKey", ddb.S(key)),
		Update:       "SET ExpiresAt = :zero REMOVE LockId",
		Condition:    "LockId = :id",
		Expr:         ddb.Expr{Values: map[string]*ddb.AV{":id": ddb.S(ref), ":zero": ddb.Int(0)}},
		ReturnValues: "ALL_OLD",
	})
	if err == nil {
		claimed := env.Int(old, "ClaimedAt", now)
		held := now - claimed
		if held < 0 {
			held = 0
		}
		return api.RespondPy(200, jsonx.O("released", true, "key", key, "ref", ref, "heldSeconds", held))
	}
	if !ddb.IsConditionFailed(err) {
		env.Must(err)
	}
	it := s.read(key)
	expires := env.Int(it, "ExpiresAt", 0)
	var reason string
	switch {
	case it.Len() == 0:
		reason = "no lock has ever been taken on this key"
	case !it.Has("LockId"):
		reason = "already released"
	case expires > now:
		reason = fmt.Sprintf("not the current holder - this key is held by another script for another %d seconds; "+
			"either your lock expired and was taken, or this ref was never valid", expires-now)
	default:
		reason = "not the current holder - the lock on this key has already expired"
	}
	return api.RespondPy(200, jsonx.O("released", false, "key", key, "ref", ref, "reason", reason))
}

// pyMatchTrailingNL: Python's re '$' also matches before a final newline.
func pyMatchTrailingNL(k string) bool {
	return strings.HasSuffix(k, "\n") && api.KeyRe.MatchString(k[:len(k)-1])
}

// New is the lock service.
func New(e *env.Env) *api.Service {
	s := &service{e}
	return &api.Service{Name: "lock", Flavor: api.Python,
		Routes: map[string]api.Handler{"acquire": s.acquire, "release": s.release},
		Index: func() *jsonx.Obj {
			return jsonx.O("description", "Short-lived (60 s, no renew) mutual exclusion on a caller-chosen key. Busy is 200 with locked:false.")
		}}
}
