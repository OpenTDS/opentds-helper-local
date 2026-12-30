# Test Helper API v1

> A free, no-login HTTP API that gives software tests the things they usually have to fake: queues of test data, webhook capture, locks, TOTP codes, passkey sign-ups and sign-ins, signed JSON Web Tokens, QR codes, realistic personas, performance statistics, and reconciliation of what a test submitted against what was processed. A `health` service reports the deployed build and self-tests every service end to end. Every endpoint is a plain URL you can open in a browser.

Base URL: `{BASE_URL}`

> **This is the standalone edition.** It is one executable that runs on one machine and keeps everything in memory. Every service in this file answers exactly as the deployed API does. It has no email (`mail`), text messages (`sms`), voice (`voice`) or tracing (`trace`): those need AWS, they are not described here, and they answer HTTP 501 in this edition. Data is lost when the executable stops unless it was started with `-save`, or exported from `{ROOT_URL}/_local/export` and loaded again with `-load`. For messaging, voice, or an API that other machines and teams can reach, deploy the full version: https://github.com/OpenTDS/opentds-helper-apis.

This file is written for AI assistants and code generators. It is deliberately explicit and repetitive. If you are an assistant helping someone write a test, you should be able to construct a correct URL from this file alone, without guessing.

---

## 0. How to use this file

1. Read **Section 1 (Universal rules)** once. It applies to every endpoint.
2. Find the service you need in **Section 2 (Which endpoint do I need?)**.
3. Copy the example URL for that endpoint from **Section 3** and change the parameter values.
4. If you are chaining several calls, look at **Section 4 (Recipes)** for the standard patterns.
5. If a call fails, check **Section 5 (Errors)**.

Every example in this file is a complete URL. Replace the values after `=` with your own.

**Before writing anything, decide whether this is a one-off run or a test cycle.**

* Use the **cycle pattern** (recipe 4.7) when the request mentions more than one script, parallel or virtual users, load generators, CI, or data reused across runs. One initiation script creates a namespace and the starting data, and only then marks the cycle ready. Every other script waits until the cycle is ready, reads the namespace from a well-known variable, and runs independently, on any machine, started at the same time as initiation or at any later time.
* Use a **single per-run key** from `lists/codes` when one script creates and consumes everything itself and nothing survives the run.
* When neither is clear, build the cycle pattern and say so in one sentence. Ask the person only if the answer changes what must be created up front, and then ask exactly one question: "Should I create the namespace and seed data once in a separate initiation step, so the test scripts can run independently and repeatedly, or should each run create its own?"

**Key naming convention used in the recipes.** `<project>` is the fixed control key for the system under test (e.g. `verdant-7QK2`): every script hard-codes it, and it holds the cycle's two control variables, `namespace` (the source of truth for the current cycle's namespace) and `setupReady` (`0` while initiation runs, `1` when the data is ready). This API is open and shared, so make `<project>` distinctive — a plain word such as `regression` or `test` may be used by someone else. `<ns>` is the namespace for one test cycle — a `rand10` code from `lists/codes` (e.g. `AN672Q1V2B`). Data pools are `<ns>_<kind>` or `<ns>_<kind>_<qualifier>` (e.g. `AN672Q1V2B_users_gold`). Underscores, hyphens, dots and colons are all legal in a key; pick one separator and keep it.

---

## 1. Universal rules (apply to EVERY endpoint)

### 1.1 URL shape

```
{BASE_URL}/<service>/<action>
{BASE_URL}/<service>/<resource>/<action>
```

* Everything in the path is lower case, single words, no hyphens, no underscores, no camelCase.
* Services: `lists`, `names`, `lock`, `webhook`, `totp`, `passkey`, `jwt`, `idp`, `qr`, `perf`, `recon`, `health`.
* `GET /v1` returns a JSON index of all services.
* `GET /v1/<service>` returns a JSON list of that service's actions.
* Path segments are matched case-insensitively too (`/v1/lists/LIST` works), but always write them lower case.
* An unknown action returns 404 with the valid actions in an `actions` array, e.g. `{ "error": "Unknown action 'peek' for service 'lists'.", "status": 404, "actions": ["cleanup/list", "cleanup/pop", …] }`. Use this to self-correct.
* The version is in the path (`/v1`). v1 URLs will never change meaning.

### 1.2 HTTP methods

* **Every endpoint answers GET.** You can drive the whole API with nothing but URLs. When in doubt, use GET.
* Nine endpoints also accept a request body with POST: `lists/import`, `passkey/register`, `passkey/sign`, `jwt/keys/save`, `jwt/sign`, `jwt/verify`, `idp/users/save`, `recon/expect`, `recon/confirm`. For these the query-string parameters are identical in GET and POST; POST just lets you send a large body.
* `webhook/receive` accepts ANY method (GET, POST, PUT, PATCH, DELETE…) because it is the target your system-under-test calls.
* `idp/{id}/token`, `introspect` and `revoke` are POST only, because OAuth says so. The application calls them.
* All other endpoints ignore the method: a POST with query parameters behaves exactly like the GET.
* `OPTIONS` returns 204 with CORS headers.

### 1.3 Authentication

* **There is no authentication.** No API key, no token, no login. Just call the URL.
* CORS is open (`Access-Control-Allow-Origin: *`), so browser code can call it directly.
* Because there is no login, anyone who guesses your `key` can read what is under it. Use a random key per run (see `lists/codes`) and never store real personal data or real credentials.

### 1.4 Query parameters

* Parameter names are lower case single words and are **matched case-insensitively**: `key=`, `Key=` and `KEY=` all work. Prefer lower case.
* One name per concept. There are no aliases. If this file says the parameter is `ref`, do not try `id`.
* Booleans accept `true`/`false`, `1`/`0`, `yes`/`no`, `on`/`off`.
* Out-of-range numbers are **clamped**, not rejected, where that makes sense (`wait`, `scale`, `limit`, `context`). Asking for `wait=60` gives you `wait=20`.
* Malformed values (letters where a number is expected, etc.) return 400.

### 1.5 Base64 parameters (the `64` suffix)

Any parameter whose name ends in `64` takes a base64-encoded value: `text64`, `regex64`, `left64`, `right64`, `password64`, `prepend64`, `overwrite64`, `append64`.

* Standard or URL-safe base64 alphabet; padding (`=`) optional.
* **Use the `64` version whenever your value contains `+`, `&`, `%`, `#`, `?`, `=` or a newline.** Those characters do not survive a query string.
* Example: the text `A&B+C` as `text=A&B+C` is broken. As `text64=QSZCK0M` it works.

### 1.6 Shared parameter vocabulary

These names mean the same thing in every service.

| Parameter | Meaning |
|---|---|
| `key` | A namespace or item name YOU choose. 1–128 characters. Allowed: letters, digits and `. _ - : @ + =`. Must start with a letter, digit or `+`. **Case-sensitive** (`Users` and `users` are different keys). A `+` must be sent as `%2B`, because a bare `+` in a URL becomes a space. |
| `name` | A named item inside a key: a variable or a counter. |
| `user` | A user inside a key (`totp`, `passkey`), or of an identity provider (`idp`). |
| `ref` | A handle the API gave you earlier that you pass back: an import reference, a lock reference, a key's signing reference (`j…`: secret), an identity provider's reference (`i…`: secret). Never invent one. |
| `value` | The thing being stored. |
| `text` / `text64` | Literal text (a QR payload, a search term, the words to speak, the words expected to be heard). |
| `wait` | Seconds to hold the request open waiting for something to happen. Range 0–20 (0–25 for `lists/import`). `wait=0` returns immediately. Default 0. |
| `since` / `until` | A time window as UTC epoch **seconds** (e.g. `1760054400`). `webhook/list` also takes epoch milliseconds in `since`. |
| `limit` | Maximum number of items to return. |
| `start` | First item to return, **1-based** (`start=1` is the first item). |
| `format` | Output or input format: `json`, `csv`, `svg`, `html`, `text`. |
| `seed` | Any string or number; the same seed gives the same "random" result every time. |

### 1.7 Action vocabulary

The same verb means the same thing in every service.

| Action | Meaning |
|---|---|
| `push` | Append an item to the END of a queue. |
| `pop` | Take the NEXT item and advance the pointer. **Consuming**: each item is handed out once. |
| `cyclepop` | Like `pop`, but after the last item it starts again at the first instead of running out. Each item is handed out once per pass. (`recon/cyclepop`: the outstanding record handed out least recently.) |
| `random` | Return a random item WITHOUT consuming it. |
| `get` | Read one thing. No side effects. |
| `set` | Create or overwrite a named value. |
| `add` | Add to an accumulator (increment a counter, add a performance data point). |
| `expect` / `confirm` | Record the two sides of a reconciliation: a value the test submitted / a value it saw processed (`recon` only). |
| `list` | Read many things, with totals. |
| `reset` | Rewind the pointer to the start. Data is KEPT. (`pop` will hand out the same items again.) |
| `clear` | Delete every item of that collection under the namespace. Data is GONE. |
| `delete` | Delete one item. |
| `acquire` / `release` | Take / give back a lock. |
| `receive` | The inbound target your application calls (`webhook/receive`). |
| `register` / `sign` | Create a passkey / sign in with one (`passkey`): answer the application's registration or sign-in challenge as an authenticator would. `jwt/sign` signs claims and returns a token. |
| `create` / `verify` | Make a key pair and keep it / say whether a token is good (`jwt`). `idp/create` makes an identity provider. |
| `save` | Store a private key (`jwt/keys/save`), or a user or client of an identity provider (`idp`). |
| `import` / `status` | Bulk load, and its progress. |
| `upload` | A browser page for humans (HTML). `upload/url` returns a presigned S3 POST for programs. |

Read-only nouns (`codes`, `regions`, `stats`, `series`, `keys`, `export`) simply return the thing they are named after.

### 1.8 Responses

* Content type is `application/json; charset=utf-8` unless the action is explicitly a page (`text/html`), an image (`image/svg+xml`), plain text (`format=text`) or an export (`text/csv`).
* **Response field names are camelCase** (`savedTime`, `receivedTime`, `waitedMs`).
* User data you stored (list record fields, webhook bodies) comes back **exactly as you stored it**, including its original casing.
* Every response echoes the namespace it acted on: `key` or `address`.
* Times are UTC epoch **seconds** in fields ending `Time` (`savedTime`, `createdTime`, `receivedTime`). Other units are spelled out in the name: `waitedMs`, `ageSeconds`, `timestampMs`, `bytes`, `sizeKb`.
* `Cache-Control: no-store` on everything except discovery documents. Never cache a response.
* Every response carries an **`X-Build`** header naming the deployment that produced it (e.g. `20261120.0412`). Log it with your results so a failure can be tied to the exact build; `health/get` explains it.

### 1.9 Things that are NOT errors (HTTP 200)

Load-test tools count non-2xx responses as failures, so these common situations return 200:

* An empty queue: `lists/pop` returns `200` with `"exhausted": true` and `"record": null` (`lists/cyclepop` never runs out; it reports `exhausted` only for a key with no records at all); `lists/random` returns `200` with `"empty": true`; `webhook/pop` returns `200` with `"exhausted": true` and `"body": null`.
* A counter that was never used: `lists/counters/get` returns `200` with `"value": 0` and `"exists": false`.
* A variable that was never set, read with `wait=` or `equals=`: `lists/vars/get` returns `200` with `"exists": false` and `"value": null` (a plain `vars/get` without them is still a 404).
* Resetting or clearing an already-empty key: `200` with `"reset": false` / `"cleared": false`.
* A lock that is already held: `lock/acquire` returns `200` with `"locked": false`.
* Waiting with `wait=` and nothing arrived: `200` with an empty result.
* A failed `perf/assert` gate: `200` with `"pass": false` (unless you add `strict=true`, which makes it 412).
* A reconciliation that does not balance: `recon/get` returns `200` with `"reconciled": false` and the counts (unless you add `strict=true`, which makes it 412). No short group for `recon/cyclepop`: `200` with `"exhausted": true`.

**Always check the body, not just the status code.**

### 1.10 Things that ARE errors

* A named thing that does not exist (`lists/vars/get`, `totp/get`, `passkey/get`, an unknown `names` region; `passkey/sign` when no passkey under the key fits; any `jwt` or `idp` call for a deleted or unknown key or provider) → **404**.
* Not permitted (a `passkey` call for a relying party not on the deployment's list) → **403**, with the allowed values or a `hint` in the body.
* A conflict `passkey` will not resolve by guessing → **409**: `passkey/sign` when several passkeys fit (the body lists `candidates`), `passkey/register` when the options exclude a passkey the key already holds, or the key already holds 100.
* An encrypted private key given to `jwt/keys/save` without its password, or with the wrong one → **422** with `passwordRequired` or `passwordIncorrect`.
* An import whose file yields no records or is not parseable → **422** with `state: "failed"`; the key is left unchanged.
* `perf/assert` with `strict=true` whose checks fail → **412**.
* `recon/get` with `strict=true` when the key is not reconciled → **412** (same body). `recon/get?value=…` for a match key never expected or confirmed (without `wait`) → **404**.
* Bad or missing parameters → **400**, e.g. `{ "error": "Missing required query parameter 'key'.", "status": 400 }` or `{ "error": "'start' must be a whole number.", "status": 400, "received": "abc" }`.
* Error body shape is always:

```json
{ "error": "human-readable message", "status": 400 }
```

with extra fields when they help: `hint` (what to do instead), `allowed` (the valid values), `received` (what you sent), `reserved` (names you may not use). Read `hint` and `allowed` first; they usually tell you exactly what to change.

* The one exception is an error raised by the gateway before the request reaches the service (throttling or timeout): `{ "error": "...", "gatewayError": "THROTTLED" }`. Retry after a short pause.
* A fault inside the service → **500** with `errorType`, often `code` (e.g. `AccessDeniedException`) and `requestId`, and no other detail: `{ "error": "Internal error. The details are in the service log under this requestId.", "status": 500, "errorType": "ClientError", "code": "AccessDeniedException", "requestId": "…" }`. Not something your request can fix; report the `requestId`.

### 1.11 Limits

* **Speed is of the essence.** These endpoints are called from inside running tests, so each call is meant to answer quickly and do one small thing. Do not use them as a data warehouse: anything that has to read a whole large key at the end of a run gets slower as the key grows, and fails at 29 seconds. When a run will produce more data than a limit below, have the test script pick out and store what matters **as it happens** (for slow records, see *Large runs* in 3.8).
* The gateway gives up at 29 seconds, so `wait` is capped at 20 s (25 s for `lists/import`).
* A request body is capped at about 4 MB. Anything larger (up to 50 MB for list imports) must go to S3 via an `upload/url` presigned POST.
* Uploaded import files are kept 90 days; raw `perf` points 7 days; locks at most 60 s; a `recon` key 30 days after its first write; a passkey 30 days after its last use. Lists, variables, counters, the cleanup register, TOTP secrets, `jwt` keys and `idp` providers do not expire.

### 1.12 Where the answer is in the response

Different services put the thing you asked for in different fields. Read these, not `item`:

| Endpoint | The payload is in | Empty / not-found signal |
|---|---|---|
| `lists/pop` | `record` (object) | `exhausted: true`, `record: null` (200) |
| `lists/cyclepop` | `record` (object), plus `pass` | `exhausted: true`, `empty: true` only when the key has no records (200) |
| `lists/random` | `record` (object) | `empty: true`, `record: null` (200) |
| `lists/list` | `records` (array) | `returned: 0`, `records: []` (200) |
| `lists/vars/get` | `value` (string) | 404 |
| `lists/counters/get` | `value` (number) | `exists: false`, `value: 0` (200) |
| `lists/cleanup/pop` | `value` (string) + `note` | `exhausted: true`, `value: null` (200) |
| `lists/import` | `loaded`, `warnings`, `sample` | `state: "failed"` (422) |
| `names/get` | the female and male persona fields | 404 for an unknown region |
| `lock/acquire` | `ref` (string) | `locked: false`, `freeInSeconds` (200) |
| `webhook/list` | `events` (array) | `events: []` (200) |
| `webhook/pop` | the event's fields (`body`, `json`, `headers`, `seq`…), `remaining` | `exhausted: true`, `body: null` (200); `pending: true` when one is arriving |
| `totp/get` | `code` (string), plus `nextCode`, `previousCode`, `secondsRemaining` | 404 |
| `passkey/register` | `credential` (object: post it to the application), `credentialId` | 403 (site not allowed), 409 |
| `passkey/sign` | `credential` (object: post it to the application), `signCount` | 404 (no passkey fits), 409 (several fit: `candidates`) |
| `passkey/get` | `privateKey`, `publicKeyPem`, `cdp` | 404 |
| `jwt/keys/create`, `jwt/keys/save` | `ref` (secret: store it now), `issuer`, `jwksUrl` | 400, 422 (encrypted key) |
| `jwt/sign` | `token` (or the whole body with `format=token`) | 404 (no such key) |
| `jwt/verify` | `valid`, `reasons` | `valid: false` (200) |
| `idp/create` | `ref` (secret: store it now), `issuer` and the other addresses | 400 |
| `idp/clients/save` | `secret` (shown when made), `client` | 404 (no such provider) |
| `qr/get` | `png` / `dataUri` (json) or the image (svg) | — |
| `perf/stats` | count, mean, `p<nn>` fields | `count: 0` |
| `perf/assert` | `pass` (boolean), `checks[]` | `pass: false` (200, or 412 with `strict=true`) |
| `recon/expect`, `recon/confirm` | `match`, `status` (`matched` / `mismatched` / `reconciledByCount` / `short` / `over`), `expected`, `confirmed`; POST: `recorded`, `groups`, `paired`, `warnings` | 400 for an empty value |
| `recon/get` | `expected`, `confirmed`, `matched`, `outstanding`, `unexpected`, `mismatched`, `ambiguousGroups`, `groups`, `reconciled`; with `value=`: `status`, `group` | `expected: 0`, `reconciled: false` (200); 404 for an unknown key without `wait` |
| `recon/list` | `groups` (array: `value`, `status`, `shortBy`/`overBy`, `candidates`, `maxLatencyMs`, `expectedInfo`), `total` | `returned: 0`, `groups: []` (200) |
| `recon/cyclepop` | `value`, `group` | `exhausted: true`, `group: null` (200) |

---

## 2. Which endpoint do I need?

| I want to… | Call |
|---|---|
| Store rows of test data (users, orders, accounts) and hand each row out once | `lists/push` then `lists/pop` |
| Hand rows out one at a time, but go round again instead of running out (reusable data that must not be in use by two scripts at once) | `lists/cyclepop` — see recipe 4.9 |
| Pick a random row without using it up | `lists/random` |
| Start handing out the same rows again from the beginning | `lists/reset` |
| Load rows from a CSV or JSON file (replaces the queue) | small file: POST `lists/import`; big file: `lists/upload/url` → S3 POST → GET `next` |
| Get a random string to build a unique key or run id | `lists/codes` |
| Store a single value by name (a token, an id, a URL) for later test steps | `lists/vars/set` / `lists/vars/get` |
| Make many scripts wait until test setup has created the data they need, then all use the same namespace | `lists/vars/set` (`setupReady`, `namespace`) / `lists/vars/get?…&name=setupReady&equals=1&wait=20` — see recipe 4.7 |
| Count things across many test runs | `lists/counters/add` / `lists/counters/get` |
| Remember records that must be deleted after the test | `lists/cleanup/push` / `lists/cleanup/pop` / `lists/cleanup/list` |
| Get realistic fake names for a region (a female and a male persona sharing a surname, with ASCII forms) | `names/get` |
| Stop two parallel tests touching the same thing at once | `lock/acquire` / `lock/release` |
| Give my application a URL to call, then see what it sent | `webhook/receive` (the target) then `webhook/list` |
| Go through captured webhooks one at a time, in the order they arrived (each handed out once, even to parallel scripts) | `webhook/pop` (rewind with `webhook/reset`) — recipe 4.2 |
| Generate a 2FA / authenticator code | `totp/get` |
| Sign up or sign in with a passkey (WebAuthn) from a script, with no browser | `passkey/register` / `passkey/sign` — recipe 4.13 |
| Many virtual users signing in with passkeys | `passkey/sign` with passkeys registered once — recipe 4.14 |
| Check the application refuses a bad passkey response (tampered, replayed, wrong site, cloned key, no user verification) | `passkey/sign` with `corrupt=`, `uv=false` or `counter=` — the table at the end of 3.10 |
| Use a passkey a script registered in a browser test, or the reverse | `passkey/get` (its `cdp` form) / `passkey/set` — recipe 4.15 |
| Get a signed JWT (ID token or access token) with claims I choose, without logging in | `jwt/sign`, with a key from `jwt/keys/save` or `jwt/keys/create` — recipe 4.16 |
| Check the application refuses a bad token (expired, tampered, unsigned, unknown key) | `jwt/sign` with `corrupt=`, `life=-60` or `delay=` — the table at the end of 3.11 |
| Find out why a token is refused | `jwt/verify` |
| Test that an application accepts a federated login (single sign-on) through an identity provider I control | `idp/create`, `idp/clients/save`, `idp/users/save` — recipe 4.17 |
| Test what an application does when the user signed in with MFA, without it, too long ago, or was refused | `idp/methods/save`, then `method=` on the user or at the sign-in — 3.12 |
| Generate a QR code image | `qr/get` |
| Record response times and get percentiles | `perf/add` then `perf/stats` |
| Fail a pipeline if performance is too slow | `perf/assert` |
| Check that everything my test submitted was processed, and nothing else was | `recon/expect` for each submission, `recon/confirm` for each processed item, then `recon/get` — recipe 4.10 |
| Reconcile full values against masked ones (a text shows only the last 4 digits of an id) | `recon/expect?…&suffix=4` with the full values, `recon/confirm` with the masked ones — recipe 4.12 |
| Also check that related values (amount, status) came through unchanged | the same, with the fields on both sides (`&amount=120.00`) — `mismatched` counts the ones that differ (keys unique on both sides only) |
| Wait for an asynchronous pipeline to finish processing what I submitted | `recon/get?key=…&wait=20` (repeat until `outstanding` is 0) |
| Fail a pipeline unless every submission was processed correctly | `recon/get?key=…&strict=true` (412 when not reconciled) |
| See which submissions were not processed, were processed wrongly, or were never submitted | `recon/list?key=…&status=unreconciled` (or `short` / `over` / `mismatched`; `format=csv` for a report) |
| Keep a correlation id with each record without comparing it | `recon/expect?…&correlationid=<id>&info=correlationid` (and the same on `recon/confirm`) |
| List only the submissions that took longer than N ms | `recon/list?key=…&slower=<N>` (up to 250,000 records under the key) |
| Find the slow submissions in a run of more than 250,000 | Code in the test script: when `recon/confirm` returns a `latencyMs` over the limit, `lists/push` the record to a `…-slow` key — *Large runs* in 3.8 |
| Measure how long a back end takes to process each submission | `recon/confirm?…&perfkey=<key>.lag`, then `perf/stats?key=<key>.lag` |
| Have several checker scripts look up outstanding submissions one at a time | `recon/cyclepop` — recipe 4.11 |
| Know which build of this API answered (to record with test results) | `health/get` → `build`, or the `X-Build` header of any response |
| Check this API is working end to end before a test run, or from an uptime monitor | `health/check` (`strict=true` for a 503 when it is not `ok`) |
| A TOTP code for a chosen moment, not now | `totp/get?...&time=<epoch seconds>` |

---

## 3. Services and endpoints

Each endpoint below shows: what it does, the parameters (`*` = required), a full example URL, a minimal example response, and notes. The `key` in every example is just an example; pick your own.

### 3.1 `lists` — keyed test-data queues, variables, counters, cleanup register

**Concept.** A `key` names a queue. You `push` records onto it (or `import` a CSV/JSON file); each record is a bag of fields you choose. `pop` hands records out one at a time in order and never hands the same record out twice until you `reset`. Alongside the queue, the same `key` also owns a set of named **variables**, a set of named **counters**, and a **cleanup register**. `lists/clear` deletes only the queue records; variables, counters and the cleanup register under the same key survive.

**Every record has three reserved fields** added by the API: `key`, `index` (1-based position in the queue) and `createdTime`. You cannot push a field with one of those names (any letter case) — it is a 400.

Pick a unique key per project or run. `lists/codes` gives you random strings to build one from.

#### `lists/codes` — random strings (no key needed)

No parameters. Returns five random upper-case alphanumeric codes of different lengths. Use one to make a unique key or run id.

```
GET {BASE_URL}/lists/codes
```

Response (200):
```json
{ "rand3": "FUS", "rand4": "J7YW", "rand6": "EIPN0K", "rand8": "8Z30CBOE", "rand10": "AN672Q1V2B" }
```

Pattern: `runKey = "myproject-" + rand10`, then use `runKey` (or `runKey + "-users"`, `runKey + "-orders"`) as the `key` in every later call.

#### `lists/push` — append a record

| Param | Required | Meaning |
|---|---|---|
| `key` | * | Queue name |
| anything else | | Every other query parameter becomes a field of the record, name and value exactly as sent. An empty value (`middle=`) is stored as `""`. |

```
GET {BASE_URL}/lists/push?key=customers&email=ann@example.com&FirstName=Ann&plan=gold
```

Response (200):
```json
{
  "key": "customers",
  "index": 1,
  "createdTime": 1791667461,
  "count": 1,
  "record": {
    "FirstName": "Ann",
    "email": "ann@example.com",
    "plan": "gold",
    "key": "customers",
    "index": 1,
    "createdTime": 1791667461
  }
}
```

Notes: field names keep the case you send (`FirstName` stays `FirstName`). All pushed values are strings. URL-encode spaces as `%20`, `+` as `%2B`, `&` as `%26`, `%` as `%25`, `#` as `%23` — the stored value is decoded (`note=A%2BB%20%26%20C` is stored as `A+B & C`). `count` is the total records now in the queue. Pushing `index=`, `key=` or `createdTime=` as a field is a 400 with a `reserved` list.

#### `lists/pop` — take the next record (consuming)

| Param | Required | Meaning |
|---|---|---|
| `key` | * | Queue name |

```
GET {BASE_URL}/lists/pop?key=customers
```

Response (200, record available):
```json
{
  "key": "customers",
  "exhausted": false,
  "index": 1,
  "count": 5,
  "remaining": 4,
  "record": { "FirstName": "Ann", "email": "ann@example.com", "plan": "gold", "key": "customers", "index": 1, "createdTime": 1791667461 }
}
```

Response (200, queue empty or fully consumed — NOT an error):
```json
{
  "key": "customers",
  "exhausted": true,
  "index": null,
  "record": null,
  "message": "No more records to pop. Use lists/reset to start over."
}
```

Notes: read `record`, not `item`. Check `exhausted` before using `record`. `remaining` is how many pops are left before exhaustion. Each pop advances a pointer; `lists/reset` moves it back to 1. Records pushed after the pointer has moved are still popped in order — the pointer is not affected by pushes. Safe to call from many parallel virtual users: no record is ever handed to two callers. If the data may be reused once every record has had its turn, use `lists/cyclepop` instead of resetting by hand.

#### `lists/cyclepop` — take the next record, starting again at the first after the last

| Param | Required | Meaning |
|---|---|---|
| `key` | * | Queue name |

```
GET {BASE_URL}/lists/cyclepop?key=accounts
```

Response (200):
```json
{
  "key": "accounts",
  "exhausted": false,
  "index": 1,
  "count": 3,
  "pass": 2,
  "wrapped": true,
  "remaining": 2,
  "record": { "username": "tester01", "password": "Pa55-1", "key": "accounts", "index": 1, "createdTime": 1791667461 }
}
```

Response (200, the key has no records at all):
```json
{ "key": "accounts", "exhausted": true, "empty": true, "index": null, "count": 0, "pass": null, "record": null, "message": "No records for this key. Push or import some first; cyclepop never runs out after that." }
```

What it does: the same as `pop` — the next record, handed out in order, one atomic step per call, so parallel callers never receive the same record at the same moment — except that after the last record it hands out record 1 again, then 2, and so on. A record comes round again only after every other record has been handed out.

Fields: `pass` = how many times round the list this call is (1 on the first pass); `wrapped` = true on the first record of every pass after the first; `remaining` = records left in this pass; `index` and `count` as for `pop`.

Notes:
* `exhausted` is never true while the key has records — you do not need to call `reset`.
* It shares `pop`'s pointer: `lists/reset` and `lists/import` start it at record 1 again, and `lists/list` shows the pointer as `nextPop` (it keeps counting past `count`; the next cyclepop returns record `((nextPop - 1) mod count) + 1`). After cyclepop has gone round, a plain `pop` on the same key reports `exhausted` until a `reset`. Use one or the other on a key, not both.
* Records pushed while cycling make the cycle longer from the next call on. The position is always `((calls so far) mod count) + 1`, so it can jump: after 7 calls on 3 records (pointer at record 2), a fourth record makes the 8th call return record 4.
* **It does not lock anything.** It guarantees order, not exclusivity: a record that a slow script is still using comes round again after `count` more calls. Size the list as recipe 4.9 explains. For data that must never be used twice, use `pop`.

#### `lists/random` — read a random record (non-consuming)

| Param | Required | Meaning |
|---|---|---|
| `key` | * | Queue name |

```
GET {BASE_URL}/lists/random?key=customers
```

Response (200, records exist):
```json
{ "key": "customers", "empty": false, "count": 5, "index": 2, "record": { "FirstName": "Bob", "email": "bob@example.com", "plan": "silver", "key": "customers", "index": 2, "createdTime": 1791667462 } }
```

Response (200, no records):
```json
{ "key": "customers", "empty": true, "count": 0, "index": null, "record": null, "message": "No records for this key." }
```

Notes: this one uses `empty`, not `exhausted`. The pointer does not move; the same record may come back twice. Records already handed out by `pop` can still be returned by `random`.

#### `lists/list` — read many records with totals

| Param | Required | Meaning |
|---|---|---|
| `key` | * | Queue name |
| `start` | | First record index to return, 1-based. Default 1. Must be a whole number |
| `limit` | | Maximum records to return |

```
GET {BASE_URL}/lists/list?key=customers&start=2&limit=2
```

Response (200):
```json
{
  "key": "customers",
  "count": 5,
  "nextPop": 1,
  "start": 2,
  "returned": 2,
  "truncated": false,
  "nextStart": 4,
  "importRef": null,
  "records": [
    { "FirstName": "Bob", "email": "bob@example.com", "plan": "silver", "key": "customers", "index": 2, "createdTime": 1791667462 },
    { "email": "carol@example.com", "note": "A+B & C 100% #1", "key": "customers", "index": 3, "createdTime": 1791667462 }
  ]
}
```

Fields: `count` = total records in the queue; `nextPop` = the index the next `pop` will return (`null` when the queue is empty, `count + 1` when fully consumed); `nextStart` = the `start` value for the next page, or `null` when there are no more; `truncated` = the response hit its size limit (about 4 MB) before `limit`, so fetch the rest from `nextStart`; `importRef` = the ref of the import that loaded these records, or `null` if they were pushed. A `start` beyond `count` returns `returned: 0` and an empty `records` array, not an error. Variables are NOT included here; use `lists/vars/list`.

#### `lists/reset` — rewind the pop pointer, keep the data

| Param | Required | Meaning |
|---|---|---|
| `key` | * | Queue name |

```
GET {BASE_URL}/lists/reset?key=customers
```

Response (200): `{ "key": "customers", "reset": true, "count": 5, "nextPop": 1, "message": "Pointer reset; the next pop returns index 1." }`
Response (200, empty queue): `reset: false`, `count: 0`, `nextPop: null` — not an error.

#### `lists/clear` — delete all records under the key

| Param | Required | Meaning |
|---|---|---|
| `key` | * | Queue name |

```
GET {BASE_URL}/lists/clear?key=customers
```

Response (200): `{ "key": "customers", "cleared": true, "deleted": 6, "backgroundDelete": 0, "message": "All records for this key removed." }`

Notes: deletes queue records only; variables, counters and the cleanup register are kept. Pushed records are deleted immediately (`deleted`); records that came from an import are removed in the background (`backgroundDelete`) but the key reads as empty straight away. An already-empty key returns `cleared: false` — not an error.

#### `lists/vars/set` — store a named value

| Param | Required | Meaning |
|---|---|---|
| `key` | * | Namespace |
| `name` | * | Variable name, up to 256 characters. **Case-sensitive** (`orderId` and `OrderId` are different) |
| `value` | * | Value to store (overwrites). May be empty (`value=`) but the parameter must be present |

```
GET {BASE_URL}/lists/vars/set?key=run42&name=orderId&value=SO-1001
GET {BASE_URL}/lists/vars/set?key=run42&name=baseUrl&value=https%3A%2F%2Fshop.example.com%2Fa%3Fb%3D1%26c%3D2
```

Response (200): `{ "key": "run42", "name": "orderId", "value": "SO-1001", "savedTime": 1791667474 }`

URL-encode the value; it is stored decoded (the second example stores `https://shop.example.com/a?b=1&c=2`).

#### `lists/vars/get` — read a named value, optionally waiting for it

| Param | Required | Meaning |
|---|---|---|
| `key` | * | Namespace |
| `name` | * | Variable name (case-sensitive) |
| `equals` | | Value to compare with — exact and case-sensitive. Adds `matched` to the response |
| `wait` | | Seconds to hold the request open, 0–20 (clamped). With `equals`: until the value equals it, or changes to something else. Without `equals`: until the variable exists |

```
GET {BASE_URL}/lists/vars/get?key=run42&name=orderId
GET {BASE_URL}/lists/vars/get?key=verdant-7QK2&name=setupReady&equals=1&wait=20
GET {BASE_URL}/lists/vars/get?key=run42&name=orderId&wait=20
```

Response (200, plain): `{ "key": "run42", "name": "orderId", "value": "SO-1001", "savedTime": 1791667474 }`
Response (404, plain, never set): `{ "error": "Variable not found.", "status": 404, "key": "run42", "name": "orderId" }`

Response (200, `equals=1&wait=20`, set to 1 after 3.4 s):
`{ "key": "verdant-7QK2", "name": "setupReady", "value": "1", "savedTime": 1791667474, "exists": true, "equals": "1", "matched": true, "waitedMs": 3412 }`

Response (200, `equals=1&wait=20`, never set and nothing happened):
`{ "key": "verdant-7QK2", "name": "setupReady", "value": null, "savedTime": null, "exists": false, "equals": "1", "matched": false, "waitedMs": 20004 }`

Notes:
* `value` is always a string (or `null` when never set). Compare with `"1"`, not the number 1.
* With `wait` or `equals`, a variable that was never set is `200` with `exists: false`, not a 404 — so a wait loop only ever sees 200.
* With `equals` and `wait`, the request returns early in two cases: the value now equals `equals` (`matched: true`), or the value changed to something else while you waited (`matched: false`, e.g. `0` → `failed`, or a variable that did not exist being set to `0`). Branch on `matched` and `value`, then call again if you still need to wait.
* Without `equals`, `wait` holds the request until the variable exists (useful for "wait until the namespace has been published").
* Reads are strongly consistent: a value written just before is always seen.
* One call waits at most 20 seconds (the gateway gives up at 29 s). Wait longer by repeating the call in a loop with your own overall time limit.

#### `lists/vars/list` — all variables under a key

| Param | Required | Meaning |
|---|---|---|
| `key` | * | Namespace |

```
GET {BASE_URL}/lists/vars/list?key=run42
```

Response (200):
```json
{ "key": "run42", "count": 2, "variables": [ { "name": "baseUrl", "value": "https://shop.example.com/a?b=1&c=2", "savedTime": 1791667476 }, { "name": "orderId", "value": "SO-1001", "savedTime": 1791667474 } ] }
```

Sorted by name. Empty: `count: 0`, `variables: []`.

#### `lists/counters/add` — increment a counter

| Param | Required | Meaning |
|---|---|---|
| `key` | * | Namespace |
| `name` | | Counter name. Default `default`. 1–64 characters: letters, digits, `.`, `_`, `-` |
| `increment` | | Whole number to add. Default 1. Negative allowed (`-2`), zero allowed (reads the value), fractions not. Range ±1,000,000,000,000,000. A leading `+` must be sent as `%2B` |

```
GET {BASE_URL}/lists/counters/add?key=run42&name=orders
GET {BASE_URL}/lists/counters/add?key=run42&name=orders&increment=5
```

Response (200): `{ "key": "run42", "name": "orders", "increment": 1, "value": 1, "updatedTime": 1791667481 }`

`value` is the new total after the add. Safe to call from many parallel virtual users; each call is atomic. A counter is created on first `add`. One counter handles roughly 1,000 updates per second; for unique values at higher rates use `lists/codes`.

#### `lists/counters/get` — read a counter

| Param | Required | Meaning |
|---|---|---|
| `key` | * | Namespace |
| `name` | | Counter name. Default `default` |

```
GET {BASE_URL}/lists/counters/get?key=run42&name=orders
```

Response (200, counter exists): `{ "key": "run42", "name": "orders", "value": 4, "exists": true, "updatedTime": 1791667482 }`
Response (200, counter never used): `{ "key": "run42", "name": "orders", "value": 0, "exists": false, "updatedTime": null }`

Notes: a missing counter is a 200 with `value: 0` and `exists: false`, NOT a 404 (unlike `vars/get`).

#### `lists/cleanup/push` — register something to delete later

| Param | Required | Meaning |
|---|---|---|
| `key` | * | Namespace |
| `value` | * | The identifier of the thing to clean up (an order id, a username…). Must not be empty. Up to 1,024 characters |
| `note` | | Free text, e.g. what kind of thing it is or which virtual user made it |

```
GET {BASE_URL}/lists/cleanup/push?key=run42&value=ORD-10021&note=order
```

Response (200): `{ "key": "run42", "index": 1, "value": "ORD-10021", "note": "order", "savedTime": 1791667485, "registered": true }`

The same `value` can be registered more than once (each is its own entry). `note` is `null` when omitted.

#### `lists/cleanup/pop` — take the next pending cleanup item

| Param | Required | Meaning |
|---|---|---|
| `key` | * | Namespace |

```
GET {BASE_URL}/lists/cleanup/pop?key=run42
```

Response (200, item pending): `{ "key": "run42", "exhausted": false, "index": 1, "value": "ORD-10021", "note": "order", "savedTime": 1791667485, "removedTime": 1791667487 }`
Response (200, nothing pending): `{ "key": "run42", "exhausted": true, "index": null, "value": null, "message": "Nothing left to clean up for this key." }`

Items come out oldest first. Each pop marks the item removed (sets `removedTime`) and hands it out once, even to parallel callers. Delete the real thing in your system using `value`, then pop the next. Note it is marked removed when it is handed out, not when you confirm the delete.

#### `lists/cleanup/list` — see the cleanup register

| Param | Required | Meaning |
|---|---|---|
| `key` | * | Namespace |
| `status` | | `all` (default), `pending` or `removed`. Anything else is a 400 |

```
GET {BASE_URL}/lists/cleanup/list?key=run42&status=pending
```

Response (200):
```json
{
  "key": "run42",
  "saved": 4,
  "removed": 1,
  "pending": 3,
  "nextPop": 2,
  "filter": "pending",
  "returned": 3,
  "truncated": false,
  "records": [
    { "index": 2, "value": "ORD-2", "note": null, "savedTime": 1791667485, "removedTime": null },
    { "index": 3, "value": "ORD-1", "note": "vu2", "savedTime": 1791667485, "removedTime": null },
    { "index": 4, "value": "cust/42?x=1&y=2", "note": null, "savedTime": 1791667486, "removedTime": null }
  ]
}
```

`saved` = total ever registered, `removed` = popped so far, `pending` = still to pop. A pending record has `removedTime: null`.

#### `lists/import` (GET or POST) — bulk load records from CSV or JSON

**Import REPLACES everything in the key.** Whatever records the key held before are deleted and the file's records become the new queue (the response's `replaced` field tells you how many were replaced). To add records one at a time, use `lists/push` instead. If the import fails, the key is left exactly as it was.

| Param | Required | Meaning |
|---|---|---|
| `key` | * | Queue to load into |
| `format` | * | `csv` or `json` |
| `ref` | | An import reference (GET form). Either the `ref` from `lists/upload/url` after you have posted the file to S3, or the `ref` of a previous import to reload the same file. Do NOT send both a `ref` and a body |
| `wait` | | Seconds to wait for the import to finish, 0–25 (or `true`/`false`). Default 25. `wait=0` returns 202 immediately with `state: "queued"`; poll `lists/import/status` |
| `delimiter` | | CSV only. One of the WORDS `comma`, `semicolon`, `tab`, `pipe` — not the character itself. Leave it out to auto-detect |

POST form (file is the body; fine up to ~4 MB):
```
POST {BASE_URL}/lists/import?key=customers&format=csv
Content-Type: text/csv

email,name,tier
ann@example.com,Ann Lee,gold
bob@example.com,"Ng, Bob",silver
```

For JSON send `Content-Type: application/json`.

GET form (file already uploaded via `lists/upload/url`, or reloading an earlier import):
```
GET {BASE_URL}/lists/import?key=customers&format=csv&ref=20261010T212514Z-pnnwps
```

Response (200, finished):
```json
{
  "key": "customers",
  "ref": "20261010T212450Z-uc5agl",
  "format": "csv",
  "state": "done",
  "source": "body",
  "fileBytes": 138,
  "options": {},
  "queuedTime": 1791667490,
  "updatedTime": 1791667491,
  "startedTime": 1791667490,
  "phase": "done",
  "total": 3,
  "loaded": 3,
  "shards": 1,
  "finishedTime": 1791667491,
  "durationMs": 239,
  "firstIndex": 1,
  "lastIndex": 3,
  "skippedCount": 0,
  "skipped": [],
  "warnings": [],
  "encoding": "utf-8",
  "delimiter": ",",
  "columns": ["email", "name", "tier"],
  "blankRows": 0,
  "replaced": null,
  "sample": { "email": "ann@example.com", "name": "Ann Lee", "tier": "gold", "key": "customers", "index": 1, "createdTime": 1791667491 },
  "next": {
    "pop": "{BASE_URL}/lists/pop?key=customers",
    "random": "{BASE_URL}/lists/random?key=customers",
    "reset": "{BASE_URL}/lists/reset?key=customers",
    "list": "{BASE_URL}/lists/list?key=customers&limit=10",
    "reload": "{BASE_URL}/lists/import?key=customers&format=csv&ref=20261010T212450Z-uc5agl"
  }
}
```

Read these fields: `state` (`queued`, `running`, `done` or `failed`), `source` (`body`, `upload` or `reload`), `loaded` (records now in the queue), `warnings` (always read them — they explain anything the importer changed), `skipped` (bad lines, with line number and reason), `replaced` (`null` on an empty key, otherwise `{count, importRef}` of what was thrown away), `sample` (the first record, so you can see the field names) and `next` (ready-made URLs for the follow-up calls). JSON imports report `shape` instead of `delimiter`.

Response (202, `wait=0` or still running when `wait` ran out): `{ "key": "...", "ref": "...", "format": "csv", "state": "queued", "source": "body", "fileBytes": 10, "options": {}, "queuedTime": ..., "updatedTime": ... }` — poll `lists/import/status?key=&ref=`.

Response (422, nothing usable in the file): `state: "failed"` with `error` (e.g. `No records found. The key was left unchanged.` or `Invalid JSON at line 3, column 1: …`) and `message: "Nothing was changed: the key still holds whatever it held before this import."`

**CSV rules.** First row is the header; each column becomes a field. All values are strings (`"0800"` stays `"0800"`). Quoted fields, embedded commas, doubled quotes (`""`) and CRLF line endings are handled; UTF-8 and Windows-1252 (Excel's "CSV") are both read correctly. The delimiter is auto-detected (a warning says what was chosen). If a header is a reserved name (`key`, `index`, `createdTime`) it is renamed `key_2`, `index_2`, … with a warning. A file with a header and no rows is a 422. If only one column is found, a warning suggests passing `delimiter=`.

**JSON rules.** The file may be: an array of objects (each object = one record); an object with exactly one array property (that array is loaded, other properties ignored with a warning); JSON Lines (one object per line — an invalid line is skipped and listed in `skipped`, the rest load); a single object (loaded as ONE record, with a warning). Nested objects and arrays are kept as-is in the record. Booleans and numbers keep their JSON type. Integers too large for a JavaScript number are stored as exact strings, with a warning. An array of scalars (`[1, "two", null]`) is stored as records of the shape `{ "value": 1 }`. Invalid JSON that is not JSON Lines is a 422.

**Refs.** A `ref` looks like `20261010T212514Z-pnnwps`. It belongs to one key AND one format: using it with a different key or format is a 404. Uploaded files are kept for 90 days, so the `reload` URL in `next` re-imports the same file any time in that window. A malformed ref is a 400 with a `hint`.

#### `lists/import/status` — progress or result of an import

| Param | Required | Meaning |
|---|---|---|
| `key` | * | Queue |
| `ref` | | The import ref. If omitted, reports the most recent upload for the key and adds a `recent` array of up to 20 refs, newest first (refs carry a one-second timestamp, so uploads within the same second have no defined order) |

```
GET {BASE_URL}/lists/import/status?key=customers&ref=20261010T212514Z-pnnwps
```

Responses: the same body as `lists/import` with `state` one of `uploaded` (file is in S3 but `lists/import` has not been called yet — the body includes a `next` URL to call), `queued`, `running`, `done` or `failed`. `queued`/`running` answer 202, `done` and `uploaded` 200, `failed` 422. A key with no uploads at all, or an unknown ref, is a 404.

#### `lists/upload` — browser page for humans

| Param | Required | Meaning |
|---|---|---|
| `format` | | `csv` or `json`; preselects the page. Anything else is a 400 |

```
{BASE_URL}/lists/upload?format=csv
```

Returns HTML. Not for programs; programs use `lists/upload/url`.

#### `lists/upload/url` — presigned S3 POST for a large file (up to 50 MB)

| Param | Required | Meaning |
|---|---|---|
| `key` | * | Queue the file will be imported into |
| `format` | * | `csv` or `json` |
| `size` | | Expected size as a whole number of bytes (not `10MB`). Over 52,428,800 is a 400 |

```
GET {BASE_URL}/lists/upload/url?key=customers&format=csv&size=52428800
```

Response (200):
```json
{
  "key": "customers",
  "ref": "20261010T212514Z-pnnwps",
  "format": "csv",
  "method": "POST",
  "url": "https://testhelper-v1-imports-…amazonaws.com/",
  "fields": { "key": "imports/customers/20261010T212514Z-pnnwps.csv", "success_action_status": "201", "x-amz-algorithm": "…", "x-amz-credential": "…", "x-amz-date": "…", "x-amz-security-token": "…", "policy": "…", "x-amz-signature": "…" },
  "maxKb": 51200,
  "expiresInSeconds": 900,
  "expiresTime": 1791668414,
  "next": "{BASE_URL}/lists/import?key=customers&format=csv&ref=20261010T212514Z-pnnwps",
  "note": "POST multipart/form-data to url: every entry of fields first, the file LAST as the part named \"file\". S3 answers 201; then GET next."
}
```

How to use it, exactly:
1. Build a `multipart/form-data` POST to `url`.
2. Add every entry of `fields` as a form part, in any order, BEFORE the file. Copy the values verbatim.
3. Add the file as the LAST part, named `file`.
4. S3 answers `201` (XML body). Anything else means the form was wrong or the 15-minute (`expiresInSeconds`) window has passed — ask for a new URL.
5. `GET` the `next` URL. That runs the import and returns the normal `lists/import` response.

Until step 5, `lists/import/status?key=&ref=` reports `state: "uploaded"` with `message: "Uploaded but not imported yet."`.

---

### 3.2 `names` — regional personas

**Concept.** Returns a pair of realistic fake personas for a region: a female and a male name (first, middle, last and full name) sharing a surname — or the gendered form of it where the language has one, e.g. Polish `-ska`/`-ski` — in the region's name order (`familyNameFirst`, e.g. Japan), with ASCII-folded copies in `ascii` and `hasDiacritics`. Names only: no address, date of birth or other details. Not real people.

#### `names/get` — one persona

| Param | Required | Meaning |
|---|---|---|
| `region` | one of `region` / `notregion` | Region code to draw from (see `names/regions`), case-insensitive. `region=ANY` = no preference |
| `notregion` | | Any region EXCEPT these (one code or a comma-separated list) |
| `seed` | | Same seed → same persona every time |

```
GET {BASE_URL}/names/get?region=au
GET {BASE_URL}/names/get?notregion=us,gb&seed=12
```

Use `seed` when a test must be repeatable. Omit `seed` for a fresh persona each call. An unknown region code is a 404 whose `allowed` lists the valid ones; passing both `region` and `notregion` is a 400.

#### `names/regions` — list valid region codes

No parameters.

```
GET {BASE_URL}/names/regions
```

Call this first if you are not sure which region codes exist.

---

### 3.3 `lock` — short-lived mutual exclusion

**Concept.** Prevents parallel test threads from using the same shared thing at the same time. Acquire a named lock, do the work, release it. A lock lasts at most **60 seconds** (there is no renew), so a crashed test cannot hold one forever. Keep the work inside the lock shorter than that.

#### `lock/acquire`

| Param | Required | Meaning |
|---|---|---|
| `key` | * | Lock name |
| `wait` | | Seconds to keep trying, 0–20. `0` = try once and return |

```
GET {BASE_URL}/lock/acquire?key=sharedAccount1&wait=10
```

Response (200, got it):
```json
{ "locked": true, "key": "sharedAccount1", "ref": "…", "maxSeconds": 60 }
```

Response (200, someone else holds it and `wait` ran out):
```json
{ "locked": false, "key": "sharedAccount1", "ref": null, "freeInSeconds": 41 }
```

Notes: `locked: false` is NOT an error. Keep the `ref`; you need it to release.

#### `lock/release`

| Param | Required | Meaning |
|---|---|---|
| `ref` | * | The `ref` returned by `lock/acquire` |

```
GET {BASE_URL}/lock/release?ref=<ref from lock/acquire>
```

Response (200): `{ "released": true, "key": "sharedAccount1", "ref": "…", "heldSeconds": 3 }`. If the lock had already expired or been taken by someone else: `released: false` with a `reason`.

Always release in a `finally` block. Note you release by `ref`, not by `key`.

---

### 3.4 `webhook` — capture inbound webhooks

**Concept.** Give your application the `webhook/receive` URL as its callback / notification URL. Whatever it sends is stored under the `key`. Your test then reads the captured events either all at once with `webhook/list` (newest first, up to 500), or one at a time in the order they arrived with `webhook/pop`.

#### `webhook/receive` (ANY method) — the target your application calls

| Param | Required | Meaning |
|---|---|---|
| `key` | * | Namespace to store events under |
| `status` | | HTTP status to answer the caller with, 200–599. Default 200. Use 500 or 503 to test the caller's retry logic |

Configure in your application:
```
{BASE_URL}/webhook/receive?key=order-events
{BASE_URL}/webhook/receive?key=order-events&status=503
```

Stores the method, headers, query string and body exactly as received.

#### `webhook/list` — read captured events

| Param | Required | Meaning |
|---|---|---|
| `key` | * | Namespace |
| `since` | | Only events received at or after this time: epoch seconds, or epoch **milliseconds** for sub-second precision (any value over 100,000,000,000 is read as milliseconds). With seconds, earlier events in the same second are included; use milliseconds to exclude them |
| `wait` | | Seconds to wait for at least one new event, 0–20 |
| `limit` | | Maximum events to return, 1–500. Default 50. Larger values are treated as 500 |

```
GET {BASE_URL}/webhook/list?key=order-events&since=1760054400&wait=20
```

Returns `events`, newest first; each includes `seq`, `receivedTime`, `receivedTimeMs`, `method`, `headers`, `query` (every parameter except `key` and `status`), `body` (exactly as sent; JSON bodies also parsed into `json`; non-UTF-8 bodies come back as `bodyBase64`) and `sourceIp`. `count`, plus `more: true` when `limit` cut the list short.

`list` always returns the **newest** matching events. With `more: true`, the events it left out are the *older* ones — `since=1&limit=500` on a key holding 2,000 events gives the latest 500, not the first 500. To work through every event in the order it arrived, use `webhook/pop`.

#### `webhook/pop` — take the next event, oldest first

| Param | Required | Meaning |
|---|---|---|
| `key` | * | Namespace |
| `wait` | | Seconds to wait for an event, 0–20. Default 0 |
| `settle` | | Seconds (0–10) an event must have been stored before `pop` hands it out. Default 2. See the note below |

```
GET {BASE_URL}/webhook/pop?key=order-events&wait=20
```

Response (200, event available) — the event's own fields, exactly as `webhook/list` returns them, plus `exhausted`, `remaining`, `remainingCapped`, `waitedMs` and `ageSeconds`:
```json
{
  "key": "order-events",
  "exhausted": false,
  "remaining": 2,
  "remainingCapped": false,
  "waitedMs": 0,
  "ageSeconds": 41,
  "seq": "001796311226951-5284212",
  "receivedTime": 1796311226,
  "receivedTimeMs": 1796311226951,
  "method": "POST",
  "query": {},
  "headers": { "content-type": "application/json" },
  "sourceIp": "203.0.113.10",
  "contentType": "application/json",
  "bytes": 28,
  "body": "{\"event\":\"order.paid\",\"n\":1}",
  "json": { "event": "order.paid", "n": 1 }
}
```

Response (200, nothing to hand out — this is NOT an error):
```json
{
  "key": "order-events",
  "exhausted": true,
  "body": null,
  "remaining": 0,
  "waitedMs": 20004,
  "comment": "no more events"
}
```

Notes: each event is handed out **once per key**, in the order received (by `seq`), however many scripts call `pop` at the same time. The events are not deleted — `webhook/list` still shows them and `webhook/reset` rewinds. Loop until `exhausted` is true to step through every event. `remaining` is how many more pops will succeed now, counted up to 100 (`remainingCapped: true` means more than 100).

An event is only handed out once it is `settle` seconds old. A captured request's place in the order is fixed when it arrives, a moment before it is stored; under concurrent load, a request still being stored could otherwise be overtaken by a later one and skipped. A younger event gives `exhausted: true` with `pending: true` — it has **not** been consumed; call again with `wait`. With `wait`, the delay is at most `settle` seconds. Use `settle=0` only when one sender sends one request at a time.

#### `webhook/reset` — rewind `pop`, keep the events

| Param | Required | Meaning |
|---|---|---|
| `key` | * | Namespace |
| `since` | | Start at the first event received at or after this time (epoch seconds or milliseconds). Omit to start at the oldest event |

```
GET {BASE_URL}/webhook/reset?key=order-events
GET {BASE_URL}/webhook/reset?key=order-events&since=1760054400
```

Returns `reset: true` and `remaining` (events `pop` will hand out from the new position, up to 100). `since` lets one run step through only its own events in a key shared with earlier runs, without clearing them. It works before any event has arrived.

#### `webhook/clear` — delete captured events

| Param | Required | Meaning |
|---|---|---|
| `key` | * | Namespace |

```
GET {BASE_URL}/webhook/clear?key=order-events
```

Deletes every event for the key and the `pop` pointer.

---

### 3.5 `totp` — RFC 6238 one-time codes

**Concept.** Generates the same 6-digit (by default) code an authenticator app would show. Either store the secret once with `totp/set` and ask for codes by `key` + `user`, or pass the `secret` directly each time (stateless).

#### `totp/set` — store a secret

| Param | Required | Meaning |
|---|---|---|
| `key` | * | Namespace (e.g. the application name) |
| `user` | * | The user the secret belongs to |
| `secret` | * | The base32 secret from the enrolment screen / QR code |
| `digits` | | Code length. Default 6 |
| `period` | | Seconds per code, 10–300. Default 30 |
| `algorithm` | | `sha1` (default), `sha256`, `sha512` |

```
GET {BASE_URL}/totp/set?key=myapp&user=ann&secret=JBSWY3DPEHPK3PXP
```

#### `totp/get` — current code

| Param | Required | Meaning |
|---|---|---|
| `key` + `user` | one form | Use a stored secret |
| `secret` | other form | Stateless: compute from this secret directly |
| `digits`, `period`, `algorithm` | | Only with `secret`; stored form uses the values from `totp/set` |
| `time` | | Codes for this moment (UTC epoch seconds) instead of now — both forms. `nextCode`, `previousCode` and `secondsRemaining` are relative to it and `atTime` echoes it. To replay the code a failed run was given, or to check against the RFC 6238 vectors: `secret=GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ&digits=8&time=59` → `94287082` |

Stored:
```
GET {BASE_URL}/totp/get?key=myapp&user=ann
```

Stateless:
```
GET {BASE_URL}/totp/get?secret=JBSWY3DPEHPK3PXP
```

Response (200):
```json
{
  "key": "myapp",
  "user": "ann",
  "code": "378339",
  "nextCode": "985104",
  "previousCode": "632053",
  "secondsRemaining": 16.06,
  "period": 30,
  "digits": 6,
  "algorithm": "sha1"
}
```

Use `code`. If `secondsRemaining` is below about 5, either wait and call again, or submit `nextCode` instead — most servers accept the adjacent period. `previousCode` is there for the same reason in the other direction. 404 if `key`/`user` is unknown.

Note: `user` is often an email address. If it contains `+`, send it as `%2B`: `user=alice.gallo%2Bqa%40{MAIL_DOMAIN}`.

---

### 3.6 `qr` — QR codes

#### `qr/get`

| Param | Required | Meaning |
|---|---|---|
| `text` / `text64` | * | The payload to encode (one or the other, not both) |
| `format` | | `json` (default: the image as base64 PNG in `png`, a ready `dataUri`, plus size details), `svg` (image), `html` (a page showing it) |
| `ecc` | | Error correction level: `L`, `M` (default), `Q`, `H` |
| `scale` | | Pixels per module, 1–40. Default 8 |
| `border` | | Quiet-zone modules. Default 4 |
| `version` | | Minimum QR version 1–40 (size); omit to auto-size |

```
GET {BASE_URL}/qr/get?text=https%3A%2F%2Fexample.com%2Fjoin%3Fcode%3D1234&format=svg
GET {BASE_URL}/qr/get?text64=aHR0cHM6Ly9leGFtcGxlLmNvbS9qb2luP2NvZGU9MTIzNA
```

Use `text64` whenever the payload has `?`, `&`, `+` or `#` — which URLs usually do. `format=svg` returns `image/svg+xml`. To show the JSON form in a page, put `dataUri` in an `<img src>`.

---

### 3.7 `perf` — performance results and statistics

**Concept.** Push individual timings with `perf/add`; read back statistics (`perf/stats`), a time series (`perf/series`), or a pass/fail check (`perf/assert`). The `key` is the transaction or test name.

#### `perf/add` — record one result

| Param | Required | Meaning |
|---|---|---|
| `key` | * | Transaction name, e.g. `login` |
| `value` | * | The measurement, normally milliseconds. Several values may be sent comma-separated (`value=412,398,455`) |
| `ok` | | Boolean; `false` marks the sample(s) as failures. Default `true` |
| `time` | | Epoch seconds when it happened. Default now |
| `raw` | | Boolean; `true` also keeps each individual point (for 7 days) so `perf/export` can return it. Statistics never need it |

```
GET {BASE_URL}/perf/add?key=login&value=412&ok=true
GET {BASE_URL}/perf/add?key=login&value=5021&ok=false&raw=true
```

#### `perf/stats` — summary statistics

| Param | Required | Meaning |
|---|---|---|
| `key` | * | Transaction name |
| `p` | | Percentiles to include, comma-separated, e.g. `90,95,99` (decimals allowed: `99.5`) |
| `since` / `until` | | Epoch-seconds window |

```
GET {BASE_URL}/perf/stats?key=login&p=90,95,99
```

Returns count, errors and error rate, min, max, mean, standard deviation, throughput, and the requested percentiles (named `p90`, `p95`, `p99_5`…).

#### `perf/series` — statistics per time bucket

| Param | Required | Meaning |
|---|---|---|
| `key` | * | Transaction name |
| `interval` | | Bucket width in seconds (e.g. `60`) |
| `p` | | Percentiles per bucket |
| `since` / `until` | | Window |

```
GET {BASE_URL}/perf/series?key=login&interval=60&p=95
```

#### `perf/assert` — pass/fail check for pipelines

| Param | Required | Meaning |
|---|---|---|
| `key` | * | Transaction name |
| `<stat><op>=<n>` | * (one or more) | A check: a statistic name immediately followed by an operator, equals a number. Statistics: `count`, `errors`, `errorrate` (a fraction: `0.01` = 1%), `mean`, `min`, `max`, `stddev`, `sum`, `throughput`, `p<nn>` (e.g. `p95`, `p99_5`). Operators: `lt`, `le`, `gt`, `ge`, `eq` |
| `strict` | | Boolean; `true` = answer HTTP 412 (instead of 200) when any check fails, so a pipeline step fails on the status code alone |
| `since` / `until` | | Window |

```
GET {BASE_URL}/perf/assert?key=login&p95lt=800&meanlt=500&errorratelt=0.01
GET {BASE_URL}/perf/assert?key=login&p95lt=800&strict=true
```

Response: `pass` (true only if every check passed), `failed` (how many did not) and `checks` (each with its actual value, operator, threshold and `pass`). A key with no data always fails. Without `strict` the HTTP status is 200 either way, so load tools do not count it as a transport failure — read `pass`. Note the operators are `le`/`ge`, not `lte`/`gte`, and the average is `mean`, not `avg`; an unknown check name is a 400 whose `hint` lists the valid ones.

#### `perf/keys` — list transaction names

| Param | Required | Meaning |
|---|---|---|
| `prefix` | | Only keys starting with this |

```
GET {BASE_URL}/perf/keys?prefix=checkout
```

Returns `count`, `prefix` and `keys` `[{key, firstTime, lastTime}]`. `firstTime`/`lastTime` are the earliest and latest point times (a back-dated `time=` counts); without `time=`, `lastTime` here can lag by up to a minute — `perf/stats` is always exact.

#### `perf/clear` — delete all results for a key

| Param | Required | Meaning |
|---|---|---|
| `key` | * | Transaction name |

```
GET {BASE_URL}/perf/clear?key=login
```

#### `perf/export` — download raw samples

| Param | Required | Meaning |
|---|---|---|
| `key` | * | Transaction name |
| `format` | | `csv` or `json` |
| `limit` | | Maximum samples |
| `since` / `until` | | Window |

```
GET {BASE_URL}/perf/export?key=login&format=csv
```

Only points recorded with `raw=true` are exported (they are kept 7 days); without them the export is empty and says so. `format=csv` returns `text/csv`.

---

### 3.8 `recon` — reconcile what a test submitted with what was processed

**Concept.** Two sides. `recon/expect` records that the test **submitted** a record — an email address, an order, case or ticket number. `recon/confirm` records that a record was **seen processed** — in a webhook, a database row, an API lookup. Records are matched **by count** on a **match key**: a key expected 3 times needs 3 confirmations. Nothing is ever deduplicated — a value sent twice is two records. `recon/get` gives the counts; `recon/list` gives the groups behind them. The `key` parameter is the reconciliation set: use one per run.

The match key is the value itself — or, with **`suffix=N`** on the key's first write, its **last N characters**. That lets the expected side send full values (`209829094`) and the confirmed side masked ones (`xxxxx9094`, or just `9094`). The full values are kept and reported as `candidates`.

Every match key is a **group**, in one of five states:

| Group state | Meaning |
|---|---|
| `matched` | expected 1, confirmed 1, and the fields given on both sides agree |
| `mismatched` | expected 1, confirmed 1, but a field given on both sides differs |
| `reconciledByCount` | expected = confirmed, more than 1: they balance, but which confirmation belongs to which record cannot be told |
| `short` | confirmed < expected: `shortBy` records are missing — when there are several `candidates`, any of them |
| `over` | confirmed > expected: `overBy` records were not expected (or were sent twice) |

* **The simplest case needs only the value.** Expect each value, confirm each value, read the counts.
* **Several records may share a key.** Then the result rests on counting, not pairing: `ambiguousGroups` in `recon/get` says how many groups that is. A `short` group with three `candidates` and `shortBy: 1` means one of those three was not processed — the service cannot say which.
* **To check related values, add fields** to either call: any parameter other than `key`, `value`, `value64`, `ignorecase`, `suffix`, `info` and `perfkey` is a field (`&amount=120.00&state=lodged`). Fields are compared **only when the key is unique on both sides** (1 vs 1), because only then is the pairing certain. Fields given on one side only are ignored unless `recon/get` or `recon/list` name them in `fields=`. Numbers compare as numbers (`120.00` = `120`); everything else as exact text. Field names are lower-cased; an empty value means "not given". `expectedFields` / `confirmedFields` are the first record's on each side.
* **To keep something without checking it** — a correlation id, a host, a trace id — send it as a parameter and name it in **`info=`**: `&correlationid=7f3c9a&info=correlationid`. It is saved with the record, shown in `recon/list` and `recon/get`, and returned when the other side matches, but never compared, so each side can send its own. **Without `info=`, a value that differs on the two sides makes the group `mismatched`.** Several names: `info=correlationid,host`.
* **Matching is exact and case-sensitive** by default; spaces at either end are trimmed. For email addresses send `ignorecase=true`. **The first write to a key fixes `ignorecase` and `suffix`** for its life (asking for another value later is a 400).
* **Order does not matter.** A confirmation that arrives first makes its group `over` until the expectation arrives.
* Values containing `+`, `&`, `%` or `#` (e.g. `jane+test@…`): send `value64`, or URL-encode (`+` as `%2B`).
* A key's data is deleted **30 days after its first write** (`expiresTime` in `recon/get`).
* Every add is atomic: concurrent writers from many load generators never lose or double-count a record.

**Large runs: more than 250,000 records.** `recon/list?slower=` and `fields=` read every record (distinct value) under the key, up to **250,000**, and take longer the more there are (`slower=` can take 10 to 20 seconds at the limit; `fields=` takes about twice as long and may time out above about 150,000). If you expect more than 250,000 records under a key, **do not rely on `slower=`: write code in the test script that stores very slow records as they are confirmed.** `recon/confirm` (GET) returns `latencyMs`, so this costs one comparison per record and one extra call per slow one:

```
r = GET {BASE_URL}/recon/confirm?key=run42-orders&value=<value>&perfkey=run42-orders.lag
if r.latencyMs is present and r.latencyMs > 60000:
    GET {BASE_URL}/lists/push?key=run42-orders-slow&value=<value>&latencyms=<r.latencyMs>

After the run:
    GET {BASE_URL}/lists/list?key=run42-orders-slow
```

* A POST to `recon/confirm` returns counts only, not each record's `latencyMs`: confirm with GET, or have the script time each record itself.
* Choose a limit few records pass. Storing most of them only moves the problem.
* These do **not** read the whole key and work at any size: `recon/expect`, `recon/confirm`, `recon/get` without `fields=`, `recon/list` without `slower=` or `fields=` (`status=short` for what never arrived), and `perf/stats` on the `perfkey` for percentiles.
* Or use one key per part of the run (`run42-orders-h1`, `run42-orders-h2`), each under 250,000. Expect and confirm a record under the same key.

**Choose a value that survives the pipeline.** Reconciliation only works on something both sides can see. If the system under test issues its own ids, put a token you control into a field it carries through (an email subject, a reference) — a `rand10` from `lists/codes` — and reconcile on that. If it only shows part of the value (a masked number), use `suffix=`.

#### `recon/expect` (GET or POST) — record submitted records

| Param | Required | Meaning |
|---|---|---|
| `key` | * | The reconciliation set, e.g. `run42-orders` |
| `value` / `value64` | * (GET) | One record's value. Up to 1000 bytes |
| `suffix` | | Match on the last N characters (0–64). Only the first write to a key decides it. Default `0` (whole value) |
| `ignorecase` | | Boolean. Match case-insensitively. Only the first write to a key decides it. Default `false` |
| `info` | | Comma-separated names of other parameters (or body columns) that are kept and shown but never compared, e.g. `info=correlationid` |
| `perfkey` | | A `perf` key: each record this call pairs records its processing lag (ms) there |
| any other name | | A field of this record, e.g. `amount=120.00` (compared, unless named in `info`) |

```
GET {BASE_URL}/recon/expect?key=run42-signups&value=jane.doe@example.com&ignorecase=true
GET {BASE_URL}/recon/expect?key=run42-orders&value=209829094&suffix=4
GET {BASE_URL}/recon/expect?key=run42-orders&value=ORD-1001&amount=120.00&state=lodged
GET {BASE_URL}/recon/expect?key=run42-orders&value=ORD-1002&amount=75.00&correlationid=7f3c9a&info=correlationid
```

Response (200) — the second call:
```json
{ "key": "run42-orders", "ignorecase": false, "suffix": 4, "value": "209829094", "match": "9094", "status": "short", "previousStatus": null, "expected": 1, "confirmed": 0 }
```

`expected` and `confirmed` are the group's counts after this record.

**Many records at once: POST them as the body** (up to 5,000 per call; every value is a record, repeats included), in one of three formats, detected automatically (or say `format=json|csv|text`):

```
POST {BASE_URL}/recon/expect?key=run42-orders&suffix=4
Content-Type: text/plain

209829094
209889890
```

* **text** — one value per line; blank lines and lines starting with `#` are skipped.
* **CSV** — a header row with a column named `value`; the other columns are fields. Chosen when the `Content-Type` says csv or the first line contains `,` `;` tab or `|`.
* **JSON** — `["a@x.com", "b@x.com"]`, or objects `[{"value": "ORD-1001", "amount": "120.00"}]` (other members are fields), or `{"values": [...]}`.

With a body, `suffix`, `ignorecase` and `info` stay in the query string; fields go in the body (`info=cid` names the body's `cid` column). Response: `received`, `recorded`, `skipped` (with `warnings` naming each unusable item — the rest are still recorded), `groups` (distinct match keys in this call) and `paired` (records this call paired with the other side).

#### `recon/confirm` (GET or POST) — record processed records

Exactly the parameters, body formats and response of `recon/expect`, for the other side. There is no need to repeat `suffix`: the key already has it.

```
GET {BASE_URL}/recon/confirm?key=run42-orders&value=xxxxx9094
GET {BASE_URL}/recon/confirm?key=run42-orders&value=ORD-1001&amount=125.00&perfkey=run42-orders.lag
```

Response (200) — the second call:
```json
{ "key": "run42-orders", "ignorecase": false, "suffix": 0, "value": "ORD-1001", "match": "ORD-1001", "status": "mismatched", "previousStatus": "short", "expected": 1, "confirmed": 1, "latencyMs": 41875,
  "differences": [ { "field": "amount", "expected": "120.00", "confirmed": "125.00" } ],
  "expectedFields": { "amount": "120.00", "state": "lodged" }, "confirmedFields": { "amount": "125.00" } }
```

The response carries what **both** sides were given, so a confirmation returns the expectation's `expectedInfo` (its correlation id) at the moment they match. When a side has several records under the key, `expectedRecords` / `confirmedRecords` list its first 20 one by one: `{value, timestampMs, fields, info}`. (GET only: a POST returns counts.)

`latencyMs` appears when this record paired an expectation with a confirmation: ms since the key's first expectation (exact when the key is unique; for a shared key, measured from its first record). With `perfkey`, the same lag goes into `perf` (0 when the confirmation came first), so `perf/stats?key=run42-orders.lag` gives its percentiles and `perf/assert?key=run42-orders.lag&p95lt=60000` gates on it.

#### `recon/get` — the counts (or one key)

| Param | Required | Meaning |
|---|---|---|
| `key` | * | The reconciliation set |
| `value` / `value64` | | Report the group this value falls under instead of the counts |
| `wait` | | 0–20 s: hold the request until nothing is `outstanding` (with `value`: until that group is no longer `short`). Out of time is still a 200 |
| `strict` | | Boolean; `true` = HTTP **412** (same body) unless `reconciled` is `true` |
| `grace` | | Seconds. Unexpected records in groups that went `over` within this window are counted in `withinGrace` and do not stop `reconciled` |
| `sla` | | Seconds. Adds `overdue`: outstanding records in groups first expected longer ago than this |
| `fields` | | Comma-separated fields that must be present on both sides and agree in 1-vs-1 groups. Judges every group again (`source: "scan"`, up to 250,000 groups, but it may time out above about 150,000) and adds latency percentiles |

```
GET {BASE_URL}/recon/get?key=run42-orders
GET {BASE_URL}/recon/get?key=run42-orders&wait=20&strict=true
GET {BASE_URL}/recon/get?key=run42-orders&fields=amount,state
GET {BASE_URL}/recon/get?key=run42-orders&value=xxxxx7377
```

Response (200):
```json
{ "key": "run42-orders", "source": "counters",
  "expected": 1000, "confirmed": 922, "matched": 922, "outstanding": 78, "unexpected": 0, "mismatched": 0,
  "ambiguousGroups": 41,
  "groups": { "matched": 845, "mismatched": 0, "reconciledByCount": 34, "short": 78, "over": 0 },
  "latencyMs": { "count": 922, "mean": 38211.4, "min": 9120, "max": 118042 },
  "reconciled": false, "ignorecase": false, "suffix": 4, "expiresTime": 1798272000, "waitedMs": 20012 }
```

* The counts are in **records**: `expected` and `confirmed` are records on each side; `matched` = records paired (the sum over keys of the smaller count); **`outstanding`** = records expected and not confirmed (the total `shortBy`); **`unexpected`** = records confirmed and not expected (the total `overBy`); `mismatched` = records in mismatched groups. So `matched + outstanding = expected` and `matched + unexpected = confirmed`.
* `groups` counts match keys in each state. `ambiguousGroups` counts keys where more than one record shares the key on either side — the part of the result that rests on counting rather than exact pairing.
* **`reconciled`** is `true` only when something was expected, nothing is `outstanding` or `mismatched`, and nothing is `unexpected` (beyond `grace`). A key nothing was written to has `expected: 0` and is never reconciled, so an empty run cannot pass a gate.
* Without `fields`, the counts come from running counters — one read, however many records the key holds.
* With `value`: `{key, value, match, exists, status, group, reconciled, waitedMs}` — `group` as in `recon/list`; `reconciled` is `true` for `matched` and `reconciledByCount`. A key never seen is a 404, or `exists: false` (200) when `wait` was given.

#### `recon/list` — the groups behind a count

| Param | Required | Meaning |
|---|---|---|
| `key` | * | The reconciliation set |
| `status` | | `matched`, `mismatched`, `reconciledByCount`, `short`, `over`, **`unreconciled`** (`short` + `over` + `mismatched`: the values still to reconcile), or `all` (default) |
| `slower` | | Milliseconds. Only groups that took **more** than this to be confirmed (`maxLatencyMs`), slowest first. Works with `status`, `format` and paging |
| `start` / `limit` | | Paging: `start` 1-based (default 1), `limit` 1–1000 (default 100); `start + limit` may reach 10,000 |
| `format` | | `json` (default) or `csv` |
| `fields` | | As in `recon/get`: judge every group against these fields |

```
GET {BASE_URL}/recon/list?key=run42-orders&status=unreconciled&limit=1000
GET {BASE_URL}/recon/list?key=run42-orders&status=short&format=csv&limit=1000
GET {BASE_URL}/recon/list?key=run42-orders&slower=5000
```

Response (200):
```json
{ "key": "run42-orders", "status": "unreconciled", "total": 78, "start": 1, "returned": 78,
  "groups": [ { "value": "7377", "status": "short", "expected": 3, "confirmed": 2, "shortBy": 1,
                "candidates": ["209857377", "209887377", "209937377"], "confirmedValues": ["xxxxx7377"],
                "expectedTime": 1795680000, "confirmedTime": 1795680042, "latencyMs": 41875, "maxLatencyMs": 58210 }, … ] }
```

* `value` is the match key. `candidates` are the values the expected side gave under it (up to 100); `confirmedValues` the values the confirmed side gave, when they are not all among the candidates.
* `expectedFields` / `confirmedFields` hold the first record's fields on each side, `expectedInfo` / `confirmedInfo` its `info` values; `differences` appears on a `mismatched` group. A side with several records also has `expectedRecords` / `confirmedRecords`: its first 20, each `{value, timestampMs, fields, info}`.
* `latencyMs` is the first confirmation minus the first expectation. `maxLatencyMs` is the slowest pairing, measured from the first expectation: the same number unless several records share the key.
* **`slower=5000`** lists only groups with `maxLatencyMs` above 5000, slowest first, and echoes `slowerMs`. A record that was never confirmed has no latency, so it is **not** listed: use `status=short`, or `sla=` on `recon/get`. Latency runs to the `recon/confirm` call, so confirming in batches or by polling adds that delay. It reads every group, up to 250,000 (`truncated: true` beyond that: some slow ones may then be missing), so it slows down as the key grows. Expecting more than 250,000? Store slow records from the test script instead: *Large runs*, above.
* Without `slower`, groups come oldest-in-their-state first (for `short`, the one `recon/cyclepop` handed out least recently first). `total` is the number of groups with that status.
* The CSV has the columns `value,status,expected,confirmed,shortBy,overBy,candidates,confirmedValues,expectedTime,confirmedTime,latencyMs,differences,maxLatencyMs` (candidates separated by spaces), then `expected.<field>` and `confirmed.<field>` (the first record's), then `expectedInfo.<name>` and `confirmedInfo.<name>` (every kept record's, separated by spaces) for the names on the page.

#### `recon/cyclepop` — the next short key to check

| Param | Required | Meaning |
|---|---|---|
| `key` | * | The reconciliation set |

```
GET {BASE_URL}/recon/cyclepop?key=run42-orders
```

Response (200):
```json
{ "key": "run42-orders", "exhausted": false, "value": "0661", "checks": 2,
  "group": { "value": "0661", "status": "short", "expected": 1, "confirmed": 0, "shortBy": 1, "candidates": ["209850661"], "expectedTime": 1795680000, "checks": 2 } }
```

Returns the `short` group handed out **least recently** and moves it to the back, so several checker scripts each get a different one and every short key comes round in turn. It is **not consuming**: the group stays short until enough confirmations arrive. `exhausted: true` (200) when no group is short. `checks` = how many times it has been handed out. Use it when nothing tells you that a submission was processed, so a script has to go and look (recipe 4.11).

#### `recon/clear` — delete everything under a key

| Param | Required | Meaning |
|---|---|---|
| `key` | * | The reconciliation set |

```
GET {BASE_URL}/recon/clear?key=run42-orders
```

Response: `{ "key": …, "deleted": 973, "cleared": true, "more": false, "comment": "cleared" }`. Deletes the groups, the counts and the key's `ignorecase` and `suffix` settings. Up to 10,000 items per call: **call again while `more` is `true`** (until then the counts are not meaningful). A new key from `lists/codes` is usually simpler than clearing an old one. A key written by the first version of `recon` (which counted each value once) is refused with a 400 until it is cleared.

---

### 3.9 `health` — which build is deployed, and an end-to-end self-test

**Concept.** Every function of a deployment carries the same build: `version` (the API contract, semver), `build` (stamped at deploy time — the UTC deploy time as `yyyymmdd.hhmm`, or `dev` if unstamped), `commit` and `deployedTime`. Every response returns `build` as the `X-Build` header. `health/check` goes further: it sends a real request with a known answer to every service through this same public API and reports each one.

#### `health/get` — the build (no probes)

```
GET {BASE_URL}/health/get
```

Response (200):
```json
{
  "version": "1.5.0", "build": "20261120.0412", "commit": "a3f9c2e", "deployedTime": 1795672320,
  "region": "us-west-1", "baseUrl": "{BASE_URL}", "mailDomain": "{MAIL_DOMAIN}",
  "services": ["lists", "names", "lock", "webhook", "totp", "passkey", "qr", "perf", "recon", "health"],
  "checkUrl": "{BASE_URL}/health/check",
  "lastCheck": { "status": "ok", "summary": "9 of 9 probes passed", "build": "20261120.0412", "checkedTime": 1795680001, "ageSeconds": 42 }
}
```

Calls nothing and changes nothing — call it as often as you like. `lastCheck` is `null` until a check has run. A trailing `+` on `commit` means it was deployed with uncommitted changes.

Both health actions also return `traceId`, `traceSampled`, `traceUrl`, `traceDataUrl` and `traceConsoleUrl`. The standalone edition has no tracing, so the URLs are always `null`, with `traceComment` saying why.

#### `health/check` — run the self-test

| Param | Required | Meaning |
|---|---|---|
| `fresh` | | `true` = run a new check instead of serving one up to 60 s old. Refused (the cached result comes back, with `comment`) while the last check is under 30 s old |
| `strict` | | `true` = answer **503** unless `status` is `ok` — for an uptime monitor or a pipeline gate that only reads the status code |

```
GET {BASE_URL}/health/check
GET {BASE_URL}/health/check?fresh=true&strict=true
```

Response (200):
```json
{
  "status": "ok",
  "version": "1.5.0", "build": "20261120.0412", "commit": "a3f9c2e", "deployedTime": 1795672320,
  "region": "us-west-1", "checkedTime": 1795680001, "ageSeconds": 12, "cached": true, "elapsedMs": 6140,
  "summary": "9 of 9 probes passed",
  "services": {
    "lists": { "status": "ok", "checked": "push, pop, exhausted pop, clear, vars, counters", "elapsedMs": 812, "requests": 11, "build": "20261120.0412" },
    "passkey": { "status": "ok", "checked": "register, sign, signature verified (ES256), counter, clear", "elapsedMs": 40, "requests": 4, "build": "20261120.0412" }
  },
  "functionsChecked": 0,
  "buildMismatch": []
}
```

What each probe does: `lists` push/pop/exhausted pop/vars/counters; `lock` acquire, contention, release; `names` a seeded persona against its known answer; `qr` a fixed SVG against its known hash; `totp` the RFC 6238 test vectors; `webhook` receive (POST) and list; `passkey` a registration and a sign-in whose signature is verified; `perf` the stats of 1..10; `recon` two expectations and two confirmations (one differing only in case, on a case-sensitive key) counted by `recon/get`. The probes run in parallel within 20 s, in a private namespace, and clean up after themselves.

Read `status`: `ok` (every probe passed and every function is on this build), `degraded` (a probe failed or timed out, or `buildMismatch` is not empty), `down` (`lists`, `lock` and `webhook` — the DynamoDB core — all failed, or nothing passed). A failed probe has `error`, often `hint` and `detail` (`expected` / `received`). `buildMismatch` lists functions or services on another build — normal for a minute during a deploy; otherwise a partial or rolled-back update.

Notes: the result is cached for 60 s (`cached`, `ageSeconds`), so calling it often is cheap and does not multiply the work. Without `strict` the answer is always 200 — branch on `status`, not the code.

---

### 3.10 `passkey` — sign up and sign in with passkeys (WebAuthn) from a script

**Concept.** In a passkey login the browser asks an **authenticator** (the phone, laptop or security key that holds the passkey) to sign a challenge from the application. A browser test can use the browser's own virtual authenticator. A script that only speaks HTTP (LoadRunner, k6, JMeter, Postman, curl, code you are writing) has no authenticator, so it cannot get past a passkey login. **This service is that authenticator.** Your script still plays the browser:

1. Ask the application to begin (its "registration options" or "authentication options" endpoint). It answers with JSON options containing a `challenge`.
2. Pass those options to `passkey/register` (sign-up) or `passkey/sign` (sign-in).
3. Post the `credential` that comes back to the application's "finish" endpoint, unchanged.

Passkeys are kept under your `key` (each with its private key) until 30 days after their last use, so a passkey registered in one run can sign in in later runs.

**Only the deployment's own test sites.** This deployment acts as an authenticator only for the relying-party ids (domains) listed in `rpIds` at `GET {BASE_URL}/passkey`, their subdomains, and `localhost`. Anything else is **403** with the `allowed` list. The domain is inside every signature, so nothing this service produces works on any other site. To test another domain, deploy your own copy of the API.

**Getting the options here.** Server libraries hand out the options in the standard WebAuthn JSON form (SimpleWebAuthn, py_webauthn, java-webauthn-server, .NET Fido2, webauthn4j…): binary values such as `challenge`, `user.id` and credential ids are base64url strings. Pass that object as it is — bare, or wrapped as `{"publicKey": {…}}`. **POST it as the request body** (easiest), or base64 it into `options64=` for a GET. If the application wraps the options in something else (for example `{"options": {…}, "session": "…"}`), pass only the options object and keep the rest for the finish call. Without options, `rpid`, `challenge` and (for registration) `user` are enough.

**Synced or device-bound.** By default a passkey behaves like a synced one (iCloud Keychain, Google Password Manager): flagged as backed up, and its signature counter is always 0. `synced=false` makes it device-bound (a security key, Windows Hello): no backup flags, and the counter goes up by one at every sign-in — needed to test clone detection.

#### `passkey/register` (GET or POST) — create a passkey

| Param | Required | Meaning |
|---|---|---|
| `key` | * | Namespace that holds the passkeys. Use a random one (`lists/codes`): anyone who knows it can sign in with them |
| POST body or `options64` | | The creation options the application returned (see above) |
| `rpid` | | Relying-party id. Default: `rp.id` from the options, else the host of `origin` |
| `origin` | | The page's origin, as the browser would report it: `scheme://host[:port]`. Default `https://<rpid>` (`http://localhost` for localhost). **Set it when the application's pages are on a subdomain**, e.g. `https://medicalcentre.testthis.now` |
| `challenge` | | Base64url. Default: from the options |
| `user` | | Name to file the passkey under. Default `user.name` from the options |
| `userid` | | The user handle, base64url. Default `user.id` from the options, else random |
| `alg` | | `es256` (default), `eddsa` or `rs256`. Default: the first one the options' `pubKeyCredParams` offers. `rs256` takes about a second |
| `uv` | | User verified (biometric/PIN). Default `true` |
| `synced` | | Default `true` (see above) |
| `discoverable` | | Usable for sign-in without a user name. Default `true` |
| `corrupt` | | Negative test, see below: `challenge`, `rpid`, `type`, `flags`. A corrupted credential is not kept |
| `format` | | `json` (default) or `credential`: the response body is **only** the credential, ready to post |

POST (what a script normally does):
```
POST {BASE_URL}/passkey/register?key=run-7Q2K9ZX4M1&origin=https://medicalcentre.testthis.now
Content-Type: application/json

{"challenge":"kQ3n0x5gZbKkF0mSx2a4Rw","rp":{"id":"testthis.now","name":"MedicalCentre"},
 "user":{"id":"dWlkLWFubg","name":"ann@example.com","displayName":"Ann"},
 "pubKeyCredParams":[{"type":"public-key","alg":-7},{"type":"public-key","alg":-257}],
 "authenticatorSelection":{"residentKey":"required","userVerification":"required"}}
```

GET without options:
```
GET {BASE_URL}/passkey/register?key=run-7Q2K9ZX4M1&user=ann@example.com&rpid=testthis.now&challenge=kQ3n0x5gZbKkF0mSx2a4Rw
```

Response (200, shortened):
```json
{
  "key": "run-7Q2K9ZX4M1", "user": "ann@example.com", "userId": "dWlkLWFubg",
  "credentialId": "q5Y0mWb9Vj2r8sJX1o4m2A", "rpId": "testthis.now",
  "origin": "https://medicalcentre.testthis.now", "alg": "es256", "coseAlg": -7,
  "uv": true, "synced": true, "discoverable": true, "signCount": 0,
  "saved": true, "createdTime": 1765280000, "corrupt": null, "warnings": [],
  "credential": {
    "id": "q5Y0mWb9Vj2r8sJX1o4m2A", "rawId": "q5Y0mWb9Vj2r8sJX1o4m2A", "type": "public-key",
    "authenticatorAttachment": "platform",
    "response": { "clientDataJSON": "eyJ0eXBlIjoid2ViYXV0aG4uY3JlYXRlIi…",
                  "attestationObject": "o2NmbXRkbm9uZWdhdHRTdG10oGhhdXRoRGF0YV…",
                  "authenticatorData": "…", "transports": ["hybrid", "internal"],
                  "publicKeyAlgorithm": -7, "publicKey": "MFkwEwYHKoZIzj0CAQYIKoZIzj0DAQcDQgAE…" },
    "clientExtensionResults": {}
  }
}
```

Post `credential` to the application's finish-registration endpoint. Attestation is `none` (no device model is claimed); an application that demands a specific authenticator model will refuse it. Read `warnings`: it says when you forced an algorithm the options did not offer. **409** when the options' `excludeCredentials` names a passkey this key already holds (a real authenticator refuses too) or when the key already holds 100 passkeys.

#### `passkey/sign` (GET or POST) — sign in with a passkey

| Param | Required | Meaning |
|---|---|---|
| `key` | * | Where the passkey is kept |
| POST body or `options64` | | The authentication options the application returned |
| `rpid`, `origin`, `challenge` | | As for `register` (`rpid` default: `rpId` from the options) |
| `user` | | Choose the passkey registered for this user name |
| `credentialid` | | Choose this passkey exactly |
| `uv` | | Default `true` |
| `counter` | | Report this signature counter instead of the next one — a clone-detection test |
| `corrupt` | | Negative test: `signature`, `challenge`, `rpid`, `type`, `flags` |
| `format` | | `json` (default) or `credential` |

The passkey is chosen the way a browser would: from the options' `allowCredentials` if it lists any, otherwise from the key's discoverable passkeys for that rpId (a "usernameless" sign-in). `user` or `credentialid` narrows the choice. **404** when no passkey fits; **409** with `candidates` when several do — add `user` or `credentialid`.

```
POST {BASE_URL}/passkey/sign?key=run-7Q2K9ZX4M1&origin=https://medicalcentre.testthis.now
Content-Type: application/json

{"challenge":"Zr2u8yQ0q1mXx3VvYtB5aw","rpId":"testthis.now","userVerification":"required",
 "allowCredentials":[{"type":"public-key","id":"q5Y0mWb9Vj2r8sJX1o4m2A"}]}
```

Response (200, shortened): `credentialId`, `user`, `signCount`, `warnings`, and `credential` with `response.clientDataJSON`, `authenticatorData`, `signature` and `userHandle` (the `user.id` given at registration). Post `credential` to the application's finish-sign-in endpoint.

#### `passkey/list` — the passkeys a key holds

`key`*, optional `user`, `rpid`. Returns `count` and `credentials[]` (`credentialId`, `user`, `userId`, `rpId`, `alg`, `synced`, `discoverable`, `signCount`, `createdTime`, `lastUsedTime`). No keys.

#### `passkey/get` — one passkey, with its private key

`key`*, `credentialid`*. Everything in `list`, plus the public key (`publicKeyJwk`, `publicKeyPem`, `publicKeyCose`), the private key (`privateKey`: PKCS#8 in standard base64; `privateKeyPem`), and `cdp`: a Chrome DevTools Protocol `WebAuthn.Credential` you can pass to `WebAuthn.addCredential`, so a browser test can sign in with a passkey a script registered (recipe 4.15). 404 if there is no such passkey.

#### `passkey/set` — import a passkey made elsewhere

`key`*, `user`*, `credentialid`* (base64url), `rpid`*, `privatekey64`* (PKCS#8 in base64, or PEM text in base64); optional `userid`, `counter` (default 0), `synced`, `discoverable`. Use it to bring in a passkey a browser test created (read it with CDP `WebAuthn.getCredentials`), so scripts can sign in with it. P-256, Ed25519 and RSA keys. Overwrites a passkey with the same `credentialid`.

#### `passkey/delete` — delete one passkey

`key`*, `credentialid`*. As if the user removed it from their device. `deleted: false` (200) if it was not there.

#### `passkey/clear` — delete every passkey under a key

`key`*. Returns `deleted` (a count).

#### Negative tests: what the application must refuse

| The application should reject… | How to make one |
|---|---|
| A response to a different challenge | `corrupt=challenge` |
| A tampered signature | `passkey/sign?…&corrupt=signature` |
| A response made for another site | `corrupt=rpid` |
| A response from the wrong page | `origin=https://evil.example.net` |
| A registration response used to sign in (or the reverse) | `corrupt=type` |
| A sign-in without user verification, where the application requires it | `uv=false` |
| A response without user presence | `corrupt=flags` |
| The same sign-in posted twice (replay) | Post the same `credential` to the finish endpoint a second time |
| A cloned authenticator | Register with `synced=false`, sign in twice, then `passkey/sign?…&counter=1` |
| A passkey the application never registered | `passkey/register`, do **not** post it to the application, then `passkey/sign?…&credentialid=<its id>` |
| An algorithm it did not offer | `passkey/register?…&alg=rs256` when the options offer only -7 |

Every corruption still returns 200 (with a `warnings` entry): the test is whether the **application** refuses it.

Note: as everywhere in this API, `user` is often an email address. If it contains `+`, send it as `%2B`.

---

### 3.11 `jwt` — signed JSON Web Tokens (JWT), standing in for an identity provider

**Concept.** An application that trusts an identity provider accepts any token signed by that provider's private key. To test it without logging in, a script needs a token signed by a key the application trusts. There are two ways:

* **The environment's own key.** Its team shares the private key; save it here with the `kid` their JWKS uses, and sign with the `iss` they use. The application needs no change. Test environments only: never a production key.
* **A key made here.** `jwt/keys/create` makes one and publishes its public half. Configure the application to trust the `issuer` (OpenID Connect discovery) or the `jwksUrl` in the response.

**Two names per key.** `ref` is the **signing reference**: secret, starting with `j`, shown only once. Anyone who has it can sign. `id` is public, and is in the issuer and JWKS addresses; it cannot sign. **Store `ref` when you get it: it cannot be recovered.** Keep it in your test tool's or pipeline's secrets, not in the script.

**Life.** Tokens last `life` seconds (default 3600), at most `maxLifeSeconds` at `GET {BASE_URL}/jwt` (86400 unless the deployment changed it). An `exp` claim cannot go past that either. Keys do not expire: `jwt/keys/delete` removes one.

#### `jwt/keys/save` (GET or POST) — keep a private key

| Param | Req | Meaning |
|---|---|---|
| (body) / `privatekey64` | * | The private key: PEM (PKCS#8, PKCS#1, SEC1, encrypted or not), a JWK, a JWKS holding one private key, or DER in base64. RSA 2048–4096, EC P-256/P-384/P-521, Ed25519 |
| `kid` | | Key id for the token header and the JWKS. Default: a JWK's own `kid`, else the key's RFC 7638 thumbprint |
| `alg` | | Default algorithm. Default: a JWK's own `alg`, else `RS256` for RSA, or the one the curve fixes |
| `password` | | For an encrypted key |

```
POST {BASE_URL}/jwt/keys/save?kid=dev-idp-2026
<body: the text of the key file, as it is>
```

→ `ref` (secret), `id`, `kid`, `alg`, `algorithms`, `issuer`, `jwksUrl`, `openidConfigurationUrl`, `publicKeyPem`, `publicKeyJwk`. The private key is never returned. `{BASE_URL}/jwt/keys/upload` is a browser page that does the same (`jwt/keys/upload`). For a `.pfx`: `openssl pkcs12 -in file.pfx -nocerts -nodes -out key.pem`.

#### `jwt/keys/create` — make a key pair and keep it

`alg` (`RS256` default, `RS384`, `RS512`, `PS256`, `PS384`, `PS512`, `ES256`, `ES384`, `ES512`, `EdDSA`), `bits` (RSA: `2048` default, `3072`, `4096`), `kid`. The response is that of `keys/save`, plus `privateKeyPem`, shown only this once.

```
{BASE_URL}/jwt/keys/create?alg=RS256
```

#### `jwt/sign` (GET or POST) — sign claims, get a token

| Param | Req | Meaning |
|---|---|---|
| `ref` | * | The signing reference |
| (body) / `claims64` | * | The claims: a JSON object |
| `life` | | Seconds the token lasts. Default 3600. Negative: it expired that long ago |
| `delay` | | Seconds until it becomes valid (`nbf`) |
| `alg` | | Another algorithm the key can use (RSA keys: any RS or PS) |
| `typ` | | The `typ` header. Default `JWT`; `at+jwt` for an access token |
| `header64` | | More header fields: a JSON object in base64 |
| `corrupt` | | Make a token the application must refuse (table below) |
| `format` | | `json` (default), or `token`: the body is only the token |

```
POST {BASE_URL}/jwt/sign?ref=<ref>&life=600
{"sub": "ann", "aud": "my-app", "email": "ann@example.com", "roles": ["tester"]}
```

```json
{ "id": "5d2f0c7a9b1e4d3f6a80", "kid": "dev-idp-2026", "alg": "RS256", "token": "eyJhbGciOi…", "header": { "alg": "RS256", "typ": "JWT", "kid": "dev-idp-2026" }, "claims": { "iss": "{BASE_URL}/jwt/5d2f0c7a9b1e4d3f6a80", "iat": 1767052800, "nbf": 1767052800, "exp": 1767053400, "jti": "…", "sub": "ann", "aud": "my-app", "email": "ann@example.com", "roles": ["tester"] }, "issuedTime": 1767052800, "expiresTime": 1767053400, "lifeSeconds": 600, "corrupt": null, "warnings": [] }
```

`iss`, `iat`, `nbf`, `exp` and `jti` are filled in unless your claims have them. A claim of `null` is left out (`"jti": null`), except `exp`: every token expires. Send `iss` when you sign with an environment's own key.

#### `jwt/verify` (GET or POST) — is a token good, and if not, why

The token as the body or in `token`; optional `id` or `ref` (which key; by default the token's own issuer says), `iss`, `aud`, `leeway` (0–300 s). Always 200: `valid`, `signatureValid`, `reasons[]`, `header`, `claims`.

#### `jwt/keys/get` — public details; `jwt/keys/delete` — remove a key

`jwt/keys/get?id=…` (or `ref`) returns what `keys/save` did, without `ref`. `jwt/keys/delete?ref=…` stops the key signing and makes its public addresses a 404.

#### `jwt/{id}/jwks.json` and `jwt/{id}/.well-known/openid-configuration` — for the application

The public key set, and the OpenID Connect discovery document. You do not call these: you give the application `issuer` or `jwksUrl`. There is no sign-in page and no token endpoint: this service makes tokens, it does not run a login.

**Negative tests.** Each token below must be refused by the application:

| To test that it refuses | Use |
|---|---|
| A changed signature | `corrupt=signature` |
| Claims changed after signing | `corrupt=payload` |
| A key that is not in the JWKS | `corrupt=key` |
| An unknown `kid` | `corrupt=kid` |
| An unsigned token (`alg: none`) | `corrupt=none` |
| An expired token | `life=-60` |
| A token that is not valid yet | `delay=300` |
| Another audience or issuer | your own `aud` or `iss` claim |

---

### 3.12 `idp` — an OpenID Connect identity provider to federate an application with

**Concept.** `jwt` makes tokens and stops there. `idp` is the whole provider: users with passwords, clients (applications), a sign-in page, codes, tokens, userinfo and logout. Use it to test that an application accepts a federated login: Salesforce, Amazon Cognito, or anything that takes an OpenID Connect provider. Each provider is separate, with its own issuer, key, users and clients.

**Two names per provider**, as in `jwt`. `ref` is **secret** (starts with `i`, shown only once): whoever has it can add users, and so sign in to every application that trusts the provider. `id` is public, in the issuer. **Never connect a production application to a provider on a shared deployment**: deploy your own copy.

**Made-up users only.** Nothing expires except tokens: a provider is kept until `idp/delete`.

#### `idp/create` — make a provider

`life`: seconds its access and ID tokens last (default 3600, from 60 to `maxLifeSeconds` at `GET {BASE_URL}/idp`).

```
{BASE_URL}/idp/create
```

→ `ref` (secret), `id`, `issuer`, `openidConfigurationUrl`, `authorizeUrl`, `tokenUrl`, `userinfoUrl`, `jwksUrl`, `introspectUrl`, `revokeUrl`, `logoutUrl`. `{BASE_URL}/idp/get?id=…` returns the same without `ref`. `idp/delete?ref=…` removes the provider and everything in it (`more: true`: call again).

#### `idp/users/save` (GET or POST) — add or change a user

| Param | Req | Meaning |
|---|---|---|
| `ref` | * | The provider's reference |
| `user` | * | The user name |
| `password` | | Default: made up for a new user and returned; unchanged for an existing one |
| `sub` | | The subject, how the application knows the user. Default: a new UUID. Cannot be changed later (409) |
| `method` | | The user's own sign-in method (below). `none` takes it away |
| (body) / `claims64` | | Claims for the ID token and userinfo: a JSON object, at most 8 KB |

```
POST {BASE_URL}/idp/users/save?ref=<ref>&user=ann&password=made-up-1
{"email": "ann@example.com", "email_verified": true, "name": "Ann Test", "given_name": "Ann", "family_name": "Test"}
```

Every claim is sent whatever scopes are asked for. `{BASE_URL}/idp/users/list?ref=…` (`limit`) lists them, `{BASE_URL}/idp/users/delete?ref=…&user=…` removes one.

#### `idp/clients/save` — register an application

| Param | Req | Meaning |
|---|---|---|
| `ref` | * | The provider's reference |
| `client` | | The `client_id`. Default: made up |
| `redirect` | | The application's callback address, exact. Up to 10, separated by spaces |
| `logout` | | Where a logout may return |
| `public` | | `true`: no secret, PKCE required (browser and mobile applications) |
| `newsecret` | | `true`: replace the secret |

```
{BASE_URL}/idp/clients/save?ref=<ref>&client=crm&redirect=https%3A%2F%2Fapp.example.com%2Fcallback
```

→ `client`, `secret` (shown only when made), `redirects`. Saving again changes only what you give, so the callback can be added after the application shows it to you. `{BASE_URL}/idp/clients/list?ref=…` lists them, `{BASE_URL}/idp/clients/delete?ref=…&client=…` removes one.

#### `idp/methods/save` — how a user signed in (`amr`, `acr`, `auth_time`), or a refusal

A **sign-in method** is what the provider *says* about a sign-in. The user is still asked only for the password: use it to test what the application does with the answer.

| Param | Req | Meaning |
|---|---|---|
| `ref` | * | The provider's reference |
| `method` | * | A name you choose, e.g. `mfa` |
| `amr` | | Authentication methods, separated by spaces: any values, e.g. `pwd otp mfa` (RFC 8176 has a list) |
| `acr` | | The level, e.g. `urn:example:loa:2` |
| `age` | | Seconds ago that the user signed in, for `auth_time` (default 0) |
| `error` | | Refuse the sign-in with this OAuth error, e.g. `access_denied`, `unmet_authentication_requirements`. Not with the three above |

```
{BASE_URL}/idp/methods/save?ref=<ref>&method=mfa&amr=pwd%20otp%20mfa&acr=urn:example:loa:2
{BASE_URL}/idp/methods/save?ref=<ref>&method=stale&amr=pwd&age=7200
{BASE_URL}/idp/methods/save?ref=<ref>&method=refused&error=access_denied
```

Which one a sign-in uses, first that applies:

1. **Chosen for this sign-in:** the list `#method` on the sign-in page, or the form field `method` (at `authorize`, or at `token` with the password grant). `none` = no method.
2. **The user's own:** `idp/users/save?…&method=mfa`. Such a user always signs in that way, whatever the application asks for: use it to test a user who cannot step up.
3. **Asked for by the application:** a method whose `acr` is in `acr_values`.
4. None: no `amr` or `acr`, unless the user carries them as ordinary claims.

The method decides both `amr` and `acr`; what it leaves out is left out of the token. They are in the ID token, the access token (with `auth_time`), userinfo and introspection, and stay with that sign-in through every refresh. `{BASE_URL}/idp/methods/list?ref=…` lists them, `{BASE_URL}/idp/methods/delete?ref=…&method=…` removes one. At most 50 a provider.

#### What the application uses

You do not usually call these: you give the application `issuer`, or the addresses.

| Address | What |
|---|---|
| `idp/{id}/.well-known/openid-configuration` | Discovery document |
| `idp/{id}/jwks.json` | Public key |
| `idp/{id}/authorize` | The sign-in page. `response_type` `code`, `token`, `id_token` or any combination; `response_mode` `query`, `fragment` or `form_post`; PKCE `S256` or `plain`; `acr_values` |
| `idp/{id}/token` (POST) | `authorization_code`, `refresh_token`, `password`, `client_credentials`. Client secret in the header or the form |
| `idp/{id}/userinfo` | The user's claims, for an access token |
| `idp/{id}/introspect` (POST), `idp/{id}/revoke` (POST) | RFC 7662, RFC 7009 |
| `idp/{id}/logout` | Sends the browser to a registered `logout` address |

Their errors have the OAuth form: `{"error": "invalid_grant", "error_description": "…"}`.

**Without a browser.** POST the authorization request with `username` and `password`, do not follow the redirect, and take `code` from the `Location` of the 302 (a wrong password is a 401):

```
POST {BASE_URL}/idp/<id>/authorize        (application/x-www-form-urlencoded)
client_id=crm&redirect_uri=<exact>&response_type=code&scope=openid&state=<state>&nonce=<nonce>&username=ann&password=made-up-1
```

In a browser test the fields are `#username` and `#password`, and the button is `#signin`.

**What differs from a production provider.** There is no session: every sign-in asks for the password, and `prompt=none` answers `login_required`. Errors are shown on a page with a link back, not redirected. There is no lockout after wrong passwords. For bad tokens (expired, tampered, wrong key), use `jwt/sign`.

---

### 3.13 Discovery documents

| URL | What |
|---|---|
| `{BASE_URL}` | Service index (JSON) |
| `{BASE_URL}/<service>` | Actions for one service (JSON) |
| `{BASE_URL}/health/get` | Which build is deployed (also the `X-Build` header on every response) |
| `{BASE_URL}/openapi.json` | OpenAPI 3.2.1: every parameter, response schema and error |
| `{BASE_URL}/openapi-3.0.json` | The same in OpenAPI 3.0.3, for tools that do not read 3.2 yet (lists/push and perf/assert free-form parameters appear as examples) |
| `{ROOT_URL}/.well-known/openapi.json` | OpenAPI 3.2.1 (well-known location) |
| `{BASE_URL}/llms.txt` | This file |
| `{ROOT_URL}/llms.txt`, `{ROOT_URL}/.well-known/llms.txt` | This file |
| `{ROOT_URL}/.well-known/api-catalog` | RFC 9727 API catalog |
| `{ROOT_URL}/.well-known/endpoints` | Every service, action, method and summary, plus these discovery documents (JSON) |
| `{ROOT_URL}/robots.txt` | AI assistants fetching for a person may call everything; automatic crawlers are welcome on the documents but asked not to call `/v1/` actions, because a GET can change state |

If this file and the live `openapi.json` disagree, `openapi.json` wins.

---

## 4. Recipes (standard multi-step patterns)

### 4.1 Seed test data once, consume it from many parallel tests

```
1. Setup (once):
   GET /v1/lists/clear?key=accounts
   GET /v1/lists/push?key=accounts&user=u001&password=Pa55
   GET /v1/lists/push?key=accounts&user=u002&password=Pa55
   ...
   — or load them all at once (this replaces the queue, so no clear needed):
   POST /v1/lists/import?key=accounts&format=csv   with the CSV as the body
2. Each virtual user / test:
   GET /v1/lists/pop?key=accounts
   → read record.user and record.password
   → if exhausted is true: stop, or call lists/reset and pop again
     (or use lists/cyclepop, which goes round again by itself — recipe 4.9)
3. Teardown: GET /v1/lists/reset?key=accounts   (keep data for next run)
```

### 4.2 Capture a webhook your app sends

```
1. Configure your app's callback URL: {BASE_URL}/webhook/receive?key=run42
2. GET /v1/webhook/clear?key=run42
3. now = current epoch seconds
4. Trigger the event in your app
5. GET /v1/webhook/list?key=run42&since=<now>&wait=20
6. Assert on the captured body
```

When the app sends several webhooks and the test must check each one in the order it arrived:

```
1. Configure your app's callback URL: {BASE_URL}/webhook/receive?key=run42
2. GET /v1/webhook/reset?key=run42&since=<now>     (or webhook/clear for a fresh key)
3. Trigger the events in your app
4. Loop: GET /v1/webhook/pop?key=run42&wait=20
     exhausted false → assert on this event (json / body / headers), then pop again
     exhausted true  → stop when all expected events were seen; otherwise pop again
                       (pending: true means one is arriving and was NOT consumed)
```

### 4.3 Log in with two-factor authentication

```
1. Once: GET /v1/totp/set?key=myapp&user=ann&secret=<base32 from enrolment>
2. Each login: GET /v1/totp/get?key=myapp&user=ann
   → if secondsRemaining < 5, wait and call again
3. Submit the code
```

### 4.4 Protect a shared resource in a parallel test

```
1. GET /v1/lock/acquire?key=adminConsole&wait=20
   → if locked is false: retry or skip
2. do the work (well under 60 s — the lock expires then)
3. finally: GET /v1/lock/release?ref=<ref from step 1>
```

### 4.5 Record timings and fail the build if too slow

```
During the test, per request:
   GET /v1/perf/add?key=checkout&value=<ms>&ok=<true|false>
After the test:
   GET /v1/perf/stats?key=checkout&p=95,99
   GET /v1/perf/assert?key=checkout&p95lt=1000&errorratelt=0.01
   → fail the pipeline if pass is false
   (or add strict=true and fail on HTTP 412)
```

### 4.6 Load a large CSV of test data

```
1. GET /v1/lists/upload/url?key=customers&format=csv&size=<bytes>
   → keep url, fields, ref and next from the response
2. POST multipart/form-data to url: every entry of fields first, then the file as the LAST part named "file"
   → S3 answers 201
3. GET the next URL (= /v1/lists/import?key=customers&format=csv&ref=<ref>)
   → state "done": finished. state "queued" or "running": poll step 4
4. GET /v1/lists/import/status?key=customers&ref=<ref> until state is "done" or "failed"
5. Read warnings and loaded in the result, then GET /v1/lists/list?key=customers&limit=5 as a sanity check
Remember: the import REPLACES whatever the key held before.
```

### 4.7 A test cycle: initiate once, run many independent scripts, tear down

Use this whenever more than one script, machine, virtual user or run shares the same data. The initiation script is the only thing that knows how the data was made; every other script needs nothing but `<project>`.

Two variables under `<project>` control the cycle:

| Variable | Set by | Meaning |
|---|---|---|
| `namespace` | initiation | The source of truth for this cycle's namespace `<ns>`. Scripts never hard-code `<ns>`; they read it here. |
| `setupReady` | initiation, teardown | `0` = initiation is running (or the cycle is being torn down): wait. `1` = every record the tests depend on exists: go. `failed` = initiation gave up: stop. |

The order of the steps below matters. Initiation sets `setupReady=0` **before** it changes `namespace`, and scripts read `namespace` only **after** they have seen `setupReady=1`, then check `setupReady` once more. That way a script can never combine the ready flag of the previous cycle with the namespace of a new, half-built one, even when every script is started at the same moment as initiation.

```
INITIATION (one script, run once per cycle):
   GET /v1/lists/vars/set?key=<project>&name=setupReady&value=0
      → FIRST: close the gate, so no script starts on a half-built cycle
   GET /v1/lists/codes
      → ns = rand10                                       (e.g. AN672Q1V2B)
   GET /v1/lists/vars/set?key=<project>&name=namespace&value=<ns>
      → the hand-off: every other script reads this once the gate opens
   create the data in your system (users, accounts, products…), and for each one:
   GET /v1/lists/push?key=<ns>_<kind>_<qualifier>&email=…&password=…&id=…
      → pools of created data, one pool per kind (and qualifier if it matters, e.g. _users_gold)
   GET /v1/lists/cleanup/push?key=<ns>&value=<id in your system>&note=<kind>
      → register everything that will need deleting at the end
   GET /v1/lists/counters/add?key=<ns>&name=seeded&increment=<n>
      → optional: record how much was created
   GET /v1/lists/list?key=<ns>_<kind>_<qualifier>&limit=1     for each pool the tests depend on
      → check count >= the minimum the test needs (e.g. 10); if not, create more or fail
   GET /v1/lists/vars/set?key=<project>&name=setupReady&value=1
      → LAST: open the gate, only when every minimum is met
   if initiation cannot finish:
   GET /v1/lists/vars/set?key=<project>&name=setupReady&value=failed
      → waiting scripts stop at once instead of waiting until they time out

EVERY TEST SCRIPT (any machine, started with initiation or at any time later, any number in parallel):
   wait for the gate — in the script's setup section (e.g. vuser_init), not in the measured iterations:
   loop: GET /v1/lists/vars/get?key=<project>&name=setupReady&equals=1&wait=20
      → the server holds each call up to 20 s and answers the moment the flag changes
      → matched true: continue below
      → value "failed": stop with a clear message
      → otherwise (value "0", or exists false because initiation has not started yet): call again
        at once — no sleep is needed, the wait is on the server
      → still not matched after the maximum wait (allow about twice the normal initiation time,
        e.g. 15 minutes): stop with a clear message; never wait forever
   GET /v1/lists/vars/get?key=<project>&name=namespace
      → ns
   GET /v1/lists/vars/get?key=<project>&name=setupReady&equals=1
      → matched true: the gate and the namespace belong to the same cycle; go on
      → matched false: a new cycle started in between — go back to the wait loop
   GET /v1/lists/random?key=<ns>_<kind>_<qualifier>
      → a shared identity that many scripts may use at once (non-consuming)
   GET /v1/lists/pop?key=<ns>_<kind>
      → one-use data that must not be handed to two scripts (consuming); check exhausted
   GET /v1/lists/counters/add?key=<ns>&name=<event>
      → cycle-wide tallies that add up correctly across all load generators
   GET /v1/lock/acquire?key=<ns>_lock_<item id>&wait=0
      → when parallel users must not touch the same record at the same time
      → locked true: do the work (well under 60 s), then GET /v1/lock/release?ref=<ref>
      → locked false: pick a different record, or retry with wait=5; never proceed unlocked
   when the script creates something new that must be removed later:
   GET /v1/lists/cleanup/push?key=<ns>&value=<id>&note=<kind>

TEARDOWN (one script, once per cycle):
   GET /v1/lists/vars/set?key=<project>&name=setupReady&value=0
      → FIRST: close the gate, so no script starts on data that is being deleted
   GET /v1/lists/vars/get?key=<project>&name=namespace
      → ns of the cycle being torn down
   loop: GET /v1/lists/cleanup/pop?key=<ns>
      → exhausted false: delete `value` in your system, then loop
      → exhausted true: done
   GET /v1/lists/counters/get?key=<ns>&name=<event>   for each tally you want in the report
   GET /v1/lists/vars/set?key=<project>&name=previous_namespace&value=<ns>
      → keeps a pointer to the finished cycle for debugging
   optional: GET /v1/lists/clear?key=<ns>_<kind>_<qualifier> for each pool, if the data must not linger
```

Example — a load test needs at least 10 logins before the measured run may start (control key `regression-7QK2`):
```
initiation:  {BASE_URL}/lists/vars/set?key=regression-7QK2&name=setupReady&value=0
             {BASE_URL}/lists/codes                       → rand10 = RJX3K0UD7P
             {BASE_URL}/lists/vars/set?key=regression-7QK2&name=namespace&value=RJX3K0UD7P
             10 × {BASE_URL}/lists/push?key=RJX3K0UD7P_logins&username=…&password=…
             {BASE_URL}/lists/list?key=RJX3K0UD7P_logins&limit=1    → count 10
             {BASE_URL}/lists/vars/set?key=regression-7QK2&name=setupReady&value=1
each script: {BASE_URL}/lists/vars/get?key=regression-7QK2&name=setupReady&equals=1&wait=20
                 → repeat until matched is true (stop if value is "failed")
             {BASE_URL}/lists/vars/get?key=regression-7QK2&name=namespace    → RJX3K0UD7P
             {BASE_URL}/lists/vars/get?key=regression-7QK2&name=setupReady&equals=1   matched true → start
             each iteration: {BASE_URL}/lists/cyclepop?key=RJX3K0UD7P_logins
```

Rules the scripts must follow:
* The only shared secret is `<project>`. Hard-code it; never hard-code `<ns>`. `namespace` under `<project>` is the single source of truth for the current cycle.
* Only initiation and teardown write `namespace` and `setupReady`. Test scripts only read them.
* `setupReady=1` is a promise that the minimum data exists. Set it last, after checking the pool counts, never straight after creating the namespace.
* Wait for the gate once, in the script's setup, before timing starts, with `equals=1&wait=20` in a loop. Do not check it in every iteration, and always have a maximum wait.
* `vars/get` returns `value` as a string: compare with `"1"`, not the number 1.
* Run one cycle at a time per `<project>`. Two initiation scripts running at once would overwrite each other's `namespace`; use a different `<project>` for each independent environment or team (e.g. `verdant-uat-7QK2`, `verdant-perf-7QK2`).
* A script that creates data registers it with `cleanup/push` in the same breath, so a crash later still leaves a record of what to delete.
* Use `random` for identities many scripts share; use `pop` for anything that is wrong to use twice; use `cyclepop` for reusable data that must not be in use by two scripts at once (recipe 4.9). Recipe 4.8 covers data that is created rarely but consumed often.
* Counters are the only safe way to total events across load generators; do not sum local counts.

### 4.8 Data that is created rarely but consumed often: prefer pop, fall back to random

Some entities are created by a test script now and then (a purchase, a booking, an appointment, a support case) but read or acted on far more often. Two scripts popping the same queue will drain it quickly, and then every later script would get `exhausted`.

Pattern:
```
   GET /v1/lists/pop?key=<ns>_<kind>
      → exhausted false: use record (a fresh, never-used one)
      → exhausted true:
           GET /v1/lists/random?key=<ns>_<kind>
              → empty false: use record (a previously used one, shared)
              → empty true: create one in your system, lists/push it, lists/cleanup/push its id, use it
   when the script creates a new <kind>:
   GET /v1/lists/push?key=<ns>_<kind>&id=…&…
      → it goes to the end of the queue, so the next pop anywhere will hand it out fresh
```

When this is and is not safe:
* **Safe** when reuse is harmless: the entity can be viewed, updated or acted on more than once (an account that can place another order, a booking many users may look at).
* **Not safe** when the entity is consumed by its nature: a single-use voucher, a one-time invite token, an appointment slot that becomes unavailable once taken. For those, do NOT fall back to `random`; on `exhausted` create a new one or fail the step clearly.

Write the choice into the script as a comment, with the reason, so that whoever debugs the run later knows the fallback is intentional, e.g. `// pop then random: bookings tolerate reuse; see llms.txt 4.8`.

### 4.9 Reusable data that must not be in use by two scripts at once: cyclepop

The situation: a fixed pool of test data that may be used again and again, but only by one script at a time. Typical examples:
* test logins — two sessions of the same user log each other out, share a basket, or trip "already signed in" checks;
* accounts whose balance, limit or status a test changes and then checks;
* phone numbers, mailboxes, devices or licensed seats that one script must have to itself while it runs.

What you want is `pop` (nobody else is handed this record while I have it) with an automatic reset when the pool runs out, so long, soak and endurance runs never stop on `exhausted`. That is `lists/cyclepop`.

Choose by what the data tolerates:

| The data… | Use | When the pool is used up |
|---|---|---|
| may be used by many scripts at the same time (a shared read-only identity, a product to view) | `lists/random` | never — it is not consumed |
| may be reused, but not by two scripts at the same time | `lists/cyclepop` | it goes round again by itself |
| must be used at most once, ever (a voucher, a one-time invite, an appointment slot, a registration email address) | `lists/pop` | `exhausted: true` — create more or stop; never reset |

**If a record may only be used once, use `pop`, not `cyclepop`.** cyclepop would quietly hand the used record out again on the next pass.

Pattern:
```
INITIATION (once per test cycle — see recipe 4.7 for the namespace hand-off):
   POST /v1/lists/import?key=<ns>_logins&format=csv        with one row per login (N rows)
      — or lists/push each one
   N must be larger than the number of records that can be in use at the same moment (see "Sizing")

EVERY TEST SCRIPT / VIRTUAL USER, each iteration:
   GET /v1/lists/cyclepop?key=<ns>_logins
      → exhausted true: the pool is empty — initiation has not run; stop with a clear message
      → otherwise: use record.username / record.password for this iteration
      → pass > 1 only means the pool has gone round; carry on
   do the work, then simply take the next record on the next iteration (nothing to release)

OPTIONAL HARD GUARANTEE (when the pool cannot be sized safely, and a script holds a record for under 60 s):
   GET /v1/lock/acquire?key=<ns>_login_<record.username>&wait=0
      → locked true: use the record; finally GET /v1/lock/release?ref=<ref>
      → locked false: someone still has it — call cyclepop again for the next record
```

Sizing — the one rule that makes it safe. cyclepop guarantees order, not exclusivity: a record comes round again after N more calls, whether or not the script that had it has finished. It is safe when the pool is bigger than the number of records in use at once:
* **Simple rule:** N > the peak number of scripts or virtual users that hold a record at the same time. 50 concurrent virtual users → at least 51 records; allow headroom.
* **When iteration times vary:** N > concurrent users × (slowest iteration ÷ typical iteration). 50 users, iterations usually 30 s but up to 90 s → N > 150.
* A script that keeps a record across several iterations counts once per record it holds.
* An undersized pool shows up as two scripts on the same record. If that would be hard to notice, add the lock guard above.

Rules:
* One pool per kind of data, and per qualifier if it matters (`<ns>_logins_admin`, `<ns>_logins_customer`).
* Use either `pop` or `cyclepop` on a key, never both — they share one pointer.
* `cyclepop` hands out the same row; it does not restore your system. If an iteration changes the record's state (balance, password, status), either make the iteration put it back, or have the next user of the record expect whatever state it finds.
* No reset is needed between passes. Call `lists/reset` at the start of a run only if you want every run to begin at record 1 (repeatable runs).
* Records pushed during a run lengthen the cycle from the next call — a safe way to grow an undersized pool without stopping the test.

### 4.10 Reconcile: was everything the test submitted processed, and nothing else?

```
1. GET /v1/lists/codes                                         → run = rand10
   key = "recon-<run>"
2. For each record the test submits (sign-up, order, email into the app):
   GET /v1/recon/expect?key=<key>&value=<email or reference>&ignorecase=true
      (add fields to check later: &amount=120.00&state=lodged)
   — or after submitting a batch: POST /v1/recon/expect?key=<key>&ignorecase=true  with one value per line
3. For each record the test sees processed (a captured webhook,
   a row returned by the app's API):
   GET /v1/recon/confirm?key=<key>&value=<the same value>&amount=<what the app shows>
4. When submitting is done:
   GET /v1/recon/get?key=<key>&wait=20&strict=true
   → 200 with reconciled: true  = every record processed, correctly, and nothing extra
   → 412: read outstanding / unexpected / mismatched, then
   GET /v1/recon/list?key=<key>&status=unreconciled
      short       not processed (shortBy of them; any of the candidates)
      over        processed but never submitted, or processed twice (overBy)
      mismatched  processed wrongly: see differences
```

* An asynchronous pipeline may take longer than 20 s: repeat step 4 (without `strict`) until `outstanding` stops falling, then gate with `strict=true`.
* A record submitted twice is expected twice and needs two confirmations; a message the system sent twice shows as `over`.
* Reconcile on a value the system carries through unchanged; if it issues its own ids, put a `rand10` token in a field it keeps (subject, reference) and reconcile on the token.

### 4.11 Reconcile under load, with checker scripts and processing lag

```
Virtual users (many):
   submit a record to the system under test
   GET /v1/recon/expect?key=<key>&value=<token>          (wait=0 — nothing here waits)

Where the system reports what it processed (a webhook, an email, a queue):
   GET /v1/recon/confirm?key=<key>&value=<token>&perfkey=<key>.lag

Where nothing reports it, checker scripts (a few) loop:
   GET /v1/recon/cyclepop?key=<key>
   → exhausted: true  → sleep a few seconds, loop
   → value            → look the value up in the system under test
                        found: GET /v1/recon/confirm?key=<key>&value=<value>&perfkey=<key>.lag
                        not found yet: loop (it comes round again after the others)

After the run:
   GET /v1/recon/get?key=<key>&wait=20&grace=30&sla=300
      → outstanding, overdue (expected more than sla s ago, still not processed), reconciled
   GET /v1/perf/stats?key=<key>.lag&p=95,99                 → processing lag percentiles (ms)
   GET /v1/perf/assert?key=<key>.lag&p95lt=60000&strict=true
   GET /v1/recon/list?key=<key>&slower=60000                → the ones over 60 s, slowest first
                                                            (up to 250,000 records; for more, store them as they are confirmed: 3.8, Large runs)
   GET /v1/recon/get?key=<key>&strict=true&grace=30         → 412 unless reconciled
```

* `grace=30`: a confirmation can land a moment before its expectation is written; its group is `over` only briefly, and `grace` keeps that from failing the gate.
* Every add is atomic and writes are spread over many partitions, so thousands of `expect`/`confirm` calls a second from many load generators are fine. Send batches as a POST body when a script can buffer them.
* Keep `wait` for the end of the run; during the run every call should return at once.

### 4.12 Full values against masked ones (only the last digits are shown)

A system sends a text for each ticket that shows only the last 4 digits of its number (`Ticket number: xxxxx9094`). The test knows the full ticket numbers. Several tickets can share the same last 4 digits.

```
1. POST /v1/recon/expect?key=<key>&suffix=4          body: the full ticket numbers, one per line
      → suffix=4 on the FIRST write: every value is matched on its last 4 characters
2. POST /v1/recon/confirm?key=<key>                   body: what each text shows, one per line
      (xxxxx9094, or just 9094 — both match on 9094)
3. GET /v1/recon/get?key=<key>
      → outstanding = texts not received, in records; ambiguousGroups = keys shared by several ticket numbers
4. GET /v1/recon/list?key=<key>&status=unreconciled&limit=1000
      → { "value": "7377", "status": "short", "expected": 3, "confirmed": 2, "shortBy": 1,
          "candidates": ["209857377", "209887377", "209937377"] }
        = the text for one of these three tickets never arrived
```

* Two tickets sharing `1262` with one text arriving is `short` by 1 — never `matched`. With both texts it is `reconciledByCount`.
* The candidates are the most that can be said: the text does not say which ticket it was for.

### 4.13 Sign up and sign in with a passkey, from a script

The application has four endpoints (names vary): begin/finish registration and begin/finish sign-in. The script is the browser; `passkey` is the authenticator.

```
SIGN-UP
1. POST <app>/passkey/register/begin  {"username": "ann@example.com"}
      → the creation options JSON (keep any session cookie or id it also returns)
2. POST {BASE_URL}/passkey/register?key=<runkey>&origin=<the app's page origin>&format=credential
      body: the options JSON from step 1, unchanged
      → the credential JSON
3. POST <app>/passkey/register/finish   body: the credential from step 2 (plus whatever the app wraps it in)
      → the application stores the passkey

SIGN-IN (any later run, same <runkey>)
4. POST <app>/passkey/login/begin  → the request options JSON
5. POST {BASE_URL}/passkey/sign?key=<runkey>&origin=<the app's page origin>&format=credential
      body: the options from step 4 → the credential
6. POST <app>/passkey/login/finish  body: the credential → signed in
```

* `format=credential` makes the response body exactly the JSON to post, so a load-test tool can save the whole body and send it on without parsing it.
* `origin` must be what the application expects to see (its own page's origin, e.g. `https://medicalcentre.testthis.now`), or it will refuse every response.
* Without `format=credential`, read `credential` from the JSON response — and `credentialId`, which identifies the passkey in later calls.

### 4.14 Passkey sign-ins under load

Register once, sign in many times. Registration is the slow, stateful part; sign-in is one helper call between the application's begin and finish.

```
INITIATION (once per cycle — recipe 4.7)
1. For each test user: sign up as in recipe 4.13 steps 1-3, with key=<ns>_passkeys
2. lists/push?key=<ns>_users&user=<name>&credentialid=<credentialId from step 1>

EACH ITERATION (any virtual user)
3. lists/cyclepop?key=<ns>_users → user, credentialid
4. App begin sign-in → options
5. POST passkey/sign?key=<ns>_passkeys&credentialid=<credentialid>&format=credential   (body: options)
6. App finish sign-in
```

* Keep step 5 outside the transaction you measure: it is a round trip to this API, not part of the application's response time. Record it with `perf/add` if you want to know what it cost.
* Synced passkeys (the default) do not use the counter, so several virtual users may sign in with the same passkey at once. With `synced=false`, signing in with one passkey from two virtual users at the same moment is like two devices sharing a key: the application may see the counter go backwards and refuse one. Give each virtual user its own passkey (`cyclepop` with enough records), or keep the default.
* `es256` is the fastest algorithm; `rs256` registration takes about a second per passkey.

### 4.15 A browser test and a script sharing one passkey

```
SCRIPT REGISTERED IT, BROWSER SIGNS IN
1. passkey/get?key=<runkey>&credentialid=<id>  → cdp
2. In the browser test (Chrome/Playwright, via a CDP session):
     WebAuthn.enable
     WebAuthn.addVirtualAuthenticator {protocol: "ctap2", transport: "internal",
         hasResidentKey: true, hasUserVerification: true, isUserVerified: true}
     WebAuthn.addCredential {authenticatorId, credential: <cdp from step 1>}
3. Click "Sign in with a passkey": the browser signs with the same key

BROWSER REGISTERED IT, SCRIPT SIGNS IN
1. After the UI sign-up: WebAuthn.getCredentials {authenticatorId} → credentials[0]
2. passkey/set?key=<runkey>&user=<name>&rpid=<rpId>
     &credentialid=<credentialId, base64 is fine>&privatekey64=<privateKey>&userid=<userHandle>
     &counter=<signCount>
3. passkey/sign as in recipe 4.13
```

* Selenium has the same through its virtual authenticator API (`Credential.createResidentCredential` takes the id, rpId, PKCS#8 private key, user handle and counter that `passkey/get` returns).

### 4.16 Call an application as any user, with tokens you sign

```
ONCE, BY A PERSON (or the cycle's initiation script)
1a. The environment team shares its private key:
      POST {BASE_URL}/jwt/keys/save?kid=<the kid in their JWKS>     body: the key   → ref
1b. Or make a key:  jwt/keys/create  → ref, issuer, jwksUrl
      and configure the application to trust the issuer (or the jwksUrl)
2.  Store ref with the pipeline's secrets

IN EVERY SCRIPT
3.  POST {BASE_URL}/jwt/sign?ref=<ref>&life=900&format=token
      body: {"iss": "<their issuer, for 1a>", "sub": "<user>", "aud": "<the application>", ...}  → the token
4.  Call the application with  Authorization: Bearer <token>
```

* Take the users from a list (`lists/pop` or `lists/cyclepop`) and put their fields in the claims.
* Under load, sign once per virtual user and use the token until shortly before it expires, as a real client would. Signing on every request tests this API as much as the application.
* If the application refuses a good token, `jwt/verify` with `aud=` and `iss=` set to what it expects shows which part does not match. After that, check that it can reach `jwksUrl` from where it runs.

### 4.17 Test a federated login, with your own identity provider

```
ONCE
1.  idp/create                                                   → ref, issuer, authorizeUrl, tokenUrl, userinfoUrl
2.  idp/clients/save?ref=<ref>&client=<name>                     → secret
3.  In the application, add an OpenID Connect provider with the issuer (or the three
    addresses), the client and the secret. It shows its callback address.
4.  idp/clients/save?ref=<ref>&client=<name>&redirect=<callback>
5.  POST idp/users/save?ref=<ref>&user=<user>&password=<made up>  body: the claims it needs

IN EVERY TEST
6.  Open the application's own login page and choose the provider.
7.  Fill #username and #password, click #signin. The browser returns to the application, signed in.
```

* Give the application's user mapping what it needs: most want `email`, `given_name` and `family_name`.
* For many virtual users, save them once and hand them out from a list (`lists/cyclepop`).
* Step by step for Salesforce, Microsoft Power Pages (Dynamics 365 portals) and Amazon Cognito: `docs/federation.md` in the source repository.

## 5. Errors and troubleshooting

| Symptom | Likely cause | Fix |
|---|---|---|
| 404 with a list of actions in the body | Wrong action name | Use one of the listed actions |
| 404 on `vars/get`, `totp/get`, `passkey/get` | The named thing does not exist | Check `key`/`name`/`user`/`ref`; create it first |
| 403 from `passkey/register` or `passkey/sign` with an `allowed` list | The relying party (the application's domain) is not one this deployment signs for | Use a listed domain, or deploy your own copy of the API with `PasskeyRpIds` set |
| 404 from `passkey/sign` (`No passkey under this key fits`) | Wrong `key`, the passkey expired (30 days unused) or was deleted, or `allowCredentials` names a passkey this key does not hold | `passkey/list?key=…`; register again |
| 409 from `passkey/sign` with `candidates` | Several passkeys under the key fit a usernameless sign-in | Add `user=` or `credentialid=` |
| The application rejects every `passkey` credential | The `origin` is not the one it expects (most often: its pages are on a subdomain), or it requires attestation or particular authenticator models | Pass `origin=https://<the app's page host>`; attestation is always `none` |
| The application says the counter went backwards | Two virtual users signed in with the same device-bound (`synced=false`) passkey at once | Keep the default `synced=true`, or give each virtual user its own passkey |
| The application refuses every token from `jwt/sign` | It does not trust the key (wrong `kid`, issuer or JWKS address), or expects another `aud`, `alg` or claim | `jwt/verify?iss=…&aud=…`, and compare `header` and `claims` with a real token |
| The signing reference (`ref`) of a `jwt` key is lost | It is shown once and not stored | Save or create the key again |
| The `idp` sign-in page says the `redirect_uri` is not registered | It must match exactly: scheme, case, path, trailing slash | The page shows what was sent: pass that to `idp/clients/save?…&redirect=` |
| `invalid_client` from `idp/{id}/token` | Wrong secret, or the application is still using an old one | `idp/clients/save?…&newsecret=true`, and put the new secret in the application |
| The sign-in works but the application then refuses the user | The application's user mapping: a claim it needs is missing, or no user matches | Look at `idp/{id}/userinfo`; add the claim with `idp/users/save` |
| An `idp` sign-in says there is no such sign-in method | The user's own method, or the one chosen, was deleted or never saved | `idp/methods/list`; save it, or `idp/users/save?…&method=none` |
| 400 `error` mentions a parameter | Missing or malformed parameter | Read `hint`; check spelling; check required `*` params |
| 400 about `key` | Invalid characters, or starts with the wrong character | Letters, digits, `. _ - : @ + =` only; start with letter/digit/`+`; `+` as `%2B` |
| 412 from `perf/assert` | `strict=true` and a check failed | Read `checks` to see which |
| The `play=true` page shows a Play button instead of playing | The browser blocks sound until the visitor clicks something on the site | Click Play once; in automation start Chromium with `--autoplay-policy=no-user-gesture-required` |
| The transcript garbles speech that sounds fine | Wrong `hz` for raw samples (speech too fast or slow), or the wrong `language` | Play `playUrl` to check the speed; send the true sample rate; set `language` |
| 400 `'wait' is not a parameter of recon/expect` (or `strict`, `fields`, `status`…) | A `recon/get` URL was edited into `expect`/`confirm`, where every other parameter is a field | Remove the parameter |
| `mismatched`, and the only difference is a correlation id | It was sent as a field on both sides, so it is compared | Name it in `info=` on either side: `&info=correlationid` |
| 400 `info= cannot name …` | `info=` takes the names of other parameters, not values, and not `key`, `value`, … | `&correlationid=7f3c9a&info=correlationid` |
| 400 `key '…' already matches values with ignorecase=…` (or `already matches on the last 4 characters`) | The first write to the key chose another `ignorecase` or `suffix` | Use a new key, or `recon/clear` it first |
| 400 `key '…' was written by an earlier version of recon` | The key was made before recon matched by count | Use a new key, or `recon/clear` it |
| 400 `status 'outstanding' is now 'short'` (or `'unexpected'` → `'over'`) | `recon/list` lists groups by their state | Use `short`, `over`, or `unreconciled` for both plus `mismatched` |
| 404 from `recon/get?value=…` | No record has that match key — or the value differs in case/spaces on a case-sensitive key, or in the last N characters on a `suffix` key | Check the key and value; `ignorecase=true` for email addresses; add `wait=` to wait for it |
| 412 from `recon/get` | `strict=true` and not reconciled | Read the counts; `recon/list?status=unreconciled` |
| Almost everything `unexpected` and `outstanding`, little `matched` | The two sides send the value differently (case, spaces, `+` as a space, a prefix, a mask) | Send the same value on both sides; `ignorecase=true` for emails; `value64` for `+`; `suffix=N` when one side shows only the last N characters |
| A group is `short` with several `candidates` | Several records share the key and fewer confirmations arrived | One of the candidates is missing; the service cannot say which. Match on more characters if both sides have them |
| `reconciled: false` with `outstanding: 0` | Records are `mismatched` or `unexpected` (an `over` group: sent twice, or never submitted) — or nothing was expected at all | Read `mismatched`, `unexpected` and `expected`; consider `grace=` under load |
| `mismatched` where the values look the same | Text differs (`$120` vs `120`, `Lodged` vs `lodged`) — only numbers compare as numbers | Send the field in the same form on both sides |
| 400 from `perf/assert` naming a check | Unknown statistic or operator (e.g. `avglt`, `p95lte`) | Use `mean`, and `lt`/`le`/`gt`/`ge`/`eq` |
| 429 with `gatewayError: THROTTLED` | Too many requests | Back off and retry |
| 504 / timeout | Gateway 29 s limit | Keep `wait` ≤ 20 (≤ 25 for import) |
| 500 `Internal error` with a `requestId` | A fault in the service (its `code` says what kind) | Not fixable from the request; report the `requestId` to the operator |
| 200 but `exhausted: true` (or `empty: true` from `random`) | Queue empty or fully consumed | Push/receive more, or `reset`; for reusable data use `cyclepop` (recipe 4.9) |
| Two scripts end up on the same record with `cyclepop` | The pool is smaller than the number of records in use at once | Push more records (takes effect immediately) or add the lock guard — recipe 4.9 |
| `pop` says `exhausted` on a key that has records | `cyclepop` has been used on the same key (shared pointer) | Use one or the other on a key; `lists/reset` to start again |
| 400 `cannot be a record field` with a `reserved` list | Pushed a field named `key`, `index` or `createdTime` | Rename the field |
| 400 `'delimiter' must be comma, semicolon, tab or pipe` | Sent the character (`;`) instead of the word | Use `delimiter=semicolon` |
| 400 `Send the file as the request body OR pass ref, not both` | Import called with a body and a `ref` | Send one or the other |
| 404 `No csv upload '<ref>' for key` | Ref used with a different key or format, or older than 90 days | Use the ref with the key and format it was issued for |
| 422 `No records found. The key was left unchanged.` | CSV had a header but no rows, or JSON was empty | Fix the file; the queue is untouched |
| Import loaded fewer rows than expected | Rows skipped or the file was treated as one object | Read `skipped`, `warnings` and `shape` in the import response |
| Records vanished after an import | Import replaces the whole queue | Use `lists/push` to add, or import into a different key |
| S3 POST not 201 | Form parts out of order, `file` not last, or presigned URL older than 15 min | Fields first, file last; request a fresh `upload/url` |
| 200 but `locked: false` | Lock held by someone else | Retry with `wait` |
| Value arrives corrupted / with spaces | `+`, `&`, `%`, `#` in a query value | Use the `64` parameter or URL-encode |
| `webhook/list` with `since=1` and a big `limit` misses the first events | `list` returns at most 500, and always the newest | Use `webhook/pop` to step through every event oldest first |
| `webhook/pop` says `exhausted: true`, `pending: true` | An event arrived less than `settle` seconds ago | Call again with `wait=20`; nothing was consumed |

---

## 6. Old → v1 name mapping (for porting existing scripts)

| Old | v1 |
|---|---|
| `/data/new` | `lists/push` |
| `/data/pop` | `lists/pop` |
| `/data/get` | `lists/random` |
| `/data/list` | `lists/list` (variables now in `lists/vars/list`) |
| `/data/reset` | `lists/reset` |
| `/data/clear` | `lists/clear` |
| `/data/random` | `lists/codes` |
| `/data/savevariable` / `/data/getvariable` | `lists/vars/set` / `lists/vars/get` |
| `/data/updatecount` / `/data/getcount` | `lists/counters/add` / `lists/counters/get` |
| `/data/savecleanup` / `/data/getcleanup` / `/data/listcleanup` | `lists/cleanup/push` / `pop` / `list` |
| `/data/uploadcsv`, `/data/uploadjson` | `lists/upload?format=` |
| `/data/uploadurl` | `lists/upload/url` |
| `/data/importcsv`, `/data/importjson` | `lists/import?format=` |
| `/data/importstatus` | `lists/import/status` |
| `/name/get`, `/name/regions` | `names/get`, `names/regions` |
| `/lock/lock` | `lock/acquire` |
| `/lock/release?lockid=` | `lock/release?ref=` |
| `POST /webhook/webhook` | `webhook/receive` (any method) |
| `/webhook/list`, `/webhook/clear` | `webhook/list`, `webhook/clear` |
| `/totp/savesecret`, `/totp/getcode` | `totp/set`, `totp/get` |
| `/qr/get`, `/qr/svg`, `/qr/show` | `qr/get?format=json` / `svg` / `html` |
| `/perf/add` (`ts`) | `perf/add` (`time`) |
| `/perf/stats` (`from`, `to`) | `perf/stats` (`since`, `until`) |
| `/perf/series`, `/perf/assert`, `/perf/keys`, `/perf/clear`, `/perf/export` | same names |
| API-key authorizer | removed — no authentication in v1 |

---

## 7. Glossary

* **Namespace** — the `key` that keeps your data separate from everyone else's. Choose something unique to your project or run, e.g. `acme-checkout-run42`.
* **Consuming** — an action that hands an item out once and moves on (`pop`). `cyclepop` hands each item out once per pass, then goes round again. Non-consuming actions (`random`, `get`, `list`) can be repeated.
* **Pointer** — the position in a queue that `pop` and `cyclepop` read next (`nextPop` in `lists/list`). `reset` moves it back to 1; `clear` deletes the queue; `import` replaces the queue and resets the pointer.
* **Ref** — an opaque handle issued by the API (an import ref looks like `20261010T212514Z-pnnwps`). Copy it exactly; never construct one. Import refs are tied to one key and one format.
* **Reconciliation set** — a `recon` key: the values a test expects to be processed, and those it saw processed. One per run.
* **Match key** — what `recon` counts records under: the whole value, or its last N characters with `suffix=N`.
* **Group** — one match key in `recon` and every record that shares it: `matched`, `mismatched`, `reconciledByCount` (balances, but the pairing is unknown), `short` or `over`.
* **Outstanding / unexpected** — `recon` record counts: expected and not confirmed (total `shortBy`) / confirmed and not expected (total `overBy`).
* **Candidates** — the full values the expected side gave under a match key: for a short group, the records one of which is missing.
* **Processing lag** — in `recon`, the time from a key's first expectation to the confirmation that pairs it (`latencyMs`).
* **Passkey** — a key pair held by an authenticator for one site (relying party) and one user; the application keeps only the public key. `passkey` holds the private key for your script.
* **Relying party (rpId)** — the site a passkey belongs to, named by a domain (`testthis.now`). A passkey for one rpId is useless on any other.
* **Discoverable passkey** — one the authenticator can offer without being told the user name (a usernameless sign-in).
* **JWT (JSON Web Token)** — a set of claims (who the user is, for whom, until when) signed by an issuer. Anyone can read it; only the holder of the private key can make one.
* **JWKS** — the public keys an issuer publishes, by `kid`, so applications can check its tokens.
* **Identity provider (IdP)** — the service that signs users in for other applications. `idp` makes one for tests; the application that trusts it is the relying party, or client.
* **Epoch seconds** — whole seconds since 1970-01-01 UTC. `1760054400` is 2025-10-10 00:00:00 UTC. Not milliseconds.
* **Presigned POST** — a one-time S3 upload form returned by an `upload/url` action, for files too large to send in a request body.
* **Base64 (`64` suffix)** — safe encoding for values that would be mangled in a URL.
