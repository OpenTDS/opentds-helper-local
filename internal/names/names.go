// Package names ports src/names.py: regional personas, repeatable with seed.
package names

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"math/big"
	"sort"
	"strings"

	"helperapi/internal/api"
	"helperapi/internal/jsonx"
	"helperapi/internal/pyrand"
)

type region struct {
	code, name, order, gendered string
	female, male, last          string
}

type lists struct {
	disp, order, gsur string
	f, m, l           []string
}

var cache = map[string]*lists{}
var byCode = map[string]*region{}

func init() {
	for i := range regions {
		r := &regions[i]
		byCode[r.code] = r
		cache[r.code] = &lists{r.name, r.order, r.gendered,
			strings.Split(r.female, "|"), strings.Split(r.male, "|"), strings.Split(r.last, "|")}
	}
}

func asciiFold(s string) string {
	if f, ok := folded[s]; ok {
		return f
	}
	return s
}

func feminine(surname string, gendered bool) string {
	if gendered && (strings.HasSuffix(surname, "ski") || strings.HasSuffix(surname, "cki") || strings.HasSuffix(surname, "dzki")) {
		return surname[:len(surname)-1] + "a"
	}
	return surname
}

// chooser is random.Random seeded, or the system generator.
type chooser interface{ choice(n int) int }

type seeded struct{ r *pyrand.Rand }

func (s seeded) choice(n int) int { return s.r.Choice(n) }

type sysRand struct{}

func (sysRand) choice(n int) int {
	v, _ := rand.Int(rand.Reader, big.NewInt(int64(n)))
	return int(v.Int64())
}

func pickTwo(rnd chooser, pool []string) (string, string) {
	first := pool[rnd.choice(len(pool))]
	middle := first
	for i := 0; i < 8; i++ {
		middle = pool[rnd.choice(len(pool))]
		if middle != first {
			break
		}
	}
	return first, middle
}

func known() []string {
	var out []string
	for _, r := range regions {
		out = append(out, r.code)
	}
	sort.Strings(out)
	return out
}

func strs(a []string) []any {
	out := make([]any, len(a))
	for i, s := range a {
		out[i] = s
	}
	return out
}

func doRegions(req *api.Req) *api.Response {
	var out []any
	for _, r := range regions {
		l := cache[r.code]
		out = append(out, jsonx.O("region", r.code, "regionName", l.disp,
			"femaleFirstNames", len(l.f), "maleFirstNames", len(l.m), "lastNames", len(l.l),
			"familyNameFirst", l.order == "F", "genderedSurnames", l.gsur == "Y",
			"combinations", len(l.f)*len(l.m)*len(l.l)))
	}
	return api.RespondPy(200, jsonx.O("count", len(out), "regions", out,
		"comment", "use names/get?region=CODE, region=ANY, or notregion=CODE,CODE"))
}

// upper is Python's str.upper() for the ASCII codes this takes.
func upper(s string) string { return strings.ToUpper(s) }

func doGet(req *api.Req) *api.Response {
	rawRegion, _ := req.Get("region")
	rawNot, _ := req.Get("notregion")
	code := upper(req.Strip(rawRegion))
	notregion := upper(req.Strip(rawNot))
	kn := known()

	if code != "" && notregion != "" {
		api.Fail(400, "Pass either 'region' or 'notregion', not both.", "region", code, "notregion", notregion)
	}
	if code == "" && notregion == "" {
		api.Fail(400, "Missing query parameter: pass 'region', or 'notregion' to get anywhere else, or region=ANY for no preference.",
			"allowed", append(strs(kn), "ANY"), "hint", "see names/regions")
	}

	seed, hasSeed := req.Get("seed")
	var rnd chooser = sysRand{}
	if hasSeed && seed != "" {
		h := sha256.Sum256([]byte(seed))
		rnd = seeded{pyrand.NewFromString(hex.EncodeToString(h[:]))}
	}

	var excluded []string
	if notregion != "" {
		for _, x := range strings.Split(notregion, ",") {
			if t := req.Strip(x); t != "" {
				excluded = append(excluded, t)
			}
		}
		var unknown []any
		for _, x := range excluded {
			if _, ok := byCode[x]; !ok {
				unknown = append(unknown, x)
			}
		}
		if len(unknown) > 0 {
			api.Fail(404, "Unknown region in notregion.", "unknown", unknown, "allowed", strs(kn))
		}
		ex := map[string]bool{}
		for _, x := range excluded {
			ex[x] = true
		}
		var pool []string
		for _, c := range kn {
			if !ex[c] {
				pool = append(pool, c)
			}
		}
		if len(pool) == 0 {
			api.Fail(400, "notregion excludes every region there is.", "excluded", strs(sortedSet(excluded)), "allowed", strs(kn))
		}
		code = pool[rnd.choice(len(pool))]
	} else if code == "ANY" {
		code = kn[rnd.choice(len(kn))]
	} else if _, ok := byCode[code]; !ok {
		api.Fail(404, "Unknown region.", "region", code, "allowed", append(strs(kn), "ANY"))
	}

	l := cache[code]
	gendered := l.gsur == "Y"
	familyFirst := l.order == "F"

	ff, fm := pickTwo(rnd, l.f)
	mf, mm := pickTwo(rnd, l.m)
	base := l.l[rnd.choice(len(l.l))]
	fl, ml := feminine(base, gendered), base

	full := func(first, middle, last string) string {
		if familyFirst {
			return last + " " + first
		}
		return first + " " + middle + " " + last
	}
	parts := [][3]string{{ff, fm, fl}, {mf, mm, ml}}
	core := jsonx.O("femaleFirstName", ff, "femaleMiddleName", fm, "femaleLastName", fl,
		"femaleFullName", full(ff, fm, fl),
		"maleFirstName", mf, "maleMiddleName", mm, "maleLastName", ml,
		"maleFullName", full(mf, mm, ml))
	fold := func(p [3]string) (string, string, string, string) {
		a, b, c := asciiFold(p[0]), asciiFold(p[1]), asciiFold(p[2])
		return a, b, c, full(a, b, c)
	}
	fa, fb, fc, fd := fold(parts[0])
	ma, mb, mc, md := fold(parts[1])
	folded := jsonx.O("femaleFirstName", fa, "femaleMiddleName", fb, "femaleLastName", fc,
		"femaleFullName", fd,
		"maleFirstName", ma, "maleMiddleName", mb, "maleLastName", mc,
		"maleFullName", md)
	diacritics := false
	for _, k := range core.Keys() {
		if core.V(k) != folded.V(k) {
			diacritics = true
		}
	}

	body := jsonx.O("region", code, "regionName", l.disp, "familyNameFirst", familyFirst,
		"genderedSurname", gendered && fl != ml)
	if len(excluded) > 0 {
		set := sortedSet(excluded)
		body.Set("excludedRegions", strs(set))
		body.Set("chosenFrom", len(regions)-len(set))
	}
	body.Update(core)
	body.Set("hasDiacritics", diacritics)
	body.Set("ascii", folded)
	if hasSeed && seed != "" {
		body.Set("seed", seed)
	} else {
		body.Set("seed", nil)
	}
	if familyFirst {
		body.Set("comment", "family name is written first here; the middle name is supplied for systems that require one but is not part of the full name")
	}
	return api.RespondPy(200, body)
}

func sortedSet(a []string) []string {
	m := map[string]bool{}
	var out []string
	for _, x := range a {
		if !m[x] {
			m[x] = true
			out = append(out, x)
		}
	}
	sort.Strings(out)
	return out
}

// New is the names service.
func New() *api.Service {
	return &api.Service{Name: "names", Flavor: api.Python,
		Routes: map[string]api.Handler{"get": doGet, "regions": doRegions},
		Index: func() *jsonx.Obj {
			return jsonx.O("description", "Regional personas: a female and a male name sharing a surname, with ASCII-folded forms. Repeatable with seed.")
		}}
}
