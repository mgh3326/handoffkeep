import { afterEach, expect, it, vi } from "vitest";
import { loadWorkStatusBacklog, loadWorkStatusPage, loadWorkStatusSummary } from "./api";

const summary = {
  total_open: 5,
  backlog: 2,
  in_work: 1,
  in_review: 1,
  waiting_deploy: 1,
  merged_no_deploy_project: 0,
  merged_before_deploy: 0,
  bundle_parents: 0,
};

function pagePayload(overrides: Record<string, unknown> = {}) {
  return {
    generated_at: "2026-11-05T05:00:00Z",
    summary,
    projects: [],
    in_work: [],
    backlog: [],
    queued: [],
    movement: [],
    backlog_total: 2,
    ...overrides,
  };
}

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
    summary,
  })));
  vi.stubGlobal("fetch", fetcher);
  expect(await loadWorkStatusSummary()).toEqual({
    generated_at: "2026-11-05T05:00:00Z",
    summary,
  });
});

it("loads and validates the status page view", async () => {
  const fetcher = vi.fn(async () => new Response(JSON.stringify(pagePayload())));
  vi.stubGlobal("fetch", fetcher);
  expect(await loadWorkStatusPage()).toEqual(pagePayload());
  expect(fetcher).toHaveBeenCalledWith("/ui/api/work-status?view=status");
});

it("rejects a status page payload without backlog_total", async () => {
  const payload = pagePayload();
  delete (payload as Record<string, unknown>).backlog_total;
  const fetcher = vi.fn(async () => new Response(JSON.stringify(payload)));
  vi.stubGlobal("fetch", fetcher);
  await expect(loadWorkStatusPage()).rejects.toThrow("malformed work-status payload");
});

it("rejects a status page payload carrying backlog rows", async () => {
  const payload = pagePayload({
    backlog: [{
      id: 1,
      title: "row",
      project: null,
      state: "backlog",
      priority: 1,
      created_at: "2026-11-05T04:00:00Z",
    }],
  });
  vi.stubGlobal("fetch", vi.fn(async () => new Response(JSON.stringify(payload))));
  await expect(loadWorkStatusPage()).rejects.toThrow("malformed work-status payload");
});

it("loads the backlog page and its project or unassigned query", async () => {
  const task = {
    id: 7,
    title: "paged task",
    project: null,
    state: "backlog",
    priority: 1,
    created_at: "2026-11-05T04:00:00Z",
    parent_id: null,
    bundle_id: null,
  };
  const payload = {
    generated_at: "2026-11-05T05:00:00Z",
    total: 1,
    offset: 50,
    tasks: [task],
    next_offset: null,
  };
  const fetcher = vi.fn(async () => new Response(JSON.stringify(payload)));
  vi.stubGlobal("fetch", fetcher);
  expect(await loadWorkStatusBacklog({ kind: "project", name: "_none" }, 50)).toEqual(payload);
  expect(await loadWorkStatusBacklog({ kind: "unassigned" }, 0)).toEqual(payload);
  expect(fetcher).toHaveBeenNthCalledWith(1, "/ui/api/work-status/backlog?project=_none&offset=50");
  expect(fetcher).toHaveBeenNthCalledWith(2, "/ui/api/work-status/backlog?unassigned=true&offset=0");
});

it("rejects a malformed backlog payload", async () => {
  const fetcher = vi.fn(async () => new Response(JSON.stringify({
    generated_at: "2026-11-05T05:00:00Z",
    total: 1,
    offset: 0,
    tasks: [],
    next_offset: "50",
  })));
  vi.stubGlobal("fetch", fetcher);
  await expect(loadWorkStatusBacklog({ kind: "all" }, 0)).rejects.toThrow("malformed work-status payload");
  expect(fetcher).toHaveBeenCalledWith("/ui/api/work-status/backlog?offset=0");
});
