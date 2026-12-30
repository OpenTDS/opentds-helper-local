package server

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"helperapi/internal/env"
)

// These port the 1.5 reference tests in tests/test_recon.py that fake the
// clock (at(monkeypatch, ms)), which the HTTP shim cannot do.

type reconT struct {
	t   *testing.T
	ts  *httptest.Server
	now atomic.Int64
}

func newReconT(t *testing.T) *reconT {
	r := &reconT{t: t}
	r.now.Store(1_800_000_000_000)
	e := env.New(env.Config{})
	e.Now = func() time.Time { return time.UnixMilli(r.now.Load()) }
	r.ts = httptest.NewServer(New(e))
	t.Cleanup(r.ts.Close)
	return r
}

func (r *reconT) at(ms int64) { r.now.Store(ms) }

func (r *reconT) call(method, action string, qs map[string]string, body string) (int, string) {
	r.t.Helper()
	v := url.Values{}
	for k, x := range qs {
		v.Set(k, x)
	}
	req, _ := http.NewRequest(method, r.ts.URL+"/v1/recon/"+action+"?"+v.Encode(), strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "text/plain")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		r.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func (r *reconT) ok(action string, qs map[string]string) map[string]any {
	r.t.Helper()
	st, b := r.call("GET", action, qs, "")
	if st != 200 {
		r.t.Fatalf("%s %v: %d %s", action, qs, st, b)
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(b), &out); err != nil {
		r.t.Fatal(err)
	}
	return out
}

func (r *reconT) post(action, key string, values []string) {
	r.t.Helper()
	if st, b := r.call("POST", action, map[string]string{"key": key}, strings.Join(values, "\n")); st != 200 {
		r.t.Fatalf("POST %s: %d %s", action, st, b)
	}
}

func vals(b map[string]any) []string {
	var out []string
	for _, g := range b["groups"].([]any) {
		out = append(out, g.(map[string]any)["value"].(string))
	}
	return out
}

func eq[T comparable](t *testing.T, what string, got, want T) {
	t.Helper()
	if got != want {
		t.Fatalf("%s: got %v, want %v", what, got, want)
	}
}

func TestReconSlowerListsTheSlowestFirst(t *testing.T) {
	r := newReconT(t)
	t0 := int64(1_800_000_000_000)
	r.post("expect", "s1", []string{"fast", "edge", "slow", "slower", "never", "bad"})
	r.ok("confirm", map[string]string{"key": "s1", "value": "early"})
	for _, x := range []struct {
		v string
		d int64
	}{{"fast", 100}, {"edge", 5000}, {"slow", 5001}, {"slower", 60000}} {
		r.at(t0 + x.d)
		r.ok("confirm", map[string]string{"key": "s1", "value": x.v})
	}
	r.at(t0 + 9000)
	r.ok("confirm", map[string]string{"key": "s1", "value": "early2"})
	r.at(t0 + 9500)
	r.ok("expect", map[string]string{"key": "s1", "value": "early2"})
	b := r.ok("list", map[string]string{"key": "s1", "slower": "5000"})
	eq(t, "order", strings.Join(vals(b), ","), "slower,slow")
	eq(t, "total", b["total"].(float64), 2)
	eq(t, "slowerMs", b["slowerMs"].(float64), 5000)
	eq(t, "max", b["groups"].([]any)[0].(map[string]any)["maxLatencyMs"].(float64), 60000)
	eq(t, "slower=0", r.ok("list", map[string]string{"key": "s1", "slower": "0"})["total"].(float64), 4)
	b = r.ok("list", map[string]string{"key": "s1", "slower": "5000", "limit": "1", "start": "2"})
	eq(t, "page", strings.Join(vals(b), ","), "slow")
	b = r.ok("list", map[string]string{"key": "s1", "slower": "5000", "status": "unreconciled"})
	if len(b["groups"].([]any)) != 0 || !strings.Contains(b["comment"].(string), "5000 ms") {
		t.Fatalf("unreconciled: %v", b)
	}
	_, csv := r.call("GET", "list", map[string]string{"key": "s1", "slower": "5000", "format": "csv"}, "")
	lines := strings.Split(strings.TrimSpace(csv), "\n")
	if len(lines) != 3 || !strings.HasPrefix(lines[1], "slower,matched") {
		t.Fatalf("csv: %q", csv)
	}
	for _, bad := range []string{"abc", "-1", ""} {
		if st, _ := r.call("GET", "list", map[string]string{"key": "s1", "slower": bad}, ""); st != 400 {
			t.Fatalf("slower=%q: %d", bad, st)
		}
	}
	// Above the slowest pairing: nothing to list.
	b = r.ok("list", map[string]string{"key": "s1", "slower": "60000"})
	eq(t, "above", b["total"].(float64), 0)
}

func TestReconSlowerUsesTheSlowestPairingOfASharedKey(t *testing.T) {
	r := newReconT(t)
	t0 := int64(1_800_000_000_000)
	r.post("expect", "s2", []string{"v", "v", "v"})
	var b map[string]any
	for _, d := range []int64{1000, 60000} {
		r.at(t0 + d)
		b = r.ok("confirm", map[string]string{"key": "s2", "value": "v"})
	}
	eq(t, "latencyMs", b["latencyMs"].(float64), 60000)
	g := r.ok("list", map[string]string{"key": "s2", "slower": "5000"})["groups"].([]any)[0].(map[string]any)
	eq(t, "status", g["status"].(string), "short")
	eq(t, "first", g["latencyMs"].(float64), 1000)
	eq(t, "max", g["maxLatencyMs"].(float64), 60000)
	maxOf := func() float64 {
		return r.ok("get", map[string]string{"key": "s2"})["latencyMs"].(map[string]any)["max"].(float64)
	}
	eq(t, "summary max", maxOf(), 60000)
	r.at(t0 + 70000)
	r.ok("confirm", map[string]string{"key": "s2", "value": "v"})
	r.at(t0 + 900000)
	r.ok("confirm", map[string]string{"key": "s2", "value": "v"})
	g = r.ok("list", map[string]string{"key": "s2", "slower": "5000"})["groups"].([]any)[0].(map[string]any)
	eq(t, "max after over", g["maxLatencyMs"].(float64), 70000)
	eq(t, "summary max after", maxOf(), 70000)
}

func TestReconSlowerPagesHoldEveryGroupOnceInOrder(t *testing.T) {
	r := newReconT(t)
	t0 := int64(1_800_000_000_000)
	var all []string
	for i := 0; i < 250; i++ {
		all = append(all, "v"+string(rune('0'+i/100))+string(rune('0'+i/10%10))+string(rune('0'+i%10)))
	}
	r.post("expect", "s4", all)
	for n := 0; n < 5; n++ {
		r.at(t0 + 1000*int64(n+1))
		r.post("confirm", "s4", all[n*50:n*50+50])
	}
	var want []string
	for n := 4; n > 0; n-- {
		want = append(want, all[n*50:n*50+50]...)
	}
	b := r.ok("list", map[string]string{"key": "s4", "slower": "1000", "limit": "1000"})
	eq(t, "total", b["total"].(float64), 200)
	eq(t, "order", strings.Join(vals(b), ","), strings.Join(want, ","))
	var got []string
	for _, s := range []string{"1", "71", "141"} {
		got = append(got, vals(r.ok("list", map[string]string{"key": "s4", "slower": "1000", "start": s, "limit": "70"}))...)
	}
	eq(t, "paged", strings.Join(got, ","), strings.Join(want, ","))
}

// MAX_RECORDS is 20: the count goes on, the records stop.
func TestReconRecordsAreCappedNotTheCount(t *testing.T) {
	r := newReconT(t)
	var v []string
	for i := 0; i < 25; i++ {
		v = append(v, "x")
	}
	r.post("expect", "i4", v)
	g := r.ok("list", map[string]string{"key": "i4"})["groups"].([]any)[0].(map[string]any)
	eq(t, "expected", g["expected"].(float64), 25)
	eq(t, "records", len(g["expectedRecords"].([]any)), 20)
	for i := 0; i < 3; i++ {
		r.ok("expect", map[string]string{"key": "i4", "value": "x"})
	}
	g = r.ok("list", map[string]string{"key": "i4"})["groups"].([]any)[0].(map[string]any)
	eq(t, "expected after", g["expected"].(float64), 28)
	eq(t, "records after", len(g["expectedRecords"].([]any)), 20)
}
