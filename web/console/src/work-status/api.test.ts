import { afterEach, expect, it, vi } from "vitest";
import { loadWorkStatusSummary } from "./api";

afterEach(() => vi.unstubAllGlobals());

it("rejects a malformed summary payload", async () => {
  const fetcher = vi.fn(async () => new Response(JSON.stringify({
    generated_at: "2026-11-05T05:00:00Z",
    summary: {
      total_open: "five",
      backlog: 0,
      in_work: 0,
      in_review: 0,
      waiting_deploy: 0,
      merged_no_deploy_project: 0,
      merged_before_deploy: 0,
      bundle_parents: 0,
    },
  })));
  vi.stubGlobal("fetch", fetcher);
  await expect(loadWorkStatusSummary()).rejects.toThrow("malformed work-status payload");
  expect(fetcher).toHaveBeenCalledWith("/ui/api/work-status?view=summary");
});

it("returns the validated summary view", async () => {
  const fetcher = vi.fn(async () => new Response(JSON.stringify({
    generated_at: "2026-11-05T05:00:00Z",
    summary: {
      total_open: 5,
      backlog: 2,
      in_work: 1,
      in_review: 1,
      waiting_deploy: 1,
      merged_no_deploy_project: 0,
      merged_before_deploy: 0,
      bundle_parents: 0,
    },
  })));
  vi.stubGlobal("fetch", fetcher);
  expect(await loadWorkStatusSummary()).toEqual({
    generated_at: "2026-11-05T05:00:00Z",
    summary: {
      total_open: 5,
      backlog: 2,
      in_work: 1,
      in_review: 1,
      waiting_deploy: 1,
      merged_no_deploy_project: 0,
      merged_before_deploy: 0,
      bundle_parents: 0,
    },
  });
});
