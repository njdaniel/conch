//! LiveKit's signalling socket, closed so that Leave arrives (#3463).
//!
//! livekit 0.9.4 leaves a room by writing Leave and a WebSocket Close frame, and drops the
//! socket at once. It has stopped reading by then. If anything LiveKit sent is still unread,
//! the kernel closes the connection with a reset and throws away what it had not sent yet,
//! and Leave can be in there: with Nagle's algorithm on, it waits for the acknowledgement of
//! the frame before it. LiveKit then keeps the participant until its media times out, about
//! 20 s later.
//!
//! So a connection that carried Leave is closed by reading on until the server closes its
//! side, which it does once it has read Leave. The SDK takes a transport of its user's for
//! this ([`livekit_net::set_ws_client`]); everything else is its own transport's.

use std::future::Future;
use std::pin::Pin;
use std::sync::Arc;
use std::sync::atomic::{AtomicBool, Ordering};
use std::time::Duration;

use livekit_net::{Header, TransportError, WsClient, WsConnectResult, WsConnection};

/// How long the server is waited for after Leave. Two round trips are enough, one for the
/// frame before Leave and one for Leave. Well inside the 2 s that leaving a room may take.
pub const LEAVE_ARRIVES: Duration = Duration::from_millis(800);

/// The first byte of an encoded `SignalRequest` that holds a `leave`: field 8, length
/// delimited. The message is one `oneof`, so its field comes first.
const LEAVE_TAG: u8 = (8 << 3) | 2;

/// What `async_trait` makes of an `async fn`.
type Boxed<'a, T> = Pin<Box<dyn Future<Output = T> + Send + 'a>>;

/// Makes the SDK's signalling connections this module's. The first call counts.
pub fn install() {
    if !livekit_net::has_ws_client()
        && let Some(inner) = livekit_net::ws_client()
    {
        livekit_net::set_ws_client(Arc::new(Client { inner }));
    }
}

struct Client {
    inner: Arc<dyn WsClient>,
}

impl WsClient for Client {
    fn connect<'a, 'b>(
        &'a self,
        url: String,
        headers: Vec<Header>,
        timeout_ms: u64,
    ) -> Boxed<'b, Result<WsConnectResult, TransportError>>
    where
        'a: 'b,
        Self: 'b,
    {
        Box::pin(async move {
            let opened = self.inner.connect(url, headers, timeout_ms).await?;
            Ok(WsConnectResult {
                connection: Arc::new(Connection {
                    inner: opened.connection,
                    leaving: AtomicBool::new(false),
                }),
            })
        })
    }
}

struct Connection {
    inner: Arc<dyn WsConnection>,
    /// Leave was handed to the socket.
    leaving: AtomicBool,
}

impl WsConnection for Connection {
    fn send<'a, 'b>(&'a self, frame: Vec<u8>) -> Boxed<'b, Result<(), TransportError>>
    where
        'a: 'b,
        Self: 'b,
    {
        if frame.first() == Some(&LEAVE_TAG) {
            self.leaving.store(true, Ordering::SeqCst);
        }
        self.inner.send(frame)
    }

    fn recv<'a, 'b>(&'a self) -> Boxed<'b, Result<Option<Vec<u8>>, TransportError>>
    where
        'a: 'b,
        Self: 'b,
    {
        self.inner.recv()
    }

    fn close<'a, 'b>(&'a self) -> Boxed<'b, ()>
    where
        'a: 'b,
        Self: 'b,
    {
        Box::pin(async move {
            // A connection closed to be opened again (a resume) may be dead: nobody waits.
            if !self.leaving.load(Ordering::SeqCst) {
                return self.inner.close().await;
            }
            let arrives = async {
                self.inner.close().await;
                while let Ok(Some(_)) = self.inner.recv().await {}
            };
            if tokio::time::timeout(LEAVE_ARRIVES, arrives).await.is_err() {
                log::warn!(
                    "LiveKit did not answer the room leave within {} ms",
                    LEAVE_ARRIVES.as_millis()
                );
            }
        })
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use futures_util::{SinkExt, StreamExt};
    use tokio::net::TcpListener;
    use tokio::sync::oneshot;
    use tokio::time::Instant;
    use tokio_tungstenite::tungstenite::Message;

    /// An encoded `SignalRequest` with a Leave: `reason` CLIENT_INITIATED, `action`
    /// DISCONNECT (which is 0 and so not written).
    const LEAVE: [u8; 4] = [LEAVE_TAG, 2, 2 << 3, 1];
    /// A frame that is not Leave (field 5, a mute), larger than what the server's kernel
    /// takes while nobody reads: what follows it stays in this side's send buffer, as Leave
    /// does behind a frame that is not acknowledged yet.
    fn earlier() -> Vec<u8> {
        let mut frame = vec![(5 << 3) | 2];
        frame.resize(256 * 1024, 0);
        frame
    }

    /// A server that sends something once the client is `up`, so that it is not read together
    /// with the handshake's answer and stays unread, and that reads nothing itself until
    /// `read`. Gives whether Leave was among what it read before the connection ended.
    async fn server(
        listener: TcpListener,
        up: oneshot::Receiver<()>,
        sent: oneshot::Sender<()>,
        read: oneshot::Receiver<()>,
    ) -> bool {
        let (socket, _) = listener.accept().await.unwrap();
        let mut socket = tokio_tungstenite::accept_async(socket).await.unwrap();
        up.await.unwrap();
        socket
            .send(Message::Binary(vec![0; 64].into()))
            .await
            .unwrap();
        sent.send(()).unwrap();
        let _ = read.await;
        while let Some(Ok(message)) = socket.next().await {
            if matches!(&message, Message::Binary(data) if data[..] == LEAVE) {
                return true;
            }
        }
        false
    }

    async fn listener() -> (TcpListener, String) {
        let socket = tokio::net::TcpSocket::new_v4().unwrap();
        socket.set_recv_buffer_size(4096).unwrap();
        socket.bind("127.0.0.1:0".parse().unwrap()).unwrap();
        let listener = socket.listen(1).unwrap();
        let url = format!("ws://{}/", listener.local_addr().unwrap());
        (listener, url)
    }

    async fn connect(url: String) -> Arc<dyn WsConnection> {
        let client = Client {
            inner: livekit_net::testing::native_ws_client(),
        };
        client
            .connect(url, Vec::new(), 5_000)
            .await
            .unwrap()
            .connection
    }

    /// #3463: Leave is still in the send buffer and something is unread when the SDK closes
    /// the connection. Dropping the socket there loses Leave.
    #[tokio::test]
    async fn leave_arrives_although_something_is_unread_and_leave_is_still_unsent() {
        let (listener, url) = listener().await;
        let (up, is_up) = oneshot::channel();
        let (sent, was_sent) = oneshot::channel();
        let (read, may_read) = oneshot::channel();
        let server = tokio::spawn(server(listener, is_up, sent, may_read));
        let connection = connect(url).await;
        up.send(()).unwrap();
        was_sent.await.unwrap();
        connection.send(earlier()).await.unwrap();
        connection.send(LEAVE.to_vec()).await.unwrap();
        // The server reads once this side has closed, or is seen to wait with that.
        let closing = tokio::spawn(async move {
            connection.close().await;
            drop(connection);
        });
        let started = Instant::now();
        while !closing.is_finished() && started.elapsed() < Duration::from_millis(200) {
            tokio::time::sleep(Duration::from_millis(5)).await;
        }
        read.send(()).unwrap();
        assert!(server.await.unwrap(), "the server never read Leave");
        closing.await.unwrap();
        assert!(
            started.elapsed() < LEAVE_ARRIVES,
            "the server's close ends the wait"
        );
    }

    #[tokio::test]
    async fn a_server_that_never_answers_holds_the_leave_for_the_limit_only() {
        let (listener, url) = listener().await;
        let (up, is_up) = oneshot::channel();
        let (sent, was_sent) = oneshot::channel();
        let (_read, may_read) = oneshot::channel();
        let server = tokio::spawn(server(listener, is_up, sent, may_read));
        let connection = connect(url).await;
        up.send(()).unwrap();
        was_sent.await.unwrap();
        connection.send(LEAVE.to_vec()).await.unwrap();
        let started = Instant::now();
        connection.close().await;
        let took = started.elapsed();
        assert!(took >= LEAVE_ARRIVES && took < LEAVE_ARRIVES + Duration::from_millis(500));
        server.abort();
    }

    /// The SDK closes a dead connection too, to open the next one.
    #[tokio::test]
    async fn a_connection_that_carried_no_leave_closes_without_waiting() {
        let (listener, url) = listener().await;
        let (up, is_up) = oneshot::channel();
        let (sent, was_sent) = oneshot::channel();
        let (_read, may_read) = oneshot::channel();
        let server = tokio::spawn(server(listener, is_up, sent, may_read));
        let connection = connect(url).await;
        up.send(()).unwrap();
        was_sent.await.unwrap();
        connection.send(vec![(5 << 3) | 2, 0]).await.unwrap();
        let started = Instant::now();
        connection.close().await;
        assert!(started.elapsed() < LEAVE_ARRIVES / 2);
        server.abort();
    }

    /// Cargo would keep two versions of livekit-net side by side, and the SDK would then ask
    /// the other one for its transport: this module would do nothing, and nothing would say so.
    #[test]
    fn the_sdk_uses_the_same_livekit_net() {
        let lock = include_str!("../../Cargo.lock");
        assert_eq!(lock.matches("name = \"livekit-net\"").count(), 1);
    }
}
