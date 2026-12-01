// The canonical unpadded base64url attempt id from pkg/schema/voice_control_v4.go.
export function validCallId(call: string): boolean {
  return /^[A-Za-z0-9_-]{21}[AQgw]$/.test(call);
}
