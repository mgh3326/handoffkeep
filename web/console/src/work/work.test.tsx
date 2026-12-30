import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { fetchBoardTasks, fetchTaskDetail } from "../shared/boardApi";
import type { BoardTask } from "../shared/boardTypes";
import { STORAGE_KEYS, writeStored } from "../shared/storage";
import { TaskRecord } from "./TaskRecord";
import { WorkPage } from "./WorkPage";
import { inView } from "./views";
import { navKey } from "../app/routes";

const task: BoardTask = { id: 101, title: "Example task", lane: "x", kind: "implement", state: "developing", priority: 2, created_by: "operator", created_at: "2026-11-05T00:00:00Z", updated_at: "2026-11-05T01:00:00Z", refs: {}, project: "a" };
const detail = { task, events: [], dwell: [], participants: { task_ref: "hk:task/101", coverage: "not_collected", segments: [] }, origins: [], documents: [], documents_truncated: false, changes: [], jobs: [], origins_truncated: false, changes_truncated: false, jobs_truncated: false };
const json = (data: unknown) => new Response(JSON.stringify(data), { status: 200, headers: { "Content-Type": "application/json" } });
const csrfMeta = (value = "fixture") => {
  document.querySelector('meta[name="hk-csrf"]')?.remove();
  const meta = document.createElement("meta");
  meta.name = "hk-csrf";
  meta.content = value;
  document.head.append(meta);
};
beforeEach(() => {
  vi.stubGlobal("matchMedia", () => ({ matches: false, addEventListener() {}, removeEventListener() {} }));
  writeStored(STORAGE_KEYS.taskSections, "{}");
});
afterEach(() => {
  vi.unstubAllGlobals();
  vi.useRealTimers();
  document.querySelector('meta[name="hk-csrf"]')?.remove();
  writeStored(STORAGE_KEYS.taskSections, "{}");
  window.history.replaceState(null, "", "/ui");
});

describe("Work", () => {
  it("W1 rejects malformed changes and shows a load error", async () => {
    vi.stubGlobal("fetch", vi.fn(async () => json({ ...detail, changes: {} })));
    await expect(fetchTaskDetail(101)).rejects.toThrow("malformed");
    render(<TaskRecord id={101} />);
    expect(await screen.findByText("불러오지 못함")).toBeTruthy();
  });
  it("W2 counts the view predicates and excludes completed decisions", () => {
    const rows = [{ ...task, awaiting_decision: true }, { ...task, id: 102, state: "completed", kind: "decide" }, { ...task, id: 103, state: "backlog" }];
    expect(rows.filter(t => inView(t, "needs-me")).map(t => t.id)).toEqual([101]);
    expect(rows.filter(t => inView(t, "active"))).toHaveLength(1);
    expect(rows.filter(t => inView(t, "all"))).toHaveLength(3);
  });
  it("W4 rejects a non-advancing cursor", async () => {
    vi.stubGlobal("fetch", vi.fn(async () => json({ tasks: [task], states: [], generated_at: "now", truncated: true, next_after_id: 101 })));
    await expect(fetchBoardTasks("a")).rejects.toThrow("non-advancing");
  });
  it("W4 walks a task list beyond 5000 rows to the end", async () => {
    const cursors: number[] = [];
    const count = 5050;
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => {
      const afterID = Number(new URL(String(input), "https://hk.test").searchParams.get("after_id") ?? 0);
      cursors.push(afterID);
      const endID = Math.min(count, afterID + 500);
      const rows = Array.from({ length: endID - afterID }, (_, i) => ({ ...task, id: afterID + i + 1 }));
      return json({ tasks: rows, states: [], generated_at: "now", truncated: endID < count, next_after_id: endID });
    }));
    const result = await fetchBoardTasks("a");
    expect(result.tasks).toHaveLength(count);
    expect(result.truncated).toBe(false);
    expect(cursors).toContain(5000);
    expect(Math.max(...cursors)).toBe(5000);
  });
  it("W4 sends the set on every board page and keeps the project and cursor", async () => {
    const urls: URL[] = [];
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => {
      const url = new URL(String(input), "https://hk.test");
      urls.push(url);
      const cursor = Number(url.searchParams.get("after_id") || 0);
      return json({ tasks: cursor ? [] : [task], states: [], generated_at: "now", truncated: cursor === 0, next_after_id: cursor ? 0 : 101 });
    }));
    await fetchBoardTasks("a", "closed");
    expect(urls.map(url => [url.searchParams.get("project"), url.searchParams.get("set"), url.searchParams.get("after_id")])).toEqual([["a", "closed", null], ["a", "closed", "101"]]);
  });
  it("W5 includes unknown states in All", () => { expect(inView({ ...task, state: "future_state" }, "all")).toBe(true); });
  it("shows the open set and its counts before closed finishes, then fills in all counts", async () => {
    window.history.replaceState(null, "", "/ui/work?project=a&view=all");
    let resolveClosed!: (response: Response) => void;
    const requested: string[] = [];
    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL) => {
      const url = new URL(String(input), "https://hk.test");
      if (url.pathname.endsWith("/projects")) return Promise.resolve(json({ projects: ["a"], owners: [] }));
      if (url.pathname.endsWith("/inbox/state")) return Promise.resolve(json({ items: [] }));
      if (url.pathname.endsWith("/board/tasks")) {
        const set = url.searchParams.get("set") || "";
        requested.push(set);
        if (set === "open") return Promise.resolve(json({ tasks: [task], states: [], generated_at: "open-time", truncated: false }));
        return new Promise<Response>(resolve => { resolveClosed = resolve; });
      }
      return Promise.resolve(new Response("", { status: 404 }));
    }));
    render(<WorkPage />);
    expect(await screen.findByText("Example task")).toBeTruthy();
    const nav = screen.getByRole("navigation", { name: "작업 보기" });
    expect(within(nav).getByRole("button", { name: "내 차례 0" })).toBeTruthy();
    expect(within(nav).getByRole("button", { name: "진행 중 1" })).toBeTruthy();
    expect(within(nav).getByRole("button", { name: "대기 0" })).toBeTruthy();
    expect(within(nav).getByRole("button", { name: "완료, 건수 확인 중" })).toBeTruthy();
    expect(within(nav).getByRole("button", { name: "전체, 건수 확인 중" })).toBeTruthy();
    const closedLoading = screen.getByRole("status");
    expect(closedLoading.textContent).toBe("닫힌 작업을 불러오는 중");
    expect(closedLoading.compareDocumentPosition(document.querySelector("#work-row-101")!) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(requested).toEqual(["open", "closed"]);
    await act(async () => resolveClosed(json({ tasks: [{ ...task, id: 102, state: "completed" }], states: [], generated_at: "closed-time", truncated: false })));
    expect(await within(nav).findByRole("button", { name: "완료 1" })).toBeTruthy();
    expect(within(nav).getByRole("button", { name: "전체 2" })).toBeTruthy();
  });
  it("counts every tab from the merged rows when one task moved to closed during the cycle", async () => {
    window.history.replaceState(null, "", "/ui/work?project=a&view=all");
    const openTasks = [
      { ...task, title: "moved while reading", updated_at: "2026-11-05T01:00:00Z" },
      { ...task, id: 102, title: "still working" },
    ];
    const closedTasks = [
      { ...task, title: "now completed", state: "completed", updated_at: "2026-11-05T02:00:00Z" },
      { ...task, id: 103, title: "already completed", state: "completed" },
    ];
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => {
      const url = new URL(String(input), "https://hk.test");
      if (url.pathname.endsWith("/projects")) return json({ projects: ["a"] });
      if (url.pathname.endsWith("/inbox/state")) return json({ items: [] });
      if (url.pathname.endsWith("/board/tasks")) return json({ tasks: url.searchParams.get("set") === "open" ? openTasks : closedTasks, states: [], generated_at: "now", truncated: false });
      return new Response("", { status: 404 });
    }));
    render(<WorkPage />);
    expect(await screen.findByText("now completed")).toBeTruthy();
    const nav = screen.getByRole("navigation", { name: "작업 보기" });
    expect(within(nav).getByRole("button", { name: "내 차례 0" })).toBeTruthy();
    expect(within(nav).getByRole("button", { name: "진행 중 1" })).toBeTruthy();
    expect(within(nav).getByRole("button", { name: "대기 0" })).toBeTruthy();
    expect(within(nav).getByRole("button", { name: "완료 2" })).toBeTruthy();
    expect(within(nav).getByRole("button", { name: "전체 3" })).toBeTruthy();
    expect(document.querySelectorAll(".work-rows a[id^='work-row-']")).toHaveLength(3);
  });
  it("shows no counts or empty state before open and does not request closed after open failure", async () => {
    window.history.replaceState(null, "", "/ui/work?project=a&view=all");
    const urls: string[] = [];
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => {
      const url = new URL(String(input), "https://hk.test");
      urls.push(url.toString());
      if (url.pathname.endsWith("/projects")) return json({ projects: ["a"] });
      return new Response("", { status: 500 });
    }));
    render(<WorkPage />);
    const nav = screen.getByRole("navigation", { name: "작업 보기" });
    expect(within(nav).getByRole("button", { name: "내 차례, 건수 확인 중" })).toBeTruthy();
    expect(screen.queryByText("지금 처리할 일 없음")).toBeNull();
    expect(await screen.findByRole("alert")).toBeTruthy();
    expect(urls.filter(url => url.includes("/board/tasks"))).toHaveLength(1);
    expect(urls.find(url => url.includes("/board/tasks"))).toContain("set=open");
  });
  it("does not start closed or next-page reads for an obsolete open cycle", async () => {
    window.history.replaceState(null, "", "/ui/work?project=a&view=all");
    let resolveAOpen!: (response: Response) => void;
    const requests: URL[] = [];
    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL) => {
      const url = new URL(String(input), "https://hk.test");
      if (url.pathname.endsWith("/projects")) return Promise.resolve(json({ projects: ["a", "b"] }));
      if (url.pathname.endsWith("/inbox/state")) return Promise.resolve(json({ items: [] }));
      if (url.pathname.endsWith("/board/tasks")) {
        requests.push(url);
        if (url.searchParams.get("project") === "a") return new Promise<Response>(resolve => { resolveAOpen = resolve; });
        return Promise.resolve(json({ tasks: [{ ...task, id: 202, project: "b" }], states: [], generated_at: "b", truncated: false }));
      }
      return Promise.resolve(new Response("", { status: 404 }));
    }));
    render(<WorkPage />);
    fireEvent.change(await screen.findByLabelText("프로젝트"), { target: { value: "b" } });
    expect(await screen.findByText("Example task")).toBeTruthy();
    await act(async () => resolveAOpen(json({ tasks: [task], states: [], generated_at: "a", truncated: false })));
    expect(requests.filter(url => url.searchParams.get("project") === "a").map(url => url.searchParams.get("set"))).toEqual(["open"]);
  });
  it("stops an obsolete open page walk before requesting its next page", async () => {
    window.history.replaceState(null, "", "/ui/work?project=a&view=all");
    let resolveAOpen!: (response: Response) => void;
    const requests: URL[] = [];
    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL) => {
      const url = new URL(String(input), "https://hk.test");
      if (url.pathname.endsWith("/projects")) return Promise.resolve(json({ projects: ["a", "b"] }));
      if (url.pathname.endsWith("/inbox/state")) return Promise.resolve(json({ items: [] }));
      if (url.pathname.endsWith("/board/tasks")) {
        requests.push(url);
        if (url.searchParams.get("project") === "a") return new Promise<Response>(resolve => { resolveAOpen = resolve; });
        return Promise.resolve(json({ tasks: [{ ...task, id: 202, project: "b" }], states: [], generated_at: "b", truncated: false }));
      }
      return Promise.resolve(new Response("", { status: 404 }));
    }));
    render(<WorkPage />);
    fireEvent.change(await screen.findByLabelText("프로젝트"), { target: { value: "b" } });
    expect(await screen.findByText("Example task")).toBeTruthy();
    await act(async () => resolveAOpen(json({ tasks: [task], states: [], generated_at: "a", truncated: true, next_after_id: 101 })));
    expect(requests.filter(url => url.searchParams.get("project") === "a").map(url => url.searchParams.get("after_id"))).toEqual([null]);
  });
  it("hides a project's old visit until its new open set loads", async () => {
    window.history.replaceState(null, "", "/ui/work?project=a&view=all");
    let aOpenCalls = 0;
    let aClosedCalls = 0;
    let resolveBOpen!: (response: Response) => void;
    let resolveReturnOpen!: (response: Response) => void;
    let resolveReturnClosed!: (response: Response) => void;
    const requests: URL[] = [];
    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL) => {
      const url = new URL(String(input), "https://hk.test");
      if (url.pathname.endsWith("/projects")) return Promise.resolve(json({ projects: ["a", "b"] }));
      if (url.pathname.endsWith("/inbox/state")) return Promise.resolve(json({ items: [] }));
      if (url.pathname.endsWith("/board/tasks")) {
        requests.push(url);
        const project = url.searchParams.get("project");
        const set = url.searchParams.get("set");
        if (project === "a" && set === "open") {
          aOpenCalls += 1;
          return aOpenCalls === 1 ? Promise.resolve(json({ tasks: [{ ...task, title: "old A" }], states: [], generated_at: "old-a", truncated: false })) : new Promise<Response>(resolve => { resolveReturnOpen = resolve; });
        }
        if (project === "a") {
          aClosedCalls += 1;
          return aClosedCalls === 1 ? Promise.resolve(json({ tasks: [{ ...task, id: 102, title: "old A closed", state: "completed" }], states: [], generated_at: "old-a-closed", truncated: false })) : new Promise<Response>(resolve => { resolveReturnClosed = resolve; });
        }
        if (set === "open") return new Promise<Response>(resolve => { resolveBOpen = resolve; });
        return Promise.resolve(json({ tasks: [{ ...task, id: 202, project: "b", title: "B" }], states: [], generated_at: "b", truncated: false }));
      }
      return Promise.resolve(new Response("", { status: 404 }));
    }));
    render(<WorkPage />);
    expect(await screen.findByText("old A closed")).toBeTruthy();
    fireEvent.change(screen.getByLabelText("프로젝트"), { target: { value: "b" } });
    await waitFor(() => expect(requests.some(url => url.searchParams.get("project") === "b" && url.searchParams.get("set") === "open")).toBe(true));
    fireEvent.change(screen.getByLabelText("프로젝트"), { target: { value: "a" } });
    const nav = screen.getByRole("navigation", { name: "작업 보기" });
    expect(screen.queryByText("old A")).toBeNull();
    expect(screen.queryByText("old A closed")).toBeNull();
    for (const label of ["내 차례", "진행 중", "대기", "완료", "전체"]) {
      expect(within(nav).getByRole("button", { name: `${label}, 건수 확인 중` })).toBeTruthy();
    }
    await waitFor(() => expect(aOpenCalls).toBe(2));
    await act(async () => resolveReturnOpen(json({ tasks: [{ ...task, title: "new A" }], states: [], generated_at: "new-a", truncated: false })));
    expect(await screen.findByText("new A")).toBeTruthy();
    expect(screen.queryByText("old A closed")).toBeNull();
    expect(within(nav).getByRole("button", { name: "완료, 건수 확인 중" })).toBeTruthy();
    expect(within(nav).getByRole("button", { name: "전체, 건수 확인 중" })).toBeTruthy();
    await act(async () => resolveReturnClosed(json({ tasks: [], states: [], generated_at: "new-a-closed", truncated: false })));
    expect(await within(nav).findByRole("button", { name: "완료 0" })).toBeTruthy();
    await act(async () => resolveBOpen(json({ tasks: [{ ...task, id: 202, project: "b", title: "late B" }], states: [], generated_at: "b", truncated: false })));
    expect(screen.queryByText("old A")).toBeNull();
    expect(screen.queryByText("old A closed")).toBeNull();
    expect(requests.filter(url => url.searchParams.get("project") === "b").map(url => url.searchParams.get("set"))).toEqual(["open"]);
  });
  it("rechecks inbox state on a failed refresh and once during a normal cycle", async () => {
    window.history.replaceState(null, "", "/ui/work?project=a&view=needs-me");
    let openCalls = 0;
    let inboxCalls = 0;
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => {
      const url = new URL(String(input), "https://hk.test");
      if (url.pathname.endsWith("/projects")) return json({ projects: ["a"] });
      if (url.pathname.endsWith("/inbox/state")) { inboxCalls += 1; return json({ items: [] }); }
      if (url.pathname.endsWith("/board/tasks")) {
        openCalls += 1;
        return openCalls === 1 ? json({ tasks: [{ ...task, awaiting_decision: true }], states: [], generated_at: "first", truncated: false }) : new Response("", { status: 500 });
      }
      return new Response("", { status: 404 });
    }));
    render(<WorkPage />);
    expect(await screen.findByText("Example task")).toBeTruthy();
    expect(inboxCalls).toBe(1);
    await act(async () => { window.dispatchEvent(new Event("hk-task-changed")); });
    expect(await screen.findByRole("alert")).toBeTruthy();
    expect(inboxCalls).toBe(2);
  });
  it("waits for each open and closed page before requesting the next one", async () => {
    window.history.replaceState(null, "", "/ui/work?project=a&view=all");
    const releases: ((response: Response) => void)[] = [];
    const requests: URL[] = [];
    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL) => {
      const url = new URL(String(input), "https://hk.test");
      if (url.pathname.endsWith("/projects")) return Promise.resolve(json({ projects: ["a"] }));
      if (url.pathname.endsWith("/inbox/state")) return Promise.resolve(json({ items: [] }));
      if (url.pathname.endsWith("/board/tasks")) {
        requests.push(url);
        return new Promise<Response>(resolve => releases.push(resolve));
      }
      return Promise.resolve(new Response("", { status: 404 }));
    }));
    render(<WorkPage />);
    const release = async (index: number, data: unknown) => { await act(async () => { releases[index](json(data)); }); };
    await waitFor(() => expect(requests).toHaveLength(1));
    expect(requests[0].searchParams.get("set")).toBe("open");
    await release(0, { tasks: [{ ...task, id: 101 }], states: [], generated_at: "open-1", truncated: true, next_after_id: 101 });
    await waitFor(() => expect(requests).toHaveLength(2));
    expect(requests[1].searchParams.get("set")).toBe("open");
    expect(requests[1].searchParams.get("after_id")).toBe("101");
    await release(1, { tasks: [{ ...task, id: 102 }], states: [], generated_at: "open-2", truncated: false });
    await waitFor(() => expect(requests).toHaveLength(3));
    expect(requests[2].searchParams.get("set")).toBe("closed");
    await release(2, { tasks: [{ ...task, id: 201, state: "completed" }], states: [], generated_at: "closed-1", truncated: true, next_after_id: 201 });
    await waitFor(() => expect(requests).toHaveLength(4));
    expect(requests[3].searchParams.get("set")).toBe("closed");
    expect(requests[3].searchParams.get("after_id")).toBe("201");
    expect(requests.map(url => [url.searchParams.get("project"), url.searchParams.get("set"), url.searchParams.get("after_id")])).toEqual([["a", "open", null], ["a", "open", "101"], ["a", "closed", null], ["a", "closed", "201"]]);
    await release(3, { tasks: [{ ...task, id: 202, state: "completed" }], states: [], generated_at: "closed-2", truncated: false });
  });
  it("shows no tab counts or empty state while the initial open read is pending", async () => {
    window.history.replaceState(null, "", "/ui/work?project=a&view=needs-me");
    let resolveOpen!: (response: Response) => void;
    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL) => {
      const url = new URL(String(input), "https://hk.test");
      if (url.pathname.endsWith("/projects")) return Promise.resolve(json({ projects: ["a"] }));
      if (url.pathname.endsWith("/board/tasks")) return new Promise<Response>(resolve => { resolveOpen = resolve; });
      if (url.pathname.endsWith("/inbox/state")) return Promise.resolve(json({ items: [] }));
      return Promise.resolve(new Response("", { status: 404 }));
    }));
    render(<WorkPage />);
    const nav = screen.getByRole("navigation", { name: "작업 보기" });
    for (const label of ["내 차례", "진행 중", "대기", "완료", "전체"]) {
      expect(within(nav).getByRole("button", { name: `${label}, 건수 확인 중` })).toBeTruthy();
    }
    expect(screen.queryByText("지금 처리할 일 없음")).toBeNull();
    await act(async () => resolveOpen(json({ tasks: [task], states: [], generated_at: "open", truncated: false })));
  });
  it("keeps the open row and scopes the closed error to closed views", async () => {
    window.history.replaceState(null, "", "/ui/work?project=a&view=all");
    let rejectClosed!: (error: Error) => void;
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => {
      const url = new URL(String(input), "https://hk.test");
      if (url.pathname.endsWith("/projects")) return json({ projects: ["a"] });
      if (url.pathname.endsWith("/inbox/state")) return json({ items: [] });
      if (url.pathname.endsWith("/board/tasks")) return url.searchParams.get("set") === "open" ? json({ tasks: [task], states: [], generated_at: "now", truncated: false }) : new Promise<Response>((_, reject) => { rejectClosed = reject; });
      return new Response("", { status: 404 });
    }));
    render(<WorkPage />);
    expect(await screen.findByText("Example task")).toBeTruthy();
    await act(async () => rejectClosed(new Error("offline")));
    expect(screen.getByRole("alert")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "완료, 건수 확인 중" }));
    expect(screen.getByRole("alert").textContent).toBe("닫힌 작업을 불러오지 못함");
    fireEvent.click(screen.getByRole("button", { name: "진행 중 1" }));
    expect(screen.queryByText("닫힌 작업을 불러오지 못함")).toBeNull();
    expect(screen.getByText("Example task")).toBeTruthy();
  });
  it("merges duplicate ids by updated time and lets closed win ties within one cycle", async () => {
    window.history.replaceState(null, "", "/ui/work?project=a&view=all");
    const openNewer = { ...task, title: "open newer", updated_at: "2026-11-05T03:00:00Z" };
    const closedOlder = { ...task, title: "closed older", updated_at: "2026-11-05T02:00:00Z", state: "completed" };
    const openOlder = { ...task, id: 102, title: "open older", updated_at: "2026-11-05T01:00:00Z" };
    const closedNewer = { ...task, id: 102, title: "closed newer", updated_at: "2026-11-05T04:00:00Z", state: "completed" };
    const openTie = { ...task, id: 103, title: "open tie", updated_at: "2026-11-05T02:00:00Z" };
    const closedTie = { ...task, id: 103, title: "closed tie", updated_at: openTie.updated_at, state: "completed" };
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => {
      const url = new URL(String(input), "https://hk.test");
      if (url.pathname.endsWith("/projects")) return json({ projects: ["a"] });
      if (url.pathname.endsWith("/inbox/state")) return json({ items: [] });
      if (url.pathname.endsWith("/board/tasks")) return json({ tasks: url.searchParams.get("set") === "open" ? [openNewer, openOlder, openTie] : [closedOlder, closedNewer, closedTie], states: [], generated_at: "now", truncated: false });
      return new Response("", { status: 404 });
    }));
    render(<WorkPage />);
    expect(await screen.findByText("open newer")).toBeTruthy();
    expect(screen.getByText("closed newer")).toBeTruthy();
    expect(screen.getByText("closed tie")).toBeTruthy();
    expect(screen.queryByText("closed older")).toBeNull();
    expect(screen.queryByText("open older")).toBeNull();
    expect(screen.queryByText("open tie")).toBeNull();
    expect(document.querySelectorAll("#work-row-101")).toHaveLength(1);
    expect(document.querySelectorAll("#work-row-102")).toHaveLength(1);
    expect(document.querySelectorAll("#work-row-103")).toHaveLength(1);
  });
  it("lets the new open set replace a duplicate from the previous cycle's closed set", async () => {
    window.history.replaceState(null, "", "/ui/work?project=a&view=all");
    let openCalls = 0;
    let resolveSecondClosed!: (response: Response) => void;
    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL) => {
      const url = new URL(String(input), "https://hk.test");
      if (url.pathname.endsWith("/projects")) return Promise.resolve(json({ projects: ["a"] }));
      if (url.pathname.endsWith("/inbox/state")) return Promise.resolve(json({ items: [] }));
      if (url.pathname.endsWith("/board/tasks")) {
        if (url.searchParams.get("set") === "open") {
          openCalls += 1;
          const title = openCalls === 1 ? "first open" : "new open";
          const updated_at = openCalls === 1 ? "2026-11-05T04:00:00Z" : "2026-11-05T03:00:00Z";
          return Promise.resolve(json({ tasks: [{ ...task, title, updated_at }], states: [], generated_at: `open-${openCalls}`, truncated: false }));
        }
        if (openCalls === 1) return Promise.resolve(json({ tasks: [{ ...task, title: "old closed", state: "completed", updated_at: "2026-11-05T05:00:00Z" }], states: [], generated_at: "closed-1", truncated: false }));
        return new Promise<Response>(resolve => { resolveSecondClosed = resolve; });
      }
      return Promise.resolve(new Response("", { status: 404 }));
    }));
    render(<WorkPage />);
    expect(await screen.findByText("old closed")).toBeTruthy();
    await act(async () => { window.dispatchEvent(new Event("hk-task-changed")); });
    expect(await screen.findByText("new open")).toBeTruthy();
    expect(screen.queryByText("old closed")).toBeNull();
    await act(async () => resolveSecondClosed(json({ tasks: [{ ...task, title: "second closed", state: "completed", updated_at: "2026-11-05T02:00:00Z" }], states: [], generated_at: "closed-2", truncated: false })));
    expect(screen.getByText("new open")).toBeTruthy();
    expect(screen.queryByText("second closed")).toBeNull();
  });
  it("ignores a closed response that arrives after switching projects", async () => {
    window.history.replaceState(null, "", "/ui/work?project=a&view=all");
    let resolveOldClosed!: (response: Response) => void;
    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL) => {
      const url = new URL(String(input), "https://hk.test");
      if (url.pathname.endsWith("/projects")) return Promise.resolve(json({ projects: ["a", "b"] }));
      if (url.pathname.endsWith("/inbox/state")) return Promise.resolve(json({ items: [] }));
      if (url.pathname.endsWith("/board/tasks")) {
        const project = url.searchParams.get("project");
        const set = url.searchParams.get("set");
        if (project === "a" && set === "open") return Promise.resolve(json({ tasks: [{ ...task, title: "project a open" }], states: [], generated_at: "a", truncated: false }));
        if (project === "a") return new Promise<Response>(resolve => { resolveOldClosed = resolve; });
        return Promise.resolve(json({ tasks: [{ ...task, id: 202, project: "b", title: "project b row" }], states: [], generated_at: "b", truncated: false }));
      }
      return Promise.resolve(new Response("", { status: 404 }));
    }));
    render(<WorkPage />);
    expect(await screen.findByText("project a open")).toBeTruthy();
    fireEvent.change(screen.getByLabelText("프로젝트"), { target: { value: "b" } });
    expect(await screen.findByText("project b row")).toBeTruthy();
    await act(async () => resolveOldClosed(json({ tasks: [{ ...task, id: 201, title: "late project a closed", state: "completed" }], states: [], generated_at: "a-closed", truncated: false })));
    expect(screen.queryByText("project a open")).toBeNull();
    expect(screen.queryByText("late project a closed")).toBeNull();
    expect(screen.getByText("project b row")).toBeTruthy();
  });
  it("ignores an open response that arrives after switching projects", async () => {
    window.history.replaceState(null, "", "/ui/work?project=a&view=all");
    let resolveOldOpen!: (response: Response) => void;
    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL) => {
      const url = new URL(String(input), "https://hk.test");
      if (url.pathname.endsWith("/projects")) return Promise.resolve(json({ projects: ["a", "b"] }));
      if (url.pathname.endsWith("/inbox/state")) return Promise.resolve(json({ items: [] }));
      if (url.pathname.endsWith("/board/tasks")) {
        const project = url.searchParams.get("project");
        const set = url.searchParams.get("set");
        if (project === "a" && set === "open") return new Promise<Response>(resolve => { resolveOldOpen = resolve; });
        return Promise.resolve(json({ tasks: [{ ...task, id: 202, project: "b", title: "project b row" }], states: [], generated_at: "b", truncated: false }));
      }
      return Promise.resolve(new Response("", { status: 404 }));
    }));
    render(<WorkPage />);
    fireEvent.change(await screen.findByLabelText("프로젝트"), { target: { value: "b" } });
    expect(await screen.findByText("project b row")).toBeTruthy();
    await act(async () => resolveOldOpen(json({ tasks: [{ ...task, title: "late project a open" }], states: [], generated_at: "a", truncated: false })));
    expect(screen.queryByText("late project a open")).toBeNull();
    expect(screen.getByText("project b row")).toBeTruthy();
  });
  it("keeps old open rows and shows the error when a later open read fails", async () => {
    window.history.replaceState(null, "", "/ui/work?project=a&view=all");
    let openCalls = 0;
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => {
      const url = new URL(String(input), "https://hk.test");
      if (url.pathname.endsWith("/projects")) return json({ projects: ["a"] });
      if (url.pathname.endsWith("/inbox/state")) return json({ items: [] });
      if (url.pathname.endsWith("/board/tasks")) {
        if (url.searchParams.get("set") === "open") {
          openCalls += 1;
          return openCalls === 1 ? json({ tasks: [{ ...task, title: "last good open" }], states: [], generated_at: "first", truncated: false }) : new Response("", { status: 500 });
        }
        return json({ tasks: [], states: [], generated_at: "closed", truncated: false });
      }
      return new Response("", { status: 404 });
    }));
    render(<WorkPage />);
    expect(await screen.findByText("last good open")).toBeTruthy();
    await waitFor(() => expect(openCalls).toBe(1));
    await act(async () => { window.dispatchEvent(new Event("hk-task-changed")); });
    expect(await screen.findByRole("alert")).toBeTruthy();
    expect(screen.getByText("last good open")).toBeTruthy();
    expect(screen.getByRole("alert").textContent).toBe("불러오지 못함");
  });
  it("keeps the state chip and adds a decision chip for an awaiting task", async () => {
    window.history.replaceState(null, "", "/ui/work?project=a&view=all");
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => {
      const url = new URL(String(input), "https://hk.test");
      if (url.pathname.endsWith("/projects")) return json({ projects: ["a"] });
      if (url.pathname.endsWith("/inbox/state")) return json({ items: [] });
      if (url.pathname.endsWith("/board/tasks")) return json({ tasks: [{ ...task, awaiting_decision: true }], states: [], generated_at: "now", truncated: false });
      return new Response("", { status: 404 });
    }));
    render(<WorkPage />);
    expect(await screen.findByText("Example task")).toBeTruthy();
    const row = document.querySelector("#work-row-101")!;
    expect(row.querySelector('[data-chip="status"][data-group="working"]')?.textContent).toContain("개발 중");
    expect(row.querySelector('[data-chip="status"][data-group="decision"]')?.textContent).toContain("결정 필요");
    expect(screen.getByRole("heading", { name: "결정 필요 · 1" })).toBeTruthy();
  });
  it("W6 displays closure evidence and never calls a merged change completion", async () => {
    vi.stubGlobal("fetch", vi.fn(async () => json({ ...detail, task: { ...task, refs: { closure: { type: "satisfied", evidence: "result link" } } }, changes: [{ id: 1, pr: "https://example.com/pr/1", state: "merged", reviews: [], tasks: [] }] })));
    render(<TaskRecord id={101} />);
    expect(await screen.findByText(/satisfied · result link/)).toBeTruthy();
    expect(screen.queryByText("완료")).toBeNull();
  });
  it("W7 shows unknown review counts", async () => {
    vi.stubGlobal("fetch", vi.fn(async () => json({ ...detail, changes: [{ id: 1, pr: "https://example.com/pr/1", state: "open", tasks: [], reviews: [{ id: 1, lens: "security", round: 1, pass: 1, high: null }] }] })));
    render(<TaskRecord id={101} />);
    expect(await screen.findByText(/h \?/)).toBeTruthy();
  });
  it("lists task attachments and shows the empty state", async () => {
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input);
      if (url.includes("/attachments")) return json({ attachments: [{ sha256: "a".repeat(64), original_name: "notes.txt", size_bytes: 12, mime: "text/plain", created_at: "2026-11-05T00:00:00Z", created_by: "operator", archived_at: null, archive_location: "", archive_url: "" }], truncated: true });
      if (url.includes("/comments")) return json({ comments: [], truncated: false });
      return json(detail);
    }));
    const { rerender } = render(<TaskRecord id={101} />);
    const link = await screen.findByRole("link", { name: "notes.txt" });
    expect(link.getAttribute("href")).toBe(`/ui/files/${"a".repeat(64)}`);
    expect(screen.getByText("100+")).toBeTruthy();
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => String(input).includes("/attachments") ? json({ attachments: [], truncated: false }) : String(input).includes("/comments") ? json({ comments: [], truncated: false }) : json(detail)));
    rerender(<TaskRecord id={102} />);
    expect(await screen.findByText("첨부 없음")).toBeTruthy();
  });
  it("shows attachment loading until the list request settles", async () => {
    let resolveAttachments!: (response: Response) => void;
    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL) => {
      const url = String(input);
      if (url.includes("/attachments")) return new Promise<Response>(resolve => { resolveAttachments = resolve; });
      if (url.includes("/comments")) return Promise.resolve(json({ comments: [], truncated: false }));
      return Promise.resolve(json(detail));
    }));
    render(<TaskRecord id={101} />);
    expect(await screen.findByText("첨부 불러오는 중…")).toBeTruthy();
    expect(detailsFor("첨부").querySelector(".work-section-count")).toBeNull();
    expect(within(screen.getByRole("navigation", { name: "구획별 건수" })).getByRole("link", { name: "첨부" })).toBeTruthy();
    await act(async () => { resolveAttachments(json({ attachments: [], truncated: false })); });
    expect(await screen.findByText("첨부 없음")).toBeTruthy();
  });
  it("shows no attachment count when the attachment load fails", async () => {
    let rejectAttachments!: (error: Error) => void;
    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL) => {
      const url = String(input);
      if (url.includes("/attachments")) return new Promise<Response>((_, reject) => { rejectAttachments = reject; });
      if (url.includes("/comments")) return Promise.resolve(json({ comments: [], truncated: false }));
      return Promise.resolve(json(detail));
    }));
    render(<TaskRecord id={101} />);
    expect(await screen.findByText("첨부 불러오는 중…")).toBeTruthy();
    await act(async () => { rejectAttachments(new Error("offline")); });
    expect(await screen.findByText("첨부를 불러오지 못했습니다.")).toBeTruthy();
    expect(detailsFor("첨부").querySelector(".work-section-count")).toBeNull();
    const nav = screen.getByRole("navigation", { name: "구획별 건수" });
    expect(within(nav).getByRole("link", { name: "첨부" })).toBeTruthy();
    expect(within(nav).queryByRole("link", { name: /첨부 \d+건/ })).toBeNull();
  });
  it("shows the attachment count in the section badge and nav after a successful load", async () => {
    const attachments = [1, 2].map(n => ({ sha256: String(n).repeat(64), original_name: `notes-${n}.txt`, size_bytes: 12, mime: "text/plain", created_at: "2026-11-05T00:00:00Z", created_by: "operator", archived_at: null, archive_location: "", archive_url: "" }));
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input);
      if (url.includes("/referenced-attachments")) return json({ groups: [], truncated: false });
      if (url.includes("/attachments")) return json({ attachments, truncated: false });
      if (url.includes("/comments")) return json({ comments: [], truncated: false });
      return json(detail);
    }));
    render(<TaskRecord id={101} />);
    expect(await screen.findByRole("link", { name: "notes-1.txt" })).toBeTruthy();
    const attachmentsSection = detailsFor("첨부");
    expect(within(attachmentsSection).getByText("2건")).toBeTruthy();
    expect(within(screen.getByRole("navigation", { name: "구획별 건수" })).getByRole("link", { name: "첨부 2건" })).toBeTruthy();
  });
  it("W8 shows task and job durations", async () => {
    vi.setSystemTime(new Date("2026-11-05T04:00:00Z"));
    const job = { job_id: "job", role: "worker", state: "spawned", host: "host", family: "openai", profile: "p", model: "m", harness: null, effort: null, skills: [], skills_supported: true, claimed_at: null, spawned_at: "2026-11-05T01:00:00Z", ready_at: "2026-11-05T01:30:00Z", ended_at: null, end_reason: null, diff_stat: null, report_doc: "", run: { what: "모델 m", why: "선택 이유 기록 없음", others: [], result: "상태 실행 중", selection_recorded: false } };
    vi.stubGlobal("fetch", vi.fn(async () => json({ ...detail, task: { ...task, started_at: "2026-11-05T01:00:00Z" }, jobs: [job] })));
    render(<TaskRecord id={101} />);
    expect(await screen.findByText("대기: 1시간")).toBeTruthy();
    expect(screen.getByText("작업: 진행 중 3시간")).toBeTruthy();
    expect(screen.getByText(/시작 → 준비 30분/)).toBeTruthy();
  });
  it("W9 displays skills and unsupported harnesses", async () => {
    const job = { job_id: "job", role: "worker", state: "ended", host: "host", family: "openai", profile: "p", model: "m", harness: null, effort: null, skills: [{name:"alpha",calls:2},{name:"beta",calls:3}], skills_supported: true, claimed_at: null, spawned_at: null, ready_at: null, ended_at: null, end_reason: null, diff_stat: null, report_doc: "", run: { what: "모델 m", why: "선택 이유 기록 없음", others: [], result: "상태 실행 중", selection_recorded: false } };
    vi.stubGlobal("fetch", vi.fn(async () => json({ ...detail, jobs: [job, { ...job, job_id: "other", skills_supported: false }] })));
    render(<TaskRecord id={101} />);
    expect(await screen.findByText(/alpha \(2\), beta \(3\)/)).toBeTruthy();
    expect(screen.getByText(/skills not supported/)).toBeTruthy();
  });
  it("shows the task's spawn request, its state and start condition", async () => {
    const spawn = { request_id: "req-7", job: "hk4377-spawn", role: "worker", state: "waiting", reason: "", attempt: 1, host: "m1b", next_check_at: null, expires_at: null, updated_at: "2026-11-13T00:00:00Z", start_condition: { task_id: 4376, until: "merged", task_state: "reviewing", met: false } };
    vi.stubGlobal("fetch", vi.fn(async () => json({ ...detail, spawn })));
    render(<TaskRecord id={101} />);
    expect(await screen.findByRole("heading", { name: "실행 요청" })).toBeTruthy();
    expect(screen.getByText("조건 대기")).toBeTruthy();
    expect(screen.getByText("#4376 (검토 중) 머지 후 시작 · 미충족")).toBeTruthy();
  });
  it("shows no spawn section when the task has no spawn request", async () => {
    vi.stubGlobal("fetch", vi.fn(async () => json(detail)));
    render(<TaskRecord id={101} />);
    expect(await screen.findByRole("heading", { name: "작업 실행" })).toBeTruthy();
    expect(screen.queryByRole("heading", { name: "실행 요청" })).toBeNull();
  });
  it("W6 reports a terminal task without closure", async () => {
    vi.stubGlobal("fetch", vi.fn(async () => json({ ...detail, task: { ...task, state: "dropped" } })));
    render(<TaskRecord id={101} />);
    expect(await screen.findByText("종결 증거 없음")).toBeTruthy();
  });
  it("W11 reports a missing task", async () => {
    vi.stubGlobal("fetch", vi.fn(async () => new Response("", { status: 404 })));
    render(<TaskRecord id={999} />);
    expect(await screen.findByText("#999 없음")).toBeTruthy();
  });
  it("W10 assigns the task page to Work", () => { expect(navKey({ view: "task", id: "101" })).toBe("work"); });
  it("W11 retries a failed record", async () => {
    let detailCalls = 0;
    const fetcher = vi.fn(async (path: string) => path.endsWith("/comments") ? json({ comments: [], truncated: false }) : path.endsWith("/referenced-attachments") ? json({ groups: [], truncated: false }) : path.endsWith("/attachments") ? json({ attachments: [], truncated: false }) : ++detailCalls === 1 ? new Response("", { status: 500 }) : json(detail));
    vi.stubGlobal("fetch", fetcher);
    render(<TaskRecord id={101} />);
    fireEvent.click(await screen.findByRole("button", { name: "다시 시도" }));
    await waitFor(() => expect(screen.getByText(/Example task/)).toBeTruthy());
    expect(detailCalls).toBe(2);
  });
  it("starts comments and attachments while detail is still pending", async () => {
    let resolveDetail!: (response: Response) => void;
    const requested: string[] = [];
    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL) => {
      const url = String(input);
      requested.push(url);
      if (url.includes("/referenced-attachments")) return Promise.resolve(json({ groups: [], truncated: false }));
      if (url.includes("/attachments")) return Promise.resolve(json({ attachments: [], truncated: false }));
      if (url.includes("/comments")) return Promise.resolve(json({ comments: [], truncated: false }));
      return new Promise<Response>(resolve => { resolveDetail = resolve; });
    }));
    render(<TaskRecord id={101} />);
    await waitFor(() => {
      expect(requested.some(url => url.includes("/comments"))).toBe(true);
      expect(requested.some(url => url.includes("/attachments"))).toBe(true);
    });
    expect(requested.some(url => url.endsWith("/tasks/101"))).toBe(true);
    await act(async () => { resolveDetail(json(detail)); });
    expect(await screen.findByText(/Example task/)).toBeTruthy();
  });
  it("keeps comments that settle before detail and requests each once", async () => {
    let resolveDetail!: (response: Response) => void;
    let resolveComments!: (response: Response) => void;
    const calls: string[] = [];
    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL) => {
      const url = String(input);
      calls.push(url);
      if (url.includes("/referenced-attachments")) return Promise.resolve(json({ groups: [], truncated: false }));
      if (url.includes("/attachments")) return Promise.resolve(json({ attachments: [], truncated: false }));
      if (url.includes("/comments")) return new Promise<Response>(resolve => { resolveComments = resolve; });
      return new Promise<Response>(resolve => { resolveDetail = resolve; });
    }));
    render(<TaskRecord id={101} />);
    expect(await screen.findByText("Loading…")).toBeTruthy();
    await act(async () => {
      resolveComments(json({ comments: [{ id: 2, task_id: 101, body: "먼저 도착한 댓글", author: "worker", created_at: "2026-11-05T02:00:00Z" }], truncated: false }));
    });
    expect(screen.queryByText("먼저 도착한 댓글")).toBeNull();
    await act(async () => { resolveDetail(json(detail)); });
    expect(await screen.findByText("먼저 도착한 댓글")).toBeTruthy();
    expect(calls.filter(url => url.includes("/comments"))).toHaveLength(1);
    expect(calls.filter(url => url.includes("/attachments"))).toHaveLength(1);
    expect(calls.filter(url => url.endsWith("/tasks/101"))).toHaveLength(1);
  });
  it("shows the comments alert beside a good detail when comments fail", async () => {
    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL) => {
      const url = String(input);
      if (url.includes("/attachments")) return Promise.resolve(json({ attachments: [], truncated: false }));
      if (url.includes("/comments")) return Promise.reject(new Error("offline"));
      return Promise.resolve(json(detail));
    }));
    render(<TaskRecord id={101} />);
    expect(await screen.findByText("댓글을 불러오지 못했습니다.")).toBeTruthy();
    expect(screen.getByText(/Example task/)).toBeTruthy();
    expect(screen.queryByText("불러오지 못함")).toBeNull();
  });
  it("still shows the missing-task message and makes all three requests on detail 404", async () => {
    const requested: string[] = [];
    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL) => {
      const url = String(input);
      requested.push(url);
      if (url.includes("/attachments")) return Promise.resolve(json({ attachments: [], truncated: false }));
      if (url.includes("/comments")) return Promise.resolve(json({ comments: [], truncated: false }));
      return Promise.resolve(new Response("", { status: 404 }));
    }));
    render(<TaskRecord id={999} />);
    expect(await screen.findByText("#999 없음")).toBeTruthy();
    expect(requested.some(url => url.includes("/comments"))).toBe(true);
    expect(requested.some(url => url.includes("/attachments"))).toBe(true);
  });
});

it("W13 keeps the existing routes available", async () => {
  const { matchRoute } = await import("../app/routes");
  expect(matchRoute("/ui")).toEqual({ view: "home" });
  expect(matchRoute("/ui/doc/guide/example")).toEqual({ view: "doc", key: "guide/example" });
  expect(matchRoute("/ui/tasks/101")).toEqual({ view: "task", id: "101" });
});

it("shows origin namespace and linked document classes, including an unclassified document", async () => {
  vi.stubGlobal("fetch", vi.fn(async () => json({
    ...detail,
    origins: [{ provider: "github", namespace: "example/repo", display_ref: "#42", url: "https://example.com/42" }],
    documents: [
      { key: "reports/one", kind: "report", origin_class: "job" },
      { key: "reports/two", kind: "note", origin_class: "" },
    ],
  })));
  render(<TaskRecord id={101} />);
  expect(await screen.findByText(/github · example\/repo/)).toBeTruthy();
  expect(screen.getByText(/report · job/)).toBeTruthy();
  expect(screen.getByText(/note · 미분류/)).toBeTruthy();
  expect(screen.getByRole("link", { name: "reports/one" }).getAttribute("href")).toBe("/ui/doc/reports/one");
  expect(screen.queryByText(/origin class: unknown/)).toBeNull();
});

it("lists documents the task references apart from its bindings, marked 참조", async () => {
  vi.stubGlobal("fetch", vi.fn(async () => json({
    ...detail,
    documents: [{ key: "reports/one", kind: "report", origin_class: "job" }],
    doc_refs: [{ key: "tbls/oci/mysql/panewire_hub/doc", kind: "design", origin_class: "" }],
  })));
  render(<TaskRecord id={101} />);
  expect(await screen.findByText(/design · 참조/)).toBeTruthy();
  expect(screen.getByRole("link", { name: "tbls/oci/mysql/panewire_hub/doc" }).getAttribute("href")).toBe("/ui/doc/tbls/oci/mysql/panewire_hub/doc");
  expect(screen.getByText(/report · job/)).toBeTruthy();
  expect(screen.queryByText(/report · job · 참조/)).toBeNull();
});

it("rejects a malformed linked document list", async () => {
  vi.stubGlobal("fetch", vi.fn(async () => json({ ...detail, documents: [{ key: "x", kind: "note", origin_class: 42 }] })));
  await expect(fetchTaskDetail(101)).rejects.toThrow("malformed");
});

it("job record shows what ran, and says so when no selection was recorded", async () => {
  const job = { job_id: "job", role: "worker", state: "spawned", host: "fictional-device", family: "", profile: "", model: "model-x", harness: null, effort: null, skills: [], skills_supported: true, claimed_at: null, spawned_at: null, ready_at: null, ended_at: null, end_reason: null, diff_stat: null, report_doc: "", run: { what: "모델 model-x · 호스트 fictional-device · 역할 worker", why: "선택 이유 기록 없음", others: [], result: "상태 실행 중", selection_recorded: false } };
  vi.stubGlobal("fetch", vi.fn(async () => json({ ...detail, jobs: [job] })));
  render(<TaskRecord id={101} />);
  expect(await screen.findByText("모델 model-x · 호스트 fictional-device · 역할 worker")).toBeTruthy();
  expect(screen.getByText("선택 이유 기록 없음")).toBeTruthy();
  expect(screen.getByText("상태 실행 중")).toBeTruthy();
  expect(screen.queryByText("다른 후보")).toBeNull();
  expect(screen.getByText("skills 없음")).toBeTruthy();
});

it("job record explains the choice, the other candidates and the result", async () => {
  const job = { job_id: "3516-builder-1", role: "builder", state: "completed", host: "mac-dev", family: "openai", profile: "terra@high", model: "gpt-6.1-terra", harness: "codex", effort: "high", skills: [], skills_supported: true, claimed_at: null, spawned_at: null, ready_at: null, ended_at: null, end_reason: "ready", diff_stat: { files: 3, insertions: 120, deletions: 8 }, report_doc: "report/3516 a",
    run: { what: "모델 gpt-6.1-terra · 하네스 codex · effort high · 프로필 terra@high · 호스트 mac-dev · 역할 builder", why: "작업 등급 B에 모델 등급 A+를 골랐습니다: 쿼터 tier waste(낭비 위험), 예상 사용률 76%, 긴급도 0.31.", override: "-m gpt-6.1-terra", others: ["claude-sonnet — 선택된 후보보다 순위가 낮음", "local-x — dropped:quota_exhausted"], result: "상태 완료 · 종료 사유 ready · 소요 1시간 5분 · 토큰 입력 1,200 / 출력 340 · diff 3 files +120 −8", selection_recorded: true } };
  vi.stubGlobal("fetch", vi.fn(async () => json({ ...detail, task: { ...task, refs: { job_id: "3516-builder-1", pr: "https://github.com/o/r/pull/9" } }, jobs: [job, { ...job, job_id: "other" }] })));
  render(<TaskRecord id={101} />);
  expect((await screen.findAllByText(/작업 등급 B에 모델 등급 A\+를 골랐습니다/)).length).toBe(2);
  expect(screen.getAllByText("직접 지정: -m gpt-6.1-terra").length).toBe(2);
  expect(screen.getAllByText("다른 후보").length).toBe(2);
  expect(screen.getAllByText("claude-sonnet — 선택된 후보보다 순위가 낮음").length).toBe(2);
  expect(screen.getAllByText("local-x — dropped:quota_exhausted").length).toBe(2);
  expect(screen.getAllByText(/소요 1시간 5분 · 토큰 입력 1,200/).length).toBe(2);
  // The report links to the document; only the job the task points at gets the PR link.
  expect(screen.getAllByRole("link", { name: "보고서" })[0].getAttribute("href")).toBe("/ui/doc/report/3516%20a");
  const prs = screen.getAllByRole("link", { name: "PR" });
  expect(prs.length).toBe(1);
  expect(prs[0].getAttribute("href")).toBe("https://github.com/o/r/pull/9");
});

it("describes priority events in Korean and omits unchanged state arrows", async () => {
  const events = [{ id: 1, kind: "metadata", field: "priority", from_value: "3", to_value: "2", from: "developing", to: "developing", by: "operator:test", note: "priority 3 → 2", at: "2026-11-05T01:00:00Z" }];
  vi.stubGlobal("fetch", vi.fn(async (path: string) => path.includes("/comments") ? json({ comments: [], truncated: false }) : json({ ...detail, events })));
  render(<TaskRecord id={101} />);
  const entry = await screen.findByText(/우선순위 P3 → P2/);
  expect(entry.textContent).not.toContain("developing");
  for (const title of ["종료 근거", "출처", "문서", "변경", "작업 실행", "소요 시간"]) expect(screen.getByRole("heading", { name: title })).toBeTruthy();
});
it("keeps translated comments and priority events in the timeline", async () => {
  const events = [{ id: 1, kind: "metadata", field: "priority", from_value: "3", to_value: "2", from: "developing", to: "developing", by: "operator", note: "priority 3 → 2", at: "2026-11-05T01:00:00Z" }];
  const comments = [{ id: 2, task_id: 101, body: "Original comment", body_ko: "댓글 번역", author: "worker", created_at: "2026-11-05T02:00:00Z" }];
  vi.stubGlobal("fetch", vi.fn(async (path: string) => path.includes("/comments") ? json({ comments, truncated: false }) : json({ ...detail, task: { ...task, title_ko: "작업 번역" }, events })));
  render(<TaskRecord id={101} />);
  expect(await screen.findByText("작업 번역")).toBeTruthy();
  expect(await screen.findByText("댓글 번역")).toBeTruthy();
  expect(screen.getByText(/우선순위 P3 → P2/)).toBeTruthy();
  expect(screen.getByRole("button", { name: "작업 #101 메뉴" })).toBeTruthy();
});

it("shows the receiving service on the task and the execution service on its order", async () => {
  vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => {
    if (String(input).endsWith("/attachments")) return json({ attachments: [], truncated: false });
    if (String(input).endsWith("/comments")) return json({ comments: [], truncated: false });
    return json({
      ...detail,
      task: { ...task, target_service: "duet" },
      orders: [{ id: "ord-aaaaaaaaaa", words: "진행시켜", target_service: "muse" }],
    });
  }));
  render(<TaskRecord id={101} />);
  expect(await screen.findByText("받는 에이전트: duet")).toBeTruthy();
  expect(screen.getByText(/실행 에이전트: muse/)).toBeTruthy();
});

it("disables comment submit for blank text and while sending, clears and reloads on success", async () => {
  csrfMeta();
  let commentsLoaded = 0;
  let finishPost: (response: Response) => void = () => {};
  const fetcher = vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input);
    if (init?.method === "POST") {
      return new Promise<Response>(resolve => { finishPost = resolve; });
    }
    if (url.endsWith("/attachments")) return Promise.resolve(json({ attachments: [], truncated: false }));
    if (url.endsWith("/comments")) {
      commentsLoaded += 1;
      return Promise.resolve(json({
        comments: commentsLoaded === 1 ? [] : [{ id: 7, task_id: 101, body: "새 코멘트", author: "operator:test", created_at: "2026-11-05T02:00:00Z" }],
        truncated: false,
      }));
    }
    return Promise.resolve(json(detail));
  });
  vi.stubGlobal("fetch", fetcher);
  render(<TaskRecord id={101} />);
  const textarea = await screen.findByLabelText("코멘트") as HTMLTextAreaElement;
  const submit = screen.getByRole("button", { name: "코멘트 등록" }) as HTMLButtonElement;
  expect(submit.disabled).toBe(true);
  fireEvent.change(textarea, { target: { value: "   " } });
  expect(submit.disabled).toBe(true);
  fireEvent.change(textarea, { target: { value: "새 코멘트" } });
  expect(submit.disabled).toBe(false);
  fireEvent.click(submit);
  await waitFor(() => expect(fetcher.mock.calls.some(call => (call[1] as RequestInit | undefined)?.method === "POST")).toBe(true));
  const post = fetcher.mock.calls.find(call => (call[1] as RequestInit | undefined)?.method === "POST");
  expect(post?.[0]).toBe("/ui/tasks/101/comments");
  const form = new URLSearchParams(String((post?.[1] as RequestInit).body));
  expect(form.get("body")).toBe("새 코멘트");
  expect(form.get("csrf")).toBe("fixture");
  expect((screen.getByRole("button", { name: "등록 중" }) as HTMLButtonElement).disabled).toBe(true);
  expect((screen.getByLabelText("코멘트") as HTMLTextAreaElement).disabled).toBe(true);
  finishPost(new Response(JSON.stringify({ id: 7, task_id: 101, body: "새 코멘트", author: "operator:test", created_at: "2026-11-05T02:00:00Z" }), { status: 201 }));
  expect(await screen.findByText("새 코멘트")).toBeTruthy();
  expect((screen.getByLabelText("코멘트") as HTMLTextAreaElement).value).toBe("");
  await waitFor(() => expect(commentsLoaded).toBeGreaterThanOrEqual(2));
  expect((screen.getByRole("button", { name: "코멘트 등록" }) as HTMLButtonElement).disabled).toBe(true);
});

it("clears a comments load error after a successful post reloads the task", async () => {
  csrfMeta();
  let commentsLoaded = 0;
  const fetcher = vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input);
    if (init?.method === "POST") {
      return Promise.resolve(new Response(JSON.stringify({ id: 7, task_id: 101, body: "다시 불러온 댓글", author: "operator:test", created_at: "2026-11-05T02:00:00Z" }), { status: 201 }));
    }
    if (url.endsWith("/attachments")) return Promise.resolve(json({ attachments: [], truncated: false }));
    if (url.endsWith("/comments")) {
      commentsLoaded += 1;
      return commentsLoaded === 1
        ? Promise.reject(new Error("offline"))
        : Promise.resolve(json({ comments: [], truncated: false }));
    }
    return Promise.resolve(json(detail));
  });
  vi.stubGlobal("fetch", fetcher);
  render(<TaskRecord id={101} />);
  const textarea = await screen.findByLabelText("코멘트") as HTMLTextAreaElement;
  expect(await screen.findByText("댓글을 불러오지 못했습니다.")).toBeTruthy();
  fireEvent.change(textarea, { target: { value: "다시 불러온 댓글" } });
  fireEvent.click(screen.getByRole("button", { name: "코멘트 등록" }));
  await waitFor(() => expect(commentsLoaded).toBe(2));
  await waitFor(() => expect(screen.queryByText("댓글을 불러오지 못했습니다.")).toBeNull());
});

it("keeps comment text and shows the error when the write fails", async () => {
  csrfMeta();
  const fetcher = vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
    if (init?.method === "POST") {
      return Promise.resolve(new Response(JSON.stringify({ error: "comment_too_long" }), { status: 413 }));
    }
    if (String(input).endsWith("/referenced-attachments")) return Promise.resolve(json({ groups: [], truncated: false }));
    if (String(input).endsWith("/attachments")) return Promise.resolve(json({ attachments: [], truncated: false }));
    if (String(input).endsWith("/comments")) return Promise.resolve(json({ comments: [], truncated: false }));
    return Promise.resolve(json(detail));
  });
  vi.stubGlobal("fetch", fetcher);
  render(<TaskRecord id={101} />);
  const textarea = await screen.findByLabelText("코멘트") as HTMLTextAreaElement;
  fireEvent.change(textarea, { target: { value: "너무 긴 코멘트" } });
  fireEvent.click(screen.getByRole("button", { name: "코멘트 등록" }));
  expect(await screen.findByRole("alert")).toBeTruthy();
  expect(screen.getByRole("alert").textContent).toBe("코멘트가 너무 깁니다.");
  expect(textarea.value).toBe("너무 긴 코멘트");
  expect(fetcher.mock.calls.filter(call => String(call[0]).endsWith("/comments") && !(call[1] as RequestInit | undefined)?.method)).toHaveLength(1);
});

it.each([
  ["a 200 HTML page", () => new Response("<!doctype html><html><body>login</body></html>", { status: 200, headers: { "Content-Type": "text/html" } })],
  ["a 201 with a cut-off JSON body", () => new Response('{"id":7,"task_id":101,"bo', { status: 201 })],
  ["a 201 for another task", () => new Response(JSON.stringify({ id: 7, task_id: 102, body: "새 코멘트", author: "operator:test", created_at: "2026-11-05T02:00:00Z" }), { status: 201 })],
])("keeps the comment and asks the reader to check when the answer is %s", async (_label, answer) => {
  csrfMeta();
  let commentsLoaded = 0;
  const fetcher = vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input);
    if (init?.method === "POST") return Promise.resolve(answer());
    if (url.endsWith("/referenced-attachments")) return Promise.resolve(json({ groups: [], truncated: false }));
    if (url.endsWith("/attachments")) return Promise.resolve(json({ attachments: [], truncated: false }));
    if (url.endsWith("/comments")) {
      commentsLoaded += 1;
      return Promise.resolve(json({ comments: [], truncated: false }));
    }
    return Promise.resolve(json(detail));
  });
  vi.stubGlobal("fetch", fetcher);
  render(<TaskRecord id={101} />);
  const textarea = await screen.findByLabelText("코멘트") as HTMLTextAreaElement;
  fireEvent.change(textarea, { target: { value: "새 코멘트" } });
  fireEvent.click(screen.getByRole("button", { name: "코멘트 등록" }));
  const alert = await screen.findByText("저장되었는지 확인하지 못했습니다. 새로고침해 확인한 뒤 다시 시도하세요.");
  expect(alert.getAttribute("role")).toBe("alert");
  expect(textarea.value).toBe("새 코멘트");
  expect(commentsLoaded).toBe(1);
});

function stubRecord(overrides: Record<string, unknown> = {}, options: { comments?: unknown[]; afterPostComments?: unknown[] } = {}) {
  let comments = options.comments ?? [];
  const fetcher = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input);
    if (init?.method === "POST") {
      comments = options.afterPostComments ?? comments;
      return new Response(JSON.stringify({ id: 999, task_id: 101, body: "posted", author: "operator", created_at: "2026-11-05T05:00:00Z" }), { status: 201 });
    }
    if (url.endsWith("/referenced-attachments")) return json({ groups: [], truncated: false });
    if (url.endsWith("/attachments")) return json({ attachments: [], truncated: false });
    if (url.endsWith("/comments")) return json({ comments, truncated: false });
    const taskID = Number(url.match(/\/tasks\/(\d+)$/)?.[1] ?? 101);
    const taskOverride = (overrides.task as Record<string, unknown> | undefined) ?? {};
    return json({ ...detail, ...overrides, task: { ...task, id: taskID, ...taskOverride } });
  });
  vi.stubGlobal("fetch", fetcher);
  return fetcher;
}

const makeOrigin = (i: number) => ({ provider: "github", namespace: "example/repo", display_ref: `#${i + 1}`, url: `https://example.com/${i + 1}` });
const makeJob = (i: number) => ({ job_id: `job-${i}`, role: "worker", state: "spawned", host: "host", family: "openai", profile: "p", model: "m", harness: null, effort: null, skills: [], skills_supported: true, claimed_at: null, spawned_at: null, ready_at: null, ended_at: null, end_reason: null, diff_stat: null, report_doc: "", run: { what: "모델 m", why: "선택 이유 기록 없음", others: [], result: "상태 실행 중", selection_recorded: false } });
const makeComment = (i: number, body = `댓글-${String(i).padStart(2, "0")}`, created_at = new Date(Date.UTC(2026, 10, 5, 1, i, 0)).toISOString()) => ({ id: i, task_id: 101, body, author: "worker", created_at });
const detailsFor = (title: string) => {
  const heading = screen.getByRole("heading", { name: title });
  const details = heading.closest("details");
  expect(details).not.toBeNull();
  return details as HTMLDetailsElement;
};

describe("TaskRecord sections", () => {
  it("starts every section open except 출처, 문서 and 작업 실행 over five items", async () => {
    stubRecord({
      body: "본문 내용",
      origins: Array.from({ length: 6 }, (_, i) => makeOrigin(i)),
      documents: Array.from({ length: 6 }, (_, i) => ({ key: `reports/${i}`, kind: "report", origin_class: "job" })),
      jobs: Array.from({ length: 6 }, (_, i) => makeJob(i)),
    });
    render(<TaskRecord id={101} />);
    expect(await screen.findByRole("heading", { name: "본문" })).toBeTruthy();
    expect(detailsFor("본문").open).toBe(true);
    expect(detailsFor("종료 근거").open).toBe(true);
    expect(detailsFor("출처").open).toBe(false);
    expect(detailsFor("문서").open).toBe(false);
    expect(detailsFor("작업 실행").open).toBe(false);
    expect(detailsFor("소요 시간").open).toBe(true);
    expect(detailsFor("타임라인").open).toBe(true);
  });

  it("keeps the three large-default sections open at exactly five items", async () => {
    stubRecord({
      origins: Array.from({ length: 5 }, (_, i) => makeOrigin(i)),
      documents: Array.from({ length: 5 }, (_, i) => ({ key: `reports/${i}`, kind: "report", origin_class: "job" })),
      jobs: Array.from({ length: 5 }, (_, i) => makeJob(i)),
    });
    render(<TaskRecord id={101} />);
    expect(await screen.findByRole("heading", { name: "출처" })).toBeTruthy();
    expect(detailsFor("출처").open).toBe(true);
    expect(detailsFor("문서").open).toBe(true);
    expect(detailsFor("작업 실행").open).toBe(true);
  });

  it("remembers a toggled section by title on another task", async () => {
    const values = new Map<string, string>();
    vi.stubGlobal("localStorage", {
      getItem: (key: string) => values.get(key) ?? null,
      setItem: (key: string, value: string) => { values.set(key, value); },
      removeItem: (key: string) => { values.delete(key); },
    });
    const overrides = { body: "본문 내용", origins: Array.from({ length: 6 }, (_, i) => makeOrigin(i)) };
    const fetcher = stubRecord(overrides);
    const { unmount } = render(<TaskRecord id={101} />);
    expect(await screen.findByRole("heading", { name: "본문" })).toBeTruthy();
    expect(detailsFor("본문").open).toBe(true);
    expect(detailsFor("출처").open).toBe(false);
    fireEvent.click(detailsFor("본문").querySelector("summary")!);
    fireEvent.click(detailsFor("출처").querySelector("summary")!);
    expect(detailsFor("본문").open).toBe(false);
    expect(detailsFor("출처").open).toBe(true);
    expect(JSON.parse(values.get(STORAGE_KEYS.taskSections) ?? "{}")).toEqual({ "본문": false, "출처": true });

    unmount();
    render(<TaskRecord id={102} />);
    await waitFor(() => expect(fetcher.mock.calls.some(call => String(call[0]).endsWith("/tasks/102"))).toBe(true));
    expect(await screen.findByRole("heading", { name: "본문" })).toBeTruthy();
    expect(detailsFor("본문").open).toBe(false);
    expect(detailsFor("출처").open).toBe(true);
  });

  it("groups documents by their first key segment with counts and keeps doc refs after the groups", async () => {
    stubRecord({
      documents: [
        { key: "task-body/one", kind: "doc", origin_class: "job" },
        { key: "reports/b", kind: "report", origin_class: "job" },
        { key: "brief/x", kind: "note", origin_class: "" },
        { key: "reports/a", kind: "report", origin_class: "job" },
        { key: "brief/y", kind: "note", origin_class: "" },
      ],
      doc_refs: [{ key: "tbls/example/doc", kind: "design", origin_class: "" }],
    });
    render(<TaskRecord id={101} />);
    expect(await screen.findByRole("heading", { name: "문서" })).toBeTruthy();
    const docs = detailsFor("문서");
    expect(within(docs).getByText("6건")).toBeTruthy();
    const groupHeadings = within(docs).getAllByRole("heading", { level: 3 });
    expect(groupHeadings.map(heading => heading.textContent)).toEqual(["brief 2개", "reports 2개", "task-body 1개"]);
    const brief = groupHeadings[0].closest(".work-doc-group") as HTMLElement;
    expect(within(brief).getAllByRole("link").map(link => link.textContent)).toEqual(["brief/x", "brief/y"]);
    const reports = groupHeadings[1].closest(".work-doc-group") as HTMLElement;
    expect(within(reports).getAllByRole("link").map(link => link.textContent)).toEqual(["reports/b", "reports/a"]);
    expect(Array.from(docs.querySelectorAll("a")).map(link => link.textContent)).toEqual([
      "brief/x", "brief/y", "reports/b", "reports/a", "task-body/one", "tbls/example/doc",
    ]);
    expect(within(docs).getByText(/design · 참조/)).toBeTruthy();
    expect(within(screen.getByRole("navigation", { name: "구획별 건수" })).getByRole("link", { name: "문서 6건" }).getAttribute("href")).toMatch(/^#task-sec-\d+$/);
  });

  it("links each rendered section from the nav and opens a closed section from its link", async () => {
    stubRecord({ origins: Array.from({ length: 6 }, (_, i) => makeOrigin(i)) });
    render(<TaskRecord id={101} />);
    expect(await screen.findByRole("heading", { name: "출처" })).toBeTruthy();
    const nav = screen.getByRole("navigation", { name: "구획별 건수" });
    const links = within(nav).getAllByRole("link");
    expect(links.map(link => link.textContent)).toEqual(["종료 근거", "출처 6건", "문서 0건", "첨부 0건", "변경 0건", "작업 실행 0건", "소요 시간", "타임라인 0건"]);
    for (const [index, link] of links.entries()) {
      const href = link.getAttribute("href")!;
      expect(href).toBe(`#task-sec-${index + 1}`);
      expect(document.getElementById(href.slice(1))).not.toBeNull();
    }
    const sourceDetails = detailsFor("출처");
    expect(sourceDetails.open).toBe(false);
    fireEvent.click(within(nav).getByRole("link", { name: "출처 6건" }));
    expect(sourceDetails.open).toBe(true);
  });

  it("shows the latest 20 timeline items and reveals the rest with 이전 N개 보기", async () => {
    stubRecord({}, { comments: Array.from({ length: 25 }, (_, i) => makeComment(i + 1)) });
    render(<TaskRecord id={101} />);
    expect(await screen.findByText("댓글-25")).toBeTruthy();
    expect(screen.queryByText("댓글-05")).toBeNull();
    expect(screen.getByText("댓글-06")).toBeTruthy();
    const timeline = detailsFor("타임라인");
    expect(within(timeline).getAllByText(/^댓글-\d{2}$/)).toHaveLength(20);
    expect(within(timeline).getByText("25건")).toBeTruthy();
    expect(timeline.lastElementChild?.className).toBe("work-comment-form");
    const more = within(timeline).getByRole("button", { name: "이전 5개 보기" });
    fireEvent.click(more);
    expect(screen.getByText("댓글-05")).toBeTruthy();
    expect(within(timeline).getAllByText(/^댓글-\d{2}$/)).toHaveLength(25);
    expect(within(timeline).queryByRole("button", { name: "이전 5개 보기" })).toBeNull();
    expect(timeline.lastElementChild?.className).toBe("work-comment-form");
  });

  it("shows a newly posted comment on a collapsed timeline", async () => {
    csrfMeta();
    const initial = Array.from({ length: 25 }, (_, i) => makeComment(i + 1));
    stubRecord({}, {
      comments: initial,
      afterPostComments: [...initial, makeComment(26, "새 댓글", "2026-11-05T10:00:00Z")],
    });
    render(<TaskRecord id={101} />);
    expect(await screen.findByText("댓글-25")).toBeTruthy();
    expect(screen.queryByText("댓글-05")).toBeNull();
    fireEvent.change(screen.getByLabelText("코멘트"), { target: { value: "새 댓글" } });
    fireEvent.click(screen.getByRole("button", { name: "코멘트 등록" }));
    const timeline = detailsFor("타임라인");
    await waitFor(() => expect(within(timeline).getByText("26건")).toBeTruthy());
    expect(within(timeline).getByText("새 댓글")).toBeTruthy();
    expect(screen.queryByText("댓글-05")).toBeNull();
    expect(within(timeline).getByRole("button", { name: "이전 6개 보기" })).toBeTruthy();
  });
});

describe("TaskRecord defaults, durations and the 변경 line (hk 10131)", () => {
  it("a section with count 0 starts closed, while 타임라인 with 0 items starts open", async () => {
    stubRecord({});
    render(<TaskRecord id={101} />);
    expect(await screen.findByRole("heading", { name: "출처" })).toBeTruthy();
    expect(detailsFor("출처").open).toBe(false);
    expect(detailsFor("문서").open).toBe(false);
    expect(detailsFor("변경").open).toBe(false);
    expect(detailsFor("작업 실행").open).toBe(false);
    expect(detailsFor("타임라인").open).toBe(true);
  });

  it("an attachment section that is loading or failed starts open", async () => {
    let rejectAttachments!: (error: Error) => void;
    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL) => {
      const url = String(input);
      if (url.endsWith("/attachments")) return new Promise<Response>((_, reject) => { rejectAttachments = reject; });
      if (url.endsWith("/comments")) return Promise.resolve(json({ comments: [], truncated: false }));
      return Promise.resolve(json(detail));
    }));
    render(<TaskRecord id={101} />);
    expect(await screen.findByText("첨부 불러오는 중…")).toBeTruthy();
    expect(detailsFor("첨부").open).toBe(true);
    await act(async () => { rejectAttachments(new Error("offline")); });
    expect(await screen.findByText("첨부를 불러오지 못했습니다.")).toBeTruthy();
    expect(detailsFor("첨부").open).toBe(true);
  });

  it("a stored choice and a hash link each open a closed section with 0 items", async () => {
    writeStored(STORAGE_KEYS.taskSections, JSON.stringify({ "문서": true }));
    window.history.replaceState(null, "", "/ui/tasks/101#task-sec-2");
    stubRecord({});
    render(<TaskRecord id={101} />);
    expect(await screen.findByRole("heading", { name: "출처" })).toBeTruthy();
    await waitFor(() => expect(detailsFor("출처").open).toBe(true));
    expect(detailsFor("문서").open).toBe(true);
    expect(detailsFor("변경").open).toBe(false);
  });

  it("shows a duration in the console's age units and an unknown one as a dash", async () => {
    const done = { ...makeJob(0), spawned_at: "2026-11-05T00:00:00Z", ready_at: "2026-11-06T06:15:00Z", ended_at: null };
    const unknown = { ...makeJob(1), spawned_at: null, ready_at: null, ended_at: null };
    stubRecord({ jobs: [done, unknown] });
    render(<TaskRecord id={101} />);
    expect(await screen.findByText("job-0: 시작 → 준비 1일 6시간 · 준비 → 종료 —")).toBeTruthy();
    expect(screen.getByText("job-1: 시작 → 준비 — · 준비 → 종료 —")).toBeTruthy();
  });

  it("the 변경 line joins only the values a change has", async () => {
    stubRecord({ changes: [{ id: 1, pr: "https://github.com/example/repo/pull/9", state: "merged", reviews: null, tasks: null }] });
    render(<TaskRecord id={101} />);
    const link = await screen.findByText("https://github.com/example/repo/pull/9");
    expect(link.parentElement?.textContent).toBe("https://github.com/example/repo/pull/9 · merged");
  });

  it("state dwell lines use the console's age units", async () => {
    stubRecord({ dwell: [{ state: "developing", seconds: 90000, open: false }] });
    render(<TaskRecord id={101} />);
    expect(await screen.findByText("개발 중: 1일 1시간")).toBeTruthy();
  });
});
