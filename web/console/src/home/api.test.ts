import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { invalidateAttention, loadAttention } from "./api";

const payload = {
  generated_at: "2026-11-05T05:00:00Z",
  decisions: { count: 0, overdue: 0, items: [] },
  tasks: { count: 0, awaiting_decision: 0, stalled: 0, items: [] },
  deploys: { count: 0, events_capped: false, items: [] },
};

let clock = 1_000_000;

beforeEach(() => {
  clock = 1_000_000;
  invalidateAttention();
  vi.spyOn(Date, "now").mockImplementation(() => clock);
});

afterEach(() => {
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  invalidateAttention();
});

function okResponse() {
  return new Response(JSON.stringify(payload));
}

it("shares one request within 5 s, in flight and after it resolves", async () => {
  const fetcher = vi.fn(async () => okResponse());
  vi.stubGlobal("fetch", fetcher);
  const first = loadAttention();
  const second = loadAttention();
  expect(second).toBe(first);
  await first;
  expect(fetcher).toHaveBeenCalledTimes(1);
  const third = loadAttention();
  expect(third).toBe(first);
  expect(fetcher).toHaveBeenCalledTimes(1);
});

it("starts a new request after 5 s", async () => {
  const fetcher = vi.fn(async () => okResponse());
  vi.stubGlobal("fetch", fetcher);
  await loadAttention();
  clock += 4999;
  await loadAttention();
  expect(fetcher).toHaveBeenCalledTimes(1);
  clock += 5000;
  await loadAttention();
  expect(fetcher).toHaveBeenCalledTimes(2);
});

it("does not share a rejected request with the next call", async () => {
  const fetcher = vi.fn()
    .mockResolvedValueOnce(new Response("", { status: 503 }))
    .mockResolvedValueOnce(okResponse());
  vi.stubGlobal("fetch", fetcher);
  await expect(loadAttention()).rejects.toThrow();
  await loadAttention();
  expect(fetcher).toHaveBeenCalledTimes(2);
});

it("starts a new request after an explicit invalidation", async () => {
  const fetcher = vi.fn(async () => okResponse());
  vi.stubGlobal("fetch", fetcher);
  await loadAttention();
  invalidateAttention();
  await loadAttention();
  expect(fetcher).toHaveBeenCalledTimes(2);
});
