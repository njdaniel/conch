// The request list: every route the spike may call, and the one place a
// request is built (#1109: Credential and API use). Routes and methods are
// those of web/src/platform/operations.ts at ed4a68f9.
//
// The list has no `.../voice/companion` route (the viewer and companion
// identities are never a phone's way into a room, ADR-016 Decision 3), and the
// camera routes take `started_at` and nothing else: never `participant=`.
// The bearer is sent only as an Authorization header (authorization below),
// never in a URL; a socket carries the single-use ticket from POST
// /v1/ws-tickets in its query and nothing else.
export type Method = 'GET' | 'POST' | 'PUT' | 'PATCH' | 'DELETE';

export interface Route {
  readonly method: Method;
  readonly path: string;
  // The query keys the route accepts. Anything else is refused.
  readonly query: readonly string[];
  readonly socket: boolean;
}

function route(method: Method, path: string, query: readonly string[] = [], socket = false): Route {
  return { method, path, query, socket };
}

export const requests = {
  // Sign-in (M4-C): a password, or the code of a one-use sign-in link. Neither
  // carries a credential in the URL; both answer with the bearer, which the app
  // holds in memory only.
  login: route('POST', '/v1/login'),
  redeemSignInLink: route('POST', '/v1/sign-in-links/redeem'),
  // Sign-out revokes the credential on the server (#2866): while
  // notifications are on the sign-in is kept on the phone, so forgetting it
  // locally is not enough.
  logout: route('DELETE', '/v1/credentials/current'),
  listChannels: route('GET', '/v1/channels'),
  listMembers: route('GET', '/v1/channels/{channel}/members'),
  whoami: route('GET', '/v1/whoami'),
  createSession: route('POST', '/v1/sessions'),
  heartbeatSession: route('POST', '/v1/sessions/{id}/heartbeat'),
  endSession: route('DELETE', '/v1/sessions/{id}'),
  wsTicket: route('POST', '/v1/ws-tickets'),
  voiceSession: route('POST', '/v1/channels/{channel}/voice/session'),
  voicePresence: route('GET', '/v1/channels/{channel}/voice', ['schema']),
  voiceTransmit: route('POST', '/v1/channels/{channel}/voice/transmit'),
  voiceOccupancy: route('GET', '/v1/voice/occupancy'),
  claimCamera: route('POST', '/v1/channels/{channel}/voice/camera', ['started_at']),
  stopCamera: route('DELETE', '/v1/channels/{channel}/voice/camera', ['started_at']),
  // Notifications (#2866): which push transports the server has on, and the
  // credential's own preferences (the server wakes nobody whose policy is
  // off). The registration routes themselves are called by the native side
  // (push/PushController.kt), which runs when JavaScript does not.
  pushConfig: route('GET', '/v1/push/config'),
  notificationPreferences: route('GET', '/v1/notifications/preferences'),
  putNotificationPreferences: route('PUT', '/v1/notifications/preferences'),
  voiceSocket: route('GET', '/v1/voice/ws', ['ticket'], true),
  occupancySocket: route('GET', '/v1/voice/occupancy/ws', ['ticket'], true),

  // Direct messages (#3332; ADR-017, ADR-016's amendment "Direct messages and
  // 1:1 calls in the Android app"), as in web/src/platform/operations.ts at
  // aef390b9. The operator's switch, /v1/dms/settings, is never in this list:
  // the phone app has no administration (the amendment's item 8).
  openDm: route('POST', '/v1/dms'),
  listDms: route('GET', '/v1/dms', ['state', 'cursor']),
  dmSnapshot: route('GET', '/v1/dms/snapshot'),
  dmPreferences: route('GET', '/v1/dms/preferences'),
  putDmPreferences: route('PUT', '/v1/dms/preferences'),
  getDm: route('GET', '/v1/dms/{conversation}'),
  setDmState: route('PUT', '/v1/dms/{conversation}/state'),
  listDmChanges: route('GET', '/v1/dms/{conversation}/changes', ['after']),
  markDmRead: route('PUT', '/v1/dms/{conversation}/read-state'),
  listDmMessages: route('GET', '/v1/dms/{conversation}/messages', ['order', 'before', 'after', 'limit']),
  postDmMessage: route('POST', '/v1/dms/{conversation}/messages'),
  editDmMessage: route('PATCH', '/v1/dms/{conversation}/messages/{message}'),
  removeDmMessage: route('DELETE', '/v1/dms/{conversation}/messages/{message}'),
  // An upload names its file in a header (the client's fileNameHeader), so no
  // file name is in a URL.
  uploadDmFile: route('POST', '/v1/dms/{conversation}/files'),
  dmFile: route('GET', '/v1/dms/{conversation}/files/{file}'),
  dmFileContent: route('GET', '/v1/dms/{conversation}/files/{file}/content'),
  searchDmMessages: route('GET', '/v1/dms/{conversation}/search', ['q', 'before', 'limit']),
  // The person's own block list (#1832), no other's.
  listBlocks: route('GET', '/v1/blocks'),
  putBlock: route('PUT', '/v1/blocks/{principal_id}'),
  deleteBlock: route('DELETE', '/v1/blocks/{principal_id}'),
  // 1:1 calls. The calls issue uses them; this app does not call yet.
  invitePrivateCall: route('POST', '/v1/dms/{conversation}/calls'),
  listPrivateCalls: route('GET', '/v1/dms/{conversation}/calls', ['cursor']),
  currentPrivateCall: route('GET', '/v1/calls/current'),
  acceptPrivateCall: route('POST', '/v1/calls/{call}/accept'),
  declinePrivateCall: route('POST', '/v1/calls/{call}/decline'),
  cancelPrivateCall: route('POST', '/v1/calls/{call}/cancel'),
  hangupPrivateCall: route('POST', '/v1/calls/{call}/hangup'),
  privateCallSession: route('POST', '/v1/calls/{call}/session'),
  // The per-person stream: the ticket is all its address carries.
  personSocket: route('GET', '/v1/events/person/ws', ['ticket'], true),
} as const satisfies Record<string, Route>;

export type RequestName = keyof typeof requests;

export interface Built {
  readonly method: Method;
  // A path and query, relative to the server; the app adds the origin.
  readonly url: string;
}

// build makes a request from the list. A path parameter is escaped; a query
// key the route does not name throws, so `participant` cannot be added.
export function build(name: RequestName, params: Readonly<Record<string, string>> = {}, query: Readonly<Record<string, string | undefined>> = {}): Built {
  const r: Route = requests[name];
  const path = r.path.replace(/\{(\w+)\}/g, (_, key: string) => {
    const value = params[key];
    if (value === undefined || value === '') throw new Error(`request ${name}: missing path parameter ${key}`);
    return encodeURIComponent(value);
  });
  const pairs: string[] = [];
  for (const [key, value] of Object.entries(query)) {
    if (value === undefined) continue;
    if (!r.query.includes(key)) throw new Error(`request ${name}: query key ${key} is not allowed`);
    pairs.push(`${encodeURIComponent(key)}=${encodeURIComponent(value)}`);
  }
  return { method: r.method, url: pairs.length === 0 ? path : `${path}?${pairs.join('&')}` };
}

// claimCameraRequest: without startedAt it starts a claim, which only the
// camera button asks for; with it, it names the claim it continues.
export function claimCameraRequest(channel: string, startedAt?: string): Built {
  return build('claimCamera', { channel }, { started_at: startedAt });
}

// stopCameraRequest names the claim it ends.
export function stopCameraRequest(channel: string, startedAt: string): Built {
  return build('stopCamera', { channel }, { started_at: startedAt });
}

// authorization is the only place the bearer becomes a header. It is held in
// memory by the app and never written anywhere.
export function authorization(bearer: string): Readonly<Record<string, string>> {
  return { Authorization: `Bearer ${bearer}` };
}
