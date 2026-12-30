// Package env holds what every service shares: the in-memory DynamoDB, the
// in-memory S3, the clock and the deployment settings.
package env

import (
	"time"

	"helperapi/internal/blob"
	"helperapi/internal/ddb"
)

// Config is the deployment's settings (the template parameters that matter locally).
type Config struct {
	Region               string // AWS_REGION ("" = none)
	MailDomain           string
	PasskeyRpIds         string
	PasskeyRetentionDays int
	PasskeyMaxPerKey     int
	WebhookRetentionDays int
	JwtMaxLifeSeconds    int    // JWT_MAX_LIFE_SECONDS (0 = the template's default, 86400)
	BaseURL              string // fixed BASE_URL; "" = derive from the Host header
	Port                 int
}

// Env is shared by every service.
type Env struct {
	DB    *ddb.DB
	Blobs *blob.Store
	Cfg   Config
	Now   func() time.Time
}

// Table names (the CloudFormation logical resources they stand for).
const (
	ListsTable    = "lists"
	VarsTable     = "lists-vars"
	CountersTable = "lists-counters"
	CleanupTable  = "lists-cleanup"
	WebhookTable  = "webhook"
	TotpTable     = "totp"
	PasskeyTable  = "passkey"
	LockTable     = "lock"
	PerfTable     = "perf"
	ReconTable    = "recon"
	HealthTable   = "health"
	JwtTable      = "jwt"
	IdpTable      = "idp"

	ImportBucket = "lists-imports"
)

// New builds the database and buckets with the same key schemas, indexes and
// TTL attributes as template.yaml.
func New(cfg Config) *Env {
	db := ddb.New()
	s := func(n string) ddb.KeyDef { return ddb.KeyDef{Name: n, Type: ddb.KS} }
	num := func(n string) ddb.KeyDef { return ddb.KeyDef{Name: n, Type: ddb.KN} }
	rk := func(k ddb.KeyDef) *ddb.KeyDef { return &k }
	db.CreateTable(ddb.TableDef{Name: ListsTable, Hash: s("key"), Range: rk(num("index"))})
	db.CreateTable(ddb.TableDef{Name: VarsTable, Hash: s("key"), Range: rk(s("name"))})
	db.CreateTable(ddb.TableDef{Name: CountersTable, Hash: s("key"), Range: rk(s("name"))})
	db.CreateTable(ddb.TableDef{Name: CleanupTable, Hash: s("key"), Range: rk(num("index"))})
	db.CreateTable(ddb.TableDef{Name: WebhookTable, Hash: s("key"), Range: rk(s("seq")), TTLAttr: "ttl"})
	db.CreateTable(ddb.TableDef{Name: TotpTable, Hash: s("key"), Range: rk(s("user"))})
	db.CreateTable(ddb.TableDef{Name: PasskeyTable, Hash: s("key"), Range: rk(s("cred")), TTLAttr: "ttl"})
	db.CreateTable(ddb.TableDef{Name: LockTable, Hash: s("LockKey"), TTLAttr: "GcAt"})
	db.CreateTable(ddb.TableDef{Name: PerfTable, Hash: s("PK"), Range: rk(s("SK")), TTLAttr: "ttl"})
	db.CreateTable(ddb.TableDef{Name: ReconTable, Hash: s("PK"), Range: rk(s("SK")), TTLAttr: "ttl",
		Indexes: []ddb.IndexDef{{Name: "ByState", Hash: s("gk"), Range: rk(num("gt"))}}})
	db.CreateTable(ddb.TableDef{Name: JwtTable, Hash: s("id"), Range: rk(s("part"))})
	db.CreateTable(ddb.TableDef{Name: IdpTable, Hash: s("id"), Range: rk(s("part")), TTLAttr: "ttl"})
	db.CreateTable(ddb.TableDef{Name: HealthTable, Hash: s("PK"), Range: rk(s("SK")), TTLAttr: "ttl"})

	bl := blob.New()
	bl.Bucket(ImportBucket, blob.Rule{Prefix: "imports/", Days: 90})
	e := &Env{DB: db, Blobs: bl, Cfg: cfg, Now: time.Now}
	db.Now = func() time.Time { return e.Now() }
	bl.Now = func() time.Time { return e.Now() }
	return e
}

// MaxLife is maxLife() in jwt.js and idp.js:
// Math.max(60, parseInt(JWT_MAX_LIFE_SECONDS || '86400') || 86400).
func (e *Env) MaxLife() int64 {
	n := int64(e.Cfg.JwtMaxLifeSeconds)
	if n == 0 {
		n = 86400
	}
	return max(60, n)
}

// NowS is int(time.time()).
func (e *Env) NowS() int64 { return e.Now().Unix() }

// NowMs is int(time.time() * 1000).
func (e *Env) NowMs() int64 { return e.Now().UnixMilli() }

// NowF is time.time().
func (e *Env) NowF() float64 { return float64(e.Now().UnixNano()) / 1e9 }
