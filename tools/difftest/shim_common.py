"""Forward Lambda proxy events to the Go standalone server."""
import base64, importlib.util, json, os, sys, urllib.parse, http.client

REAL = os.path.join(os.path.dirname(os.path.abspath(__file__)), 'realsrc')
PORT = int(os.environ.get('GO_PORT', '18081'))


def load_real(name):
    if REAL not in sys.path:
        sys.path.append(REAL)
    spec = importlib.util.spec_from_file_location('_real_' + name, os.path.join(REAL, name + '.py'))
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod


def forward(service, event):
    method = (event.get('httpMethod') or 'GET').upper()
    proxy = (event.get('pathParameters') or {}).get('proxy') or ''
    if service == 'discovery':
        path = '/' + proxy
    else:
        if not proxy:
            parts = (event.get('resource') or '').strip('/').split('/')
            proxy = '/'.join(parts[1:]) if len(parts) > 1 and '{' not in parts[-1] else ''
        path = '/v1/' + service + ('/' + proxy if proxy else '')
    qs = event.get('queryStringParameters') or {}
    query = '&'.join(urllib.parse.quote(str(k), safe='') + '=' + urllib.parse.quote(str(v), safe='')
                     for k, v in qs.items())
    url = urllib.parse.quote(path, safe='/') + ('?' + query if query else '')
    headers = {str(k): str(v) for k, v in (event.get('headers') or {}).items()}
    body = event.get('body')
    if body is not None:
        body = base64.b64decode(body) if event.get('isBase64Encoded') else body.encode('utf-8', 'surrogatepass')
        if event.get('isBase64Encoded') and not any(k.lower() == 'content-type' for k in headers):
            headers['Content-Type'] = 'application/octet-stream'
    conn = http.client.HTTPConnection('127.0.0.1', PORT, timeout=120)
    conn.putrequest(method, url, skip_host=True, skip_accept_encoding=True)
    if not any(k.lower() == 'host' for k in headers):
        conn.putheader('Host', 'api.example.com')
    for k, v in headers.items():
        conn.putheader(k, v)
    if body is not None:
        conn.putheader('Content-Length', str(len(body)))
    conn.endheaders(body)
    r = conn.getresponse()
    data = r.read()
    hdrs = {}
    for k, v in r.getheaders():
        if k.lower() in ('date', 'content-length', 'x-amzn-requestid', 'connection'):
            continue
        hdrs[k] = v
    ctype = r.getheader('Content-Type') or ''
    res = {'statusCode': r.status, 'headers': hdrs, 'body': data.decode('utf-8')}
    log = os.environ.get('CONTRACT_LOG')
    if log and service != 'discovery':
        p = '/' + '/'.join([service] + [x for x in proxy.lower().split('/') if x])
        with open(log, 'a', encoding='utf-8') as f:
            f.write(json.dumps({'path': p, 'method': method, 'status': res['statusCode'],
                                'headers': hdrs, 'body': res['body']}) + '\n')
    return res
