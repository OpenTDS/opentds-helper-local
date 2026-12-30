package idp

import (
	"strings"
)

// The pages of idp (idp_page.js): the sign-in form, a notice, and the page
// that posts an answer to the application (response_mode=form_post).

func esc(v string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&#39;").Replace(v)
}

func layout(title, body string) string {
	return `<!doctype html>
<html lang="en"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="robots" content="noindex">
<title>` + esc(title) + `</title>
<style>
 :root { color-scheme: light dark; }
 body { font: 16px/1.5 system-ui, sans-serif; max-width: 26rem; margin: 3rem auto; padding: 0 1rem; }
 h1 { font-size: 1.5rem; }
 label { display: block; margin: 1rem 0 .25rem; font-weight: 600; }
 input, select { width: 100%; box-sizing: border-box; font: inherit; padding: .5rem; }
 button { font: inherit; padding: .5rem 1.25rem; margin: 1.25rem 1rem 0 0; }
 .test { border-left: 4px solid #c60; padding: .25rem 1rem; }
 .error { border-left: 4px solid #c00; padding: .25rem 1rem; }
 .small { font-size: .85rem; overflow-wrap: anywhere; }
</style></head><body>
` + body + `
</body></html>
`
}

const testNote = `<p class="test"><strong>For software testing only.</strong> Use the made-up user a tester ` +
	`gave you. Never type a real password here.</p>`

// fields keeps its order: the order Object.entries gives.
type fields struct {
	keys []string
	vals map[string]string
}

func (f *fields) add(k, v string) {
	if f.vals == nil {
		f.vals = map[string]string{}
	}
	if _, ok := f.vals[k]; !ok {
		f.keys = append(f.keys, k)
	}
	f.vals[k] = v
}

func inputs(f *fields) string {
	var parts []string
	for _, k := range f.keys {
		parts = append(parts, `<input type="hidden" name="`+esc(k)+`" value="`+esc(f.vals[k])+`">`)
	}
	return strings.Join(parts, "\n")
}

// way is a way back to the application: a URL, or a form to post.
type way struct {
	url    string
	post   string
	fields *fields
	host   string
}

func wayBack(to *way, id, text string) string {
	if to.url != "" {
		return `<a id="` + id + `" href="` + esc(to.url) + `" rel="noreferrer">` + esc(text) + `</a>`
	}
	return `<form method="post" action="` + esc(to.post) + `">` + "\n" + inputs(to.fields) + "\n" +
		`<button type="submit" id="` + id + `">` + esc(text) + `</button></form>`
}

type methodOption struct{ name, says string }

type signInPage struct {
	action, client, host, user, err, chosen, asks, meets string
	fields                                               *fields
	cancel                                               *way
	methods                                              []methodOption
}

func signIn(p signInPage) string {
	option := func(value, text string) string {
		sel := ""
		if p.chosen == value {
			sel = " selected"
		}
		return `<option value="` + esc(value) + `"` + sel + `>` + esc(text) + `</option>`
	}
	choice := ""
	if len(p.methods) > 0 {
		def := "Default: the user's own"
		if p.meets != "" {
			def = "Default: the user's own, or " + p.meets + " as asked"
		}
		var opts []string
		for _, m := range p.methods {
			opts = append(opts, option(m.name, m.name+" ("+m.says+")"))
		}
		choice = `<label for="method">How this sign-in was made</label>
<select id="method" name="method">
` + option("", def) + "\n" + strings.Join(opts, "\n") + "\n" + option("none", "none (say nothing)") + `
</select>`
	}
	errHTML := ""
	if p.err != "" {
		errHTML = `<p class="error" role="alert">` + esc(p.err) + `</p>`
	}
	userAttr := " autofocus"
	pwAttr := ""
	if p.user != "" {
		userAttr, pwAttr = "", " autofocus"
	}
	asks := ""
	if p.asks != "" {
		asks = `<p class="small">The application asks for the level <strong>` + esc(p.asks) + `</strong>.</p>`
	}
	inForm, after := "", ""
	if p.cancel.url != "" {
		inForm = " " + wayBack(p.cancel, "cancel", "Cancel")
	} else {
		after = wayBack(p.cancel, "cancel", "Cancel")
	}
	return layout("Test sign-in", `<h1>Test sign-in</h1>
`+testNote+`
`+errHTML+`
<form method="post" action="`+esc(p.action)+`">
`+inputs(p.fields)+`
<label for="username">User name</label>
<input id="username" name="username" value="`+esc(p.user)+`" autocomplete="off" autocapitalize="none" spellcheck="false" required`+userAttr+`>
<label for="password">Password</label>
<input id="password" name="password" type="password" autocomplete="off" required`+pwAttr+`>
`+choice+`
`+asks+`
<button type="submit" id="signin">Sign in</button>`+inForm+`
</form>
`+after+`
<p class="small">Signing in to client <strong>`+esc(p.client)+`</strong>, then returning to <strong>`+esc(p.host)+`</strong>.</p>`)
}

func notice(title, text, detail string, link *way) string {
	d := ""
	if detail != "" {
		d = `<p class="small"><code>` + esc(detail) + `</code></p>`
	}
	l := ""
	if link != nil {
		l = `<div>` + wayBack(link, "continue", "Continue to "+link.host) + `</div>`
	}
	return layout(title, `<h1>`+esc(title)+`</h1>
`+testNote+`
<p>`+esc(text)+`</p>
`+d+`
`+l)
}

func postPage(to *way, script string) string {
	return layout("Returning to the application", `<h1>Returning to `+esc(to.host)+`</h1>
<form method="post" action="`+esc(to.post)+`">
`+inputs(to.fields)+`
<noscript><button type="submit">Continue</button></noscript>
</form>
<script>`+script+`</script>`)
}
