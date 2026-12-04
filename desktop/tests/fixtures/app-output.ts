// Wire forms from pkg/schema, also used by the isolation log scan.
// Match the fixed-length base64url payload with zero unused bits in its final
// character (four bits for 16-byte codes, two for 32-byte tokens). Text can
// touch either end, as in value%3D<token>_suffix. A longer identifier with a
// canonical token substring still counts as a leak. A fabricated probe value
// must end on a canonical character too, or this scan cannot see it.
const appSecrets = [
  ['a recovery code', /conch_recovery_[A-Za-z0-9_-]{21}[AQgw]/],
  ['a sign-in or reset link secret', /conch_sil_[A-Za-z0-9_-]{42}[AEIMQUYcgkosw048]/],
  ['a setup token', /conch_setup_[A-Za-z0-9_-]{42}[AEIMQUYcgkosw048]/],
  ['a WebSocket ticket', /conch_wst_[A-Za-z0-9_-]{42}[AEIMQUYcgkosw048]/],
  ['an invite code', /conch_inv_[A-Za-z0-9_-]{42}[AEIMQUYcgkosw048]/],
  ['a pending login challenge', /conch_chal_[A-Za-z0-9_-]{42}[AEIMQUYcgkosw048]/],
  ['a bearer token', /conch_[A-Za-z0-9_-]{42}[AEIMQUYcgkosw048]/],
] as const;

// When both forms match at one position, the specific prefix comes first.
const appSecretPattern = new RegExp(appSecrets.map(([, pattern]) => `(${pattern.source})`).join('|'), 'g');

export function assertNoAppSecrets(...streams: string[]): void {
  const found = new Set<string>();
  for (const stream of streams) {
    for (const match of stream.matchAll(appSecretPattern)) {
      appSecrets.forEach(([label], index) => {
        if (match[index + 1] !== undefined) found.add(label);
      });
    }
  }
  const labels = appSecrets.map(([label]) => label).filter((label) => found.has(label));
  if (labels.length > 0) throw new Error(`secret leak in desktop app output: ${labels.join(', ')}`);
}
