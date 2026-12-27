export function createStatusLoader({ request, apply, requestTimeoutMillis, setTimer = setTimeout, clearTimer = clearTimeout }) {
  let latestRequest = 0;
  let cancelActive;

  async function refresh() {
    const requestNumber = ++latestRequest;
    cancelActive?.();
    let controller, timeout, interrupted;
    if (requestTimeoutMillis > 0) {
      controller = new AbortController();
      interrupted = new Promise((_, reject) => {
        const interrupt = message => {
          reject(new Error(message));
          controller.abort();
        };
        cancelActive = () => interrupt("Status request cancelled.");
        timeout = setTimer(() => interrupt("Status request timed out."), requestTimeoutMillis);
      });
    }

    try {
      // Race as well as abort: a stalled response or decoder must not keep
      // polling blocked, even if cancellation is not observed by the request.
      const status = interrupted ? await Promise.race([request(controller.signal), interrupted]) : await request();
      if (requestNumber !== latestRequest) return;
      apply({ kind: "success", status });
    } catch (error) {
      if (requestNumber !== latestRequest) return;
      apply({ kind: "error", message: error instanceof Error ? error.message : String(error) });
    } finally {
      if (timeout !== undefined) clearTimer(timeout);
      if (requestNumber === latestRequest) cancelActive = undefined;
    }
  }

  return {
    refresh,
    cancel() {
      latestRequest += 1;
      cancelActive?.();
      cancelActive = undefined;
    },
  };
}
