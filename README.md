# opentds-helper-local: the OpenTDS test helper API as one executable

`helperapi` runs the [OpenTDS test helper API](https://github.com/OpenTDS/opentds-helper-apis)
(v1.7.0, commit e75b9df) on your own machine, with no AWS account. Every service that
can run locally is in it. DynamoDB and S3 are simulated in memory, and the whole memory
can be exported to a file and loaded back.

The deployable repo is the specification. Each Go package under `internal/` is a
line-by-line port of the matching Lambda function, and keeps its status codes, JSON
layout, number formatting, error messages and edge cases.

## Download

Each [release](../../releases) has one file per platform. Each file is the whole program, with nothing to install:

| Platform | File |
|---|---|
| Windows (Intel/AMD) | `helperapi-windows-amd64.exe` |
| Windows (ARM) | `helperapi-windows-arm64.exe` |
| Linux (Intel/AMD) | `helperapi-linux-amd64` |
| Linux (ARM, e.g. Graviton, Raspberry Pi 4/5) | `helperapi-linux-arm64` |
| macOS (Apple silicon) | `helperapi-darwin-arm64` |
| macOS (Intel) | `helperapi-darwin-amd64` |

On Linux and macOS, make the file executable first: `chmod +x helperapi-*`. The macOS
builds are not signed. The first time you run one, macOS blocks it. Allow it in System
Settings > Privacy & Security, or run `xattr -d com.apple.quarantine helperapi-darwin-arm64`.

## Run it

```powershell
.\helperapi-windows-amd64.exe -port 8080
```

```sh
./helperapi-linux-amd64 -port 8080
```

Then open <http://localhost:8080/> for the landing page, or call the API under
`http://localhost:8080/v1`:

```sh
curl "http://localhost:8080/v1/lists/push?key=run1&user=ann"
curl "http://localhost:8080/v1/lists/pop?key=run1"
curl "http://localhost:8080/v1/health/check"
```

### Command line

| Flag | Default | Meaning |
|---|---|---|
| `-load FILE` | | Load a previous export at start-up. A bare file name argument does the same. |
| `-port N` | 8080 | The port to serve on. |
| `-bind ADDR` | 127.0.0.1 | The address to listen on. Use `0.0.0.0` to serve other machines. |
| `-save FILE` | | Export memory to FILE on shutdown (Ctrl+C, closing the window, or SIGTERM). Use `-save load` to write back to the `-load` file. |
| `-autosave 5m` | off | Also export to the `-save` file at this interval. |
| `-base-url URL` | `http://<Host>/v1` | The base URL put into links and token issuers, like the deployment's `BASE_URL`. |
| `-passkey-rpids LIST` | | The relying-party ids that passkey signs for (`PasskeyRpIds`). `localhost` is always allowed. |
| `-mail-domain D` | example.com | The mail domain the documentation shows. |
| `-region R` | none | The AWS region the services report. |
| `-jwt-max-life S` | 86400 | The longest a `jwt` or `idp` token may last, in seconds (`JWT_MAX_LIFE_SECONDS`). |
| `-passkey-retention-days`, `-passkey-max-per-key`, `-webhook-retention-days` | 30, 100, 30 | The template parameters of the same names. |

### Export and import while running

| Endpoint | What it does |
|---|---|
| `GET /_local/export` | Downloads the whole memory (every table and stored file) as one JSON file. |
| `POST /_local/import` | Replaces the memory with an export sent as the request body. |
| `POST /_local/save?file=PATH` | Writes an export to a file on this machine. |
| `POST /_local/reset` | Empties the memory. |
| `GET /_local/status` | Shows item counts per table. |

```sh
curl -o state.json http://localhost:8080/_local/export
./helperapi-linux-amd64 -load state.json -port 8080
curl -X POST --data-binary "@state.json" http://localhost:8080/_local/import
```

The export holds DynamoDB items in DynamoDB's own JSON form (`{"S": ...}`, `{"N": ...}`),
so it is easy to inspect or edit. It holds everything the services keep, as the deployment
keeps it: `jwt` private keys (sealed under each key's `ref`), each `idp` provider's signing
key, and its users' password hashes. Treat an export like the test data it holds.

## What is included

| Service | Runtime ported | Notes |
|---|---|---|
| lists (queues, vars, counters, cleanup, CSV/JSON import, upload page) | Node.js | The import worker runs in the background, as the worker Lambda does. |
| jwt (signing keys, tokens, JWKS, OpenID Connect discovery, negative tests) | Node.js | RSA, RSA-PSS, ECDSA and EdDSA. Keys are sealed with AES-256-GCM, as on AWS. |
| idp (an OpenID Connect provider: users, clients, sign-in methods, sign-in page, every grant, userinfo, introspect, revoke, logout) | Node.js | Passwords are hashed with scrypt, as on AWS. |
| names, lock, webhook, totp, passkey, qr, perf, recon | Python | |
| health | Python | `health/check` probes every included service through the same router. |
| discovery (`/v1`, `/v1/openapi.json`, `/llms.txt`, `/.well-known/*`, `/`) | Python | Serves the repo's own documents. |
| mail, sms, voice, trace | not included | These need SES, SMS, Polly/Transcribe or X-Ray. They answer HTTP 501 with an explanation. |

The landing page, `llms.txt`, both OpenAPI documents, the service index and `health/get` describe only
the included services. The landing page opens with a note on what this edition cannot do and links to the
full version. These documents are made from the reference repo's by `tools/gen_standalone_docs.py`:

```sh
python tools/gen_standalone_docs.py reference/src internal/discovery/assets
```

It stops if the reference text it edits has changed, so a newer reference is never half-converted.

The DynamoDB simulation covers the parts the services rely on:

- Condition, update, key-condition, filter and projection expressions.
- `ReturnValues`, atomic `ADD`, `if_not_exists` and list operations.
- Number semantics: 38-digit decimals with DynamoDB's range and errors.
- Global secondary indexes (recon's `ByState`).
- Query paging at 1 MB, `Limit` and `ExclusiveStartKey`.
- Batch limits of 25 and 100 items, and the 400 KB item size limit.
- Validation errors with DynamoDB's messages.
- TTL deletion, which runs every minute.

S3 keeps the import files and status objects, with the 90-day lifecycle rule.

## Known differences from the deployed API

1. **Links use http.** Links and token issuers default to `http://<host>/v1`. Pass
   `-base-url` to match a deployment exactly. An application that checks a token's
   issuer must be given the issuer this executable reports.
2. **Uploads go to the executable.** `lists/upload/url` returns a presigned POST for the
   executable's own S3 stand-in, `<root>/_local/s3/lists-imports/`, instead of an AWS
   bucket. It is signed with a local key and checked the way S3 checks it: the policy,
   the signature, the expiry, the key and the size. The upload page and scripts work
   unchanged.
3. **QR PNG bytes can differ.** Go's zlib does not compress byte-for-byte like CPython's,
   so `png`, `pngBytes` and `dataUri` can differ. The decoded image is identical, and the
   SVG output is byte-identical.
4. **health/check runs eleven probes, not fourteen.** There are no mail, sms or voice
   probes, so the summary reads "11 of 11". `functionsChecked` is 0, and the trace URLs are always
   null, with a `traceComment` saying the standalone build has no tracing.
5. **Header names arrive normalised.** Go's HTTP server normalises incoming header names
   (`content-type` becomes `Content-Type`). Webhook captures show them in that form.
6. **No API Gateway limits on rate or time.** There is no throttling and no 29-second
   timeout. The 10 MB request limit, the binary media types (`text/csv`,
   `application/octet-stream`) and gzip compression above 8 KB are simulated.
7. **Expired items are deleted sooner.** TTL deletion runs every minute. AWS can take up
   to a few days. The services hide expired items themselves, as they do on AWS.
8. **Some key-parsing hints can differ.** `jwt/keys/save` answers the same status and message
   as Node.js for every key it refuses. The `hint` field quotes the crypto library's own
   error, and for a few malformed keys Go's wording differs from OpenSSL's. One edge case also
   differs: Node.js accepts an EC JWK whose private part does not match its public point, but
   this build refuses it.

## How it was checked

- **The regression suite and load test.** `regression/` and `loadtest/` are copied from the
  deployable repo, where they check the AWS deployment. Here they check this executable, against
  this edition's own OpenAPI document. GitHub runs both against `helperapi-windows-amd64.exe`,
  started on the runner: the regression suite on every change and nightly
  (`.github/workflows/regression.yml`), and the load test when a release is published or by hand
  (`.github/workflows/loadtest.yml`). The regression suite checks the documented rules of every
  `lists`, `jwt` and `idp` endpoint and tests those three services in depth. It also checks each response against the OpenAPI
  document and reconciles each test through `recon`. All 986 tests pass. The load test runs eight
  states over every included service except `perf` and `health`, and reconciles the result through
  `recon`. To run them on your own machine:

  ```powershell
  .\helperapi-windows-amd64.exe -port 18080 -base-url http://127.0.0.1:18080/v1
  pip install -r regression/requirements.txt -r loadtest/requirements.txt
  python -m pytest regression --base-url http://127.0.0.1:18080/v1 -n 4
  python loadtest/run.py --base-url http://127.0.0.1:18080/v1 --users 20
  ```

- **Built-in self-test.** `health/check` passes all eleven probes. The probes include the
  known answers for names, QR and TOTP, the ES256 passkey signature round trip, a jwt token
  checked against its JWKS, an idp sign-in with its ID token checked against the provider's
  JWKS, and recon count matching.
- **The reference repo's own test suites.** `tools/difftest/setup.py` builds a copy of the
  reference tests whose handlers send each event to the running executable over HTTP.
  The results:
  - names, qr, perf and totp: every test passes.
  - jwt (Node.js suite): 26 of 28 pass. idp (Node.js suite): 14 of 19 pass.
  - lists (Node.js suite): 21 of 22 pass. The one failure is the upload URL difference above.
  - recon: 28 of 46 pass. The 1.5 tests of `slower=`, `maxLatencyMs` and the record
    lists fake the clock or shrink `MAX_RECORDS`, so they are ported to Go instead
    (`internal/server/recon_test.go`), with the real limits.
  - passkey: 30 of 32 pass. Every credential is verified by `py_webauthn`.
  - discovery: 5 of 10 pass. The other five fail by design: they expect mail, sms and voice in
    the documents, or need the repo's docs build tools.
  - The OpenAPI contract test (`test_zz_contract`) validates every response against
    the published OpenAPI document.

  The remaining failures come from tests that reach inside the reference code. They
  monkeypatch constants such as `MAX_HOLD_S`, read or write rows straight in DynamoDB, set
  environment variables in the test process, fake the clock or stub `health.http`.
- **Unit tests.** Run `go test ./...`. They include golden outputs computed with the
  Python reference.
- **Platforms.** The Windows and Linux (x86-64) builds were run, with `health/check`, export
  on shutdown and load at start-up. The ARM and macOS builds are cross-compiled from the same
  code, which has no platform-specific parts, but were not run before release.

To run the suites yourself, clone the deployable repo with LF line endings next to this one:

```sh
git clone -c core.autocrlf=false -c core.eol=lf https://github.com/OpenTDS/opentds-helper-apis reference
python tools/difftest/setup.py reference ../difftest
```

`setup.py` prints how to start the executables and run each suite.

## Build

Go 1.25 or later:

```sh
go build -o helperapi .
```

The build is a single static file with the documents embedded. For other platforms, set
`GOOS` and `GOARCH`. This is how the release files are made:

```sh
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "-s -w" -o helperapi-linux-arm64 .
```

`.github/workflows/release.yml` builds all six and attaches them to a GitHub release when a
`v*` tag is pushed.

### Layout

```
main.go                 command line, start-up, save on shutdown
internal/server         API Gateway stand-in: routing, events, /_local endpoints, local S3 POST
internal/ddb            in-memory DynamoDB (expressions, indexes, paging, TTL, export)
internal/blob           in-memory S3
internal/api, jsonx     request parsing and Python/Node-exact JSON output
internal/jose, jsx      Node.js crypto and JavaScript semantics (keys, JWS, URL and form parsing)
internal/<service>      one package per service
tools/                  generators for embedded data, and the difftest harness
```

## Licence

MIT, as the deployable repo. See `LICENSE` and `NOTICE`.
