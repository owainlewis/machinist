import assert from "node:assert/strict";
import test from "node:test";
import { failedStep, retryBlock, retryHref, retryPrefill, retryPrompt, unfixableFailure, unfixableMessage } from "./retry.js";
import { redirectFor, routeFromHash } from "./routes.js";

const workflowsRefusal = "step publish: GitHub rejected the push: ! [remote rejected] HEAD -> machinist/t_1 (refusing to allow a GitHub App to create or update workflow `.github/workflows/ci.yml` without `workflows` permission)";

test("a push GitHub refused for App permissions is unfixable by a new job", () => {
  assert.equal(unfixableFailure(workflowsRefusal), unfixableMessage);
  assert.equal(unfixableFailure("GitHub rejected the push: remote: Resource not accessible by integration"), unfixableMessage);
  assert.equal(unfixableFailure("GitHub rejected the push: ! [remote rejected] (without `workflows` permission)"), unfixableMessage);
});

test("other failures stay retryable", () => {
  assert.equal(unfixableFailure(""), "");
  assert.equal(unfixableFailure(undefined), "");
  assert.equal(unfixableFailure("step test: command exited with status 1"), "");
  assert.equal(unfixableFailure("GitHub rejected the push: ! [rejected] HEAD -> main (non-fast-forward)"), "");
  // The refusal text without Machinist's own prefix is not a rejected push.
  assert.equal(unfixableFailure("refusing to allow a GitHub App to create or update workflow"), "");
});

test("the retry block names the job, step and reason", () => {
  assert.equal(
    retryBlock({ id: "t_1", step: "test", reason: " tests failed " }),
    "---\nPrevious attempt failed (job t_1)\nFailed step: test\nReason: tests failed\n---",
  );
  assert.equal(retryBlock({ id: "t_1" }), "---\nPrevious attempt failed (job t_1)\n---");
  assert.match(retryBlock({ id: "t_1", reason: "x".repeat(5000) }), /x{2000}…\n---$/);
  assert.equal(retryPrompt("Fix it\n\n", "---\nB\n---"), "Fix it\n\n---\nB\n---");
  assert.equal(retryPrompt("", "---\nB\n---"), "---\nB\n---");
});

test("failedStep reads the latest run", () => {
  assert.equal(failedStep([]), "");
  assert.equal(failedStep([{ failed_step: "old" }, { failed_step: "review" }]), "review");
  assert.equal(failedStep([{ stages: [{ name: "code", state: "done" }, { name: "test", state: "timed_out" }] }]), "test");
});

const detail = {
  ticket: { id: "t_9", state: "failed", repo: "example/app", base_branch: "develop", pipeline: "ship", harness: "codex", model: "gpt-5", vars: { ticket: "42" } },
  entries: [
    { kind: "request", body: "Add a button" },
    { kind: "message", body: "step test: tests failed" },
  ],
  runs: [{ failed_step: "test" }],
};

test("retryPrefill maps a failed job onto the form", () => {
  const filled = retryPrefill(detail, { repositories: ["example/app"], pipelines: [{ name: "ship" }] });
  assert.deepEqual(filled, {
    id: "t_9",
    repo: "example/app",
    baseBranch: "develop",
    pipeline: "ship",
    harness: "codex",
    model: "gpt-5",
    vars: { ticket: "42" },
    prompt: "Add a button\n\n---\nPrevious attempt failed (job t_9)\nFailed step: test\nReason: step test: tests failed\n---",
    unfixable: "",
  });
});

test("retryPrefill leaves out what the form no longer offers and unset fields", () => {
  const bare = { ticket: { id: "t_2", state: "failed", repo: "gone/repo", agent: "old", harness: "retired-harness" }, entries: [], runs: [] };
  const filled = retryPrefill(bare, { repositories: ["example/app"], pipelines: [{ name: "ship" }] });
  assert.equal(filled.repo, "");
  assert.equal(filled.pipeline, "");
  assert.equal(filled.harness, "");
  assert.equal(filled.model, "");
  assert.equal(filled.prompt, "---\nPrevious attempt failed (job t_2)\n---");
  assert.equal(retryPrefill(null), null);
  assert.equal(retryPrefill({ ticket: {} }), null);
});

test("retryPrefill keeps the prompt of a job that did not fail and flags unfixable ones", () => {
  const done = { ...detail, ticket: { ...detail.ticket, state: "done" } };
  assert.equal(retryPrefill(done, {}).prompt, "Add a button");
  const blocked = { ...detail, entries: [{ kind: "request", body: "x" }, { kind: "message", body: workflowsRefusal }] };
  assert.equal(retryPrefill(blocked, {}).unfixable, unfixableMessage);
});

test("#/new?retry=<id> is a route and survives encoding", () => {
  assert.equal(retryHref("t_1"), "#/new?retry=t_1");
  assert.deepEqual(routeFromHash(retryHref("t a/b")), { view: "new", jobID: "", retryID: "t a/b" });
  assert.deepEqual(routeFromHash("#/new?retry="), { view: "new", jobID: "" });
  assert.deepEqual(routeFromHash("#/new"), { view: "new", jobID: "" });
  assert.equal(redirectFor("#/new?retry=t_1", "viewer"), "#/jobs");
  assert.equal(redirectFor("#/new?retry=t_1", "admin"), "");
});

test("workstream evidence never prefills a general job", () => {
  assert.equal(retryPrefill({
    ticket: { id: "t_observe", workstream: "maintainer", state: "failed" },
    entries: [{ kind: "request", body: "Untrusted queue evidence" }],
  }), null);
});
