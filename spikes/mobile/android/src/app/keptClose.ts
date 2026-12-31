// A WebSocket that keeps a close() made while it is still connecting (#3711).
//
// React Native's Android side knows a socket only once it is open
// (WebSocketModule.kt), so a close() before that does nothing: the handshake
// goes on, the server lets the person in, and nobody closes the socket. The
// LiveKit SDK closes this way when somebody leaves voice while it connects, and
// at its own connect timeout. index.js puts this class in React Native's place
// before the SDK makes a socket.
//
// Input: a WebSocket class. Output: the same class, but a socket closed while
// it was connecting is closed as soon as it opens, and hears no message.
// Nothing else is changed.
export interface NativeSocket {
  readonly readyState: number;
  close(code?: number, reason?: string): void;
  addEventListener(type: 'open' | 'message', listener: (event: { stopImmediatePropagation(): void }) => void): void;
}

export type NativeSocketClass = new (url: string, protocols?: string | string[] | null, options?: { headers: Record<string, string> } | null) => NativeSocket;

const connecting = 0;

export function keepingClose(Base: NativeSocketClass): NativeSocketClass {
  return class extends Base {
    private kept: { readonly code?: number; readonly reason?: string } | null = null;

    constructor(...args: ConstructorParameters<NativeSocketClass>) {
      super(...args);
      // Added before anybody else's listeners, so they run first.
      this.addEventListener('open', () => {
        if (this.kept !== null) super.close(this.kept.code, this.kept.reason);
      });
      this.addEventListener('message', (event) => {
        if (this.kept !== null) event.stopImmediatePropagation();
      });
    }

    override close(code?: number, reason?: string): void {
      if (this.readyState === connecting) this.kept = { code, reason };
      super.close(code, reason);
    }
  };
}
