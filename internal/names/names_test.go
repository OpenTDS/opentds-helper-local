package names

import (
	"strings"
	"testing"

	"helperapi/internal/api"
)

func call(q string) string {
	ev := &api.Event{Method: "GET", Proxy: "get", Query: api.ParseQuery(q), Headers: api.NewParams()}
	return string(New().Run(ev).Body)
}

func TestGolden(t *testing.T) {
	out := call("region=AU&seed=health-check")
	if !strings.Contains(out, "Grace Debbie Gallo") || !strings.Contains(out, "Clive Neville Gallo") {
		t.Fatal(out)
	}
	t.Log(call("notregion=au,nz&seed=x"))
}
