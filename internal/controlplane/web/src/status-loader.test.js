import assert from "node:assert/strict";
import test from "node:test";
import { createStatusLoader } from "./status-loader.js";

test("an older success cannot replace a newer request failure", async () => {
  const first = deferred();
  const second = deferred();
  const requests = [first.promise, second.promise];
  const applied = [];
  const loader = createStatusLoader({ request: () => requests.shift(), apply: (result) => applied.push(result) });

  const olderRefresh = loader.refresh();
  const newerRefresh = loader.refresh();
  second.reject(new Error("newer request failed"));
  await newerRefresh;
  first.resolve({ tickets: [] });
  await olderRefresh;

  assert.deepEqual(applied, [{ kind: "error", message: "newer request failed" }]);
});

test("timeout and cancellation abort hung requests, clear timers, and produce no stale result", async () => {
  const signals = [];
  const timers = new Map();
  const applied = [];
  let id = 0;
  const loader = createStatusLoader({
    request: signal => { signals.push(signal); return new Promise(() => {}); },
    requestTimeoutMillis: 15_000,
    apply: result => applied.push(result),
    setTimer: callback => { timers.set(++id, callback); return id; },
    clearTimer: timer => timers.delete(timer),
  });
  const first = loader.refresh();
  timers.get(1)();
  await first;
  assert.equal(signals[0].aborted, true);
  assert.equal(timers.size, 0);
  assert.deepEqual(applied, [{ kind: "error", message: "Status request timed out." }]);

  const second = loader.refresh();
  const third = loader.refresh();
  await second;
  assert.equal(signals[1].aborted, true, "a superseded fetch is aborted");
  assert.equal(timers.size, 1);
  loader.cancel();
  await third;
  assert.equal(signals[2].aborted, true, "cleanup aborts the current fetch");
  assert.equal(timers.size, 0);
  assert.equal(applied.length, 1, "cancelled requests cannot replace the latest result");
});

test("generic status loader leaves unbounded callers unchanged", async () => {
  const pending = deferred();
  const applied = [];
  const args = [];
  let timerCalls = 0;
  const loader = createStatusLoader({
    request: (...values) => { args.push(values); return pending.promise; },
    apply: result => applied.push(result),
    setTimer: () => { timerCalls++; return 1; },
    clearTimer: () => {},
  });
  const refresh = loader.refresh();
  try {
    assert.equal(timerCalls, 0);
    assert.deepEqual(args, [[]]);
  } finally {
    loader.cancel();
    pending.resolve({ tickets: [] });
    await refresh;
  }
  assert.deepEqual(applied, []);
});

function deferred() {
  let resolve;
  let reject;
  const promise = new Promise((resolvePromise, rejectPromise) => {
    resolve = resolvePromise;
    reject = rejectPromise;
  });
  return { promise, resolve, reject };
}
