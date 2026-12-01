const requestTimeoutMs = 10_000;

// Bound the whole operation, including body readers and transports that
// cannot cancel their underlying work.
export async function withRequestDeadline<T>(
  run: (signal: AbortSignal) => Promise<T>, fallback: T, caller?: AbortSignal,
): Promise<T> {
  if (caller?.aborted) return fallback;
  const controller = new AbortController();
  let abort = () => {};
  const cancelled = new Promise<T>((resolve) => {
    abort = () => {
      resolve(fallback);
      controller.abort();
    };
  });
  caller?.addEventListener('abort', abort, { once: true });
  const timer = window.setTimeout(abort, requestTimeoutMs);
  try {
    return await Promise.race([run(controller.signal), cancelled]);
  } finally {
    window.clearTimeout(timer);
    caller?.removeEventListener('abort', abort);
  }
}
