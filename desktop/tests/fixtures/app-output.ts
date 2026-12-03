// Wire forms from pkg/schema, also used by the isolation log scan.
const appSecrets = [
  ['a recovery code', /conch_recovery_[A-Za-z0-9_-]{22}(?![A-Za-z0-9_-])/],
  ['a sign-in or reset link secret', /conch_sil_[A-Za-z0-9_-]{43}(?![A-Za-z0-9_-])/],
  ['a setup token', /conch_setup_[A-Za-z0-9_-]{43}(?![A-Za-z0-9_-])/],
  ['a WebSocket ticket', /conch_wst_[A-Za-z0-9_-]{43}(?![A-Za-z0-9_-])/],
  ['an invite code', /conch_inv_[A-Za-z0-9_-]{43}(?![A-Za-z0-9_-])/],
  ['a pending login challenge', /conch_chal_[A-Za-z0-9_-]{43}(?![A-Za-z0-9_-])/],
  ['a bearer token', /conch_[A-Za-z0-9_-]{43}(?![A-Za-z0-9_-])/],
] as const;

export function assertNoAppSecrets(...streams: string[]): void {
  const labels = appSecrets.filter(([, pattern]) => streams.some((stream) => pattern.test(stream))).map(([label]) => label);
  if (labels.length > 0) throw new Error(`secret leak in desktop app output: ${labels.join(', ')}`);
}
