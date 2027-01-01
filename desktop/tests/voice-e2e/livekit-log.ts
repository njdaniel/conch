// Keeps LiveKit's log of a failed run: `docker logs … | node livekit-log.ts`.
// Input: LiveKit's log on stdin. Output: what may be kept of it (scrub.ts) on
// stdout.
import { createInterface } from 'node:readline';

import { livekitLine, type RoomLabels } from './scrub.ts';

const rooms: RoomLabels = new Map();
for await (const line of createInterface({ input: process.stdin })) console.log(livekitLine(line, rooms));
