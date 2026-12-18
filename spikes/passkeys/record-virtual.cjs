#!/usr/bin/env node
// Records ceremonies from Chromium's virtual authenticators (issue #3082,
// PK1): the rows of the spike an agent can run on one Linux machine. Real
// authenticators (Safari with iCloud Keychain, Windows Hello, a YubiKey,
// Google Password Manager) need a person and the page in index.html.
//
// It serves this directory on 127.0.0.1, opens it as http://localhost in
// headless Chromium (Playwright's build), adds a virtual authenticator over
// the DevTools protocol, and drives spike.js: one registration and one
// sign-in per profile and algorithm. Each vector is written to OUT_DIR as
// JSON. It also tries a .local RP ID and reports what Chromium does.
//
// Usage:
//   node spikes/passkeys/record-virtual.cjs OUT_DIR
// Playwright is the web client's (web/node_modules, from `npm ci` in web/);
// set PLAYWRIGHT_MODULE to its path to use another checkout's.
'use strict';

const fs = require('node:fs');
const http = require('node:http');
const path = require('node:path');

const here = __dirname;
const repo = path.resolve(here, '..', '..');
const playwrightPath = process.env.PLAYWRIGHT_MODULE || path.join(repo, 'web', 'node_modules', 'playwright');
const { chromium } = require(playwrightPath);

const outDir = process.argv[2];
if (!outDir) {
  console.error('usage: record-virtual.cjs OUT_DIR');
  process.exit(2);
}
fs.mkdirSync(outDir, { recursive: true });

const files = { '/': 'index.html', '/index.html': 'index.html', '/spike.js': 'spike.js', '/spike.css': 'spike.css' };
const types = { '.html': 'text/html', '.js': 'text/javascript', '.css': 'text/css' };

function serve() {
  const server = http.createServer((req, res) => {
    const name = files[new URL(req.url, 'http://x').pathname];
    if (!name) {
      res.writeHead(404).end();
      return;
    }
    res.writeHead(200, { 'content-type': types[path.extname(name)] + '; charset=utf-8' });
    res.end(fs.readFileSync(path.join(here, name)));
  });
  return new Promise((resolve) => server.listen(0, '127.0.0.1', () => resolve(server)));
}

// Virtual authenticator profiles (DevTools protocol WebAuthn domain).
const profiles = [
  {
    name: 'platform-uv',
    describe: 'Chromium virtual authenticator: CTAP 2.1, internal transport, resident keys, user verification (a platform passkey)',
    options: { protocol: 'ctap2', ctap2Version: 'ctap2_1', transport: 'internal', hasResidentKey: true, hasUserVerification: true, isUserVerified: true },
    uv: 'required', rk: 'required',
  },
  {
    name: 'synced-uv',
    describe: 'Chromium virtual authenticator: CTAP 2.1, internal transport, user verification, backup eligible and backed up (a synced passkey)',
    options: { protocol: 'ctap2', ctap2Version: 'ctap2_1', transport: 'internal', hasResidentKey: true, hasUserVerification: true, isUserVerified: true, defaultBackupEligibility: true, defaultBackupState: true },
    uv: 'required', rk: 'required',
  },
  {
    name: 'security-key-up',
    describe: 'Chromium virtual authenticator: CTAP 2.0, USB transport, no user verification (a security key without a PIN)',
    options: { protocol: 'ctap2', ctap2Version: 'ctap2_0', transport: 'usb', hasResidentKey: false, hasUserVerification: false },
    uv: 'discouraged', rk: 'discouraged',
  },
  {
    name: 'u2f',
    describe: 'Chromium virtual authenticator: U2F (CTAP1), USB transport',
    options: { protocol: 'u2f', transport: 'usb', hasResidentKey: false, hasUserVerification: false },
    uv: 'discouraged', rk: 'discouraged', algs: [-7],
  },
];

const algNames = { '-7': 'es256', '-8': 'eddsa', '-257': 'rs256' };

async function record(browser, base, profile, alg, attestation) {
  const context = await browser.newContext();
  const page = await context.newPage();
  const cdp = await context.newCDPSession(page);
  await page.goto(base);
  await cdp.send('WebAuthn.enable', { enableUI: false });
  await cdp.send('WebAuthn.addVirtualAuthenticator', { options: { ...profile.options, automaticPresenceSimulation: true } });
  const name = `chromium-virtual-${profile.name}-${algNames[alg]}${attestation === 'none' ? '' : '-' + attestation}`;
  const vector = await page.evaluate(async ({ alg, profile, attestation, name }) => {
    document.getElementById('algES256').checked = alg === -7;
    document.getElementById('algEdDSA').checked = alg === -8;
    document.getElementById('algRS256').checked = alg === -257;
    document.getElementById('uv').value = profile.uv;
    document.getElementById('rk').value = profile.rk;
    document.getElementById('attestation').value = attestation;
    document.getElementById('name').value = name;
    document.getElementById('ranBy').value = 'agent fable-opus-3082, spikes/passkeys/record-virtual.cjs';
    document.getElementById('authenticator').value = profile.describe;
    await window.conchSpike.register();
    if (!window.conchSpike.state.vector.error) await window.conchSpike.assert();
    return window.conchSpike.state.vector;
  }, { alg, profile: { uv: profile.uv, rk: profile.rk, describe: profile.describe }, attestation, name });
  await page.close();
  await context.close();
  return { name, vector };
}

// Whether Chromium accepts a .local RP ID. A .local deployment would serve
// https with a certificate its machines trust; here a throwaway self-signed
// certificate (openssl, in a temporary directory, deleted after) is
// trusted by its SPKI pin, and conch.local resolves to 127.0.0.1. Over
// plain http a .local origin is not a secure context at all.
async function dotLocal() {
  const { execFileSync } = require('node:child_process');
  const https = require('node:https');
  const os = require('node:os');
  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'conch-dotlocal-'));
  try {
    const key = path.join(tmp, 'key.pem');
    const cert = path.join(tmp, 'cert.pem');
    execFileSync('openssl', ['req', '-x509', '-newkey', 'ec', '-pkeyopt', 'ec_paramgen_curve:P-256', '-nodes',
      '-keyout', key, '-out', cert, '-days', '1', '-subj', '/CN=conch.local', '-addext', 'subjectAltName=DNS:conch.local'], { stdio: 'ignore' });
    const spkiDER = new (require('node:crypto').X509Certificate)(fs.readFileSync(cert)).publicKey.export({ type: 'spki', format: 'der' });
    const pin = require('node:crypto').createHash('sha256').update(spkiDER).digest('base64');
    const server = https.createServer({ key: fs.readFileSync(key), cert: fs.readFileSync(cert) }, (req, res) => {
      const name = files[new URL(req.url, 'https://x').pathname];
      if (!name) {
        res.writeHead(404).end();
        return;
      }
      res.writeHead(200, { 'content-type': types[path.extname(name)] + '; charset=utf-8' });
      res.end(fs.readFileSync(path.join(here, name)));
    });
    await new Promise((resolve) => server.listen(0, '127.0.0.1', resolve));
    const origin = `https://conch.local:${server.address().port}`;
    const browser = await chromium.launch({
      headless: true,
      args: ['--host-resolver-rules=MAP conch.local 127.0.0.1', `--ignore-certificate-errors-spki-list=${pin}`],
    });
    const results = [];
    try {
      for (const rpId of ['conch.local', 'local']) {
        const context = await browser.newContext();
        const page = await context.newPage();
        const cdp = await context.newCDPSession(page);
        await page.goto(origin + '/');
        await cdp.send('WebAuthn.enable', { enableUI: false });
        await cdp.send('WebAuthn.addVirtualAuthenticator', { options: { ...profiles[0].options, automaticPresenceSimulation: true } });
        results.push(await page.evaluate(async (rpId) => {
          const out = { origin: location.origin, isSecureContext: window.isSecureContext, rp_id: rpId };
          document.getElementById('rpId').value = rpId;
          document.getElementById('algEdDSA').checked = false;
          document.getElementById('algRS256').checked = false;
          await window.conchSpike.register();
          const v = window.conchSpike.state.vector;
          out.registration = v.error ? `refused: ${v.error.name}: ${v.error.message}` : `accepted: fmt ${v.observed.fmt}, alg ${v.observed.alg}`;
          if (!v.error) {
            await window.conchSpike.assert();
            out.assertion = v.assertion_error ? `refused: ${v.assertion_error.name}: ${v.assertion_error.message}` : 'accepted';
          }
          return out;
        }, rpId));
        await context.close();
      }
    } finally {
      await browser.close();
      server.close();
    }
    return results;
  } finally {
    fs.rmSync(tmp, { recursive: true, force: true });
  }
}

(async () => {
  const server = await serve();
  const port = server.address().port;
  const base = `http://localhost:${port}/`;
  const browser = await chromium.launch({ headless: true });
  const report = { browser: browser.version(), recorded: new Date().toISOString(), rows: [] };
  try {
    for (const profile of profiles) {
      for (const alg of profile.algs || [-7, -8, -257]) {
        for (const attestation of ['none', 'direct']) {
          const { name, vector } = await record(browser, base, profile, alg, attestation);
          const row = { name, profile: profile.name, alg, attestation };
          if (vector.error || vector.assertion_error) {
            row.result = 'refused by the browser: ' + JSON.stringify(vector.error || vector.assertion_error);
          } else {
            row.result = 'ok';
            row.observed = vector.observed;
            fs.writeFileSync(path.join(outDir, name + '.json'), JSON.stringify(vector, null, 2) + '\n');
          }
          report.rows.push(row);
          console.log(name, row.result, row.observed ? `fmt=${row.observed.fmt} alg=${row.observed.alg} reg=${row.observed.registration_flags} get=${row.observed.assertion_flags} counts=${row.observed.registration_sign_count}/${row.observed.assertion_sign_count}` : '');
        }
      }
    }
  } finally {
    await browser.close();
  }
  report.dotLocal = await dotLocal();
  console.log('.local RP ID:', JSON.stringify(report.dotLocal));
  fs.writeFileSync(path.join(outDir, 'report.json'), JSON.stringify(report, null, 2) + '\n');
  server.close();
})().catch((e) => {
  console.error(e);
  process.exit(1);
});
