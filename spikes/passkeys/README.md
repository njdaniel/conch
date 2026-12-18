# passkeys spike: record ceremonies from real authenticators

The authenticator spike of issue #3082 (PK1;
[design](../../docs/design/passkeys.md) §8.3 and §13). It answers what the
verifier in `internal/webauthn` meets in practice: which attestation
formats and algorithms each browser and authenticator sends when Conch asks
for attestation `none`, and whether Chrome refuses a `.local` RP ID. Each
run saves the ceremony's public material as a vector that
`internal/webauthn`'s tests and the differential test
(`spikes/passkeys-diff/`) replay.

## The page (by hand)

`index.html` with `spike.js` registers a passkey, signs in with it, and
shows the vector. There is no server: challenges come from
`crypto.getRandomValues`, and the Go tests replay them. Nothing private
leaves the page; the private key never leaves the authenticator.

WebAuthn needs a secure context: serve the directory on `localhost`, or
over https on a real name.

```sh
python3 -m http.server --bind 127.0.0.1 --directory spikes/passkeys 8787
# open http://localhost:8787/ (the RP ID is localhost)
```

For each row of the matrix: fill in who ran it and on what, keep the
options at their defaults (attestation `none`, as Conch asks), press
Register, then Sign in, then Download. Put the file in
`internal/webauthn/testdata/recorded/` and run
`go test ./internal/webauthn/ -run Recorded`: it must verify. Then run the
differential test. Record the row's result in the pull request, including
the format and algorithm the page shows. Set Attestation to `direct` to see
what the authenticator itself sends; such a vector is refused at the format
by design, and the test checks that.

## The virtual rows (an agent can run them)

`record-virtual.cjs` drives the page in headless Chromium with its virtual
authenticators (a platform passkey, a synced one, a security key without a
PIN, and a U2F key), for ES256, EdDSA and RS256, with attestation `none` and
`direct`, and checks a `.local` RP ID over https. It uses the web client's
Playwright (`npm ci` in `web/` first, or set `PLAYWRIGHT_MODULE`):

```sh
node spikes/passkeys/record-virtual.cjs /tmp/vectors
```

`results/` keeps the report of each run. Virtual authenticators prove what
Chromium does with a ceremony; they do not prove what a real authenticator
sends.

## The matrix

The rows the issue asks for, and what each needs. A row nobody has run is
**not run**, never assumed to work.

| Row | Needs |
| --- | --- |
| Chrome, platform passkey | Chrome on any desktop |
| Chrome, Google Password Manager | Chrome signed in to a Google account with passkey sync |
| Firefox | Firefox with a platform authenticator or a security key |
| Safari, iCloud Keychain | Safari on a Mac or iPhone signed in to iCloud |
| Windows Hello | Windows 10 or 11 with Hello set up (older ones send RS256) |
| YubiKey | a YubiKey (5 series or a Security Key), with and without a PIN |
| `.local` RP ID in Chrome | a `.local` name served over https with a trusted certificate |
| Dual-stack addresses | a network with IPv4 and IPv6, the desktop app and a browser; count how often the browser's and Electron main's requests reach the server from different keyed addresses |
