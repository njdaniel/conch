// The passkeys spike (issue #3082, PK1): register, sign in, and show the
// public ceremony material as one vector for internal/webauthn/testdata/.
// No server: challenges come from crypto.getRandomValues, and the Go tests
// replay them. Plain browser JavaScript, no build step, no dependencies.
'use strict';

const $ = (id) => document.getElementById(id);

function b64url(buf) {
  const bytes = new Uint8Array(buf);
  let s = '';
  for (const b of bytes) s += String.fromCharCode(b);
  return btoa(s).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '');
}

function random(n) {
  const b = new Uint8Array(n);
  crypto.getRandomValues(b);
  return b;
}

// A small CBOR reader, enough to show the attestation format and the key's
// algorithm. The Go verifier is the strict one; this only labels the run.
function cborDecode(bytes) {
  let off = 0;
  function arg(ai) {
    if (ai < 24) return ai;
    const size = { 24: 1, 25: 2, 26: 4, 27: 8 }[ai];
    if (!size) throw new Error('unsupported CBOR head');
    let v = 0;
    for (let i = 0; i < size; i++) v = v * 256 + bytes[off++];
    return v;
  }
  function item() {
    const ib = bytes[off++];
    const major = ib >> 5;
    const ai = ib & 0x1f;
    if (major === 7) {
      return { 20: false, 21: true, 22: null }[ai];
    }
    const n = arg(ai);
    switch (major) {
      case 0: return n;
      case 1: return -1 - n;
      case 2: { const b = bytes.slice(off, off + n); off += n; return b; }
      case 3: { const t = new TextDecoder().decode(bytes.slice(off, off + n)); off += n; return t; }
      case 4: { const a = []; for (let i = 0; i < n; i++) a.push(item()); return a; }
      case 5: { const m = new Map(); for (let i = 0; i < n; i++) { const k = item(); m.set(k, item()); } return m; }
      default: throw new Error('unsupported CBOR major type ' + major);
    }
  }
  const v = item();
  return { value: v, length: off };
}

function flagNames(f) {
  const names = [];
  if (f & 0x01) names.push('UP');
  if (f & 0x04) names.push('UV');
  if (f & 0x08) names.push('BE');
  if (f & 0x10) names.push('BS');
  if (f & 0x40) names.push('AT');
  if (f & 0x80) names.push('ED');
  return names.join(' ') + ' (0x' + f.toString(16).padStart(2, '0') + ')';
}

function counter(authData) {
  return new DataView(authData.buffer, authData.byteOffset).getUint32(33);
}

const state = { vector: null, userHandle: null, rawId: null };

function status(text, error) {
  $('status').textContent = text;
  $('status').className = error ? 'error' : '';
}

function summary(rows) {
  const dl = $('summary');
  dl.replaceChildren();
  for (const [k, v] of rows) {
    const dt = document.createElement('dt');
    dt.textContent = k;
    const dd = document.createElement('dd');
    dd.textContent = v;
    dl.append(dt, dd);
  }
}

function algorithms() {
  const algs = [];
  if ($('algES256').checked) algs.push(-7);
  if ($('algEdDSA').checked) algs.push(-8);
  if ($('algRS256').checked) algs.push(-257);
  return algs;
}

function showVector() {
  $('vector').textContent = JSON.stringify(state.vector, null, 2);
}

async function register() {
  const challenge = random(32);
  const userHandle = random(32);
  const algs = algorithms();
  const rpId = $('rpId').value;
  const hint = $('hint').value;
  const options = {
    rp: { id: rpId, name: 'Conch passkeys spike' },
    user: { id: userHandle, name: 'spike-' + b64url(random(4)), displayName: 'Conch spike' },
    challenge,
    pubKeyCredParams: algs.map((alg) => ({ type: 'public-key', alg })),
    timeout: 120000,
    attestation: $('attestation').value,
    authenticatorSelection: {
      userVerification: $('uv').value,
      residentKey: $('rk').value,
      requireResidentKey: $('rk').value === 'required',
    },
    hints: hint ? [hint] : [],
  };
  status('Registering...');
  let cred;
  try {
    cred = await navigator.credentials.create({ publicKey: options });
  } catch (e) {
    status('Registration failed: ' + e.name + ': ' + e.message, true);
    state.vector = { error: { ceremony: 'registration', name: e.name, message: e.message }, rp_id: rpId, origin: location.origin };
    showVector();
    return;
  }
  const r = cred.response;
  const att = cborDecode(new Uint8Array(r.attestationObject)).value;
  const authData = att.get('authData');
  const credIdLen = (authData[53] << 8) | authData[54];
  const cose = cborDecode(authData.slice(55 + credIdLen)).value;
  state.userHandle = userHandle;
  state.rawId = new Uint8Array(cred.rawId);
  state.vector = {
    name: $('name').value,
    recorded: new Date().toISOString().slice(0, 10),
    recorded_by: $('ranBy').value,
    browser: navigator.userAgent,
    authenticator: $('authenticator').value,
    rp_id: rpId,
    origin: location.origin,
    algorithms: algs,
    user_verification: $('uv').value,
    attestation_requested: $('attestation').value,
    user_handle: b64url(userHandle),
    registration: {
      challenge: b64url(challenge),
      raw_id: b64url(cred.rawId),
      client_data_json: b64url(r.clientDataJSON),
      attestation_object: b64url(r.attestationObject),
      transports: typeof r.getTransports === 'function' ? r.getTransports() : [],
      authenticator_attachment: cred.authenticatorAttachment || '',
    },
    observed: {
      fmt: att.get('fmt'),
      att_stmt_keys: Array.from(att.get('attStmt').keys()),
      alg: cose.get(3),
      registration_flags: flagNames(authData[32]),
      registration_sign_count: counter(authData),
      aaguid: b64url(authData.slice(37, 53)),
    },
  };
  summary([
    ['fmt', state.vector.observed.fmt + ' (statement keys: ' + (state.vector.observed.att_stmt_keys.join(', ') || 'none') + ')'],
    ['alg', String(state.vector.observed.alg)],
    ['flags', state.vector.observed.registration_flags],
    ['sign count', String(state.vector.observed.registration_sign_count)],
    ['transports', state.vector.registration.transports.join(', ')],
  ]);
  showVector();
  $('assert').disabled = false;
  status('Registered. Now sign in.');
}

async function assert() {
  const challenge = random(32);
  status('Signing in...');
  let cred;
  try {
    cred = await navigator.credentials.get({
      publicKey: {
        challenge,
        rpId: state.vector.rp_id,
        allowCredentials: [{ type: 'public-key', id: state.rawId }],
        userVerification: state.vector.user_verification,
        timeout: 120000,
      },
    });
  } catch (e) {
    status('Sign-in failed: ' + e.name + ': ' + e.message, true);
    state.vector.assertion_error = { name: e.name, message: e.message };
    showVector();
    return;
  }
  const r = cred.response;
  const authData = new Uint8Array(r.authenticatorData);
  state.vector.assertion = {
    challenge: b64url(challenge),
    raw_id: b64url(cred.rawId),
    client_data_json: b64url(r.clientDataJSON),
    authenticator_data: b64url(r.authenticatorData),
    signature: b64url(r.signature),
    user_handle: r.userHandle ? b64url(r.userHandle) : '',
  };
  state.vector.observed.assertion_flags = flagNames(authData[32]);
  state.vector.observed.assertion_sign_count = counter(authData);
  summary([
    ['fmt', state.vector.observed.fmt],
    ['alg', String(state.vector.observed.alg)],
    ['registration flags', state.vector.observed.registration_flags],
    ['assertion flags', state.vector.observed.assertion_flags],
    ['sign counts', state.vector.observed.registration_sign_count + ' then ' + state.vector.observed.assertion_sign_count],
  ]);
  showVector();
  $('download').disabled = false;
  status('Done. Download the vector, or copy it from below.');
}

function download() {
  const blob = new Blob([JSON.stringify(state.vector, null, 2) + '\n'], { type: 'application/json' });
  const a = document.createElement('a');
  a.href = URL.createObjectURL(blob);
  a.download = (state.vector.name || 'passkey-vector') + '.json';
  a.click();
  URL.revokeObjectURL(a.href);
}

$('rpId').value = location.hostname;
$('register').addEventListener('click', () => { register(); });
$('assert').addEventListener('click', () => { assert(); });
$('download').addEventListener('click', download);
// For the virtual-authenticator recorder: it reads the vector from here.
window.conchSpike = { state, register, assert };
