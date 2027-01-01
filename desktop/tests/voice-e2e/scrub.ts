// What of a service's log may be kept with a failed run (issue #3915). Input:
// one line of LiveKit's or conchd's log. Output: the line without tokens, keys,
// room names and addresses. The artifacts of a public repository's run are
// public, and a room name is half of what a forged grant needs.

// A room keeps its identity as "room-1", "room-2", in the order seen, so that
// the log still shows when one was replaced by the next.
export type RoomLabels = Map<string, string>;

// A room name is its prefix and 26 base32 characters (store.IsVoiceRoomName).
const roomName = /[\w-]*-[a-z2-7]{26}(?![A-Za-z0-9_-])/gu;

export function scrub(text: string, rooms: RoomLabels): string {
  return text
    .replace(/eyJ[\w-]+(?:\.[\w-]+)*/gu, '[token]')
    .replace(/(bearer\s+)[^\s"',}]+/giu, '$1[removed]')
    .replace(/((?:access_token|secret|password|pwd|ufrag)["']?\s*[=: ]\s*["']?)[^\s"'&,}]+/giu, '$1[removed]')
    .replace(roomName, (name) => {
      const label = rooms.get(name) ?? `room-${String(rooms.size + 1)}`;
      rooms.set(name, label);
      return label;
    })
    .replace(/\b[0-9a-f]{32,}\b/giu, '[removed]')
    .replace(/\[?(?:[0-9a-f]{1,4}:){3,7}:?[0-9a-f]{0,4}(?:%\w+)?\]?/giu, '[address]')
    .replace(/\b(?!127\.0\.0\.1\b)(?:\d{1,3}\.){3}\d{1,3}\b/gu, '[address]');
}

// The fields of LiveKit's lines that say who, in which room, what happened and
// why. Every other field is left out, whatever it holds: a line of a join
// carries the whole grant.
const keptFields = [
  'room', 'participant', 'reason', 'error', 'status', 'method', 'duration', 'sessionDuration', 'connectionType', 'transport',
  'localCandidateType', 'localProtocol', 'remoteCandidateType', 'remoteProtocol', 'state', 'kind', 'source', 'version',
] as const;

// LiveKit writes: time, level, logger, file, message, fields as JSON, with tabs
// between. A line of another shape, such as a crash, is kept as text.
export function livekitLine(line: string, rooms: RoomLabels): string {
  const parts = line.split('\t');
  const [time = '', level = '', , , message = '', fields] = parts;
  if (parts.length < 5 || !/^\d{4}-\d\d-\d\dT/u.test(time)) return scrub(line, rooms);
  let kept = '';
  if (fields !== undefined) {
    try {
      const all = JSON.parse(fields) as Record<string, unknown>;
      const picked = keptFields.flatMap((name) => {
        const value = all[name];
        return typeof value === 'string' || typeof value === 'number' ? [`${name}=${String(value)}`] : [];
      });
      kept = picked.join(' ');
    } catch {
      kept = '(fields not readable)';
    }
  }
  return scrub([time, level, message, kept].join('  ').trimEnd(), rooms);
}
