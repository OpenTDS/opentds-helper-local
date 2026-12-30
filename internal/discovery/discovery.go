// Package discovery ports src/discovery.py: the index, OpenAPI documents,
// llms.txt, the landing page and the .well-known documents.
package discovery

import (
	_ "embed"
	"fmt"
	"sort"
	"strings"
	"sync"

	"helperapi/internal/api"
	"helperapi/internal/jsonx"
)

//go:embed assets/discovery_openapi.json
var openapiDoc string

//go:embed assets/discovery_openapi30.json
var openapi30Doc string

//go:embed assets/discovery_llms.md
var llmsDoc string

//go:embed assets/discovery_site.html
var siteDoc string

var cache = api.Header{Name: "Cache-Control", Value: "public, max-age=300"}

// Docs serves the documents for one base URL.
type Docs struct {
	MailDomain string // "" = example.com

	mu       sync.Mutex
	rendered map[string]map[string]string // base -> name -> text
	services map[string][]any
}

func (d *Docs) mail() string {
	if d.MailDomain == "" {
		return "example.com"
	}
	return d.MailDomain
}

// RootOf is BASE_URL.rsplit('/v1', 1)[0].
func RootOf(base string) string {
	if i := strings.LastIndex(base, "/v1"); i >= 0 {
		return base[:i] + base[i+3:]
	}
	return base
}

func (d *Docs) load(base, name string) string {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.rendered == nil {
		d.rendered = map[string]map[string]string{}
	}
	m := d.rendered[base]
	if m == nil {
		m = map[string]string{}
		d.rendered[base] = m
	}
	if t, ok := m[name]; ok {
		return t
	}
	var src string
	switch name {
	case "openapi":
		src = openapiDoc
	case "openapi30":
		src = openapi30Doc
	case "llms":
		src = llmsDoc
	default:
		src = siteDoc
	}
	t := strings.NewReplacer().Replace(src)
	t = strings.ReplaceAll(t, "{BASE_URL}", base)
	t = strings.ReplaceAll(t, "{MAIL_DOMAIN}", d.mail())
	t = strings.ReplaceAll(t, "{ROOT_URL}", RootOf(base))
	m[name] = t
	return t
}

// OpenAPI is the rendered OpenAPI 3.2 document.
func (d *Docs) OpenAPI(base string) string { return d.load(base, "openapi") }

func (d *Docs) servicesFor(base string) []any {
	d.mu.Lock()
	if s, ok := d.services[base]; ok {
		d.mu.Unlock()
		return s
	}
	d.mu.Unlock()
	specV, err := jsonx.ParsePy(d.OpenAPI(base))
	if err != nil {
		panic(err)
	}
	spec := specV.(*jsonx.Obj)
	out := jsonx.O()
	for _, t := range spec.V("tags").([]any) {
		to := t.(*jsonx.Obj)
		name := to.V("name").(string)
		if name == "discovery" {
			continue
		}
		desc, ok := to.Get("description")
		if !ok {
			desc = ""
		}
		out.Set(name, jsonx.O("name", name, "description", desc, "url", base+"/"+name, "actions", []any{}))
	}
	paths := spec.V("paths").(*jsonx.Obj)
	for _, path := range paths.Keys() {
		trimmed := strings.Trim(path, "/")
		svc := strings.Split(trimmed, "/")[0]
		so, ok := out.V(svc).(*jsonx.Obj)
		if !ok || !strings.Contains(trimmed, "/") {
			continue
		}
		ops := paths.V(path).(*jsonx.Obj)
		var methods []string
		for _, m := range ops.Keys() {
			switch m {
			case "get", "post", "put", "patch", "delete":
				methods = append(methods, strings.ToUpper(m))
			}
		}
		sort.Strings(methods)
		var summary any = ""
		for _, k := range ops.Keys() {
			if o, ok := ops.V(k).(*jsonx.Obj); ok {
				summary = o.V("summary")
				break
			}
		}
		action := strings.SplitN(trimmed, "/", 2)[1]
		actions := so.V("actions").([]any)
		exists := false
		for _, a := range actions {
			if a.(*jsonx.Obj).V("action") == action {
				exists = true
			}
		}
		if !exists {
			ms := make([]any, len(methods))
			for i, m := range methods {
				ms[i] = m
			}
			so.Set("actions", append(actions, jsonx.O("action", action, "url", base+path, "methods", ms, "summary", summary)))
		}
	}
	list := make([]any, 0, out.Len())
	for _, k := range out.Keys() {
		list = append(list, out.V(k))
	}
	d.mu.Lock()
	if d.services == nil {
		d.services = map[string][]any{}
	}
	d.services[base] = list
	d.mu.Unlock()
	return list
}

func (d *Docs) index(base string) *jsonx.Obj {
	root := RootOf(base)
	return jsonx.O("name", "Test Helper API", "version", "v1", "build", api.BuildInfo(),
		"baseUrl", base, "mailDomain", d.mail(),
		"docs", jsonx.O("llms", base+"/llms.txt", "openapi", base+"/openapi.json",
			"openapi30", base+"/openapi-3.0.json", "apiCatalog", root+"/.well-known/api-catalog",
			"health", base+"/health/check"),
		"conventions", []any{
			"Every action answers GET: {baseUrl}/<service>/<action>?param=value.",
			"Parameter names are lower case and case-insensitive; names ending in 64 take base64.",
			"key = your namespace; use a fresh one per test run (lists/codes -> rand10).",
			"No authentication. Responses are camelCase JSON; times are UTC epoch seconds.",
			`Empty queue = HTTP 200 with exhausted:true. Errors = {"error": "...", "status": N}.`,
		},
		"services", d.servicesFor(base))
}

func apiCatalog(base string) *jsonx.Obj {
	root := RootOf(base)
	return jsonx.O("linkset", []any{jsonx.O(
		"anchor", base,
		"service-desc", []any{
			jsonx.O("href", base+"/openapi.json", "type", "application/vnd.oai.openapi+json;version=3.2"),
			jsonx.O("href", base+"/openapi-3.0.json", "type", "application/vnd.oai.openapi+json;version=3.0")},
		"service-doc", []any{jsonx.O("href", base+"/llms.txt", "type", "text/markdown")},
		"service-meta", []any{jsonx.O("href", root+"/.well-known/endpoints", "type", "application/json")},
	)})
}

// userAgents fetch a URL because a person asked them to. They may call the
// API itself; crawlers that follow links on their own stay on the documents,
// because a GET here can change state (USER_AGENTS in discovery.py).
var userAgents = []string{"Claude-User", "Claude-Agent", "ChatGPT-User", "Perplexity-User",
	"MistralAI-User", "Google-Agent"}

func robotsText() string {
	var b strings.Builder
	b.WriteString("# AI assistants acting for a person: the whole API is open to you.\n")
	for _, a := range userAgents {
		b.WriteString("User-agent: " + a + "\n")
	}
	b.WriteString("Allow: /\n\n" +
		"# Everyone else: the documents are open; calls under /v1/ can change state.\n" +
		"User-agent: *\nAllow: /llms.txt\nAllow: /.well-known/\n" +
		"Allow: /v1/openapi.json\nAllow: /v1/openapi-3.0.json\nAllow: /v1/llms.txt\n" +
		"Disallow: /v1/\n")
	return b.String()
}

func jsonResp(obj any, extra ...api.Header) *api.Response {
	return api.Raw(200, []byte(jsonx.Py(obj)), "application/json; charset=utf-8", append([]api.Header{cache}, extra...)...)
}

// Handle answers one request; path is the {proxy+} part (may be "").
func (d *Docs) Handle(ev *api.Event, path string) *api.Response {
	method := strings.ToUpper(ev.Method)
	if method == "" {
		method = "GET"
	}
	if method == "OPTIONS" {
		return api.Raw(204, []byte{}, "text/plain")
	}
	path = strings.Trim(path, "/")
	low := strings.ToLower(path)
	head := method == "HEAD"
	base := ev.BaseURL
	root := RootOf(base)
	accept := ""
	for _, k := range ev.Headers.Keys() {
		if strings.ToLower(k) == "accept" {
			accept, _ = ev.Headers.Get(k)
		}
	}
	body := func(s string) []byte {
		if head {
			return []byte{}
		}
		return []byte(s)
	}
	link := api.Header{Name: "Link", Value: fmt.Sprintf(`<%s/.well-known/api-catalog>; rel="api-catalog"`, root)}
	switch {
	case low == "" && strings.Contains(accept, "text/html"):
		return api.Raw(200, body(d.load(base, "site")), "text/html; charset=utf-8", cache)
	case low == "" || low == "v1" || low == "index.json":
		return jsonResp(d.index(base))
	case low == "openapi.json" || low == ".well-known/openapi.json":
		return api.Raw(200, []byte(d.load(base, "openapi")), "application/json; charset=utf-8", cache)
	case low == "openapi-3.0.json":
		return api.Raw(200, []byte(d.load(base, "openapi30")), "application/json; charset=utf-8", cache)
	case low == "llms.txt" || low == ".well-known/llms.txt":
		return api.Raw(200, []byte(d.load(base, "llms")), "text/plain; charset=utf-8", cache)
	case low == ".well-known/guide.md":
		return api.Raw(200, []byte(d.load(base, "llms")), "text/markdown; charset=utf-8", cache)
	case low == ".well-known/api-catalog":
		return api.Raw(200, body(jsonx.Py(apiCatalog(base))), "application/linkset+json; charset=utf-8", cache, link)
	case low == ".well-known/endpoints":
		return jsonResp(jsonx.O("baseUrl", base, "services", d.servicesFor(base)), link)
	case low == "robots.txt":
		return api.Raw(200, []byte(robotsText()), "text/plain; charset=utf-8", cache)
	}
	var names []any
	for _, s := range d.servicesFor(base) {
		names = append(names, s.(*jsonx.Obj).V("name"))
	}
	return api.ErrorResponse(api.Python, api.Err(404, fmt.Sprintf("No such path '/%s'. Start at %s (service index) or %s/llms.txt (guide).",
		path, base, base), "services", names))
}
