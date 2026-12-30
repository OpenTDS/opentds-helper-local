// Shim: forwards __SERVICE__ events to the Go standalone server.
const SERVICE = '__SERVICE__';
const real = SERVICE === 'lists' ? require('../realsrc/lists.js') : {};
const PORT = process.env.GO_PORT || '18081';
exports._t = real._t;
exports.handler = async (event) => {
  const method = String(event.httpMethod || 'GET').toUpperCase();
  let proxy = (event.pathParameters && event.pathParameters.proxy) || '';
  if (!proxy) {
    const res = String(event.resource || '').split('/').filter(Boolean);
    if (res.length > 1 && res[0].toLowerCase() === SERVICE && !res[res.length - 1].includes('{')) proxy = res.slice(1).join('/');
  }
  const qs = event.queryStringParameters || {};
  const q = Object.entries(qs).map(([k, v]) => encodeURIComponent(k) + '=' + encodeURIComponent(v == null ? '' : String(v))).join('&');
  const url = `http://127.0.0.1:${PORT}/v1/${SERVICE}${proxy ? '/' + proxy.split('/').map(encodeURIComponent).join('/') : ''}${q ? '?' + q : ''}`;
  const headers = { ...(event.headers || {}) };
  delete headers.Host; delete headers.host;
  let body;
  if (event.body !== null && event.body !== undefined) {
    body = event.isBase64Encoded ? Buffer.from(event.body, 'base64') : Buffer.from(event.body, 'utf8');
    if (event.isBase64Encoded && !Object.keys(headers).some((k) => k.toLowerCase() === 'content-type')) headers['Content-Type'] = 'application/octet-stream';
  }
  const r = await fetch(url, { method, headers, body: method === 'GET' || method === 'HEAD' ? undefined : body, redirect: 'manual' });
  const out = {};
  r.headers.forEach((v, k) => { if (!['date', 'content-length', 'x-amzn-requestid', 'connection', 'keep-alive'].includes(k)) out[k === 'www-authenticate' ? 'WWW-Authenticate' : k.split('-').map((p) => p[0].toUpperCase() + p.slice(1)).join('-')] = v; });
  return { statusCode: r.status, headers: out, body: await r.text() };
};
