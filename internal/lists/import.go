package lists

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"math"
	mrand "math/rand"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"helperapi/internal/api"
	"helperapi/internal/ddb"
	"helperapi/internal/env"
	"helperapi/internal/jsonx"
)

//go:embed upload_page.html
var pageTemplate string

const (
	maxFileKB       = 51200
	maxBodyKB       = 4096
	maxRecords      = 1000000
	maxRecordBytes  = 350 * 1024
	maxSkipped      = 100
	presignTTL      = 900
	maxWaitImport   = 25
	recordsPerShard = 12500
	maxShards       = 16
	staleMs         = 16 * 60 * 1000
)

// graceMs is the cleanup grace (CLEANUP_GRACE_MS, default 5 s).
var graceMs = 5000

var refRe = regexp.MustCompile(`^[0-9]{8}T[0-9]{6}Z-[a-z0-9]{6}$`)
var refInKey = regexp.MustCompile(`/([0-9]{8}T[0-9]{6}Z-[a-z0-9]{6})\.(csv|json)$`)

var formats = map[string][2]string{"csv": {"csv", "text/csv"}, "json": {"json", "application/json"}}
var delimiters = map[string]string{"comma": ",", ",": ",", "semicolon": ";", ";": ";", "tab": "\t", "\\t": "\t", "pipe": "|", "|": "|"}

func objKey(key, ref, format string) string {
	return "imports/" + key + "/" + ref + "." + formats[format][0]
}
func statusKey(key, ref string) string { return "imports/" + key + "/" + ref + ".status.json" }

func jsISO(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000Z") }

func newRef(now time.Time) string {
	t := now.UTC().Format("20060102T150405Z")
	const alphabet = "abcdefghijklmnopqrstuvwxyz0123456789"
	b := make([]byte, 6)
	rand.Read(b)
	r := make([]byte, 6)
	for i, c := range b {
		r[i] = alphabet[int(c)%36]
	}
	return t + "-" + string(r)
}

// q is encodeURIComponent.
func q(s string) string {
	var b strings.Builder
	for _, c := range []byte(s) {
		if c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || strings.IndexByte("-_.!~*'()", c) >= 0 {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

func formatParam(req *api.Req, required bool) string {
	f, ok := req.Text("format")
	if !ok {
		if required {
			api.Fail(400, "Missing required query parameter 'format' (csv or json).", "allowed", []any{"csv", "json"})
		}
		return ""
	}
	format := strings.ToLower(f)
	if _, ok := formats[format]; !ok {
		api.Fail(400, "'format' must be csv or json.", "allowed", []any{"csv", "json"}, "received", f)
	}
	return format
}

func refParam(req *api.Req, required bool) string {
	var ref string
	if required {
		ref = req.Required("ref")
	} else {
		ref, _ = req.Text("ref")
	}
	if ref != "" && !refRe.MatchString(ref) {
		api.Fail(400, "'ref' is not a valid import reference.", "received", ref, "hint", "e.g. 20260922T031500Z-k3x9qa")
	}
	return ref
}

var waitNum = regexp.MustCompile(`^[+-]?[0-9]+(\.[0-9]+)?$`)

func waitParam(req *api.Req) int {
	v, ok := req.QS.Get("wait")
	if !ok || api.JSTrim(v) == "" {
		return maxWaitImport
	}
	s := strings.ToLower(api.JSTrim(v))
	if waitNum.MatchString(s) {
		f, _ := strconv.ParseFloat(s, 64)
		return int(math.Max(0, math.Min(maxWaitImport, math.Trunc(f))))
	}
	switch s {
	case "true", "yes", "on", "y", "t":
		return maxWaitImport
	case "false", "no", "off", "n", "f":
		return 0
	}
	api.Fail(400, "'wait' must be a number of seconds (0-25) or true/false.", "received", v)
	return 0
}

// ------------------------------------------------------------------ presigned POST (local S3)

// LocalAccessKey is the access key the local presigned POST policies carry.
const LocalAccessKey = "LOCALHELPERAPI"

func (s *service) region() string {
	if s.e.Cfg.Region != "" {
		return s.e.Cfg.Region
	}
	return "local"
}

func hmacSHA(k []byte, s string) []byte {
	m := hmac.New(sha256.New, k)
	m.Write([]byte(s))
	return m.Sum(nil)
}

func (s *service) signingKey(day string) []byte {
	k := hmacSHA([]byte("AWS4"+s.secret), day)
	k = hmacSHA(k, s.region())
	k = hmacSHA(k, "s3")
	return hmacSHA(k, "aws4_request")
}

func (s *service) presignPost(base, objectKey string, maxBytes int) (string, *jsonx.Obj) {
	now := s.e.Now()
	amz := now.UTC().Format("20060102T150405Z")
	day := amz[:8]
	fields := jsonx.O("key", objectKey, "success_action_status", "201", "x-amz-algorithm", "AWS4-HMAC-SHA256",
		"x-amz-credential", fmt.Sprintf("%s/%s/%s/s3/aws4_request", LocalAccessKey, day, s.region()), "x-amz-date", amz)
	conds := []any{jsonx.O("bucket", env.ImportBucket)}
	for _, k := range fields.Keys() {
		conds = append(conds, jsonx.O(k, fields.V(k)))
	}
	conds = append(conds, []any{"content-length-range", 1, maxBytes})
	policy := jsonx.O("expiration", jsISO(now.Add(presignTTL*time.Second)), "conditions", conds)
	b64 := base64.StdEncoding.EncodeToString([]byte(jsonx.Marshal(policy, jsonx.JSCompact)))
	fields.Set("policy", b64)
	fields.Set("x-amz-signature", hex.EncodeToString(hmacSHA(s.signingKey(day), b64)))
	return strings.TrimSuffix(RootOf(base), "/") + "/_local/s3/" + env.ImportBucket + "/", fields
}

// RootOf strips the trailing /v1 of a base URL.
func RootOf(base string) string {
	if i := strings.LastIndex(base, "/v1"); i >= 0 {
		return base[:i] + base[i+3:]
	}
	return base
}

// S3Post accepts a browser/script POST upload the way S3 does for the
// presigned policies above. fields are the form fields (file excluded).
func S3Post(bucket string, fields map[string]string, file []byte) (int, string) {
	s := theService
	xmlErr := func(status int, code, msg string) (int, string) {
		return status, fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>`+"\n<Error><Code>%s</Code><Message>%s</Message></Error>", code, msg)
	}
	if s == nil || bucket != env.ImportBucket {
		return xmlErr(404, "NoSuchBucket", "The specified bucket does not exist")
	}
	policyB64 := fields["policy"]
	raw, err := base64.StdEncoding.DecodeString(policyB64)
	if err != nil || policyB64 == "" {
		return xmlErr(403, "AccessDenied", "Invalid according to Policy: Policy could not be decoded")
	}
	cred := strings.Split(fields["x-amz-credential"], "/")
	if len(cred) != 5 || cred[0] != LocalAccessKey {
		return xmlErr(403, "InvalidAccessKeyId", "The AWS Access Key Id you provided does not exist in our records.")
	}
	if !hmac.Equal([]byte(hex.EncodeToString(hmacSHA(s.signingKey(cred[1]), policyB64))), []byte(fields["x-amz-signature"])) {
		return xmlErr(403, "SignatureDoesNotMatch", "The request signature we calculated does not match the signature you provided. Check your key and signing method.")
	}
	pv, err := jsonx.ParseJS(string(raw))
	po, _ := pv.(*jsonx.Obj)
	if err != nil || po == nil {
		return xmlErr(403, "AccessDenied", "Invalid according to Policy: Policy could not be parsed")
	}
	exp, err := time.Parse("2006-01-02T15:04:05.000Z", fmt.Sprint(po.V("expiration")))
	if err != nil || s.e.Now().After(exp) {
		return xmlErr(403, "AccessDenied", "Invalid according to Policy: Policy expired.")
	}
	conds, _ := po.V("conditions").([]any)
	for _, c := range conds {
		switch x := c.(type) {
		case *jsonx.Obj:
			for _, k := range x.Keys() {
				want := fmt.Sprint(x.V(k))
				got := fields[k]
				if k == "bucket" {
					got = bucket
				}
				if got != want {
					return xmlErr(403, "AccessDenied", fmt.Sprintf(`Invalid according to Policy: Policy Condition failed: ["eq", "$%s", "%s"]`, k, want))
				}
			}
		case []any:
			if len(x) == 3 && x[0] == "content-length-range" {
				lo, _ := x[1].(float64)
				hi, _ := x[2].(float64)
				if float64(len(file)) < lo {
					return xmlErr(400, "EntityTooSmall", "Your proposed upload is smaller than the minimum allowed size")
				}
				if float64(len(file)) > hi {
					return xmlErr(400, "EntityTooLarge", "Your proposed upload exceeds the maximum allowed size")
				}
			}
		}
	}
	key := fields["key"]
	ct := fields["content-type"]
	if ct == "" {
		ct = "binary/octet-stream"
	}
	s.e.Blobs.Bucket(env.ImportBucket).Put(key, file, ct, s.e.Now())
	sum := sha256.Sum256(file)
	return 201, fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>`+"\n<PostResponse><Location>/%s/%s</Location><Bucket>%s</Bucket><Key>%s</Key><ETag>\"%x\"</ETag></PostResponse>",
		bucket, key, bucket, key, sum[:16])
}

// ------------------------------------------------------------------ upload page / url

func (s *service) uploadPage(req *api.Req) *api.Response {
	format := formatParam(req, false)
	if format == "" {
		format = "csv"
	}
	cfg := jsonx.Marshal(jsonx.O("format", format, "base", req.Event.BaseURL, "keyRe", api.KeyRe.String(), "maxBytes", maxFileKB*1024), jsonx.JSCompact)
	cfg = strings.ReplaceAll(cfg, "<", `<`)
	page := strings.Replace(pageTemplate, "__CONFIG__", cfg, 1)
	page = strings.ReplaceAll(page, "__MAXMB__", strconv.Itoa(maxFileKB/1024))
	page = strings.ReplaceAll(page, "__MAXBODYKB__", strconv.Itoa(maxBodyKB))
	page = strings.ReplaceAll(page, "__MAXRECORDKB__", strconv.Itoa(maxRecordBytes/1024))
	page = strings.ReplaceAll(page, "__MAXRECORDS__", "1,000,000")
	return api.Raw(200, []byte(page), "text/html; charset=utf-8")
}

func (s *service) uploadURL(req *api.Req) *api.Response {
	key := req.Key("key")
	format := formatParam(req, true)
	declared := 0.0
	if size, ok := req.Text("size"); ok {
		if !regexp.MustCompile(`^[0-9]+$`).MatchString(size) {
			api.Fail(400, "'size' must be a whole number of bytes.", "received", size)
		}
		declared, _ = strconv.ParseFloat(size, 64)
	}
	if declared > maxFileKB*1024 {
		api.Fail(400, fmt.Sprintf("The file is larger than the %d KB limit.", maxFileKB), "maxKb", maxFileKB, "bytes", declared)
	}
	ref := newRef(s.e.Now())
	base := req.Event.BaseURL
	url, fields := s.presignPost(base, objKey(key, ref, format), maxFileKB*1024)
	return respond(200, jsonx.O("key", key, "ref", ref, "format", format, "method", "POST", "url", url, "fields", fields,
		"maxKb", maxFileKB, "expiresInSeconds", presignTTL, "expiresTime", nowS(s.e)+presignTTL,
		"next", fmt.Sprintf("%s/lists/import?key=%s&format=%s&ref=%s", base, q(key), format, ref),
		"note", `POST multipart/form-data to url: every entry of fields first, the file LAST as the part named "file". `+
			"S3 answers 201; then GET next."))
}

// ------------------------------------------------------------------ status

func (s *service) readStatus(key, ref string) *jsonx.Obj {
	o := s.e.Blobs.Bucket(env.ImportBucket).Get(statusKey(key, ref))
	if o == nil {
		return nil
	}
	v, err := jsonx.ParseJS(strings.ToValidUTF8(string(o.Data), "�"))
	if err != nil {
		panic(&api.Internal{Type: "SyntaxError", Err: err})
	}
	st, ok := v.(*jsonx.Obj)
	if !ok {
		panic(&api.Internal{Type: "TypeError", Err: errors.New("status is not an object")})
	}
	state := st.V("state")
	if state == "queued" || state == "running" {
		upd, _ := st.V("updatedTime").(float64)
		if float64(s.e.Now().UnixMilli())-upd*1000 > staleMs {
			st.Set("state", "failed")
			st.Set("error", "The import worker stopped without finishing (timeout or out of memory). Try a smaller file.")
			st.Set("message", "Nothing was changed: the key still holds whatever it held before this import.")
		}
	}
	return st
}

func (s *service) writeStatus(st *jsonx.Obj) {
	st.Set("updatedTime", nowS(s.e))
	body := jsonx.Marshal(st, jsonx.JSCompact)
	s.e.Blobs.Bucket(env.ImportBucket).Put(statusKey(st.V("key").(string), st.V("ref").(string)), []byte(body), "application/json", s.e.Now())
}

func (s *service) objectSize(k string) (int, bool) {
	o := s.e.Blobs.Bucket(env.ImportBucket).Get(k)
	if o == nil {
		return 0, false
	}
	return len(o.Data), true
}

func statusResponse(st *jsonx.Obj) *api.Response {
	state := st.V("state")
	if state == "failed" {
		e := st.V("error")
		if e == nil || e == "" {
			e = "Import failed."
		}
		out := jsonx.O("error", e, "status", 422)
		out.Update(st)
		return respond(422, out)
	}
	if state == "queued" || state == "running" {
		return respond(202, st)
	}
	return respond(200, st)
}

// ------------------------------------------------------------------ import

func (s *service) doImport(req *api.Req) *api.Response {
	key := req.Key("key")
	format := formatParam(req, true)
	wait := waitParam(req)
	options := jsonx.O()
	if format == "csv" {
		if dl, ok := req.Text("delimiter"); ok {
			d, ok := delimiters[strings.ToLower(dl)]
			if !ok {
				api.Fail(400, "'delimiter' must be comma, semicolon, tab or pipe (or leave it out to auto-detect).",
					"allowed", []any{"comma", "semicolon", "tab", "pipe"}, "received", dl)
			}
			options.Set("delimiter", d)
		}
	}
	ref := refParam(req, false)
	base := req.Event.BaseURL
	var bytesN int
	var source string
	if req.Method == "POST" && req.Event.HasBody() {
		if ref != "" {
			api.Fail(400, "Send the file as the request body OR pass ref, not both.")
		}
		buf := req.BodyBytes()
		if len(buf) > maxBodyKB*1024 {
			api.Fail(413, fmt.Sprintf("Body is %d KB; the one-call route takes up to %d KB. "+
				"For bigger files GET %s/lists/upload/url?key=%s&format=%s, POST the file to S3, then "+
				"GET %s/lists/import?key=%s&format=%s&ref=REF. The upload page does all of this for you.",
				(len(buf)+1023)/1024, maxBodyKB, base, q(key), format, base, q(key), format), "maxKb", maxBodyKB)
		}
		ref = newRef(s.e.Now())
		s.e.Blobs.Bucket(env.ImportBucket).Put(objKey(key, ref, format), buf, formats[format][1], s.e.Now())
		bytesN = len(buf)
		source = "body"
	} else if ref != "" {
		size, ok := s.objectSize(objKey(key, ref, format))
		if !ok {
			api.Fail(404, fmt.Sprintf("No %s upload '%s' for key '%s'. ", format, ref, key)+
				"Refs belong to one key and one format, and uploaded files expire after 90 days.", "key", key, "ref", ref, "format", format)
		}
		prev := s.readStatus(key, ref)
		if prev != nil && (prev.V("state") == "queued" || prev.V("state") == "running") {
			panic(&api.ApiError{Status: 409, Message: "This upload is already being imported; poll lists/import/status.", Extra: prev})
		}
		bytesN = size
		source = "upload"
		if prev != nil {
			source = "reload"
		}
	} else {
		api.Fail(400, "Nothing to import. POST the file as the request body, or pass ref from lists/upload/url.",
			"hint", fmt.Sprintf("Humans: open %s/lists/upload?format=%s in a browser.", base, format))
	}
	st := jsonx.O("key", key, "ref", ref, "format", format, "state", "queued", "source", source, "fileBytes", bytesN,
		"options", options, "queuedTime", nowS(s.e))
	s.writeStatus(st)
	job := importJob{key: key, ref: ref, format: format, options: options.Copy(), base: base}
	s.background(func() { s.runImport(job) })
	if wait == 0 {
		return statusResponse(st)
	}
	deadline := time.Now().Add(time.Duration(wait) * time.Second)
	cur := st
	for time.Now().Before(deadline) {
		time.Sleep(min(500*time.Millisecond, max(0, time.Until(deadline))))
		if r := s.readStatus(key, ref); r != nil {
			cur = r
		}
		if cur.V("state") == "done" || cur.V("state") == "failed" {
			break
		}
	}
	return statusResponse(cur)
}

func (s *service) importStatus(req *api.Req) *api.Response {
	key := req.Key("key")
	ref := refParam(req, false)
	var recent []any
	type upl struct {
		ref, format string
		size        int
	}
	var recentL []upl
	if ref == "" {
		set := map[string]bool{}
		for _, o := range s.e.Blobs.Bucket(env.ImportBucket).List("imports/" + key + "/") {
			if m := refInKey.FindStringSubmatch(o.Key); m != nil {
				set[fmt.Sprintf("%s|%s|%d", m[1], m[2], len(o.Data))] = true
			}
		}
		var sorted []string
		for k := range set {
			sorted = append(sorted, k)
		}
		sort.Sort(sort.Reverse(sort.StringSlice(sorted)))
		if len(sorted) == 0 {
			api.Fail(404, "No uploads for this key.", "key", key)
		}
		for i, r := range sorted {
			if i >= 20 {
				break
			}
			p := strings.Split(r, "|")
			n, _ := strconv.Atoi(p[2])
			recentL = append(recentL, upl{p[0], p[1], n})
			recent = append(recent, jsonx.O("ref", p[0], "format", p[1], "fileBytes", n))
		}
		ref = recentL[0].ref
	}
	st := s.readStatus(key, ref)
	if st == nil {
		var r *upl
		for i := range recentL {
			if recentL[i].ref == ref {
				r = &recentL[i]
				break
			}
		}
		if r == nil {
			for _, f := range []string{"csv", "json"} {
				if n, ok := s.objectSize(objKey(key, ref, f)); ok {
					r = &upl{ref, f, n}
					break
				}
			}
		}
		if r == nil {
			api.Fail(404, fmt.Sprintf("No upload '%s' for key '%s'.", ref, key), "key", key, "ref", ref)
		}
		out := jsonx.O("key", key, "ref", ref, "state", "uploaded", "format", r.format, "fileBytes", r.size,
			"message", "Uploaded but not imported yet.",
			"next", fmt.Sprintf("%s/lists/import?key=%s&format=%s&ref=%s", req.Event.BaseURL, q(key), r.format, ref))
		if len(recent) > 0 {
			out.Set("recent", recent)
		}
		return respond(200, out)
	}
	if len(recent) > 0 {
		st.Set("recent", recent)
	}
	return statusResponse(st)
}

// ------------------------------------------------------------------ decoding

var cp1252 = map[byte]rune{0x80: '€', 0x82: '‚', 0x83: 'ƒ', 0x84: '„', 0x85: '…', 0x86: '†',
	0x87: '‡', 0x88: 'ˆ', 0x89: '‰', 0x8A: 'Š', 0x8B: '‹', 0x8C: 'Œ',
	0x8E: 'Ž', 0x91: '‘', 0x92: '’', 0x93: '“', 0x94: '”', 0x95: '•',
	0x96: '–', 0x97: '—', 0x98: '˜', 0x99: '™', 0x9A: 'š', 0x9B: '›',
	0x9C: 'œ', 0x9E: 'ž', 0x9F: 'Ÿ'}

type importError struct{ msg string }

func (e *importError) Error() string { return e.msg }

func ierr(format string, a ...any) *importError { return &importError{fmt.Sprintf(format, a...)} }

func utf16Decode(b []byte, bigEndian bool) string {
	u := make([]uint16, len(b)/2)
	for i := range u {
		if bigEndian {
			u[i] = uint16(b[2*i])<<8 | uint16(b[2*i+1])
		} else {
			u[i] = uint16(b[2*i]) | uint16(b[2*i+1])<<8
		}
	}
	return string(utf16.Decode(u))
}

func decode(buf []byte, allowLegacy bool) (string, string, error) {
	if len(buf) >= 3 && buf[0] == 0xEF && buf[1] == 0xBB && buf[2] == 0xBF {
		return strings.ToValidUTF8(string(buf[3:]), "�"), "utf-8 (BOM)", nil
	}
	if len(buf) >= 2 && buf[0] == 0xFF && buf[1] == 0xFE {
		return utf16Decode(buf[2:], false), "utf-16le", nil
	}
	if len(buf) >= 2 && buf[0] == 0xFE && buf[1] == 0xFF {
		return utf16Decode(buf[2:], true), "utf-16be", nil
	}
	if utf8.Valid(buf) {
		t := string(buf)
		return strings.TrimPrefix(t, "\ufeff"), "utf-8", nil
	}
	if !allowLegacy {
		return "", "", ierr("The file is not valid UTF-8. JSON must be UTF-8 (or UTF-16 with a byte-order mark).")
	}
	var b strings.Builder
	for _, c := range buf {
		if r, ok := cp1252[c]; ok {
			b.WriteRune(r)
		} else {
			b.WriteRune(rune(c))
		}
	}
	return b.String(), "windows-1252", nil
}

func freeName(base string, taken map[string]bool) string {
	n := 2
	for taken[fmt.Sprintf("%s_%d", base, n)] {
		n++
	}
	return fmt.Sprintf("%s_%d", base, n)
}

// ------------------------------------------------------------------ CSV

func detectDelimiter(text string) string {
	counts := map[rune]int{',': 0, ';': 0, '\t': 0, '|': 0}
	inQ := false
	units := 0
	for _, c := range text {
		if units >= 65536 {
			break
		}
		if c >= 0x10000 {
			units += 2
		} else {
			units++
		}
		if c == '"' {
			inQ = !inQ
		} else if !inQ && (c == '\n' || c == '\r') {
			break
		} else if _, ok := counts[c]; ok && !inQ {
			counts[c]++
		}
	}
	best := ','
	for _, d := range []rune{';', '\t', '|'} {
		if counts[d] > counts[best] {
			best = d
		}
	}
	return string(best)
}

type csvRow struct {
	fields []string
	line   int
	stray  bool
}

func csvRows(text string, delim byte, yield func(csvRow) error) error {
	n := len(text)
	i, line := 0, 1
	for i < n {
		startLine := line
		var fields []string
		stray := false
		for {
			var field string
			if text[i] == '"' {
				i++
				var buf strings.Builder
				for {
					qi := strings.IndexByte(text[i:], '"')
					if qi < 0 {
						return ierr("Line %d: a quoted field is never closed. Every opening \" needs a closing \", "+
							"and a \" inside a quoted value must be doubled (\"\").", startLine)
					}
					qi += i
					chunk := text[i:qi]
					line += strings.Count(chunk, "\n")
					buf.WriteString(chunk)
					if qi+1 < n && text[qi+1] == '"' {
						buf.WriteByte('"')
						i = qi + 2
						continue
					}
					i = qi + 1
					break
				}
				st := i
				for i < n && text[i] != delim && text[i] != '\n' && text[i] != '\r' {
					i++
				}
				if i > st {
					buf.WriteString(text[st:i])
					stray = true
				}
				field = buf.String()
			} else {
				st := i
				for i < n && text[i] != delim && text[i] != '\n' && text[i] != '\r' {
					i++
				}
				field = text[st:i]
			}
			fields = append(fields, field)
			if i >= n {
				break
			}
			c := text[i]
			if c == delim {
				i++
				if i >= n {
					fields = append(fields, "")
					break
				}
				continue
			}
			if c == '\r' {
				i++
				if i < n && text[i] == '\n' {
					i++
				}
			} else {
				i++
			}
			line++
			break
		}
		if err := yield(csvRow{fields, startLine, stray}); err != nil {
			return err
		}
	}
	return nil
}

type header struct {
	names   []string
	renamed []string
}

func dedupeHeader(fields []string) header {
	var h header
	seen := map[string]int{}
	for idx, raw := range fields {
		name := api.JSTrim(raw)
		if name == "" {
			name = fmt.Sprintf("col%d", idx+1)
			h.renamed = append(h.renamed, fmt.Sprintf("column %d (blank) -> %s", idx+1, name))
		}
		base := name
		n := seen[base]
		if n > 0 {
			for {
				n++
				name = fmt.Sprintf("%s_%d", base, n)
				if _, ok := seen[name]; !ok {
					break
				}
			}
			h.renamed = append(h.renamed, fmt.Sprintf(`duplicate "%s" -> %s`, base, name))
		}
		if n == 0 {
			seen[base] = 1
		} else {
			seen[base] = n
		}
		seen[name] = 1
		h.names = append(h.names, name)
	}
	taken := map[string]bool{}
	for _, nm := range h.names {
		taken[nm] = true
	}
	for i, nm := range h.names {
		for _, r := range reserved {
			if nm == r {
				nn := freeName(nm, taken)
				taken[nn] = true
				h.names[i] = nn
				h.renamed = append(h.renamed, fmt.Sprintf(`"%s" -> %s (%s is reserved: every record already has it)`, nm, nn, nm))
			}
		}
	}
	return h
}

type skippedRec struct {
	at     *jsonx.Obj
	reason string
}

type parsed struct {
	records      []*jsonx.Obj
	skipped      []any
	skippedTotal int
	warnings     []any
	blankRows    int
	info         *jsonx.Obj
}

func (p *parsed) skip(at *jsonx.Obj, reason string) {
	p.skippedTotal++
	if len(p.skipped) < maxSkipped {
		o := at.Copy()
		o.Set("reason", reason)
		p.skipped = append(p.skipped, o)
	}
}

func parseCSV(buf []byte, opts *jsonx.Obj) (*parsed, error) {
	text, encoding, _ := decode(buf, true)
	delimiter, given := opts.V("delimiter").(string)
	if !given || delimiter == "" {
		given = false
		delimiter = detectDelimiter(text)
	}
	p := &parsed{skipped: []any{}, warnings: []any{}}
	var hdr *header
	padded, strayRows := 0, 0
	err := csvRows(text, delimiter[0], func(row csvRow) error {
		f := row.fields
		empty := true
		for _, v := range f {
			if v != "" {
				empty = false
				break
			}
		}
		if hdr == nil {
			if empty {
				return nil
			}
			h := dedupeHeader(f)
			hdr = &h
			return nil
		}
		if empty {
			p.blankRows++
			return nil
		}
		if len(f) > len(hdr.names) {
			for _, v := range f[len(hdr.names):] {
				if v != "" {
					p.skip(jsonx.O("line", row.line), fmt.Sprintf("%d fields but the header has %d; the extra values would be lost "+
						"(an unquoted delimiter inside a value?)", len(f), len(hdr.names)))
					return nil
				}
			}
		} else if len(f) < len(hdr.names) {
			padded++
		}
		if row.stray {
			strayRows++
		}
		rec := jsonx.O()
		for c, nm := range hdr.names {
			if c < len(f) {
				rec.Set(nm, f[c])
			} else {
				rec.Set(nm, "")
			}
		}
		rec = jsNormalize(rec).(*jsonx.Obj)
		if bad := checkRecord(rec); bad != "" {
			p.skip(jsonx.O("line", row.line), bad)
			return nil
		}
		p.records = append(p.records, rec)
		if len(p.records) > maxRecords {
			return ierr("More than %d records; split the file.", maxRecords)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if hdr == nil {
		return nil, ierr("The file is empty: no header row found.")
	}
	if padded > 0 {
		p.warnings = append(p.warnings, fmt.Sprintf("%d row(s) had fewer fields than the header; the missing trailing values were loaded as empty strings.", padded))
	}
	if strayRows > 0 {
		p.warnings = append(p.warnings, fmt.Sprintf(`%d row(s) had text straight after a closing quote (e.g. "abc"def); it was kept as part of the value.`, strayRows))
	}
	if len(hdr.renamed) > 0 {
		p.warnings = append(p.warnings, "Header names changed: "+strings.Join(hdr.renamed, "; ")+".")
	}
	if delimiter != "," && !given {
		p.warnings = append(p.warnings, "Delimiter auto-detected as "+jsonx.Marshal(delimiter, jsonx.JSCompact)+".")
	}
	if len(hdr.names) == 1 && len(p.records) > 0 {
		p.warnings = append(p.warnings, "Only one column was found. If the file uses a different delimiter, pass delimiter=semicolon|tab|pipe.")
	}
	dname := delimiter
	if dname == "\t" {
		dname = "tab"
	}
	cols := make([]any, len(hdr.names))
	for i, n := range hdr.names {
		cols[i] = n
	}
	p.info = jsonx.O("encoding", encoding, "delimiter", dname, "columns", cols)
	return p, nil
}

// ------------------------------------------------------------------ JSON

// jsNormalize re-orders every object's keys the way a JS object holds them.
func jsNormalize(v any) any {
	switch x := v.(type) {
	case *jsonx.Obj:
		o := jsonx.O()
		for _, k := range jsonx.JSKeyOrder(x.Keys()) {
			o.Set(k, jsNormalize(x.V(k)))
		}
		return o
	case []any:
		for i := range x {
			x[i] = jsNormalize(x[i])
		}
		return x
	}
	return v
}

func parseJSONText(t string, bigInts *int) (any, error) {
	n := 0
	v, err := jsonx.Parse(t, jsonx.ParseOptions{JS: true, BigIntAsString: true, BigInts: &n})
	if err != nil {
		return nil, err
	}
	*bigInts += n
	return jsNormalize(v), nil
}

var posRe = regexp.MustCompile(`position (\d+)`)
var posTail = regexp.MustCompile(` in JSON at position \d+.*$`)

// utf16Prefix is text.slice(0, units).
func utf16Prefix(text string, units int) string {
	n := 0
	for i, r := range text {
		if n >= units {
			return text[:i]
		}
		if r >= 0x10000 {
			n += 2
		} else {
			n++
		}
	}
	return text
}

func jsonErr(e error, text string, offsetLine int) *importError {
	msg := e.Error()
	where := ""
	if m := posRe.FindStringSubmatch(msg); m != nil {
		pos, _ := strconv.Atoi(m[1])
		before := utf16Prefix(text, pos)
		ln := strings.Count(before, "\n") + 1 + offsetLine
		col := pos + 1
		if j := strings.LastIndex(before, "\n"); j >= 0 {
			col = pos - utf16Len(before[:j])
		}
		where = fmt.Sprintf(" at line %d, column %d", ln, col)
	}
	return ierr("Invalid JSON%s: %s", where, posTail.ReplaceAllString(msg, ""))
}

func isJSSpace(r rune) bool {
	return r == ' ' || r == '\t' || r == '\n' || r == '\r' || r == '\v' || r == '\f' || r == 0xa0 || r == 0xfeff ||
		r == 0x1680 || (r >= 0x2000 && r <= 0x200a) || r == 0x2028 || r == 0x2029 || r == 0x202f || r == 0x205f || r == 0x3000
}

func isRecordObj(x any) bool {
	_, ok := x.(*jsonx.Obj)
	return ok
}

func parseJSON(buf []byte) (*parsed, error) {
	text, encoding, err := decode(buf, false)
	if err != nil {
		return nil, err
	}
	bigInts := 0
	trimmed := strings.TrimLeftFunc(text, isJSSpace)
	if trimmed == "" {
		return nil, ierr("The file is empty.")
	}
	p := &parsed{skipped: []any{}, warnings: []any{}}
	var items []any
	var lineOf []int
	shape := ""
	switch trimmed[0] {
	case '[':
		v, err := parseJSONText(text, &bigInts)
		if err != nil {
			return nil, jsonErr(err, text, 0)
		}
		arr, ok := v.([]any)
		if !ok {
			return nil, ierr("Expected an array of records.")
		}
		items = arr
		shape = "array"
	case '{':
		whole, err := parseJSONText(text, &bigInts)
		if err == nil {
			w := whole.(*jsonx.Obj)
			var arrays []string
			for _, k := range w.Keys() {
				a, ok := w.V(k).([]any)
				if !ok || len(a) == 0 {
					continue
				}
				all := true
				for _, x := range a {
					if !isRecordObj(x) {
						all = false
						break
					}
				}
				if all {
					arrays = append(arrays, k)
				}
			}
			if len(arrays) == 1 {
				items = w.V(arrays[0]).([]any)
				shape = "object." + arrays[0]
				var others []string
				for _, k := range w.Keys() {
					if k != arrays[0] {
						others = append(others, k)
					}
				}
				if len(others) > 0 {
					p.warnings = append(p.warnings, fmt.Sprintf(`Loaded the "%s" array; other top-level properties were ignored: %s.`,
						arrays[0], strings.Join(others[:min(10, len(others))], ", ")))
				}
			} else {
				items = []any{w}
				shape = "single object"
				p.warnings = append(p.warnings, "The file is a single JSON object, so it was loaded as ONE record. For many records use an array [ {...}, {...} ] or JSON Lines.")
			}
		} else {
			shape = "json lines"
			lines := regexp.MustCompile(`\r?\n`).Split(text, -1)
			for i, raw := range lines {
				l := api.JSTrim(raw)
				if l == "" {
					continue
				}
				v, err := parseJSONText(l, &bigInts)
				if err != nil {
					if len(items) == 0 && i < 3 {
						if _, e2 := parseJSONText(text, new(int)); e2 != nil {
							return nil, jsonErr(e2, text, 0)
						}
					}
					p.skip(jsonx.O("line", i+1), jsonErr(err, l, i).msg)
				} else {
					items = append(items, v)
					lineOf = append(lineOf, i+1)
				}
				if len(items) > maxRecords {
					return nil, ierr("More than %d records; split the file.", maxRecords)
				}
			}
		}
	default:
		return nil, ierr("A JSON file must start with [ (an array of records) or { (an object, or JSON Lines).")
	}
	if len(items) > maxRecords {
		return nil, ierr("More than %d records; split the file.", maxRecords)
	}
	wrapped := 0
	type ren struct {
		label string
		n     int
	}
	var renamed []*ren
	renIdx := map[string]*ren{}
	columns := []string{}
	colSet := map[string]bool{}
	for idx, raw := range items {
		at := jsonx.O("item", idx+1)
		if shape == "json lines" {
			at = jsonx.O("line", lineOf[idx])
		}
		v, ok := raw.(*jsonx.Obj)
		if !ok {
			v = jsonx.O("value", raw)
			wrapped++
		}
		hasReserved := false
		for _, r := range reserved {
			if v.Has(r) {
				hasReserved = true
			}
		}
		if hasReserved {
			taken := map[string]bool{}
			for _, k := range v.Keys() {
				taken[k] = true
			}
			out := jsonx.O()
			for _, k := range v.Keys() {
				isRes := false
				for _, r := range reserved {
					if k == r {
						isRes = true
					}
				}
				if isRes {
					nn := freeName(k, taken)
					taken[nn] = true
					out.Set(nn, v.V(k))
					label := fmt.Sprintf(`"%s" -> %s`, k, nn)
					if r, ok := renIdx[label]; ok {
						r.n++
					} else {
						r := &ren{label, 1}
						renIdx[label] = r
						renamed = append(renamed, r)
					}
				} else {
					out.Set(k, v.V(k))
				}
			}
			v = jsNormalize(out).(*jsonx.Obj)
		}
		if bad := checkRecord(v); bad != "" {
			p.skip(at, bad)
			continue
		}
		if len(colSet) < 200 {
			for _, k := range v.Keys() {
				if !colSet[k] {
					colSet[k] = true
					columns = append(columns, k)
				}
			}
		}
		p.records = append(p.records, v)
	}
	if wrapped > 0 {
		p.warnings = append(p.warnings, fmt.Sprintf(`%d item(s) were not objects and were stored as {"value": ...}.`, wrapped))
	}
	if bigInts > 0 {
		p.warnings = append(p.warnings, fmt.Sprintf("%d integer(s) too large for a JavaScript number were kept exactly as strings.", bigInts))
	}
	if len(renamed) > 0 {
		parts := make([]string, len(renamed))
		for i, r := range renamed {
			parts[i] = fmt.Sprintf("%s in %d record(s)", r.label, r.n)
		}
		p.warnings = append(p.warnings, "Reserved property names renamed (every record already has key, index, createdTime): "+
			strings.Join(parts, "; ")+".")
	}
	cols := make([]any, len(columns))
	for i, c := range columns {
		cols[i] = c
	}
	p.info = jsonx.O("encoding", encoding, "shape", shape, "columns", cols)
	return p, nil
}

// ------------------------------------------------------------------ record checks

func checkRecord(rec *jsonx.Obj) string {
	n := len(jsonx.Marshal(rec, jsonx.JSCompact))
	if n > maxRecordBytes {
		return fmt.Sprintf("record is %d KB; the limit is %d KB", (n+1023)/1024, maxRecordBytes/1024)
	}
	return walk(rec, 1)
}

func walk(v any, depth int) string {
	if depth > 30 {
		return "nested more than 30 levels deep (DynamoDB allows 32)"
	}
	switch x := v.(type) {
	case float64:
		a := math.Abs(x)
		if a != 0 && (a >= 1e126 || a < 1e-130) {
			return fmt.Sprintf("number %s is outside the range DynamoDB can store (1e-130 to 1e125) - quote it as a string", jsonx.JSNumber(x))
		}
	case []any:
		for _, e := range x {
			if r := walk(e, depth+1); r != "" {
				return r
			}
		}
	case *jsonx.Obj:
		for _, k := range x.Keys() {
			if k == "" {
				return "has a property with an empty name, which DynamoDB cannot store"
			}
			if r := walk(x.V(k), depth+1); r != "" {
				return r
			}
		}
	}
	return ""
}

// ------------------------------------------------------------------ worker

type importJob struct {
	key, ref, format string
	options          *jsonx.Obj
	base             string
}

// background runs a worker job detached, like an asynchronous Lambda invoke.
func (s *service) background(fn func()) {
	go func() {
		defer func() {
			if r := recover(); r != nil {
				log.Printf("lists worker: %v", r)
			}
		}()
		fn()
	}()
}

func (s *service) runImport(ev importJob) {
	key, ref, format := ev.key, ev.ref, ev.format
	t0 := time.Now()
	st := s.readStatus(key, ref)
	if st == nil {
		st = jsonx.O("key", key, "ref", ref, "format", format)
	}
	if st.V("state") == "done" || st.V("state") == "running" {
		return
	}
	st = st.Copy()
	st.Set("state", "running")
	st.Set("startedTime", nowS(s.e))
	st.Set("phase", "parsing")
	st.Delete("error")
	st.Delete("message")
	s.writeStatus(st)

	rb := make([]byte, 3)
	rand.Read(rb)
	gen := strconv.FormatInt(time.Now().UnixMilli(), 36) + hex.EncodeToString(rb)
	shards, written := 0, 0
	fail := func(e any) {
		msg := "Internal error. The details are in the service log."
		if ie, ok := e.(*importError); ok {
			msg = ie.msg
		} else {
			log.Printf("lists import %s/%s: %v", key, ref, e)
		}
		st = st.Copy()
		st.Set("state", "failed")
		st.Set("phase", "failed")
		st.Set("finishedTime", nowS(s.e))
		st.Set("durationMs", time.Since(t0).Milliseconds())
		st.Set("error", msg)
		st.Set("message", "Nothing was changed: the key still holds whatever it held before this import.")
		func() {
			defer func() { recover() }()
			s.writeStatus(st)
		}()
		if written > 0 && shards > 0 {
			s.deleteGeneration(key, gen, shards, 0)
		}
	}
	defer func() {
		if r := recover(); r != nil {
			fail(r)
		}
	}()
	obj := s.e.Blobs.Bucket(env.ImportBucket).Get(objKey(key, ref, format))
	if obj == nil {
		fail(errors.New("NoSuchKey: The specified key does not exist."))
		return
	}
	var p *parsed
	var err error
	if format == "csv" {
		p, err = parseCSV(obj.Data, ev.options)
	} else {
		p, err = parseJSON(obj.Data)
	}
	if err != nil {
		fail(err)
		return
	}
	recs := p.records
	if len(recs) == 0 {
		if p.skippedTotal > 0 {
			fail(ierr("No loadable records: all %d were skipped (see skipped). The key was left unchanged.", p.skippedTotal))
		} else {
			fail(ierr("No records found. The key was left unchanged."))
		}
		return
	}
	shards = min(maxShards, max(1, (len(recs)+recordsPerShard-1)/recordsPerShard))
	st = st.Copy()
	st.Set("phase", "writing")
	st.Set("total", len(recs))
	st.Set("loaded", 0)
	st.Set("shards", shards)
	s.writeStatus(st)

	created := nowS(s.e)
	lastReport := time.Now()
	for from := 0; from < len(recs); from += 25 {
		to := min(len(recs), from+25)
		reqs := make([]ddb.WriteRequest, 0, to-from)
		for i := from; i < to; i++ {
			index := i + 1
			reqs = append(reqs, ddb.WriteRequest{Put: ddb.NewMap(
				"key", ddb.S(fmt.Sprintf("%s#%s#%d", key, gen, index%shards)), "index", ddb.Int(int64(index)),
				"data", toAV(recs[i]), "createdTime", ddb.Int(created))})
		}
		must(s.e.DB.BatchWriteItem(env.ListsTable, reqs))
		written += len(reqs)
		if time.Since(lastReport) > 2*time.Second {
			lastReport = time.Now()
			st.Set("loaded", written)
			s.writeStatus(st)
		}
	}
	meta := ddb.NewMap("key", ddb.S(key), "index", ddb.Int(0), "count", ddb.Int(int64(len(recs))), "nextPop", ddb.Int(1),
		"gen", ddb.S(gen), "shards", ddb.Int(int64(shards)), "importRef", ddb.S(ref), "importFormat", ddb.S(format),
		"importTime", ddb.Int(created), "createdTime", ddb.Int(created))
	old, err := s.e.DB.PutItem(ddb.PutInput{Table: env.ListsTable, Item: meta, ReturnValues: "ALL_OLD"})
	must(err)
	if old != nil && old.Len() == 0 {
		old = nil
	}
	kq := q(key)
	base := ev.base
	st = st.Copy()
	st.Set("state", "done")
	st.Set("phase", "done")
	st.Set("finishedTime", nowS(s.e))
	st.Set("durationMs", time.Since(t0).Milliseconds())
	st.Set("loaded", len(recs))
	st.Set("firstIndex", 1)
	st.Set("lastIndex", len(recs))
	st.Set("skippedCount", p.skippedTotal)
	st.Set("skipped", p.skipped)
	st.Set("warnings", p.warnings)
	st.Update(p.info)
	st.Set("blankRows", p.blankRows)
	var replaced any
	if old != nil {
		var ir any
		if r := attrOrNull(old, "importRef"); r != nil && r != "" {
			ir = r
		}
		replaced = jsonx.O("count", numOr(old, "count", 0), "importRef", ir)
	}
	st.Set("replaced", replaced)
	sample := recs[0].Copy()
	sample.Set("key", key)
	sample.Set("index", 1)
	sample.Set("createdTime", created)
	st.Set("sample", sample)
	st.Set("next", jsonx.O(
		"pop", fmt.Sprintf("%s/lists/pop?key=%s", base, kq),
		"random", fmt.Sprintf("%s/lists/random?key=%s", base, kq),
		"reset", fmt.Sprintf("%s/lists/reset?key=%s", base, kq),
		"list", fmt.Sprintf("%s/lists/list?key=%s&limit=10", base, kq),
		"reload", fmt.Sprintf("%s/lists/import?key=%s&format=%s&ref=%s", base, kq, format, ref)))
	if p.skippedTotal > len(p.skipped) {
		st.Set("skippedNote", fmt.Sprintf("Only the first %d of %d skipped records are listed.", len(p.skipped), p.skippedTotal))
	}
	s.writeStatus(st)

	if old != nil && truthy(old, "shards") {
		s.deleteGeneration(key, str(old, "gen"), int(num(old, "shards")), graceMs)
	} else if old != nil && num(old, "count") > 0 {
		s.deletePlainRows(key)
	}
}

func (s *service) deleteKeys(keys []*ddb.Map) {
	for i := 0; i < len(keys); i += 25 {
		reqs := make([]ddb.WriteRequest, 0, 25)
		for _, k := range keys[i:min(i+25, len(keys))] {
			reqs = append(reqs, ddb.WriteRequest{Delete: k})
		}
		must(s.e.DB.BatchWriteItem(env.ListsTable, reqs))
	}
}

func (s *service) queryKeys(pk string, from int) []*ddb.Map {
	var keys []*ddb.Map
	in := ddb.QueryInput{Table: env.ListsTable, KeyCondition: "#k = :k AND #i >= :lo", Projection: "#k, #i",
		Expr: ddb.Expr{Names: names("#k", "key", "#i", "index"), Values: vals(":k", pk, ":lo", from)}}
	for {
		page, err := s.e.DB.Query(in)
		must(err)
		for _, it := range page.Items {
			keys = append(keys, ddb.NewMap("key", it.Get("key"), "index", it.Get("index")))
		}
		if page.LastEvaluatedKey == nil {
			return keys
		}
		in.ExclusiveStartKey = page.LastEvaluatedKey
	}
}

func (s *service) deleteGeneration(key, gen string, shards, grace int) {
	if grace > 0 {
		time.Sleep(time.Duration(grace) * time.Millisecond)
	}
	var all []*ddb.Map
	for sh := 0; sh < shards; sh++ {
		all = append(all, s.queryKeys(fmt.Sprintf("%s#%s#%d", key, gen, sh), 0)...)
	}
	s.deleteKeys(all)
}

func (s *service) deletePlainRows(key string) {
	if graceMs > 0 {
		time.Sleep(time.Duration(graceMs) * time.Millisecond)
	}
	s.deleteKeys(s.queryKeys(key, 1))
}

var _ = bytes.Equal
var _ = mrand.Intn
