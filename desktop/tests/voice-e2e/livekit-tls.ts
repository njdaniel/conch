// The packaged client requires trusted WSS for the screen companion. LiveKit
// still owns RTC and its loopback HTTP API. This test listener terminates TLS
// for client HTTPS requests and upgrades; it never interprets the signaling.
import { readFileSync } from 'node:fs';
import { request } from 'node:http';
import { createServer } from 'node:https';
import type { AddressInfo } from 'node:net';
import type { Duplex } from 'node:stream';

export async function livekitTLS(upstream: URL, cert: string, key: string): Promise<{
  readonly url: string;
  readonly close: () => Promise<void>;
}> {
  const sockets = new Set<Duplex>();
  const server = createServer({ cert: readFileSync(cert), key: readFileSync(key) }, (incoming, outgoing) => {
    const proxy = request(upstream, { method: incoming.method, path: incoming.url, headers: incoming.headers }, (response) => {
      outgoing.writeHead(response.statusCode ?? 502, response.headers);
      response.pipe(outgoing);
    });
    proxy.on('error', () => {
      if (outgoing.headersSent) outgoing.destroy();
      else outgoing.writeHead(502).end();
    });
    outgoing.on('close', () => { proxy.destroy(); });
    incoming.pipe(proxy);
  });
  server.on('connection', (socket) => {
    sockets.add(socket);
    socket.once('close', () => { sockets.delete(socket); });
  });
  server.on('upgrade', (incoming, client, head) => {
    const proxy = request(upstream, { method: incoming.method, path: incoming.url, headers: incoming.headers });
    proxy.on('upgrade', (response, target, first) => {
      client.write(`HTTP/1.1 101 Switching Protocols\r\n${response.rawHeaders.map((header, i, raw) =>
        i % 2 === 0 ? `${header}: ${raw[i + 1] ?? ''}\r\n` : '').join('')}\r\n`);
      if (first.length > 0) client.write(first);
      if (head.length > 0) target.write(head);
      target.on('error', () => { client.destroy(); });
      target.once('close', () => { client.destroy(); });
      client.once('close', () => { target.destroy(); });
      target.pipe(client).pipe(target);
    });
    proxy.on('response', (response) => { response.resume(); client.end('HTTP/1.1 502 Bad Gateway\r\n\r\n'); });
    proxy.on('error', () => { client.destroy(); });
    client.on('error', () => { proxy.destroy(); });
    client.once('close', () => { proxy.destroy(); });
    proxy.end();
  });
  await new Promise<void>((resolve, reject) => {
    server.once('error', reject);
    server.listen(0, '127.0.0.1', resolve);
  });
  return {
    url: `wss://127.0.0.1:${String((server.address() as AddressInfo).port)}`,
    close: () => new Promise<void>((resolve) => {
      for (const socket of sockets) socket.destroy();
      server.close(() => { resolve(); });
    }),
  };
}
