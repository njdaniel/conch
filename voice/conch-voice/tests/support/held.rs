//! A session loop that is busy when a test says so: the whole loop is one future, and while
//! it is held nothing polls it. Every other task of the client runs on, as when a step of the
//! loop takes long on a thread of its own.

use std::future::{Future, poll_fn};
use std::sync::{Arc, Mutex};
use std::task::{Poll, Waker};

/// The hold on one future. Cloning shares it.
#[derive(Clone, Default)]
pub struct Held(Arc<Mutex<State>>);

#[derive(Default)]
struct State {
    held: bool,
    waker: Option<Waker>,
}

impl Held {
    /// From now on the future is not run.
    pub fn hold(&self) {
        self.0.lock().unwrap().held = true;
    }

    /// The future runs again, and finds everything that happened meanwhile.
    pub fn let_go(&self) {
        let waker = {
            let mut state = self.0.lock().unwrap();
            state.held = false;
            state.waker.take()
        };
        if let Some(waker) = waker {
            waker.wake();
        }
    }

    /// Runs `future`, except while it is held.
    pub async fn over<F: Future>(self, future: F) -> F::Output {
        let mut future = Box::pin(future);
        poll_fn(|cx| {
            {
                let mut state = self.0.lock().unwrap();
                state.waker = Some(cx.waker().clone());
                if state.held {
                    return Poll::Pending;
                }
            }
            future.as_mut().poll(cx)
        })
        .await
    }
}
