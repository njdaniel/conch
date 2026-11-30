// Main-only writes use the activation's Client. The renderer invokes
// dedicated IPC methods with validated arguments.
import { invitePrivateCallRequestV1, privateCallActionRequestV1, privateCallConflictV1, privateCallResponseV1, voiceCompanionAudioRequestV1, voiceCompanionAudioV1 } from '../../../web/src/schema/generated.ts';
import { fromServer, type Validator } from '../../../web/src/schema/validate.ts';
import { operations, type Operation, type OperationId } from '../../../web/src/platform/operations.ts';

const check = <T>(validator: Validator<T>): Validator<never> => validator as unknown as Validator<never>;
type MainOperation = Operation & { readonly conflict?: Validator<never> };
const callConflict = check(fromServer(privateCallConflictV1));

const privateCallAction = (path: string) => ({
  method: 'POST',
  path,
  auth: 'bearer',
  request: check(privateCallActionRequestV1),
  response: check(fromServer(privateCallResponseV1)),
  conflict: callConflict,
  renderer: false,
} as const satisfies MainOperation);

export const mainOperations = {
  privateCallInvite: {
    method: 'POST', path: '/v1/dms/{conversation}/calls', auth: 'bearer',
    request: check(invitePrivateCallRequestV1), response: check(fromServer(privateCallResponseV1)),
    conflict: callConflict, renderer: false,
  },
  privateCallAnswer: privateCallAction('/v1/calls/{call}/accept'),
  privateCallDecline: privateCallAction('/v1/calls/{call}/decline'),
  privateCallCancel: privateCallAction('/v1/calls/{call}/cancel'),
  privateCallHangup: privateCallAction('/v1/calls/{call}/hangup'),
  // The consent: scope and publisher in, the consent as recorded out. A
  // request stays strict; an answer tolerates a key it lacks (as the table's
  // replies do).
  voiceShareAudio: {
    method: 'PUT',
    path: '/v1/channels/{channel}/voice/companion/audio',
    auth: 'bearer',
    request: check(voiceCompanionAudioRequestV1),
    response: check(fromServer(voiceCompanionAudioV1)),
    renderer: false,
  },
  // The withdrawal: 204 whether or not a consent was there.
  voiceShareAudioEnd: { method: 'DELETE', path: '/v1/channels/{channel}/voice/companion/audio', auth: 'bearer', renderer: false },
} as const satisfies Record<string, MainOperation>;

export type MainOperationId = keyof typeof mainOperations;

// Every operation Client.send may send: the shared table's and main's own.
export type SendableOperationId = OperationId | MainOperationId;

export function operationOf(id: SendableOperationId): MainOperation {
  return Object.hasOwn(mainOperations, id) ? mainOperations[id as MainOperationId] : operations[id as OperationId];
}
