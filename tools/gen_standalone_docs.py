"""Make the standalone build's discovery documents from the reference repo's.

    python tools/gen_standalone_docs.py reference/src internal/discovery/assets

The standalone executable leaves out mail, sms, voice and trace (they need
AWS), so its llms.txt, OpenAPI documents and landing page must not offer them.
This script takes the reference documents and removes every endpoint, recipe,
example and mention of those services, renumbers the guide's sections, and adds
the notes about what is different in the standalone edition. Every edit is
checked: if the reference text it expects has changed, the script stops, so a
newer reference is never silently half-converted.
"""
import json
import os
import re
import sys

EXCLUDED = ('mail', 'sms', 'voice', 'trace')
REPO = 'https://github.com/OpenTDS/opentds-helper-apis'
ENDPOINT = re.compile(r'\b(mail|sms|voice|trace)/[a-z]')


def once(text, old, new, label=''):
    n = text.count(old)
    if n != 1:
        sys.exit(f'{label}: expected exactly one match, found {n}:\n{old[:200]}')
    return text.replace(old, new)


def apply(text, edits, label):
    for old, new in edits:
        text = once(text, old, new, label)
    return text


# --------------------------------------------------------------------- llms.txt

LLMS_DROP_SECTIONS = ['### 3.4 `mail`', '### 3.5 `sms`', '### 3.11 `voice`', '### 3.13 `trace`',
                      '### 4.2 ', '### 4.3 ', '### 4.8 ', '### 4.10 ', '### 4.11 ',
                      '### 4.15 ', '### 4.16 ', '### 4.17 ']

LLMS_NOTE = f'''Base URL: `{{BASE_URL}}`

> **This is the standalone edition.** It is one executable that runs on one machine and keeps everything in memory. Every service in this file answers exactly as the deployed API does. It has no email (`mail`), text messages (`sms`), voice (`voice`) or tracing (`trace`): those need AWS, they are not described here, and they answer HTTP 501 in this edition. Data is lost when the executable stops unless it was started with `-save`, or exported from `{{ROOT_URL}}/_local/export` and loaded again with `-load`. For messaging, voice, or an API that other machines and teams can reach, deploy the full version: {REPO}.
'''

LLMS_EDITS = [
    ('queues of test data, throwaway email inboxes, SMS capture, webhook capture, locks, TOTP codes, passkey sign-ups and sign-ins, signed JSON Web Tokens, QR codes, realistic personas, performance statistics, reconciliation of what a test submitted against what was processed, and both halves of a spoken conversation with a voice interface: saying things to it, and hearing what it says back.',
     'queues of test data, webhook capture, locks, TOTP codes, passkey sign-ups and sign-ins, signed JSON Web Tokens, QR codes, realistic personas, performance statistics, and reconciliation of what a test submitted against what was processed.'),
    ('Base URL: `{BASE_URL}`\n', LLMS_NOTE),
    ('* Services: `lists`, `names`, `lock`, `mail`, `sms`, `webhook`, `totp`, `passkey`, `jwt`, `idp`, `qr`, `perf`, `recon`, `voice`, `health`, `trace`.',
     '* Services: `lists`, `names`, `lock`, `webhook`, `totp`, `passkey`, `jwt`, `idp`, `qr`, `perf`, `recon`, `health`.'),
    ('* Sixteen endpoints also accept a request body with POST: `lists/import`, `mail/send`, `mail/attachments/save`, `passkey/register`, `passkey/sign`, `jwt/keys/save`, `jwt/sign`, `jwt/verify`, `idp/users/save`, `recon/expect`, `recon/confirm`, `voice/say`, `voice/save`, `voice/listen`, `voice/find`, `voice/compare`.',
     '* Nine endpoints also accept a request body with POST: `lists/import`, `passkey/register`, `passkey/sign`, `jwt/keys/save`, `jwt/sign`, `jwt/verify`, `idp/users/save`, `recon/expect`, `recon/confirm`.'),
    ('* `sms/receive` is POST only and needs a secret header (see Section 3.5). Normal callers never use it.\n', ''),
    ('* The single exception is `sms/receive`, which requires the `X-Device-Key` header. Only registered capture handsets have that key.\n', ''),
    ('| `address` | An email address. This is the mail catcher\'s namespace. Case-insensitive. |\n', ''),
    ('an import reference, a received-attachment reference, a lock reference, a generated utterance (`v…`), a listening (`h…`), a key',
     'an import reference, a lock reference, a key'),
    (' Default 0, except `voice/listen`, `voice/find` and `voice/compare`, where it is 20: they have nothing to return until the audio is transcribed.', ' Default 0.'),
    ('`sms/get` and `webhook/list` also take epoch milliseconds', '`webhook/list` also takes epoch milliseconds'),
    ('`json`, `csv`, `svg`, `html`, `text`; for `voice`, the audio format (`mp3`, `wav`, `pcm`, …).', '`json`, `csv`, `svg`, `html`, `text`.'),
    ('| `url` / `view` / `download` | Booleans on the actions that return a file (`mail/attachments/get`, `voice/say`, `voice/get`): a presigned URL instead of base64, or a redirect to the file itself. `voice` also has `play`: a web page that plays the audio by itself. |\n', ''),
    ('| `send` / `receive` | Outbound / inbound message. |', '| `receive` | The inbound target your application calls (`webhook/receive`). |'),
    ('without its password, or with the wrong one → the same **422**.', 'without its password, or with the wrong one → **422** with `passwordRequired` or `passwordIncorrect`.'),
    ('| `save` | Store a file, a private key', '| `save` | Store a private key'),
    ('| `say` | Turn text into spoken audio (`voice` only). The same request always returns the same stored audio. |\n', ''),
    ('| `listen` | Turn audio into the words spoken in it (`voice` only). The same audio is transcribed once. |\n', ''),
    ('| `find` | Search inside stored content: a file\'s text, or the words heard in audio. |\n', ''),
    ('| `compare` | How alike two stored things are: two files, or what was heard and what was expected. |\n', ''),
    ('| `text` | Extract the text of a stored file. |\n', ''),
    ('`export`, `voices`, `tags`) simply', '`export`) simply'),
    ('`mail/pop` and `webhook/pop` return `200` with `"exhausted": true` and `"body": null`; `sms/get` returns `200` with `"found": false`.',
     '`webhook/pop` returns `200` with `"exhausted": true` and `"body": null`.'),
    ('* Audio that is still being transcribed: `voice/listen`, `voice/find` and `voice/compare` return `200` with `"pending": true`. Ask again until it is `false`.\n', ''),
    ('* Words that were not said: `voice/find` returns `200` with `"found": false`; a `voice/compare` below `min` returns `200` with `"pass": false`.\n', ''),
    ('(`lists/vars/get`, `totp/get`, `mail/attachments/get`, `passkey/get`,', '(`lists/vars/get`, `totp/get`, `passkey/get`,'),
    ('* Not permitted (`mail/send` with a `from` outside the mail domain or a `to` that is not allowed; `sms/send` to an unregistered number; `sms/mocksend` to a registered one; a `passkey` call for a relying party not on the deployment\'s list)',
     '* Not permitted (a `passkey` call for a relying party not on the deployment\'s list)'),
    ('* Too fast (`sms/send` more than once per 10 s per handset) → **429** with `retryAfterSeconds`.\n', ''),
    ('* A password-protected PDF opened without the right password → **422** with `passwordRequired` or `passwordIncorrect`.\n', ''),
    ('* `voice/say` with `strict=true` and a tag the engine cannot render → **422** with the `tags` that would not be heard.\n', ''),
    ('* `voice/say` needing new synthesis after the deployment\'s daily budget is used up → **429** with `budgetExhausted: true` (audio already stored still works). `voice/listen` has a daily budget of its own, with the same 429.\n', ''),
    ('* Audio the transcriber cannot make words of (`voice/listen`, `voice/find`, `voice/compare`) → **422** with `state: "failed"` and the reason in `detail`.\n', ''),
    ('* Audio in a format `voice/listen` does not take (Ogg, FLAC, WebM, M4A, AMR) → **400** with `detected` and a `hint` on converting it.\n', ''),
    ('(up to 50 MB for list imports, 100 MB for mail attachments)', '(up to 50 MB for list imports)'),
    ('* Received email and its attachments are kept 7 days; uploaded import files 90 days; raw `perf` points 7 days; locks at most 60 s; generated `voice` utterances 30 days after their last use; a `recon` key 30 days after its first write; a passkey 30 days after its last use; audio given to `voice/listen`, and its words, 30 days. Lists, variables, counters, the cleanup register, TOTP secrets, `jwt` keys, `idp` providers, saved attachments and saved audio do not expire.',
     '* Uploaded import files are kept 90 days; raw `perf` points 7 days; locks at most 60 s; a `recon` key 30 days after its first write; a passkey 30 days after its last use. Lists, variables, counters, the cleanup register, TOTP secrets, `jwt` keys and `idp` providers do not expire.'),
    ('* One `voice/say` utterance is at most 3000 characters. Audio POSTed to `voice/listen` is at most 4096 KB (about 87 s of 24 kHz samples, 131 s at 16 kHz; much longer as MP3).\n', ''),
    # health
    ('"region": "us-west-1", "baseUrl": "{BASE_URL}", "mailDomain": "{MAIL_DOMAIN}",\n  "services": ["lists", "names", "lock", "mail", "sms", "webhook", "totp", "qr", "perf", "recon", "voice", "health", "trace"],',
     '"region": "us-west-1", "baseUrl": "{BASE_URL}", "mailDomain": "{MAIL_DOMAIN}",\n  "services": ["lists", "names", "lock", "webhook", "totp", "passkey", "qr", "perf", "recon", "health"],'),
    ('"lastCheck": { "status": "ok", "summary": "11 of 11 probes passed",', '"lastCheck": { "status": "ok", "summary": "9 of 9 probes passed",'),
    ('Both health actions also return `traceId`, `traceSampled` and `traceUrl`: this request\'s trace as a public page (`trace/get?…&format=html` — no sign-in), with `traceDataUrl` the same as JSON and `traceConsoleUrl` the AWS console view for whoever operates the deployment. The trace is written as the request finishes, so it appears a few seconds after the response; the page waits for it. These are `null`, with `traceComment`, when the deployment has tracing switched off.',
     'Both health actions also return `traceId`, `traceSampled`, `traceUrl`, `traceDataUrl` and `traceConsoleUrl`. The standalone edition has no tracing, so the URLs are always `null`, with `traceComment` saying why.'),
    ('  "summary": "11 of 11 probes passed",', '  "summary": "9 of 9 probes passed",'),
    ('    "mail":  { "status": "ok", "checked": "send (SES), receive (MX, receipt rule, S3, parser), pop, attachment find", "deliveryMs": 4310, "elapsedMs": 5120, "requests": 5, "build": "20261120.0412" }',
     '    "passkey": { "status": "ok", "checked": "register, sign, signature verified (ES256), counter, clear", "elapsedMs": 40, "requests": 4, "build": "20261120.0412" }'),
    ('  "functionsChecked": 15,', '  "functionsChecked": 0,'),
    ('`perf` the stats of 1..10; `recon` two expectations and two confirmations (one differing only in case, on a case-sensitive key) counted by `recon/get`; `mail` a real send to this domain\'s catcher, delivered through SES inbound, popped, and its attachment searched; `sms` a mock text (no real text is sent); `voice` the Polly voice list, a stored utterance, and `voice/find` listening to that utterance (Amazon Transcribe) for its words — `listen` says what was heard, or that listening is switched off. On the first check after a deploy the voice probe can be `timeout` with a hint while that utterance is transcribed for the first time; the next check reads the stored transcript.',
     '`passkey` a registration and a sign-in whose signature is verified; `perf` the stats of 1..10; `recon` two expectations and two confirmations (one differing only in case, on a case-sensitive key) counted by `recon/get`.'),
    ('`checkTraceUrl` (page) and `checkTraceDataUrl` (JSON) are the trace of the run that produced the result: the health function and every probe request it made, in one trace, so a slow or failed probe can be followed into the service that caused it. It equals `traceUrl` when `cached` is `false`; for a cached result `traceUrl` is just this request (a read of the stored result).\n\n', ''),
    (' A mail failure with a hint about the receipt rule means sending works but inbound mail is not arriving.', ''),
    # recon
    ('`recon/confirm` records that a record was **seen processed** — in an email caught with `mail/pop`, a text, a webh',
     '`recon/confirm` records that a record was **seen processed** — in a webh'),
    ('3. For each record the test sees processed (an email caught by mail/pop, a webhook,', '3. For each record the test sees processed (a captured webhook,'),
    ('with `webhook/pop` — the same way `mail/pop` reads an inbox.', 'with `webhook/pop`.'),
    ('Notes: like `mail/pop`, each event is handed out', 'Notes: each event is handed out'),
    ('If this file says the parameter is `address`, do not try `email`.', 'If this file says the parameter is `ref`, do not try `id`.'),
    ('| 400 `The body is not audio this service can read` |', '| DROP |'),
    # troubleshooting
    ('| 404 on `vars/get`, `totp/get`, `attachments/get` |', '| 404 on `vars/get`, `totp/get`, `passkey/get` |'),
    ('| 200 but `exhausted: true` (or `empty: true` from `random`, `found: false` from `sms/get`) | Queue/inbox empty or fully consumed | Push/receive more,',
     '| 200 but `exhausted: true` (or `empty: true` from `random`) | Queue empty or fully consumed | Push/receive more,'),
    ('| 422 `passwordRequired` / `passwordIncorrect` | Protected PDF | Pass `password` or `password64` |\n', ''),
    ('| Search in attachment finds nothing |', '| DROP |'),
    ('| Browser asks for the PDF\'s password after `get?view=true` |', '| DROP |'),
    ('| Saved PDF downloads as a nameless binary / `view=true` saves instead of opening |', '| DROP |'),
    ('| `compare` says `same: true` but `sameBytes: false` |', '| DROP |'),
    # glossary
    ('the `key` (or `address` for mail) that keeps', 'the `key` that keeps'),
    ('(an import ref looks like `20261010T212514Z-pnnwps`, an utterance ref like `v7k2m9q4x1ab`)', '(an import ref looks like `20261010T212514Z-pnnwps`)'),
    ('* **Utterance** — one piece of generated speech from `voice/say`, stored under its `ref`. The same request is always the same utterance.\n', ''),
    ('* **Tag** — a direction in square brackets inside `voice/say` text, e.g. `[anxious]` or `[pause]`. Never spoken.\n', ''),
    ('* **Registered handset** — a real phone running the capture app, able to receive real texts and post them to `sms/receive`.\n', ''),
    ('* **Mocked** — an SMS that was simulated with `sms/mocksend` rather than received by a handset.\n', ''),
]

# Rows of tables (Which endpoint do I need?, Where the answer is, Errors, the old
# name mapping) that are only about a left-out service are dropped whole.
ROW_DROP = re.compile(r'`(mail|sms|voice|trace)/|`/(email|sms)/|POST /sms/|^\| DROP \||`voice/')


def headings(lines):
    """(index, level, text) of every Markdown heading outside fenced code."""
    out, fence = [], False
    for i, ln in enumerate(lines):
        if ln.startswith('```'):
            fence = not fence
            continue
        m = re.match(r'(#{1,6}) ', ln)
        if m and not fence:
            out.append((i, len(m.group(1)), ln))
    return out


def drop_sections(text):
    lines = text.split('\n')
    hs = headings(lines)
    kill = set()
    for k, (i, lvl, ln) in enumerate(hs):
        if any(ln.startswith(p) for p in LLMS_DROP_SECTIONS):
            end = len(lines)
            for j, l2, _ in hs[k + 1:]:
                if l2 <= lvl:
                    end = j
                    break
            kill.update(range(i, end))
    found = sum(1 for _, _, ln in hs if any(ln.startswith(p) for p in LLMS_DROP_SECTIONS))
    if found != len(LLMS_DROP_SECTIONS):
        sys.exit(f'llms: expected {len(LLMS_DROP_SECTIONS)} sections to drop, found {found}')
    return '\n'.join(l for n, l in enumerate(lines) if n not in kill)


def renumber(text):
    """Number sections 3.x and recipes 4.x consecutively again, and every reference to them."""
    mapping = {}
    for top in ('3', '4'):
        n = 0
        for m in re.finditer(rf'^### {top}\.(\d+) ', text, re.M):
            n += 1
            mapping[f'{top}.{m.group(1)}'] = f'{top}.{n}'

    def heading(m):
        return f'### {mapping[m.group(1)]} '
    text = re.sub(r'^### ([34]\.\d+) ', heading, text, flags=re.M)

    def ref(m):
        old = m.group(2)
        if old not in mapping:
            sys.exit(f'llms: reference to a removed section: {m.group(0)}')
        return m.group(1) + mapping[old]
    text = re.sub(r'((?:[Rr]ecipes? |llms\.txt |[Ss]ection |the end of |\* in |\*Large runs\* in |: |sign-in — ))([34]\.\d+)\b', ref, text)
    return text, mapping


def llms(src):
    text = apply(src, LLMS_EDITS, 'llms').replace('run42-sms', 'run42-orders')
    text = drop_sections(text)
    lines = [ln for ln in text.split('\n') if not (ln.startswith('|') and ROW_DROP.search(ln))]
    text = '\n'.join(lines)
    text = re.sub(r'\n---\n\n---\n', '\n---\n', text)
    text, mapping = renumber(text)
    return text, mapping


# --------------------------------------------------------------------- OpenAPI

TRACE_NULL = ('traceUrl', 'traceDataUrl', 'traceConsoleUrl', 'checkTraceUrl', 'checkTraceDataUrl')


def openapi(raw, mapping):
    d = json.loads(raw)
    d['paths'] = {p: v for p, v in d['paths'].items() if p.strip('/').split('/')[0] not in EXCLUDED}
    d['tags'] = [t for t in d['tags'] if t['name'] not in EXCLUDED]
    d['components'].get('securitySchemes', {}).pop('smsDeviceKey', None)
    while True:  # drop components nothing refers to any more
        refs = json.dumps(d)
        gone = [(sec, name) for sec, items in d['components'].items() if sec != 'securitySchemes'
                for name in items if f'"#/components/{sec}/{name}"' not in refs]
        if not gone:
            break
        for sec, name in gone:
            del d['components'][sec][name]

    info = d['info']
    info['description'] = once(info['description'],
                               'locks, an email catcher and sender with attachment search, a webhook catcher, TOTP codes, a passkey (WebAuthn) authenticator, signed JSON Web Tokens with their JWKS and OpenID Connect discovery, OpenID Connect identity providers with users and a sign-in page, QR codes, performance statistics, reconciliation of submitted against processed records and spoken utterances for voice interfaces, plus',
                               'locks, a webhook catcher, TOTP codes, a passkey (WebAuthn) authenticator, signed JSON Web Tokens with their JWKS and OpenID Connect discovery, OpenID Connect identity providers with users and a sign-in page, QR codes, performance statistics and reconciliation of submitted against processed records, plus', 'openapi info')
    info['description'] = once(info['description'], 'no authentication (except the SMS capture app\'s device key).', 'no authentication.', 'openapi info')
    info['description'] = ('Standalone edition: one executable, all in memory, without the mail, sms, voice and trace '
                           f'services (they need AWS and answer 501 here; deploy the full version from {REPO} for them). '
                           + info['description'])

    def fix(o):
        if isinstance(o, dict):
            for k in list(o):
                v = o[k]
                if k in TRACE_NULL and isinstance(v, str) and ('/trace/get' in v or 'console.aws' in v):
                    o[k] = None
                    if k == 'traceUrl' and 'traceComment' not in o:
                        o['traceComment'] = 'this request was not traced: the standalone build has no tracing (the trace service needs AWS X-Ray)'
                elif k == 'services' and isinstance(v, list) and 'mail' in v:
                    o[k] = ['lists', 'names', 'lock', 'webhook', 'totp', 'passkey', 'qr', 'perf', 'recon', 'health']
                elif k == 'services' and isinstance(v, dict) and 'mail' in v:
                    v.pop('mail')
                elif k == 'summary' and v == '11 of 11 probes passed':
                    o[k] = '9 of 9 probes passed'
                elif k == 'functionsChecked' and isinstance(v, int):
                    o[k] = 0
                elif k == 'traceSampled' and v is True:
                    o[k] = False
                else:
                    o[k] = fix(v)
            return o
        if isinstance(o, list):
            return [fix(v) for v in o]
        if isinstance(o, str):
            return fix_text(o, mapping)
        return o
    d = fix(d)
    out = json.dumps(d, indent=1, ensure_ascii=False) + '\n'
    left = ENDPOINT.findall(out)
    if left:
        sys.exit(f'openapi: still mentions {sorted(set(left))}')
    return out


TEXT_EDITS = [
    (' - from the system under test, an email caught with mail/pop, a text, a webhook, a lookup.', ' - from the system under test, a webhook, a lookup.'),
    (' traceUrl is this request\'s X-Ray trace as a public page (no sign-in); it appears a few seconds after the response, and the page waits for it.',
     ' The standalone edition has no tracing, so traceUrl is always null.'),
    (', perf (stats of 1..10), mail (a real send to this domain\'s catcher, delivery through SES inbound, pop, and a search of its attachment), sms (a mock text - no real text is sent) and voice (Polly voices, a stored utterance, and voice/find listening to that utterance through Amazon Transcribe for its words; transcribed once, then read from storage, so it is free after the first check).',
     ', passkey (register, sign, signature verified), perf (stats of 1..10) and recon (expect, confirm, get).'),
    (' traceUrl is this request\'s X-Ray trace as a public page (no sign-in); checkTraceUrl is the trace of the run that produced the result (the same unless cached), which holds the health function and every probe request it made. Traces appear a few seconds after the response.',
     ' The standalone edition has no tracing, so the trace URLs are always null.'),
    ('One probe per service: lists, names, lock, mail, sms, webhook, totp, qr, perf, voice.', 'One probe per service: lists, names, lock, webhook, totp, passkey, qr, perf, recon.'),
    ('This request\'s trace as a public page (trace/get?format=html; no sign-in). The trace is written as the request finishes; the page waits for it. null when not traced.',
     'Always null: the standalone edition has no tracing.'),
    ('The same trace as JSON (trace/get).', 'Always null: the standalone edition has no tracing.'),
    ('The trace of that check run (public page).', 'Always null: the standalone edition has no tracing.'),
    ('That run\'s trace as a public page: the health function and every probe request it made, in one trace. Equals traceUrl when cached is false.',
     'Always null: the standalone edition has no tracing.'),
    ('That run\'s trace as JSON.', 'Always null: the standalone edition has no tracing.'),
    ('run42-sms', 'run42-orders'),
]


def fix_text(s, mapping):
    for old, new in TEXT_EDITS:
        s = s.replace(old, new)

    def ref(m):
        return m.group(1) + mapping.get(m.group(2), m.group(2))
    return re.sub(r'(llms\.txt recipe )(4\.\d+)', ref, s)


# --------------------------------------------------------------------- landing page

def cut(text, start, end, label):
    """Remove from the line holding start up to (not including) the line holding end."""
    i = text.find(start)
    if i < 0 or text.find(start, i + 1) >= 0:
        sys.exit(f'{label}: start marker not found once: {start}')
    i = text.rfind('\n', 0, i) + 1
    j = text.find(end, i + len(start))
    if j < 0:
        sys.exit(f'{label}: end marker not found: {end}')
    j = text.rfind('\n', 0, j) + 1
    return text[:i] + text[j:]


SITE_NOTE = f'''  <section id="standalone">
    <div class="callout">
      <h2>This is the standalone edition</h2>
      <p>You are using the standalone build of the Test Helper API: a single executable that runs on this
        machine and keeps everything in memory. The services below answer exactly as the deployed API does, but
        some things only the full version on AWS can do.</p>
      <ul>
        <li><strong>No messaging or voice.</strong> Email (<code>mail</code>), text messages (<code>sms</code>),
          spoken audio (<code>voice</code>) and request tracing (<code>trace</code>) need AWS services. They are
          left out of this edition: their URLs answer HTTP 501, and this page, the guide and the OpenAPI documents
          do not describe them.</li>
        <li><strong>Only as far as this machine reaches.</strong> The API is served at <code>{{BASE_URL}}</code>.
          An application under test can only reach it if it can reach this machine: a cloud-hosted
          application, a third-party webhook sender or another team's pipeline usually cannot.</li>
        <li><strong>Memory, not a database.</strong> Data is lost when the executable stops, unless it was
          started with <code>-save</code> or exported from <a href="{{ROOT_URL}}/_local/export">/_local/export</a>
          and loaded again with <code>-load</code>. A single process also has a single machine's capacity.</li>
        <li><strong>No AWS limits.</strong> There is no throttling, no sign-in in front of it and no 29-second
          gateway timeout. Upload URLs (<code>lists/upload/url</code>) point at this executable instead of an S3
          bucket.</li>
      </ul>
      <p style="margin-bottom:0">If your tests need email, text messages or voice, or the helper APIs must be
        reachable beyond this machine, shared by a team or sized for load tests, we recommend downloading the full
        version and deploying it to your own AWS account: <a href="{REPO}">{REPO}</a>.</p>
    </div>
  </section>

'''

EXAMPLES_NOTE = f'''    <p class="note">Standalone edition: there are no <code>mail</code>, <code>sms</code>, <code>voice</code> or
      <code>trace</code> examples, because those services need AWS. For them, deploy the full version from
      <a href="{REPO}">{REPO}</a>.</p>
'''

SITE_EDITS = [
    ('test-data queues, an email catcher, TOTP codes, webhook capture,', 'test-data queues, TOTP codes, webhook capture,'),
    ('<a href="#how">How it works</a>', '<a href="#standalone">Standalone edition</a><a href="#how">How it works</a>'),
    ('<a href="#open">Open use &amp; your own copy</a><a href="#email">Email policy</a>', '<a href="#open">Open use &amp; your own copy</a>'),
    ('''    <p class="status-line">Open source under the MIT License &middot;
      <a href="https://github.com/OpenTDS/opentds-helper-apis">get the full source on GitHub and deploy your own copy</a></p>''',
     f'''    <p class="status-line">Standalone edition &middot; running on this machine, in memory &middot;
      <a href="#standalone">what is different</a> &middot; <a href="{REPO}">full version</a></p>'''),
    ('''    <p class="lede">Catch the email an application sends, answer its MFA prompt, share test data between
      virtual users, prove a webhook fired, and gate a build on response times.''',
     '''    <p class="lede">Answer an application's MFA prompt, sign in with a passkey, share test data between
      virtual users, prove a webhook fired, and gate a build on response times.'''),
    ('  <section id="how">\n', SITE_NOTE + '  <section id="how">\n'),
    ('Calls that wait for something (an email, a webhook, a lock)', 'Calls that wait for something (a variable, a webhook, a lock)'),
    ('''    <h2>A worked example: sign-up with email verification and MFA</h2>''', '''    <h2>A worked example: sign-up with MFA</h2>'''),
    ('''      <li>Wait for the verification email and read the code or link from its body:<br>
        <code>{BASE_URL}/mail/pop?address=signup-7q2k9zx4m1@{MAIL_DOMAIN}&amp;wait=20</code></li>
''', ''),
    ('''        journeys, email verification, multi-factor login, documents and integrations''', '''        journeys, multi-factor login, passkeys and integrations'''),
    ('''      <p>Script a journey against one of them using <code>mail/pop</code> to catch its emails,
        <code>totp</code> to answer''', '''      <p>Script a journey against one of them using <code>totp</code> to answer'''),
    ('''      <div class="card">
        <h3>Get the source on GitHub</h3>
        <p>Everything needed to deploy the entire stack is in the
          <a href="https://github.com/OpenTDS/opentds-helper-apis">OpenTDS/opentds-helper-apis</a> repository, under the MIT License: the CloudFormation
          template, the function code for every service, the deployment script and the documentation —
          including the guide for AI assistants. The README has the prerequisites and deployment steps.</p>
      </div>''',
     f'''      <div class="card">
        <h3>Download the full version</h3>
        <p>All of the source files needed to deploy the entire stack, including the services this standalone
          edition leaves out, are at <a href="{REPO}">{REPO}</a>: the CloudFormation template, the function
          code for every service, the deployment script and the documentation.</p>
      </div>'''),
    ('''        or an email address on this domain can read what is stored under it.''', '''        can read what is stored under it.'''),
    ('''      <p>Text messages: real texts are only accepted from registered capture handsets that hold the
        device key, and real sends only go to those handsets. Anyone who knows a handset's number can read
        its recent texts, so they are test SIMs only.</p>
''', ''),
    ('''Stored data expires: received email after 7 days, captured
        webhooks after 30 days, uploaded import files after 90 days. Don't use the email service to contact
        anyone outside your own test environment.</p>''', '''Stored data expires: captured
        webhooks after 30 days, uploaded import files after 90 days.</p>'''),
    ('''      next one returns. Where a call needs a POST, a button sends it from this page and shows the answer.</p>
''', '''      next one returns. Where a call needs a POST, a button sends it from this page and shows the answer.</p>
''' + EXAMPLES_NOTE),
    ("['run key', S.key], ['email', S.email], ['inbox', S.inbox], ['sender', S.sender], ['user', S.user], ['mock phone', S.mockNumber]]);",
     "['run key', S.key], ['email', S.email], ['user', S.user]]);"),
    ("['Actions for one service', '', 'mail', function () { return null; }],", "['Actions for one service', '', 'lists', function () { return null; }],"),
    ('Left and right markers, as for mail attachments.', 'Left and right markers.'),  # inside voice, removed below
    ('Test Helper API v1 ·\n    <a href="https://github.com/OpenTDS/opentds-helper-apis">Source on GitHub</a> ·',
     'Test Helper API v1 (standalone edition) ·\n    <a href="' + REPO + '">Full version on GitHub</a> ·'),
]


def site(src):
    text = apply(src, SITE_EDITS, 'site')
    for svc in ('mail', 'sms', 'voice', 'trace'):  # the service cards
        text = cut(text, f'        <h3><code>{svc}</code></h3>', '      <div class="card">' if svc != 'trace' else '    </div>\n  </section>', 'site card ' + svc)
        # cut() left the card's opening <div class="card"> line: remove it
    text = re.sub(r'      <div class="card">\n(?=      <div class="card">|    </div>\n  </section>)', '', text)
    text = cut(text, '  <section id="email">', '  <section id="use">', 'site email section')
    for sec in ('mail', 'sms', 'voice'):  # the live examples
        text = cut(text, f"      {{ id: '{sec}', title: '{sec}',", '      { id: ', 'site examples ' + sec)
    left = ENDPOINT.findall(text)
    if left:
        sys.exit(f'site: still mentions {sorted(set(left))}')
    return text


def main():
    src, out = sys.argv[1], sys.argv[2]

    def read(name):
        with open(os.path.join(src, name), encoding='utf-8', newline='') as f:
            t = f.read()
        if '\r' in t:
            sys.exit(f'{name} has CRLF line endings: check the reference out with core.autocrlf=false')
        return t

    def write(name, text):
        with open(os.path.join(out, name), 'w', encoding='utf-8', newline='') as f:
            f.write(text)

    text, mapping = llms(read('discovery_llms.md'))
    left = ENDPOINT.findall(text)
    if left:
        sys.exit(f'llms: still mentions {sorted(set(left))}')
    write('discovery_llms.md', text)
    for name in ('discovery_openapi.json', 'discovery_openapi30.json'):
        write(name, openapi(read(name), mapping))
    write('discovery_site.html', site(read('discovery_site.html')))
    print('sections renumbered:', ', '.join(f'{k}->{v}' for k, v in mapping.items() if k != v))


if __name__ == '__main__':
    main()
