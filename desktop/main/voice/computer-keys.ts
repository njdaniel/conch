// The computer's key bindings (issue #2632): one voice.toml in the app's data
// root holds `[keys]` for every profile (VoiceIdentity.keysDir), so a talk key
// set once is there for a server added later.
//
// Input: the helper's `config adopt-keys` run (OneShot.adoptKeys) and the
// profile directories to look in. Output: a promise that settles once the
// adoption has been tried. Owns: that it is tried before the first use of the
// key directory and not again in this run of the app.
//
// An installation from before #2632 kept the keys in each profile's own
// voice.toml. The helper copies the first profile with a complete Talk binding into the
// key directory, if that directory has no voice.toml yet; main never reads a
// key or a device, and passes only directory paths. Once the directory has a
// voice.toml nothing is adopted again, so a later run is a no-op.
//
// The helper skips refused profiles. If none has a complete Talk binding,
// the dock offers setup. A run refused as busy or cancelled is retried by
// the next caller.
import type { VoiceSaveResult } from '../../../web/src/platform/desktop/bridge.ts';

export function createKeysAdoption(adopt: (from: readonly string[], current: () => boolean) => Promise<VoiceSaveResult>): (from: readonly string[], current?: () => boolean) => Promise<void> {
  let tried: Promise<void> | null = null;
  return async (from, current = () => true) => {
    while (current()) {
      const ongoing = tried;
      if (ongoing === null) {
        tried = adopt(from, current).then((result) => {
          if (!result.ok && (result.error === 'busy' || result.error === 'cancelled')) tried = null;
        });
        await tried;
        return;
      }
      await ongoing;
      // A caller waiting on an overtaken run can use its own profile order.
      if (tried === ongoing) return;
    }
  };
}
