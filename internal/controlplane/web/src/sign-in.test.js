import assert from "node:assert/strict";
import test from "node:test";
import React, { act } from "react";
import { createRoot } from "react-dom/client";
import { JSDOM } from "jsdom";
import { createServer } from "vite";

async function mountSignIn(context, { url, authStatus, fetchImpl, props = {} }) {
  const dom = new JSDOM('<div id="root"></div>', { url });
  const previous = new Map();
  for (const name of ["window", "document", "navigator", "localStorage", "Event", "MouseEvent", "HTMLElement", "getComputedStyle", "fetch", "IS_REACT_ACT_ENVIRONMENT"]) {
    previous.set(name, Object.getOwnPropertyDescriptor(globalThis, name));
    if (name in dom.window) Object.defineProperty(globalThis, name, { configurable: true, writable: true, value: dom.window[name] });
  }
  globalThis.fetch = fetchImpl;
  const server = await createServer({ server: { middlewareMode: true, hmr: false }, appType: "custom" });
  let root;
  context.after(async () => {
    globalThis.IS_REACT_ACT_ENVIRONMENT = true;
    await act(async () => root?.unmount());
    await server.close();
    dom.window.close();
    for (const [name, descriptor] of previous) {
      if (descriptor) Object.defineProperty(globalThis, name, descriptor);
      else delete globalThis[name];
    }
  });
  globalThis.IS_REACT_ACT_ENVIRONMENT = false;
  const { SignIn } = await server.ssrLoadModule("/src/sign-in.jsx");
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  root = createRoot(document.getElementById("root"));
  await act(async () => {
    root.render(React.createElement(SignIn, { authStatus, onSignedIn: () => {}, ...props }));
  });
}

test("GitHub OAuth mode hides token input and prepares fragment invites", { timeout: 30000 }, async context => {
  const preparedTokens = [];
  await mountSignIn(context, {
    url: "http://localhost/#/invite#minv_secret123",
    authStatus: { methods: ["github"], token_signin_enabled: false },
    fetchImpl: async (url, options = {}) => {
      if (url === "/api/v1/invites/prepare" && options.method === "POST") {
        preparedTokens.push(JSON.parse(options.body).token);
        return { ok: true, status: 200, json: async () => ({ valid: true, role: "member", target_hint: "github:alice", start_url: "/auth/github/start" }) };
      }
      throw new Error(`unexpected ${url}`);
    },
  });

  // Fragment secret was cleared from URL and sent via POST.
  assert.deepEqual(preparedTokens, ["minv_secret123"]);
  assert.equal(window.location.hash, "#/sign-in");
  assert.equal(document.querySelector("#token"), null, "token input hidden when token_signin_enabled is false");
  assert.equal(document.querySelector("#token-hint"), null, "token helper hint hidden when token_signin_enabled is false");
  const oauthLink = document.querySelector(".sign-in-oauth-btn");
  assert.ok(oauthLink);
  assert.equal(oauthLink.getAttribute("href"), "/auth/github/start");
  assert.match(document.querySelector('[role="status"]').textContent, /invited as member/);
});

test("SignIn shows friendly error banners for OAuth denial reasons", { timeout: 30000 }, async context => {
  await mountSignIn(context, {
    url: "http://localhost/#/sign-in?error=not_invited",
    authStatus: { methods: ["github"], token_signin_enabled: false },
    fetchImpl: async () => { throw new Error("unexpected fetch"); },
  });
  assert.match(document.querySelector('[role="alert"]').textContent, /not invited/i);
});

test("SignIn shows token creation helper hint immediately when token sign-in is enabled", { timeout: 30000 }, async context => {
  await mountSignIn(context, {
    url: "http://localhost/#/sign-in",
    authStatus: { methods: [], token_signin_enabled: true },
    fetchImpl: async () => { throw new Error("unexpected fetch"); },
  });
  const input = document.querySelector("#token");
  const hint = document.querySelector("#token-hint");
  assert.ok(input);
  assert.ok(hint, "expected token helper hint before any error occurs");
  assert.equal(input.getAttribute("aria-describedby"), "token-hint");
  assert.match(hint.textContent, /machinist token create <name>/);
  assert.equal(document.querySelector('[role="alert"]'), null);
});

test("SignIn replaces a boot error with a token error that has no Retry button", { timeout: 30000 }, async context => {
  let releaseSession;
  let retries = 0;
  await mountSignIn(context, {
    url: "http://localhost/#/sign-in",
    authStatus: { methods: [], token_signin_enabled: true },
    props: { error: "boot failed", onRetry: async () => { retries += 1; } },
    fetchImpl: async (url, options = {}) => {
      if (url === "/api/v1/session" && options.method === "POST") {
        await new Promise(resolve => { releaseSession = resolve; });
        return { ok: false, status: 400, json: async () => ({ error: "invalid token" }) };
      }
      throw new Error(`unexpected ${url}`);
    },
  });
  const bootAlert = document.querySelector('[role="alert"]');
  assert.match(bootAlert.textContent, /boot failed/);
  assert.ok(bootAlert.querySelector(".page-error-retry"), "boot error offers Retry");

  const input = document.querySelector("#token");
  const setValue = Object.getOwnPropertyDescriptor(window.HTMLInputElement.prototype, "value").set;
  await act(async () => {
    setValue.call(input, "bad-token");
    input.dispatchEvent(new window.Event("input", { bubbles: true }));
  });
  await act(async () => {
    document.querySelector("form").dispatchEvent(new window.Event("submit", { bubbles: true, cancelable: true }));
  });
  assert.equal(document.querySelector('[role="alert"]'), null, "boot error stays cleared while sign-in is pending");

  await act(async () => { releaseSession(); });
  for (let i = 0; i < 20 && !document.querySelector('[role="alert"]'); i++) {
    await act(() => new Promise(resolve => setTimeout(resolve, 10)));
  }
  const tokenAlert = document.querySelector('[role="alert"]');
  assert.ok(tokenAlert, "expected token error banner");
  assert.match(tokenAlert.textContent, /invalid token/);
  assert.equal(tokenAlert.querySelector(".page-error-retry"), null, "token error has no Retry button");
  assert.equal(retries, 0);
});

test("App passes boot /api/v1/auth/status fetch errors to SignIn and recovers on retry", { timeout: 30000 }, async context => {
  const dom = new JSDOM('<div id="root"></div>', { url: "http://localhost/#/" });
  const previous = new Map();
  for (const name of ["window", "document", "navigator", "localStorage", "Event", "MouseEvent", "HTMLElement", "getComputedStyle", "fetch", "IS_REACT_ACT_ENVIRONMENT"]) {
    previous.set(name, Object.getOwnPropertyDescriptor(globalThis, name));
    if (name in dom.window) Object.defineProperty(globalThis, name, { configurable: true, writable: true, value: dom.window[name] });
  }
  let attempts = 0;
  globalThis.fetch = async url => {
    if (url === "/api/v1/auth/status") {
      attempts += 1;
      if (attempts === 1) {
        return { ok: false, status: 503, json: async () => ({ error: "control plane starting" }) };
      }
      return { ok: true, status: 200, json: async () => ({ authenticated: false, methods: ["github"], token_signin_enabled: true }) };
    }
    throw new Error(`unexpected ${url}`);
  };
  const server = await createServer({ server: { middlewareMode: true, hmr: false }, appType: "custom", logLevel: "silent" });
  let appRoot;
  context.after(async () => {
    globalThis.IS_REACT_ACT_ENVIRONMENT = true;
    await act(async () => appRoot?.unmount());
    await server.close();
    dom.window.close();
    for (const [name, descriptor] of previous) {
      if (descriptor) Object.defineProperty(globalThis, name, descriptor);
      else delete globalThis[name];
    }
  });
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  const loaded = await server.ssrLoadModule("/src/main.jsx");
  appRoot = loaded.appRoot;

  for (let i = 0; i < 40 && !document.querySelector(".sign-in"); i++) {
    await act(() => new Promise(resolve => setTimeout(resolve, 20)));
  }
  const alert = document.querySelector('.sign-in [role="alert"]');
  assert.ok(alert, "expected boot error banner on SignIn");
  assert.match(alert.textContent, /control plane starting/);

  const retryBtn = alert.querySelector(".page-error-retry");
  assert.ok(retryBtn, "expected Retry button on boot error banner");
  await act(async () => retryBtn.dispatchEvent(new dom.window.MouseEvent("click", { bubbles: true })));
  for (let i = 0; i < 40 && !document.querySelector(".sign-in-oauth-btn"); i++) {
    await act(() => new Promise(resolve => setTimeout(resolve, 20)));
  }
  assert.ok(document.querySelector(".sign-in-oauth-btn"), "retry loads updated auth methods");
  assert.equal(document.querySelector('.sign-in [role="alert"]'), null, "boot error clears after successful retry");
});
