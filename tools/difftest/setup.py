"""Build a copy of the reference test suite whose handlers call the Go executable.

    python tools/difftest/setup.py reference OUTDIR

OUTDIR then holds tests/ (the reference suites), realsrc/ (the reference code,
used for test helpers only) and src/ (shims: every handler(event) is sent as an
HTTP request to the executable on GO_PORT, default 18081). Start the executable
with the settings the suites expect, then run them:

    helperapi -port 18081 -base-url https://api.example.com/v1 -mail-domain example.com
    helperapi -port 18082 -base-url https://api.example.com/v1 -passkey-rpids "testthis.now, *.example.org"
    helperapi -port 18083 -base-url https://api.example.org/v1 -mail-domain example.org
    cd OUTDIR
    GO_PORT=18081 python -m pytest tests/test_names.py tests/test_lock.py tests/test_webhook_totp.py \
        tests/test_qr.py tests/test_perf.py tests/test_recon.py tests/test_zz_contract.py
    GO_PORT=18082 python -m pytest tests/test_passkey.py
    GO_PORT=18083 python -m pytest tests/test_discovery.py
    cd tests/node && npm install && PYTHON=<python with moto[server]> GO_PORT=18081 node --test lists.test.js jwt.test.js idp.test.js

Every test resets the executable's memory first (POST /_local/reset), so run the
suites against a server holding nothing you want to keep. Tests that reach into
the reference code's internals (monkeypatching constants, writing to DynamoDB
directly, faking the clock) cannot affect the executable and are expected to fail.
"""
import os
import shutil
import sys

ref, out = sys.argv[1], sys.argv[2]
here = os.path.dirname(os.path.abspath(__file__))
if os.path.exists(out):
    sys.exit(f'{out} exists')
os.makedirs(os.path.join(out, 'src'))
shutil.copytree(os.path.join(ref, 'tests'), os.path.join(out, 'tests'))
shutil.copytree(os.path.join(ref, 'src'), os.path.join(out, 'realsrc'))
shutil.copytree(os.path.join(ref, 'tools'), os.path.join(out, 'tools'))
shutil.copy(os.path.join(ref, 'template.yaml'), out)
shutil.copy(os.path.join(here, 'shim_common.py'), out)
for name in os.listdir(os.path.join(ref, 'src')):
    p = os.path.join(ref, 'src', name)
    if name.endswith('.py') or name == '__pycache__':
        continue
    if name in ('lists.js', 'jwt.js', 'idp.js'):
        with open(os.path.join(here, 'node_shim.js'), encoding='utf-8') as f:
            shim = f.read().replace('__SERVICE__', name[:-3])
        with open(os.path.join(out, 'src', name), 'w', encoding='utf-8') as f:
            f.write(shim)
    elif os.path.isfile(p):
        shutil.copy(p, os.path.join(out, 'src', name))
for m in ('lock', 'names', 'webhook', 'totp', 'passkey', 'qr', 'perf', 'recon', 'health', 'discovery'):
    with open(os.path.join(out, 'src', m + '.py'), 'w', encoding='utf-8') as f:
        f.write(f'''import sys as _sys, os as _os
_sys.path.insert(0, _os.path.dirname(_os.path.dirname(_os.path.abspath(__file__))))
import shim_common as _shim
_real = _shim.load_real('{m}')
globals().update({{k: v for k, v in _real.__dict__.items() if not k.startswith('__')}})
def handler(event, context):
    return _shim.forward('{m}', event)
''')
with open(os.path.join(out, 'tests', 'conftest.py'), 'a', encoding='utf-8') as f:
    f.write('''

import sys as _s, urllib.request as _ur, pytest as _pytest
_s.path.append(os.path.join(os.path.dirname(os.path.dirname(os.path.abspath(__file__))), "realsrc"))


@_pytest.fixture(autouse=True)
def _go_reset():
    port = os.environ.get('GO_PORT', '18081')
    _ur.urlopen(_ur.Request('http://127.0.0.1:%s/_local/reset' % port, data=b'', method='POST')).read()
    yield
''')
print('ready:', out)
