import { act, render, screen, within } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { CheckRunPage } from "./CheckRunPage";
import { CheckRunsPage } from "./CheckRunsPage";
import { parseCheckRunDetail, parseCheckRuns } from "./api";
import { checkRunDuration } from "./duration";
import type { CheckRun, CheckRunDetailResponse, CheckRunsResponse } from "./types";

const passing: CheckRun = {
  project: "demo-project", number: 4, started_at: "2026-12-29T03:00:00Z", ended_at: "2026-12-29T03:05:00Z", where: "made-up-host", head: "abc123",
  drives: [{ name: "road", verdict: "pass", minutes: 1.25 }], findings: [], figures: [],
};
const failing: CheckRun = {
  project: "demo-project", number: 3, started_at: "2026-12-28T03:00:00Z", ended_at: "2026-12-28T03:08:00Z", where: "made-up-host", head: "def456",
  drives: [{ name: "hill", verdict: "pass" }, { name: "road", verdict: "fail", minutes: 2.5, note: "rough road" }],
  findings: [{ task: 456, note: "line one\n<b>line two</b>", title: "Made up task", title_ko: "가짜 작업", title_ko_stale: false, state: "developing" }],
  figures: [
    { name: "frame time", value: 34.25, unit: "ms", limit: 30, previous: 31, previous_run: 2, change: 3.25 },
    { name: "lower", value: 18.5, unit: "fps", previous: 20, previous_run: 2, change: -1.5 },
    { name: "same", value: 3.5, previous: 3.5, previous_run: 2, change: 0 },
    { name: "first", value: 1.25 },
    { name: "under", value: 29, limit: 30 },
  ],
  note: "first line\n<b>literal text</b>",
};
const listPayload: CheckRunsResponse = { as_of: "2026-12-30T03:00:00Z", projects: ["demo-project", "other-project"], project: "demo-project", runs: [passing, failing] };
const detailPayload: CheckRunDetailResponse = { as_of: listPayload.as_of, run: failing };

function serve(body: unknown, status = 200) {
  vi.stubGlobal("fetch", vi.fn(async () => new Response(typeof body === "string" ? body : JSON.stringify(body), { status })));
}

function visitList(path = "/ui/check-runs") {
  window.history.pushState(null, "", path);
  return render(<CheckRunsPage />);
}
function visitDetail() {
  window.history.pushState(null, "", "/ui/check-runs/demo-project/3");
  return render(<CheckRunPage project="demo-project" number={3} />);
}
async function settle() { await act(async () => { for (let i = 0; i < 20; i += 1) await Promise.resolve(); }); }

afterEach(() => {
  vi.useRealTimers();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  window.history.pushState(null, "", "/");
});

describe("check run payload", () => {
  it("accepts list and detail shapes and rejects malformed payloads", () => {
    expect(parseCheckRuns(listPayload).runs).toHaveLength(2);
    expect(parseCheckRunDetail(detailPayload).run.number).toBe(3);
    expect(() => parseCheckRuns({ ...listPayload, runs: "bad" })).toThrow(/malformed check runs payload/);
    expect(() => parseCheckRunDetail({ ...detailPayload, run: { ...failing, drives: [{ ...failing.drives[0], verdict: "maybe" }] } })).toThrow();
  });
});

it("formats one second in seconds and exact short fractions in bounded minutes", () => {
  expect(checkRunDuration("2026-12-29T03:00:00Z", "2026-12-29T03:00:01Z")).toBe("1초");
  expect(checkRunDuration("2026-12-29T03:00:00Z", "2026-12-29T03:01:15Z")).toBe("1.25분");
});

describe("CheckRunsPage", () => {
  it("shows a passed run and a failed run with a figure over its limit in words", async () => {
    serve(listPayload);
    visitList();
    expect(window.location.pathname).toBe("/ui/check-runs");
    const first = await screen.findByRole("link", { name: /4차 점검/ });
    expect(screen.getByRole("heading", { name: "프로젝트 demo-project" })).toBeTruthy();
    expect(first.getAttribute("href")).toBe("/ui/check-runs/demo-project/4");
    expect(within(first).getByText("통과 1 / 1")).toBeTruthy();
    expect(within(first).getByText("소요 5분")).toBeTruthy();
    expect(within(first).getByText("발견 0건")).toBeTruthy();
    const second = screen.getByRole("link", { name: /3차 점검/ });
    expect(within(second).getByText("실패한 주행 있음 · 한도 초과 수치 1개")).toBeTruthy();
    expect(within(second).getByText("한도 초과 1건")).toBeTruthy();
    expect(within(second).getByText("통과 1 / 2")).toBeTruthy();
    expect(within(second).getByText("발견 1건")).toBeTruthy();
  });

  it("shows a one-second run without a repeating decimal", async () => {
    const quick = { ...passing, number: 5, ended_at: "2026-12-29T03:00:01Z" };
    serve({ ...listPayload, runs: [quick] });
    visitList();
    const row = await screen.findByRole("link", { name: /5차 점검/ });
    expect(within(row).getByText("소요 1초")).toBeTruthy();
  });

  it("updates the displayed default project when a later poll selects another one", async () => {
    vi.spyOn(document, "hidden", "get").mockReturnValue(false);
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
    let calls = 0;
    vi.stubGlobal("fetch", vi.fn(async () => {
      calls += 1;
      const response = calls === 1 ? listPayload : { ...listPayload, project: "other-project", runs: [{ ...passing, project: "other-project" }] };
      return { ok: true, status: 200, json: async () => response } as Response;
    }));
    visitList();
    await settle();
    expect(screen.getByRole("heading", { name: "프로젝트 demo-project" })).toBeTruthy();
    await act(async () => { vi.advanceTimersByTime(60_000); });
    await settle();
    expect(screen.getByRole("heading", { name: "프로젝트 other-project" })).toBeTruthy();
    expect(screen.getByRole("link", { name: /4차 점검/ }).getAttribute("href")).toBe("/ui/check-runs/other-project/4");
  });

  it("shows links to other projects, or the no-run state when no project has runs", async () => {
    serve(listPayload);
    visitList();
    const link = await screen.findByRole("link", { name: "other-project" });
    expect(link.getAttribute("href")).toBe("/ui/check-runs?project=other-project");
    serve({ ...listPayload, projects: [], project: "", runs: [] });
    visitList();
    expect(await screen.findByText("등록된 점검 실행이 없습니다.")).toBeTruthy();
  });

  it("shows loading and first-load failure without rendering empty data", async () => {
    vi.stubGlobal("fetch", vi.fn(() => new Promise(() => {})));
    visitList();
    expect(screen.getByRole("status").textContent).toBe("점검 실행 불러오는 중…");
    vi.unstubAllGlobals();
    serve("", 503);
    visitList();
    expect(await screen.findByText(/점검 실행 데이터를 불러오지 못했습니다/)).toBeTruthy();
    expect(screen.queryByText("등록된 점검 실행이 없습니다.")).toBeNull();
  });

  it("keeps older data and gives the time when refresh fails", async () => {
    vi.spyOn(document, "hidden", "get").mockReturnValue(false);
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
    let calls = 0;
    vi.stubGlobal("fetch", vi.fn(async () => {
      calls += 1;
      return calls === 1 ? ({ ok: true, status: 200, json: async () => listPayload } as Response) : ({ ok: false, status: 503, json: async () => ({}) } as Response);
    }));
    visitList();
    await settle();
    expect(screen.getByText("4차 점검")).toBeTruthy();
    await act(async () => { vi.advanceTimersByTime(60_000); });
    await settle();
    expect(screen.getByText(/갱신에 실패했습니다/).textContent).toContain("2026-12-30 12:00 KST");
    expect(screen.getByText("4차 점검")).toBeTruthy();
  });
});

describe("CheckRunPage", () => {
  it("orders failed drives first and renders finding, state, figures and note in order", async () => {
    serve(detailPayload);
    visitDetail();
    expect(window.location.pathname).toBe("/ui/check-runs/demo-project/3");
    await screen.findByRole("heading", { name: "3차 점검" });
    const main = screen.getByRole("main", { name: "점검 실행" });
    const headings = Array.from(main.querySelectorAll("h2")).map((heading) => heading.textContent);
    expect(headings).toEqual(["주행", "발견 사항", "수치", "메모"]);
    const driveNames = Array.from(main.querySelectorAll(".cr-drive .cr-row-head strong")).map((node) => node.textContent);
    expect(driveNames).toEqual(["road", "hill"]);
    expect(within(main).getByText("실패")).toBeTruthy();
    const task = within(main).getByRole("link", { name: /가짜 작업/ });
    expect(task.getAttribute("href")).toBe("/ui/tasks/456");
    expect(within(task).getByText("개발 중")).toBeTruthy();
    expect(Array.from(main.querySelectorAll(".cr-preserve-text")).some((node) => node.textContent === "line one\n<b>line two</b>")).toBe(true);
    expect(Array.from(main.querySelectorAll(".cr-preserve-text")).some((node) => node.textContent?.includes("<b>literal text</b>"))).toBe(true);
    expect(within(main).queryByText("literal text", { exact: true })).toBeNull();
    expect(within(main).getByText("한도 초과")).toBeTruthy();
    expect(within(main).getByText("+3.25 (2차 대비)")).toBeTruthy();
    expect(within(main).getByText("-1.5 (2차 대비)")).toBeTruthy();
    expect(within(main).getByText("변화 없음", { exact: true })).toBeTruthy();
    expect(within(main).getAllByText("이전 값 없음")).toHaveLength(2);
    expect(within(main).getByText("34.25 ms")).toBeTruthy();
    expect(within(main).getByText("1.25")).toBeTruthy();
  });

  it("shows a one-second duration in seconds", async () => {
    const quick = { ...failing, started_at: "2026-12-29T03:00:00Z", ended_at: "2026-12-29T03:00:01Z" };
    serve({ ...detailPayload, run: quick });
    visitDetail();
    expect((await screen.findByRole("heading", { name: "3차 점검" })).parentElement?.textContent).toContain("소요 1초");
  });

  it("shows loading, first-load failure, and not-found states", async () => {
    vi.stubGlobal("fetch", vi.fn(() => new Promise(() => {})));
    visitDetail();
    expect(screen.getByRole("status").textContent).toBe("점검 실행 불러오는 중…");
    vi.unstubAllGlobals();
    serve("", 503);
    visitDetail();
    expect(await screen.findByText(/점검 실행 데이터를 불러오지 못했습니다/)).toBeTruthy();
    serve({ error: "not_found" }, 404);
    visitDetail();
    expect(await screen.findByText("점검 실행을 찾을 수 없습니다.")).toBeTruthy();
  });

  it("keeps older run data with its as-of time after a failed refresh", async () => {
    vi.spyOn(document, "hidden", "get").mockReturnValue(false);
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
    let calls = 0;
    vi.stubGlobal("fetch", vi.fn(async () => {
      calls += 1;
      return calls === 1 ? ({ ok: true, status: 200, json: async () => detailPayload } as Response) : ({ ok: false, status: 503, json: async () => ({}) } as Response);
    }));
    visitDetail();
    await settle();
    await act(async () => { vi.advanceTimersByTime(60_000); });
    await settle();
    expect(screen.getByText(/갱신에 실패했습니다/).textContent).toContain("2026-12-30 12:00 KST");
    expect(screen.getByRole("heading", { name: "3차 점검" })).toBeTruthy();
  });
});
