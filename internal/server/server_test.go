package server

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"helperapi/internal/env"
)

func get(t *testing.T, base, path string) string {
	t.Helper()
	r, err := http.Get(base + path)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	b, _ := io.ReadAll(r.Body)
	return string(b)
}

// Memory exported from one server and loaded into another reads back the same.
func TestSnapshotRoundTrip(t *testing.T) {
	a := New(env.New(env.Config{}))
	ta := httptest.NewServer(a)
	defer ta.Close()
	get(t, ta.URL, "/v1/lists/push?key=rt&name=Zo%C3%AB")
	get(t, ta.URL, "/v1/lists/vars/set?key=rt&name=token&value=abc")
	get(t, ta.URL, "/v1/perf/add?key=rt&value=1,2,3")
	snap := a.Snapshot()

	b := New(env.New(env.Config{}))
	if err := b.Restore(snap); err != nil {
		t.Fatal(err)
	}
	tb := httptest.NewServer(b)
	defer tb.Close()
	if s := get(t, tb.URL, "/v1/lists/pop?key=rt"); !strings.Contains(s, `"name": "Zoë"`) {
		t.Fatalf("pop after restore: %s", s)
	}
	if s := get(t, tb.URL, "/v1/lists/vars/get?key=rt&name=token"); !strings.Contains(s, `"value": "abc"`) {
		t.Fatalf("vars after restore: %s", s)
	}
	if s := get(t, tb.URL, "/v1/perf/stats?key=rt"); !strings.Contains(s, `"count": 3`) {
		t.Fatalf("perf after restore: %s", s)
	}
	if err := b.Restore([]byte(`{"format": "something-else"}`)); err == nil {
		t.Fatal("a foreign file was accepted")
	}
}

// Every probe of health/check passes against this build.
func TestHealthCheck(t *testing.T) {
	ts := httptest.NewServer(New(env.New(env.Config{})))
	defer ts.Close()
	if s := get(t, ts.URL, "/v1/health/check"); !strings.Contains(s, `"summary": "11 of 11 probes passed"`) {
		t.Fatalf("health/check: %s", s)
	}
}

func TestExcludedAndDiscovery(t *testing.T) {
	ts := httptest.NewServer(New(env.New(env.Config{})))
	defer ts.Close()
	r, _ := http.Get(ts.URL + "/v1/mail/send")
	if r.StatusCode != 501 {
		t.Fatalf("mail: %d", r.StatusCode)
	}
	if s := get(t, ts.URL, "/v1"); !strings.Contains(s, `"name": "Test Helper API"`) {
		t.Fatalf("index: %.200s", s)
	}
}
