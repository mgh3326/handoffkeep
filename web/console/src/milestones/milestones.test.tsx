import { act, render, screen, within } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { MilestonePage } from "./MilestonePage";
import { MilestonesPage } from "./MilestonesPage";
import { parseMilestoneDetail, parseMilestones } from "./api";
import { progressOf } from "./Progress";
import type { Milestone, MilestoneDetailResponse, MilestonesResponse } from "./types";

const alpha: Milestone = {
  id: 12,
  project: "handoffkeep",
  name: "알파",
  description: "첫 번째 묶음",
  sort_order: 0,
  tasks: { open: 5, blocked: 2, merged: 3, dropped: 2 },
};
const empty: Milestone = {
  id: 14,
  project: "handoffkeep",
  name: "감마",
  description: "",
  sort_order: 2,
  tasks: { open: 0, blocked: 0, merged: 0, dropped: 0 },
};
const beta: Milestone = {
  id: 13,
  project: "handoffkeep",
  name: "베타",
  description: "",
  sort_order: 1,
  tasks: { open: 0, blocked: 0, merged: 4, dropped: 0 },
};
const other: Milestone = {
  id: 20,
  project: "ops-tools",
  name: "정리",
  description: "",
  sort_order: 0,
  tasks: { open: 1, blocked: 0, merged: 1, dropped: 0 },
};

const listPayload: MilestonesResponse = {
  as_of: "2026-12-29T03:00:00Z",
  // The store's order: by project, unfinished before finished, then sort_order.
  milestones: [alpha, empty, beta, other],
};

const detailPayload: MilestoneDetailResponse = {
  as_of: "2026-12-29T03:00:00Z",
  milestone: alpha,
  tasks: [
    { id: 100, title: "막는 일", title_ko_stale: false, state: "developing", awaiting_decision: false, stalled: false, updated_at: "2026-12-28T00:00:00Z", blocked_by: [] },
    {
      id: 101,
      title: "Triage this",
      title_ko: "분류할 일",
      title_ko_stale: false,
      state: "triage",
      awaiting_decision: false,
      stalled: false,
      updated_at: "2026-12-28T00:00:00Z",
      blocked_by: [100, 99],
    },
    {
      id: 102,
      title: "Old wording",
      title_ko: "예전 번역",
      title_ko_stale: true,
      state: "reviewing",
      awaiting_decision: false,
      stalled: false,
      updated_at: "2026-12-28T00:00:00Z",
      blocked_by: [100],
    },
    { id: 103, title: "머지된 일", title_ko_stale: false, state: "merged", awaiting_decision: false, stalled: false, updated_at: "2026-12-28T00:00:00Z", blocked_by: [] },
    { id: 104, title: "버려진 일", title_ko_stale: false, state: "dropped", awaiting_decision: false, stalled: false, updated_at: "2026-12-28T00:00:00Z", blocked_by: [] },
  ],
  truncated: false,
};

function serve(body: unknown, status = 200) {
  vi.stubGlobal("fetch", vi.fn(async () => new Response(typeof body === "string" ? body : JSON.stringify(body), { status })));
}

function visit(path: string, page: "list" | "detail") {
  window.history.pushState(null, "", path);
  return render(page === "list" ? <MilestonesPage /> : <MilestonePage id={path.split("/").pop() ?? ""} />);
}

// Let a resolved read and its state update run: a Response body takes several
// microtask hops before the poll hook sees the payload.
async function settle() {
  await act(async () => {
    for (let i = 0; i < 20; i += 1) await Promise.resolve();
  });
}

afterEach(() => {
  vi.useRealTimers();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  window.history.pushState(null, "", "/");
});

describe("payload parsers", () => {
  it("accepts the list shape", () => {
    expect(parseMilestones(listPayload).milestones).toHaveLength(4);
  });

  it("throws on a malformed list payload instead of returning an empty list", () => {
    expect(() => parseMilestones({ as_of: "2026-12-29T03:00:00Z" })).toThrow(/malformed milestones payload/);
    expect(() => parseMilestones({ as_of: "x", milestones: [{ ...alpha, tasks: "nope" }] })).toThrow();
  });

  it("throws when blocked_by is not a list of ids", () => {
    const bad = { ...detailPayload, tasks: [{ ...detailPayload.tasks[0], blocked_by: "100" }] };
    expect(() => parseMilestoneDetail(bad)).toThrow(/malformed milestone payload/);
    const noId = { ...detailPayload, tasks: [{ ...detailPayload.tasks[0], blocked_by: [0] }] };
    expect(() => parseMilestoneDetail(noId)).toThrow();
  });
});

describe("progress", () => {
  it("counts merged over merged plus open; dropped is in neither number", () => {
    expect(progressOf({ open: 5, blocked: 0, merged: 3, dropped: 0 })).toEqual({ total: 8, merged: 3, percent: 38 });
    expect(progressOf({ open: 5, blocked: 0, merged: 3, dropped: 40 })).toEqual({ total: 8, merged: 3, percent: 38 });
  });

  it("has no percentage with nothing open and nothing merged", () => {
    expect(progressOf({ open: 0, blocked: 0, merged: 0, dropped: 2 }).percent).toBeNull();
  });
});

describe("MilestonesPage", () => {
  it("shows each project as a section, with progress words and a text bar", async () => {
    serve(listPayload);
    visit("/ui/milestones", "list");
    expect(await screen.findByRole("heading", { name: "handoffkeep" })).toBeTruthy();
    expect(screen.getByRole("heading", { name: "ops-tools" })).toBeTruthy();
    const link = screen.getByRole("link", { name: /알파/ });
    expect(link.getAttribute("href")).toBe("/ui/milestones/12");
    expect(within(link).getByText("완료 3 / 8")).toBeTruthy();
    expect(within(link).getByText("남은 작업 5")).toBeTruthy();
    expect(within(link).getByText("막힘 2")).toBeTruthy();
    expect(within(link).getByText("제외 2")).toBeTruthy();
    const bar = within(link).getByRole("progressbar", { name: "완료 3 / 8" });
    expect(bar.getAttribute("aria-valuenow")).toBe("3");
    expect(bar.getAttribute("aria-valuemax")).toBe("8");
  });

  it("shows 작업 없음 and no bar for a milestone with no tasks", async () => {
    serve(listPayload);
    visit("/ui/milestones", "list");
    const link = await screen.findByRole("link", { name: /감마/ });
    expect(within(link).getByText("작업 없음")).toBeTruthy();
    expect(within(link).queryByRole("progressbar")).toBeNull();
  });

  it("keeps a finished milestone in a closed disclosure at the end of its project", async () => {
    serve(listPayload);
    visit("/ui/milestones", "list");
    const summary = await screen.findByText("완료된 마일스톤 1개");
    const disclosure = summary.closest("details");
    expect(disclosure).toBeTruthy();
    expect(disclosure?.hasAttribute("open")).toBe(false);
    expect(within(disclosure as HTMLElement).getByRole("link", { name: /베타/ })).toBeTruthy();
    // The unfinished milestones come before the disclosure.
    const section = summary.closest("section") as HTMLElement;
    const names = Array.from(section.querySelectorAll(".ms-name")).map((n) => n.textContent);
    expect(names).toEqual(["알파", "감마", "베타"]);
  });

  it("does not show 막힘 when nothing is blocked", async () => {
    serve(listPayload);
    visit("/ui/milestones", "list");
    const link = await screen.findByRole("link", { name: /정리/ });
    expect(within(link).getByText("완료 1 / 2")).toBeTruthy();
    expect(within(link).queryByText(/막힘/)).toBeNull();
  });

  it("?project= shows one project and links back to all", async () => {
    serve(listPayload);
    visit("/ui/milestones?project=ops-tools", "list");
    expect(await screen.findByRole("heading", { name: "ops-tools" })).toBeTruthy();
    expect(screen.queryByRole("heading", { name: "handoffkeep" })).toBeNull();
    expect(screen.getByRole("link", { name: "전체 보기" }).getAttribute("href")).toBe("/ui/milestones");
  });

  it("shows loading, the empty text, and the failed-first-load text as their own states", async () => {
    vi.stubGlobal("fetch", vi.fn(() => new Promise(() => {})));
    visit("/ui/milestones", "list");
    expect(screen.getByRole("status").textContent).toBe("마일스톤 불러오는 중…");
  });

  it("says the milestones are empty when the list is empty", async () => {
    serve({ as_of: listPayload.as_of, milestones: [] });
    visit("/ui/milestones", "list");
    expect(await screen.findByText("마일스톤이 없습니다.")).toBeTruthy();
  });

  it("says the load failed, and renders no milestone, when the first load fails", async () => {
    vi.stubGlobal("fetch", vi.fn(async () => new Response("", { status: 503 })));
    visit("/ui/milestones", "list");
    expect(await screen.findByRole("alert")).toBeTruthy();
    expect(screen.getByText(/마일스톤 데이터를 불러오지 못했습니다/)).toBeTruthy();
    expect(screen.queryByRole("link", { name: /알파/ })).toBeNull();
    expect(screen.queryByText("마일스톤이 없습니다.")).toBeNull();
  });

  it("shows the failed text, not an empty list, for a malformed payload", async () => {
    serve({ as_of: "2026-12-29T03:00:00Z", milestones: "nope" });
    visit("/ui/milestones", "list");
    expect(await screen.findByText(/마일스톤 데이터를 불러오지 못했습니다/)).toBeTruthy();
    expect(screen.queryByText("마일스톤이 없습니다.")).toBeNull();
  });

  it("keeps the older data and says the refresh failed", async () => {
    // The poll loop reads on its own timer; hidden is pinned to false, as the
    // poll hook's own test does.
    vi.spyOn(document, "hidden", "get").mockReturnValue(false);
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
    let calls = 0;
    vi.stubGlobal(
      "fetch",
      vi.fn(async () => {
        calls += 1;
        // Plain response objects: the body needs no stream reads, so the
        // fake timers never have to run a real I/O tick.
        return calls === 1
          ? ({ ok: true, status: 200, json: async () => listPayload } as Response)
          : ({ ok: false, status: 503, json: async () => ({}) } as Response);
      }),
    );
    visit("/ui/milestones", "list");
    await settle();
    expect(screen.getByRole("link", { name: /알파/ })).toBeTruthy();
    await act(async () => {
      vi.advanceTimersByTime(60_000);
    });
    await settle();
    expect(screen.getByText(/갱신에 실패했습니다/)).toBeTruthy();
    expect(screen.getByRole("link", { name: /알파/ })).toBeTruthy();
  });
});

describe("MilestonePage", () => {
  it("shows the name, description, progress and the tasks, unfinished first", async () => {
    serve(detailPayload);
    visit("/ui/milestones/12", "detail");
    expect(await screen.findByRole("heading", { name: "알파" })).toBeTruthy();
    expect(screen.getByText("첫 번째 묶음")).toBeTruthy();
    expect(screen.getByText("완료 3 / 8")).toBeTruthy();
    const back = screen.getByRole("link", { name: "← handoffkeep 마일스톤" });
    expect(back.getAttribute("href")).toBe("/ui/milestones?project=handoffkeep");
    const open = screen.getByRole("heading", { name: "남은 작업" }).closest("section") as HTMLElement;
    const openIds = Array.from(open.querySelectorAll(".ms-task-link")).map((a) => a.getAttribute("href"));
    expect(openIds).toEqual(["/ui/tasks/100", "/ui/tasks/101", "/ui/tasks/102"]);
  });

  it("shows the Korean title when recorded and the original with 갱신 필요 when stale", async () => {
    serve(detailPayload);
    visit("/ui/milestones/12", "detail");
    const triage = (await screen.findByText("분류할 일")).closest("a") as HTMLElement;
    expect(triage.getAttribute("href")).toBe("/ui/tasks/101");
    const stale = screen.getByText("Old wording").closest(".ms-task-title") as HTMLElement;
    expect(stale.textContent).toContain("갱신 필요");
    expect(stale.textContent).not.toContain("예전 번역");
  });

  it("keeps blocker links inside their own task card after the task link", async () => {
    serve(detailPayload);
    visit("/ui/milestones/12", "detail");
    await screen.findByRole("heading", { name: "알파" });
    const firstBlockedCard = screen.getByRole("link", { name: /#101 분류할 일/ }).closest(".ms-task") as HTMLElement;
    const firstLine = within(firstBlockedCard).getByText("막힘:", { exact: false }).closest(".ms-blocked-by") as HTMLElement;
    expect(firstLine.textContent).toBe("막힘: #100, #99");
    expect(within(firstLine).getByRole("link", { name: "#100" }).getAttribute("href")).toBe("/ui/tasks/100");
    expect(within(firstLine).getByRole("link", { name: "#99" }).getAttribute("href")).toBe("/ui/tasks/99");
    expect(Array.from(firstBlockedCard.querySelectorAll(":scope > a")).map((link) => link.getAttribute("href"))).toEqual([
      "/ui/tasks/101",
    ]);
    expect(firstBlockedCard.querySelector("a a")).toBeNull();

    const secondBlockedCard = screen.getByRole("link", { name: /Old wording/ }).closest(".ms-task") as HTMLElement;
    const secondLine = within(secondBlockedCard).getByText("막힘:", { exact: false }).closest(".ms-blocked-by");
    expect(secondLine?.textContent).toBe("막힘: #100");
    expect(secondBlockedCard.querySelector("a a")).toBeNull();

    const unblockedCard = screen.getByRole("link", { name: /#100 막는 일/ }).closest(".ms-task") as HTMLElement;
    expect(within(unblockedCard).queryByText("막힘:", { exact: false })).toBeNull();
  });

  it("keeps merged and dropped tasks in closed disclosures", async () => {
    serve(detailPayload);
    visit("/ui/milestones/12", "detail");
    const merged = (await screen.findByText("완료된 작업 1건")).closest("details") as HTMLDetailsElement;
    const dropped = screen.getByText("제외된 작업 1건").closest("details") as HTMLDetailsElement;
    expect(merged.hasAttribute("open")).toBe(false);
    expect(dropped.hasAttribute("open")).toBe(false);
    expect(within(merged).getByRole("link", { name: /머지된 일/ }).getAttribute("href")).toBe("/ui/tasks/103");
  });

  it("says the list is cut when the server truncated it", async () => {
    serve({ ...detailPayload, truncated: true });
    visit("/ui/milestones/12", "detail");
    expect(await screen.findByText(/목록이 잘렸습니다/)).toBeTruthy();
  });

  it("says the milestone is not there for a 404", async () => {
    serve({ error: "milestone_not_found" }, 404);
    visit("/ui/milestones/999", "detail");
    expect(await screen.findByText("마일스톤을 찾을 수 없습니다.")).toBeTruthy();
  });

  it("says the load failed for a server error and for a malformed payload", async () => {
    serve({ error: "internal_error" }, 500);
    const first = visit("/ui/milestones/12", "detail");
    expect(await screen.findByText(/마일스톤 데이터를 불러오지 못했습니다/)).toBeTruthy();
    first.unmount();
    serve({ ...detailPayload, tasks: "nope" });
    visit("/ui/milestones/12", "detail");
    expect(await screen.findByText(/마일스톤 데이터를 불러오지 못했습니다/)).toBeTruthy();
    expect(screen.queryByText("작업이 없습니다.")).toBeNull();
  });
});
