package qr

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"

	"helperapi/internal/api"
)

func get(q string) *api.Response {
	ev := &api.Event{Method: "GET", Proxy: "get", Query: api.ParseQuery(q), Headers: api.NewParams(), BaseURL: "http://x/v1"}
	return New().Run(ev)
}

func TestGolden(t *testing.T) {
	r := get("text=HEALTH%20CHECK&format=svg")
	h := sha256.Sum256(r.Body)
	if hex.EncodeToString(h[:]) != "c7f11a94fa5c390539e0bb2fbea90e7c7a937f9dec598f34a516470e78c04a6f" {
		t.Fatal(string(r.Body))
	}
}

func TestVersions(t *testing.T) {
	n := map[int]int{1: 5, 7: 60, 20: 300, 40: 1200}
	for _, v := range []int{1, 7, 20, 40} {
		for _, e := range []string{"L", "M", "Q", "H"} {
			txt := ""
			for i := 0; i < n[v]; i++ {
				txt += "x"
			}
			m, s, _, _, err := Make(txt, e, v)
			if err != nil {
				t.Log(v, e, err)
				continue
			}
			h := sha256.Sum256([]byte(SVG(m, s, 8, 4)))
			t.Logf("%d %s %s", v, e, hex.EncodeToString(h[:])[:12])
		}
	}
}
