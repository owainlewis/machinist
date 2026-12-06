import assert from "node:assert/strict";
import test from "node:test";
import { applyStepEdits, copyStep, insertStep, moveStep, removeStepAt, stepEditorState, stepKind, stepSummary, updateStep } from "./pipelines.js";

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

test("stepEditorState reads the editable fields and defaults the rest to empty", () => {
  assert.deepEqual(stepEditorState({ name: "work", run: "true", timeout: "30m", gate: { message: "Ship it?" } }), {
    name: "work", run: "true", agent: "", timeout: "30m", idle_timeout: "",
  });
  assert.deepEqual(stepEditorState({}), { name: "", run: "", agent: "", timeout: "", idle_timeout: "" });
});

test("applyStepEdits applies edited fields and round-trips the rest untouched", () => {
  const step = {
    name: "work", run: "true", timeout: "1h", idle_timeout: "10m",
    before: "checkout", after: "publish", agent: "implement",
    gate: { message: "Ship it?", timeout: "24h" }, harness: "pi", model: "sonnet",
  };
  const edited = applyStepEdits(step, { name: "work", run: "echo edited", agent: "", timeout: "2h", idle_timeout: "" });
  assert.deepEqual(edited, {
    name: "work", run: "echo edited", timeout: "2h",
    before: "checkout", after: "publish", gate: { message: "Ship it?", timeout: "24h" }, harness: "pi", model: "sonnet",
  }, "emptied agent and idle_timeout are dropped; gate/before/after/harness/model round-trip");
  assert.equal(step.run, "true", "original step is not mutated");
  assert.equal(step.agent, "implement", "original step is not mutated");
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