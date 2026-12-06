import assert from "node:assert/strict";
import test from "node:test";
import { copyStep, insertStep, moveStep, removeStepAt, stepKind, stepSummary } from "./pipelines.js";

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

test("copyStep detaches nested gate and trigger data", () => {
  const original = { name: "approval", gate: { message: "Ship it?" } };
  const copied = copyStep(original);
  copied.gate.message = "changed";
  assert.equal(original.gate.message, "Ship it?");
});