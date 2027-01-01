// The rules and the words for the person's choice of microphone and speakers,
// shared by channel voice (connection.ts) and private calls (sdk.ts, the call
// controller): how a chosen device is found again, and what a microphone that
// cannot be used means for the person. Input: a device list, a choice, an
// error's name. Output: a device or a sentence. It owns no device and no state.

// A microphone the browser lists, or the one chosen: its device id and its
// name.
export interface Microphone {
  readonly id: string;
  readonly label: string;
}

// An output the browser lists, or the one chosen (issue #660): its device id
// and its name.
export type Output = Microphone;

// outputName names an output: null is the system default.
function outputName(output: Output | null): string {
  return output === null ? 'System default' : output.label;
}

// What the page says when the browser refuses an output, or no longer lists
// it; and when the output in use went and the SDK moved sound to another.
export function outputRefused(choice: Output | null, inUse: Output | null): string {
  return `Could not play sound on ${outputName(choice)}; it stays on ${outputName(inUse)}.`;
}

export function outputMoved(now: Output | null): string {
  return `Your speakers were disconnected; sound now plays on ${outputName(now)}.`;
}

// deviceReason says what a device error means for the person, by its name
// alone, or null for an error that is worth trying again (an AbortError, or
// one that is not a device's). Retrying a microphone the browser refused, or
// one that is not there, cannot succeed until the person does something, so
// those stop instead (issue #586). The words name no device, room or token.
// again is what the person does next: a call that goes on without a
// microphone is not joined again (issue #3822).
export function deviceReason(name: unknown, watchOnly = false, again = 'join again'): string | null {
  // Someone already watching only is not told to watch only.
  const or = watchOnly ? '.' : ', or use Watch only.';
  switch (name) {
    case 'NotAllowedError':
    case 'SecurityError':
      return `Your browser blocked the microphone. Allow it for this site in the address bar, then ${again}${or}`;
    case 'NotFoundError':
    case 'OverconstrainedError':
      return `No microphone was found. Connect one and ${again}${or}`;
    case 'NotReadableError':
      return `The microphone is in use by another program, or could not be opened. Close it and ${again}${or}`;
    default:
      return null;
  }
}

// errorName is the name of a thrown error. A DOMException is not an Error
// everywhere, so its name is read as a property.
export function errorName(err: unknown): unknown {
  return typeof err === 'object' && err !== null && 'name' in err ? err.name : undefined;
}

// The names of a capture that failed because the device asked for is not there.
export const goneErrors: ReadonlySet<unknown> = new Set(['NotFoundError', 'OverconstrainedError']);

// findDevice finds a chosen device among those listed: by its id, or, if that
// is no longer listed, the one device listed under its name. It is null with
// none under that name, or more than one.
export function findDevice(list: readonly Microphone[], chosen: Microphone): Microphone | null {
  const listed = list.find((d) => d.id === chosen.id);
  if (listed !== undefined) return listed;
  const named = list.filter((d) => d.label === chosen.label);
  return named.length === 1 ? (named[0] ?? null) : null;
}
