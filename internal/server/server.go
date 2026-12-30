// Package server is the local stand-in for API Gateway: it turns HTTP
// requests into the proxy events the services expect, routes them the way
// the two REST APIs in template.yaml do, and serves the local extras
// (snapshot export/import, the S3 upload endpoint).
package server

import (
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"helperapi/internal/api"
	"helperapi/internal/discovery"
	"helperapi/internal/env"
	"helperapi/internal/health"
	"helperapi/internal/idp"
	"helperapi/internal/jsonx"
	"helperapi/internal/jwt"
	"helperapi/internal/lists"
	"helperapi/internal/lock"
	"helperapi/internal/names"
	"helperapi/internal/passkey"
	"helperapi/internal/perf"
	"helperapi/internal/qr"
	"helperapi/internal/recon"
	"helperapi/internal/totp"
	"helperapi/internal/webhook"
)

// SnapshotFormat names the export file format.
const SnapshotFormat = "helperapi-snapshot"

const maxPayload = 10 * 1024 * 1024 // API Gateway's request limit
const minCompression = 8192         // MinimumCompressionSize
var binaryTypes = map[string]bool{"text/csv": true, "application/octet-stream": true}

// Excluded are the services this build leaves out (they need AWS mail, SMS,
// speech or X-Ray).
var Excluded = map[string]string{
	"mail":  "email (Amazon SES)",
	"sms":   "text messages",
	"voice": "speech (Amazon Polly and Transcribe)",
	"trace": "AWS X-Ray traces",
}

// Server holds the whole in-memory state and the routes.
type Server struct {
	Env      *env.Env
	services map[string]*api.Service
	docs     *discovery.Docs
	snapMu   sync.Mutex
}

// New builds every service over one environment.
func New(e *env.Env) *Server {
	s := &Server{Env: e, services: map[string]*api.Service{}, docs: &discovery.Docs{MailDomain: e.Cfg.MailDomain}}
	p := perf.New(e)
	for _, svc := range []*api.Service{
		lists.New(e), names.New(), lock.New(e), webhook.New(e), totp.New(e), passkey.New(e), jwt.New(e), idp.New(e), qr.New(),
		p.API(), recon.New(e, p).API(), health.New(e, s.call),
	} {
		s.services[svc.Name] = svc
	}
	return s
}

// ------------------------------------------------------------------ routing

func (s *Server) baseURL(host string) string {
	if s.Env.Cfg.BaseURL != "" {
		return strings.TrimRight(s.Env.Cfg.BaseURL, "/")
	}
	if host == "" {
		return "/v1"
	}
	return "http://" + host + "/v1"
}

// Request is one HTTP request, already read.
type Request struct {
	Method   string
	Path     string // decoded
	RawQuery string
	Headers  *api.Params
	Body     []byte
	Host     string
	SourceIP string
}

func (s *Server) event(r *Request, proxy string) *api.Event {
	ev := &api.Event{Method: r.Method, Path: r.Path, Proxy: proxy, Query: api.ParseQuery(r.RawQuery),
		Headers: r.Headers, SourceIP: r.SourceIP, RequestID: api.NewRequestID()}
	if len(r.Body) > 0 {
		ct := ""
		for _, k := range r.Headers.Keys() {
			if strings.EqualFold(k, "content-type") {
				ct, _ = r.Headers.Get(k)
			}
		}
		mt, _, _ := mime.ParseMediaType(ct)
		if binaryTypes[strings.ToLower(mt)] {
			ev.Body = r.Body
			ev.IsBase64 = true
		} else {
			ev.Body = []byte(strings.ToValidUTF8(string(r.Body), "�"))
		}
	}
	ev.BaseURL = s.baseURL(r.Host)
	ev.RootURL = discovery.RootOf(ev.BaseURL)
	return ev
}

func excludedResponse(name string, ev *api.Event) *api.Response {
	if strings.ToUpper(ev.Method) == "OPTIONS" {
		return api.Raw(204, []byte{}, "text/plain")
	}
	return api.ErrorResponse(api.Python, api.Err(501,
		fmt.Sprintf("The %s service is not part of this standalone build: it needs %s, which only the deployed API has.", name, Excluded[name]),
		"service", name, "standalone", true))
}

// Dispatch routes one request like the v1 and root APIs.
func (s *Server) Dispatch(r *Request) *api.Response {
	p := r.Path
	if p == "/v1" || strings.HasPrefix(p, "/v1/") {
		rest := strings.TrimPrefix(strings.TrimPrefix(p, "/v1"), "/")
		svc, proxy, _ := strings.Cut(rest, "/")
		if sv, ok := s.services[svc]; ok {
			return sv.Run(s.event(r, proxy))
		}
		if _, ok := Excluded[svc]; ok {
			return excludedResponse(svc, s.event(r, proxy))
		}
		return s.docs.Handle(s.event(r, rest), rest)
	}
	rest := strings.TrimPrefix(p, "/")
	return s.docs.Handle(s.event(r, rest), rest)
}

// call is the health probes' way in: a request through the same router.
func (s *Server) call(method, rawURL string, body []byte, headers map[string]string) health.Resp {
	u, err := url.Parse(rawURL)
	if err != nil {
		return health.Resp{Status: 400, Headers: map[string]string{}, Body: []byte(err.Error())}
	}
	h := api.NewParams()
	h.Set("User-Agent", "testhelper-health/1")
	keys := make([]string, 0, len(headers))
	for k := range headers {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		h.Set(k, headers[k])
	}
	if u.Host != "" {
		h.Set("Host", u.Host)
	}
	res := s.Dispatch(&Request{Method: method, Path: u.Path, RawQuery: u.RawQuery, Headers: h, Body: body,
		Host: u.Host, SourceIP: "127.0.0.1"})
	out := health.Resp{Status: res.Status, Headers: map[string]string{}, Body: res.Body}
	for _, hd := range res.Headers {
		out.Headers[strings.ToLower(hd.Name)] = hd.Value
	}
	return out
}

// ------------------------------------------------------------------ HTTP

func gatewayError(w http.ResponseWriter, status int, msg, kind string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Headers", "*")
	w.Header().Set("x-amzn-ErrorType", kind)
	w.WriteHeader(status)
	fmt.Fprintf(w, `{"error": %s, "gatewayError": "%s"}`, jsonx.Quote(msg), kind)
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/_local/") {
		s.serveLocal(w, r)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxPayload+1))
	if err != nil {
		gatewayError(w, 400, "Bad request", "BAD_REQUEST_BODY")
		return
	}
	if len(body) > maxPayload {
		gatewayError(w, 413, "Request Too Long", "REQUEST_TOO_LARGE")
		return
	}
	h := api.NewParams()
	for k, vs := range r.Header {
		if len(vs) > 0 {
			h.Set(k, vs[len(vs)-1])
		}
	}
	h.Set("Host", r.Host)
	ip, _, _ := net.SplitHostPort(r.RemoteAddr)
	req := &Request{Method: r.Method, Path: r.URL.Path, RawQuery: r.URL.RawQuery, Headers: h, Body: body, Host: r.Host, SourceIP: ip}
	res := s.Dispatch(req)
	for _, hd := range res.Headers {
		w.Header().Set(hd.Name, hd.Value)
	}
	w.Header().Set("x-amzn-RequestId", api.NewRequestID())
	out := res.Body
	if len(out) >= minCompression && strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
		var b bytes.Buffer
		gz := gzip.NewWriter(&b)
		gz.Write(out)
		gz.Close()
		out = b.Bytes()
		w.Header().Set("Content-Encoding", "gzip")
	}
	w.Header().Set("Content-Length", fmt.Sprint(len(out)))
	w.WriteHeader(res.Status)
	if r.Method != http.MethodHead {
		w.Write(out)
	}
}

// ------------------------------------------------------------------ local extras

func localJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.WriteHeader(status)
	io.WriteString(w, jsonx.Py(v))
}

func (s *Server) serveLocal(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/_local/")
	switch {
	case strings.HasPrefix(path, "s3/"):
		s.serveS3(w, r, strings.Trim(strings.TrimPrefix(path, "s3/"), "/"))
	case path == "status":
		localJSON(w, 200, s.Status())
	case path == "export" && (r.Method == "GET" || r.Method == "HEAD"):
		data := s.Snapshot()
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="helperapi-%s.json"`, time.Now().UTC().Format("20060102T150405Z")))
		w.Header().Set("Cache-Control", "no-store")
		w.Write(data)
	case path == "import" && r.Method == "POST":
		data, err := io.ReadAll(r.Body)
		if err == nil {
			err = s.Restore(data)
		}
		if err != nil {
			localJSON(w, 400, jsonx.O("error", "Not a usable snapshot: "+err.Error(), "status", 400))
			return
		}
		localJSON(w, 200, jsonx.O("imported", true, "state", s.Status()))
	case path == "reset" && r.Method == "POST":
		s.snapMu.Lock()
		s.Env.DB.Clear()
		s.Env.Blobs.Clear()
		s.snapMu.Unlock()
		localJSON(w, 200, jsonx.O("reset", true, "state", s.Status()))
	case path == "save" && r.Method == "POST":
		file := r.URL.Query().Get("file")
		if file == "" {
			localJSON(w, 400, jsonx.O("error", "Pass ?file=<path> to choose where to save.", "status", 400))
			return
		}
		if err := s.SaveFile(file); err != nil {
			localJSON(w, 500, jsonx.O("error", err.Error(), "status", 500))
			return
		}
		abs, _ := filepath.Abs(file)
		localJSON(w, 200, jsonx.O("saved", true, "file", abs))
	default:
		localJSON(w, 404, jsonx.O("error", "Local endpoints: GET /_local/status, GET /_local/export, POST /_local/import, POST /_local/save?file=PATH, POST /_local/reset.", "status", 404))
	}
}

// serveS3 is the upload endpoint the presigned POSTs of lists/upload/url point at.
func (s *Server) serveS3(w http.ResponseWriter, r *http.Request, bucket string) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Methods", "POST, GET, HEAD, OPTIONS")
	w.Header().Set("Access-Control-Allow-Headers", "*")
	w.Header().Set("Access-Control-Expose-Headers", "ETag")
	if r.Method == "OPTIONS" {
		w.WriteHeader(200)
		return
	}
	if r.Method != "POST" {
		w.WriteHeader(405)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 60*1024*1024)
	mr, err := r.MultipartReader()
	if err != nil {
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(400)
		io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?>`+"\n<Error><Code>InvalidArgument</Code><Message>Bucket POST must be of the enclosure-type multipart/form-data</Message></Error>")
		return
	}
	fields := map[string]string{}
	var file []byte
	gotFile := false
	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			w.WriteHeader(400)
			return
		}
		name := part.FormName()
		data, _ := io.ReadAll(part)
		if name == "file" {
			file, gotFile = data, true
			break // S3 ignores fields after the file
		}
		fields[strings.ToLower(name)] = string(data)
	}
	_ = multipart.ErrMessageTooLarge
	if !gotFile {
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(400)
		io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?>`+"\n<Error><Code>InvalidArgument</Code><Message>POST requires exactly one file upload per request.</Message></Error>")
		return
	}
	status, body := lists.S3Post(bucket, fields, file)
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(status)
	io.WriteString(w, body)
}

// ------------------------------------------------------------------ snapshots

// Status summarises what is held in memory.
func (s *Server) Status() *jsonx.Obj {
	tables := jsonx.O()
	for _, n := range s.Env.DB.TableNames() {
		tables.Set(n, s.Env.DB.Table(n).ItemCount())
	}
	return jsonx.O("build", api.BuildInfo(), "tables", tables, "objects", s.Env.Blobs.Count(),
		"excluded", []any{"mail", "sms", "voice", "trace"})
}

// Snapshot is the whole memory as one JSON document.
func (s *Server) Snapshot() []byte {
	s.snapMu.Lock()
	defer s.snapMu.Unlock()
	doc := jsonx.O("format", SnapshotFormat, "version", 1, "savedTime", s.Env.NowS(),
		"build", api.BuildInfo(), "dynamodb", s.Env.DB.Export(), "s3", s.Env.Blobs.Export())
	return []byte(jsonx.Marshal(doc, jsonx.Style{Indent: 1}))
}

// Restore replaces the memory with a snapshot.
func (s *Server) Restore(data []byte) error {
	v, err := jsonx.ParsePy(strings.TrimPrefix(string(data), "\ufeff"))
	if err != nil {
		return err
	}
	doc, ok := v.(*jsonx.Obj)
	if !ok || doc.V("format") != SnapshotFormat {
		return fmt.Errorf("the file is not a %s export", SnapshotFormat)
	}
	db, _ := doc.V("dynamodb").(*jsonx.Obj)
	s3, _ := doc.V("s3").(*jsonx.Obj)
	if db == nil || s3 == nil {
		return errors.New("the export has no dynamodb or s3 section")
	}
	s.snapMu.Lock()
	defer s.snapMu.Unlock()
	if err := s.Env.DB.Import(db); err != nil {
		return err
	}
	return s.Env.Blobs.Import(s3)
}

// LoadFile restores a snapshot file.
func (s *Server) LoadFile(path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return s.Restore(data)
}

// SaveFile writes a snapshot atomically (temp file, then rename).
func (s *Server) SaveFile(path string) error {
	data := s.Snapshot()
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".helperapi-*.tmp")
	if err != nil {
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// Housekeeping runs DynamoDB TTL deletion and S3 lifecycle expiry, as AWS does
// in the background.
func (s *Server) Housekeeping(stop <-chan struct{}) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
			s.Env.DB.SweepTTL()
			s.Env.Blobs.Sweep()
		}
	}
}
