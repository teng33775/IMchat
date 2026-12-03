import http from 'node:http';
import { readFile } from 'node:fs/promises';

const host = '127.0.0.1';
const port = Number(process.env.IMCHAT_WEB_PORT || 3000);
const backendPort = Number(process.env.IMCHAT_BACKEND_PORT || 8080);
const origin = `http://${host}:${port}`;
const assets = new Map([
  ['/', ['index.html', 'text/html']],
  ['/app.js', ['app.js', 'text/javascript']],
  ['/outbox.js', ['outbox.js', 'text/javascript']],
  ['/style.css', ['style.css', 'text/css']],
]);

function json(res, status, message) {
  res.writeHead(status, { 'Content-Type': 'application/json; charset=utf-8' });
  res.end(JSON.stringify({ message }));
}

const server = http.createServer(async (req, res) => {
  res.setHeader('Cache-Control', 'no-store');
  res.setHeader('X-Content-Type-Options', 'nosniff');
  if (req.headers.host !== `${host}:${port}` ||
      (req.headers.origin && req.headers.origin !== origin)) {
    return json(res, 403, '请使用终端显示的本机地址打开页面');
  }
  const path = req.url.split('?')[0];
  if (path === '/health' || path.startsWith('/api/')) {
    const headers = { host: `${host}:${backendPort}` };
    for (const name of ['authorization', 'content-type', 'content-length', 'range']) {
      if (req.headers[name]) headers[name] = req.headers[name];
    }
    const proxy = http.request({ host, port: backendPort, path: req.url, method: req.method, headers }, upstream => {
      const outputHeaders = { 'Content-Type': upstream.headers['content-type'] || 'application/json' };
      for (const name of ['content-length', 'accept-ranges', 'content-range']) {
        if (upstream.headers[name]) outputHeaders[name] = upstream.headers[name];
      }
      res.writeHead(upstream.statusCode, outputHeaders);
      upstream.pipe(res);
    });
    proxy.setTimeout(8000, () => proxy.destroy());
    proxy.on('error', () => {
      if (res.headersSent) res.destroy();
      else json(res, 502, `无法连接 IMchat 后端（${host}:${backendPort}）`);
    });
    res.on('close', () => proxy.destroy());
    req.pipe(proxy);
    return;
  }
  const asset = assets.get(path);
  if (!asset || req.method !== 'GET') return json(res, 404, '页面不存在');
  try {
    const content = await readFile(new URL(`./dist/${asset[0]}`, import.meta.url));
    res.setHeader('Content-Security-Policy', "default-src 'self'; img-src 'self' blob:; media-src 'self' blob:; connect-src 'self' " + origin.replace('http:', 'ws:') + "; frame-ancestors 'none'; base-uri 'none'; form-action 'none'");
    res.writeHead(200, { 'Content-Type': `${asset[1]}; charset=utf-8` });
    res.end(content);
  } catch {
    json(res, 500, '前端资源读取失败');
  }
});

server.on('upgrade', (req, socket, head) => {
  socket.on('error', () => socket.destroy());
  const protocols = (req.headers['sec-websocket-protocol'] || '').split(',').map(value => value.trim());
  const token = protocols[1];
  if (req.url !== '/ws' || req.headers.host !== `${host}:${port}` || req.headers.origin !== origin ||
      protocols.length !== 2 || protocols[0] !== 'imchat' || !/^[\w-]+\.[\w-]+\.[\w-]+$/.test(token || '')) {
    socket.end('HTTP/1.1 403 Forbidden\r\nConnection: close\r\n\r\n');
    return;
  }
  // 浏览器将令牌放在子协议列表里，本地代理转换为后端要求的鉴权头。
  const proxy = http.request({ host, port: backendPort, path: '/ws', headers: {
    Connection: 'Upgrade', Upgrade: 'websocket',
    'Sec-WebSocket-Key': req.headers['sec-websocket-key'] || '',
    'Sec-WebSocket-Version': '13', Authorization: `Bearer ${token}`,
  } });
  const reject = status => socket.end(`HTTP/1.1 ${status} Rejected\r\nConnection: close\r\n\r\n`);
  proxy.setTimeout(8000, () => proxy.destroy());
  proxy.on('error', () => reject(502));
  proxy.on('response', response => { response.resume(); reject(response.statusCode); });
  proxy.on('upgrade', (response, upstream, upstreamHead) => {
    upstream.setTimeout(0);
    upstream.on('error', () => socket.destroy());
    upstream.on('close', () => socket.destroy());
    socket.on('close', () => upstream.destroy());
    socket.write('HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n' +
      `Sec-WebSocket-Accept: ${response.headers['sec-websocket-accept']}\r\nSec-WebSocket-Protocol: imchat\r\n\r\n`);
    if (head.length) upstream.write(head);
    if (upstreamHead.length) socket.write(upstreamHead);
    socket.pipe(upstream).pipe(socket);
  });
  socket.on('close', () => proxy.destroy());
  proxy.end();
});

server.listen(port, host, () => console.log(`IMchat Web · ${origin}`));
