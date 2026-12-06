import assert from "node:assert/strict";
import test from "node:test";
import { applyStepEdits, copyStep, insertStep, moveStep, removeStepAt, rowsToVars, stepEditorState, stepKind, stepSummary, updateStep, varsToRows } from "./pipelines.js";

const steps = [
  { name: "checkout", run: "checkout.sh" },
  { name: "implement", agent: "implement" },
  { name: "approval", gate: { message: "Ship it?" } },
  { name: "deploy", trigger: { preset: "release" } },
];

test("stepKind classifies by the factory key that drives the step", () => {
  assert.equal(stepKind(steps[0]), "shell");
  assert.equal(stepKind(steps[1]), "agent");
  assert.equal(stepKind(steps[2]), "gate");
  assert.equal(stepKind(steps[3]), "trigger");
  assert.equal(stepKind({}), "shell");
});

test("stepSummary shows what the row does", () => {
  assert.equal(stepSummary(steps[0]), "checkout.sh");
  assert.equal(stepSummary(steps[1]), "implement");
  assert.equal(stepSummary(steps[2]), "Ship it?");
  assert.equal(stepSummary({ gate: {} }), "approval gate");
  assert.equal(stepSummary({ trigger: { pipeline: "release" } }), "release");
  assert.equal(stepSummary({}), "");
});

test("moveStep rearranges without mutating the original", () => {
  const moved = moveStep(steps, 0, 2);
  assert.deepEqual(moved.map(step => step.name), ["implement", "approval", "checkout", "deploy"]);
  assert.deepEqual(steps.map(step => step.name), ["checkout", "implement", "approval", "deploy"], "original untouched");
  assert.equal(moveStep(steps, 1, 1), steps, "same position is a no-op");
  assert.equal(moveStep(steps, 9, 0), steps, "out of range is a no-op");
  assert.equal(moveStep(steps, 0, 9), steps);
});

test("removeStepAt drops one step", () => {
  assert.deepEqual(removeStepAt(steps, 1).map(step => step.name), ["checkout", "approval", "deploy"]);
  assert.equal(removeStepAt(steps, 9), steps);
});

test("insertStep copies the step and clamps the index", () => {
  const source = { name: "legacy", run: "echo legacy" };
  const inserted = insertStep(steps, 1, source);
  assert.deepEqual(inserted.map(step => step.name), ["checkout", "legacy", "implement", "approval", "deploy"]);
  assert.notEqual(inserted[1], source, "inserted step is a copy");
  assert.deepEqual(insertStep(steps, 99, source).map(step => step.name), ["checkout", "implement", "approval", "deploy", "legacy"], "insert clamps to the end");
  assert.equal(insertStep(steps, -3, source)[0].name, "legacy", "insert clamps to the top");
});

test("varsToRows and rowsToVars round-trip, dropping empty keys", () => {
  assert.deepEqual(varsToRows({ env: "prod", region: "eu" }), [{ key: "env", value: "prod" }, { key: "region", value: "eu" }]);
  assert.deepEqual(varsToRows(undefined), []);
  assert.deepEqual(rowsToVars([{ key: "env", value: "prod" }, { key: "", value: "dropped" }, { key: " " }]), { env: "prod" });
});

test("stepEditorState reads every field, with gate and trigger as structured state", () => {
  assert.deepEqual(stepEditorState({ name: "work", run: "true", timeout: "30m", gate: { message: "Ship it?" } }), {
    name: "work", kind: "gate", before: "", after: "", run: "true", agent: "", harness: "", model: "",
    timeout: "30m", idle_timeout: "", gate: { message: "Ship it?", timeout: "", details: "" }, trigger: null,
  });
  assert.deepEqual(stepEditorState({}), {
    name: "", kind: "shell", before: "", after: "", run: "", agent: "", harness: "", model: "",
    timeout: "", idle_timeout: "", gate: null, trigger: null,
  });
  assert.deepEqual(stepEditorState({ name: "deploy", trigger: { preset: "release", vars: { env: "prod" } } }).trigger,
    { preset: "release", vars: [{ key: "env", value: "prod" }] });
});

test("applyStepEdits writes shell and agent steps with only the fields they allow", () => {
  const shell = applyStepEdits({ name: "old" }, { kind: "shell", name: "work", run: "echo hi", timeout: "2h", idle_timeout: "10m", harness: "pi", model: "sonnet", agent: "implement" });
  assert.deepEqual(shell, { name: "work", run: "echo hi", timeout: "2h", idle_timeout: "10m", harness: "pi", model: "sonnet" },
    "agent is not written for a shell step");
  const agent = applyStepEdits({}, { kind: "agent", name: "review", agent: "review", harness: "codex", model: "gpt-5", timeout: "1h" });
  assert.deepEqual(agent, { name: "review", agent: "review", timeout: "1h", harness: "codex", model: "gpt-5" });
  assert.deepEqual(applyStepEdits({}, { kind: "shell", name: "x", run: "", timeout: "1h" }), { name: "x", timeout: "1h" }, "emptied fields are dropped");
});

test("applyStepEdits switches step kind and drops fields the factory would reject", () => {
  const gated = applyStepEdits({ name: "work", run: "true", timeout: "1h" },
    { kind: "gate", name: "work", gate: { message: "Ship it?", timeout: "24h", details: "see PR" }, run: "true", timeout: "1h" });
  assert.deepEqual(gated, { name: "work", gate: { message: "Ship it?", timeout: "24h", details: "see PR" } },
    "run and step-level timeout are not written for a gate step");

  // A gate made explicit stays even while its fields are empty.
  assert.deepEqual(applyStepEdits({}, { kind: "gate", name: "approval", gate: { message: "", timeout: "", details: "" } }),
    { name: "approval", gate: {} });

  const triggered = applyStepEdits({}, { kind: "trigger", name: "deploy", trigger: { preset: "release", vars: [{ key: "env", value: "prod" }, { key: "", value: "x" }] } });
  assert.deepEqual(triggered, { name: "deploy", trigger: { preset: "release", vars: { env: "prod" } } });
  assert.deepEqual(applyStepEdits({}, { kind: "trigger", name: "deploy", trigger: { preset: "", vars: [] } }), { name: "deploy" },
    "an empty trigger is dropped");

  // before/after apply to any kind; the original step is never mutated.
  const original = { name: "work", run: "true" };
  assert.deepEqual(applyStepEdits(original, { kind: "shell", name: "work", before: "checkout", after: "", run: "true" }),
    { name: "work", before: "checkout", run: "true" });
  assert.deepEqual(original, { name: "work", run: "true" });
});

test("updateStep replaces one entry without mutating the original", () => {
  const replaced = updateStep(steps, 1, { name: "implement", agent: "review" });
  assert.equal(replaced[1].agent, "review");
  assert.equal(steps[1].agent, "implement", "original untouched");
  assert.equal(updateStep(steps, 9, { name: "x" }), steps, "out of range is a no-op");
  assert.equal(updateStep(steps, -1, { name: "x" }), steps);
});

test("copyStep detaches nested gate and trigger data", () => {
  const original = { name: "approval", gate: { message: "Ship it?" } };
  const copied = copyStep(original);
  copied.gate.message = "changed";
  assert.equal(original.gate.message, "Ship it?");
});