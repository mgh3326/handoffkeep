import { describe, expect, it } from "vitest";
import type { BoardTask } from "../shared/boardTypes";
import { inView } from "./views";

const task = (values: Partial<BoardTask>): BoardTask => ({
  id: 1, title: "Task", lane: "test", kind: "implement", state: "developing",
  priority: 2, created_by: "test", created_at: "2026-01-01T00:00:00Z",
  updated_at: "2026-01-01T00:00:00Z", refs: {}, ...values,
});

describe("needs-me view", () => {
  it.each([
    ["plain backlog is not an operator action", task({ state: "backlog" }), false],
    ["plain unstarted is not an operator action", task({ state: "unstarted" }), false],
    ["awaiting a decision is an operator action", task({ awaiting_decision: true }), true],
    ["an open decision request on a live task is an operator action", task({ refs: { decision_request: { id: "d1", revision: 1, status: "open" } } }), true],
    ["a decide task on a live task is an operator action", task({ kind: "decide" }), true],
    ["a stalled reviewing task is an operator action", task({ state: "reviewing", stalled: true }), true],
    ["a completed decide task is not an operator action", task({ state: "completed", kind: "decide" }), false],
    ["an open decision request on a terminal task is excluded", task({ state: "dropped", refs: { decision_request: { id: "d1", revision: 1, status: "open" } } }), false],
  ])("%s", (_name, row, expected) => {
    expect(inView(row, "needs-me")).toBe(expected);
  });

  it("does not change the other views", () => {
    const row = task({ state: "backlog", stalled: true });
    expect(inView(row, "active")).toBe(false);
    expect(inView(row, "backlog")).toBe(true);
    expect(inView(row, "shipped")).toBe(false);
    expect(inView(row, "all")).toBe(true);
  });
});
