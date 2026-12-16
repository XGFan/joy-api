const http = require('node:http');
const spec = require('../internal/render/testdata/compatible.json');
spec.servers = [{ url: 'http://127.0.0.1:18181' }];

const hostile = structuredClone(spec);
hostile.info.description = 'Untrusted description\n\n<img src=x onerror="window.__pwned=1">\n\n<script>window.__pwned=2</script>';

// Mirror the same-origin routing of the public docs and API.
http.createServer((req, res) => {
  if (req.url.startsWith('/docs')) {
    http.get('http://127.0.0.1:18182' + req.url, upstream => {
      res.writeHead(upstream.statusCode, upstream.headers);
      upstream.pipe(res);
    }).on('error', () => res.writeHead(502).end());
    return;
  }
  res.setHeader('Content-Type', 'application/json');
  if (req.url === '/openapi.json') {
    res.end(JSON.stringify(req.headers['x-fixture'] === 'hostile' ? hostile : spec));
  } else if (req.method === 'GET' && req.url === '/v1/models') res.end('["fixture-model"]');
  else res.writeHead(404).end();
}).listen(18181, '127.0.0.1');
