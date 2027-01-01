// The WebSocket of the per-person stream (#3332), over React Native's.
//
// React Native's Android side knows a socket only once it is open
// (WebSocketModule.kt), so a close() before that does nothing: the handshake
// goes on, and the connection would stay up after the app left the front or
// signed out. So a socket that was closed while it was connecting is closed
// again when it opens.
//
// Input: the WebSocket class, an address and who listens. Output: a handle
// that closes it, after which the listeners hear nothing. It never logs.
import type { SocketEvents, SocketHandle } from '../logic/personStream';

// A handler as React Native and as this file type it: written as a method, so
// that the compiler takes either's event type.
type Handler<E> = { handle(event: E): void }['handle'];

export interface PhoneSocket {
  onopen: Handler<never> | null;
  onmessage: Handler<{ data?: unknown }> | null;
  onclose: Handler<{ code?: number; reason?: string }> | null;
  close(): void;
}

export function socketOpener(Socket: new (url: string) => PhoneSocket): (url: string, events: SocketEvents) => SocketHandle {
  return (url, events) => {
    const socket = new Socket(url);
    let closed = false;
    socket.onopen = () => {
      if (closed) socket.close();
      else events.onOpen();
    };
    socket.onmessage = (event) => {
      if (!closed) events.onFrame(event.data);
    };
    // An error is followed by a close, which says all the app needs.
    socket.onclose = (event) => {
      if (!closed) events.onClose(event.code ?? 1006, event.reason);
    };
    return {
      close: () => {
        closed = true;
        socket.close();
      },
    };
  };
}
