import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { WaitsPage } from "./WaitsPage";
import type { WaitsResponse } from "./types";

const waitsPayload: WaitsResponse = {
  as_of: "2026-11-18T03:00:00Z",
  sections: [
    {
      key: "needs_operator",
      count: 2,
      truncated: false,
      rows: [
        {
          key: "decision:dr-5128-1",
          section: "needs_operator",
          source: "derived:decision_request",
          task_id: 5128,
          title: "Design console waits page",
          project: "handoffkeep",
          lane: "handoffkeep-design",
          state: "developing",
          on_kind: "operator",
          on_ref: "dr-5128-1",
          reason: "Which storage option should the waits page read?",
          since: "2026-11-15T03:00:00Z",
          age_seconds: 273600,
          next_action: "answer_decision",
          grounds_link: "/ui/tasks/5128",
          request_id: "dr-5128-1",
          decision_id: 12,
        },
        {
          key: "decision:dr-5129-1",
          section: "needs_operator",
          source: "derived:decision_request",
          task_id: 5129,
          title: "Confirm the rollout order",
          lane: "handoffkeep-design",
          state: "reviewing",
          on_kind: "operator",
          on_ref: "dr-5129-1",
          reason: "Roll out before or after the migration?",
          since: "2026-11-16T00:00:00Z",
          age_seconds: 97200,
          next_action: "confirm_answer",
          answer: {
            result: "pending_confirmation",
            words: "After the migration, in one release",
            actor: "robin",
            at: "2026-11-17T08:00:00Z",
          },
        },
      ],
    },
    { key: "failed_start", count: 0, truncated: false, rows: [] },
    {
      key: "waiting_on",
      count: 5,
      truncated: true,
      rows: [
        {
          key: "blocks:4265:5130",
          section: "waiting_on",
          source: "derived:blocks",
          task_id: 5130,
          title: "Wait for the blocking task",
          lane: "handoffkeep-core",
          state: "developing",
          on_kind: "task",
          on_ref: "#4265",
          reason: "waits for the blocking task",
          since: "2026-11-17T00:00:00Z",
          age_seconds: 10800,
          next_action: "wait_task",
        },
      ],
    },
    {
      key: "idle_started",
      count: 1,
      truncated: false,
      rows: [
        {
          key: "drift:5131",
          section: "idle_started",
          source: "derived:drift_idle_started",
          task_id: 5131,
          title: "Quiet developing task",
          lane: "panewire",
          state: "developing",
          reason: "no activity for a day",
          since: "2026-11-16T12:00:00Z",
          age_seconds: 57600,
          next_action: "check_progress",
        },
      ],
    },
    {
      key: "settled_task",
      count: 1,
      truncated: false,
      rows: [
        {
          key: "wait:7",
          section: "settled_task",
          source: "session:tester",
          task_id: 5140,
          title: "Old wait on a merged task",
          project: "handoffkeep",
          lane: "handoffkeep-core",
          state: "merged",
          on_kind: "operator",
          reason: "clear the old wait",
          since: "2026-10-20T03:00:00Z",
          age_seconds: 2505600,
          next_action: "clear_wait",
          grounds_link: "/ui/tasks/5140",
        },
      ],
    },
  ],
  backlog: {
    count: 40,
    truncated: false,
    rows: [
      {
        task_id: 4270,
        title: "Ordinary backlog item",
        lane: "handoffkeep",
        created_at: "2026-11-12T01:00:00Z",
      },
    ],
  },
};

function serve(body: unknown, status = 200) {
  vi.stubGlobal(
    "fetch",
    vi.fn(async () => new Response(JSON.stringify(body), { status })),
  );
}

function visit(search = "", hash = "") {
  window.history.pushState(null, "", `/ui/waits${search}${hash}`);
  return render(<WaitsPage />);
}

describe("WaitsPage", () => {
  beforeEach(() => {
    serve(waitsPayload);
  });

  afterEach(() => {
    vi.unstubAllGlobals();
    window.history.pushState(null, "", "/");
  });

  it("renders the five sections in order with Korean headings, counts and the read time", async () => {
    visit();
    const headings = (await screen.findAllByRole("heading", { level: 2 })).map((h) => h.textContent);
    expect(headings).toEqual([
      "운영자의 답변을 기다리는 것",
      "시작에 실패해 멈춘 것",
      "다른 작업·레인·PR·배포를 기다리는 것",
      "진행 중이지만 활동이 없는 것",
      "종료된 작업의 대기",
      "일반 백로그",
    ]);

    const needs = screen.getByRole("region", { name: "운영자의 답변을 기다리는 것" });
    expect(within(needs).getByText("2건")).toBeTruthy();
    const failed = screen.getByRole("region", { name: "시작에 실패해 멈춘 것" });
    expect(within(failed).getByText("0건")).toBeTruthy();
    expect(within(failed).queryByText("없음")).toBeNull();
    expect(failed.querySelector(".wt-list, .wt-note, .wt-empty")).toBeNull();
    const waiting = screen.getByRole("region", { name: "다른 작업·레인·PR·배포를 기다리는 것" });
    expect(within(waiting).getByText("5건")).toBeTruthy();
    expect(within(waiting).getByText(/목록이 잘렸습니다/)).toBeTruthy();
    const settled = screen.getByRole("region", { name: "종료된 작업의 대기" });
    expect(within(settled).getByText("1건")).toBeTruthy();
    expect(within(settled).getByText("대기 해제")).toBeTruthy();

    expect(screen.getByText("기준 시각")).toBeTruthy();
    const asOf = screen.getByText("2026-11-18 12:00 KST");
    expect(asOf.tagName).toBe("TIME");
    expect(asOf.getAttribute("title")).toBe("2026-11-18 03:00 UTC");
    expect(within(needs).getByText("3일 4시간")).toBeTruthy();
  });

  it("links a decision request id to its decision page with an accessible name", async () => {
    visit();
    const link = await screen.findByRole("link", { name: "dr-5128-1 결정 보기" });
    expect(link.getAttribute("href")).toBe("/ui/decisions/12");
    expect(link.textContent).toBe("결정 보기");
    expect(screen.getByRole("link", { name: "Design console waits page" }).getAttribute("href")).toBe("/ui/tasks/5128");
  });

  it.each([undefined, 0, -2, 1.5, "12"]) ("does not link an invalid decision id %s", async (decisionID) => {
    const invalid = JSON.parse(JSON.stringify(waitsPayload)) as Record<string, unknown>;
    const sections = invalid.sections as Array<Record<string, unknown>>;
    const rows = sections[0].rows as Array<Record<string, unknown>>;
    if (decisionID === undefined) delete rows[0].decision_id;
    else rows[0].decision_id = decisionID;
    serve(invalid);
    visit();
    expect((await screen.findAllByText("dr-5128-1")).length).toBeGreaterThan(0);
    expect(screen.queryByRole("link", { name: /dr-5128-1 결정 보기/ })).toBeNull();
  });

  it("shows KST row, answer and backlog times with the UTC instant in title", async () => {
    visit();
    const needs = await screen.findByRole("region", { name: "운영자의 답변을 기다리는 것" });
    const since = within(needs).getByText("2026-11-15 12:00 KST");
    expect(since.tagName).toBe("TIME");
    expect(since.getAttribute("title")).toBe("2026-11-15 03:00 UTC");
    const answered = within(needs).getByText("2026-11-17 17:00 KST");
    expect(answered.tagName).toBe("TIME");
    expect(answered.getAttribute("title")).toBe("2026-11-17 08:00 UTC");
    const backlog = screen.getByRole("region", { name: "일반 백로그" });
    const created = within(backlog).getByText("2026-11-12 10:00 KST");
    expect(created.tagName).toBe("TIME");
    expect(created.getAttribute("title")).toBe("2026-11-12 01:00 UTC");
  });

  it("shows an answer row's words and actor with the confirmation label, and no button", async () => {
    visit();
    const needs = await screen.findByRole("region", { name: "운영자의 답변을 기다리는 것" });
    expect(within(needs).getByText("답변 기록됨 · 확인 대기")).toBeTruthy();
    expect(within(needs).getByText("답변: After the migration, in one release")).toBeTruthy();
    expect(within(needs).getByText(/기록한 사람 robin/)).toBeTruthy();
    expect(within(needs).getByText("운영자 답변 필요")).toBeTruthy();
    // The page is read-only: nothing on it is a button, answer or otherwise.
    expect(screen.queryAllByRole("button")).toEqual([]);
  });

  it("shows a jump link with each section's count to its heading id, and opens the collapsed settled_task disclosure", async () => {
    visit();
    const counts = await screen.findByRole("navigation", { name: "구획별 건수" });
    const links = within(counts).getAllByRole("link");
    expect(links.map((link) => [link.textContent, link.getAttribute("href")])).toEqual([
      ["운영자 답변 2건", "#waits-needs_operator"],
      ["시작 실패 0건", "#waits-failed_start"],
      ["대기 5건", "#waits-waiting_on"],
      ["활동 없음 1건", "#waits-idle_started"],
      ["종료된 작업 1건", "#waits-settled_task"],
    ]);
    expect(screen.getByRole("heading", { name: "운영자의 답변을 기다리는 것" }).id).toBe("waits-needs_operator");
    expect(screen.getByRole("heading", { name: "시작에 실패해 멈춘 것" }).id).toBe("waits-failed_start");
    expect(screen.getByRole("heading", { name: "다른 작업·레인·PR·배포를 기다리는 것" }).id).toBe("waits-waiting_on");
    expect(screen.getByRole("heading", { name: "진행 중이지만 활동이 없는 것" }).id).toBe("waits-idle_started");
    expect(screen.getByRole("heading", { name: "종료된 작업의 대기" }).id).toBe("waits-settled_task");

    const settled = screen.getByRole("region", { name: "종료된 작업의 대기" });
    const details = settled.querySelector("details");
    expect(details).not.toBeNull();
    expect(details?.open).toBe(false);
    expect(within(settled).getByText("Old wait on a merged task")).toBeTruthy();

    fireEvent.click(within(counts).getByRole("link", { name: "종료된 작업 1건" }));
    expect(details?.open).toBe(true);
    expect(details?.hasAttribute("open")).toBe(true);
  });

  it("settled_task can be opened from its own disclosure summary", async () => {
    visit();
    const settled = await screen.findByRole("region", { name: "종료된 작업의 대기" });
    const summary = settled.querySelector("summary");
    expect(summary).not.toBeNull();
    const details = settled.querySelector("details");
    expect(details?.open).toBe(false);
    summary?.click();
    expect(details?.open).toBe(true);
  });

  it("lists the ordinary backlog apart from the sections", async () => {
    visit();
    const backlog = await screen.findByRole("region", { name: "일반 백로그" });
    expect(within(backlog).getByText("40건")).toBeTruthy();
    expect(within(backlog).getByText("Ordinary backlog item")).toBeTruthy();
    expect(within(backlog).getByRole("link", { name: /Ordinary backlog item/ }).getAttribute("href")).toBe("/ui/tasks/4270");
    for (const name of ["운영자의 답변을 기다리는 것", "다른 작업·레인·PR·배포를 기다리는 것"]) {
      expect(within(screen.getByRole("region", { name })).queryByText("Ordinary backlog item")).toBeNull();
    }
  });

  it("?section= shows only that section's rows and keeps the count line for all", async () => {
    visit("?section=waiting_on");
    const waiting = await screen.findByRole("region", { name: "다른 작업·레인·PR·배포를 기다리는 것" });
    expect(within(waiting).getByText("Wait for the blocking task")).toBeTruthy();
    expect(screen.queryByText("Design console waits page")).toBeNull();
    expect(screen.queryByRole("region", { name: "운영자의 답변을 기다리는 것" })).toBeNull();
    expect(screen.queryByRole("region", { name: "일반 백로그" })).toBeNull();
    const counts = screen.getByLabelText("구획별 건수");
    expect(counts.textContent).toContain("운영자 답변 2건");
    expect(counts.textContent).toContain("대기 5건");
  });

  it("?item= highlights the matching row, and says so when no row matches", async () => {
    visit("?item=decision:dr-5128-1");
    const title = await screen.findByText("Design console waits page");
    const row = title.closest("li");
    expect(row?.getAttribute("data-focus")).toBe("true");
    expect(row?.id).toBe("wait-decision:dr-5128-1");
    expect(screen.getByText("Confirm the rollout order").closest("li")?.getAttribute("data-focus")).toBeNull();
  });

  it("?section=settled_task starts with the settled_task disclosure open and its rows visible", async () => {
    visit("?section=settled_task");
    const settled = await screen.findByRole("region", { name: "종료된 작업의 대기" });
    const details = settled.querySelector("details");
    expect(details?.open).toBe(true);
    expect(details?.hasAttribute("open")).toBe(true);
    expect(within(settled).getByText("Old wait on a merged task")).toBeTruthy();
  });

  it("a #waits-settled_task hash starts with the settled_task disclosure open", async () => {
    visit("", "#waits-settled_task");
    const settled = await screen.findByRole("region", { name: "종료된 작업의 대기" });
    const details = settled.querySelector("details");
    expect(details?.open).toBe(true);
    expect(details?.hasAttribute("open")).toBe(true);
  });

  it("?item= of a settled row opens the disclosure and focuses the row after it opens", async () => {
    const original = HTMLElement.prototype.scrollIntoView;
    let openAtScroll: boolean | null = null;
    const scroll = vi.fn(() => {
      openAtScroll = document.querySelector("details")?.open ?? null;
    });
    HTMLElement.prototype.scrollIntoView = scroll;
    try {
      visit("?item=wait:7");
      const title = await screen.findByText("Old wait on a merged task");
      const row = title.closest("li");
      expect(row?.id).toBe("wait-wait:7");
      expect(row?.getAttribute("data-focus")).toBe("true");
      const settled = screen.getByRole("region", { name: "종료된 작업의 대기" });
      expect(settled.querySelector("details")?.open).toBe(true);
      await waitFor(() => expect(scroll).toHaveBeenCalledWith({ block: "center" }));
      expect(openAtScroll).toBe(true);
    } finally {
      HTMLElement.prototype.scrollIntoView = original;
    }
  });

  it("under a section filter only the visible section is a jump link", async () => {
    visit("?section=waiting_on");
    const counts = await screen.findByRole("navigation", { name: "구획별 건수" });
    const links = within(counts).getAllByRole("link");
    expect(links.map((link) => [link.textContent, link.getAttribute("href")])).toEqual([
      ["대기 5건", "#waits-waiting_on"],
    ]);
    expect(within(counts).getByText("운영자 답변 2건").tagName).toBe("SPAN");
    expect(within(counts).getByText("종료된 작업 1건").tagName).toBe("SPAN");
  });

  it("?item= that matches no row says it cannot be found", async () => {
    visit("?item=decision:missing");
    expect(await screen.findByText(/찾을 수 없습니다/)).toBeTruthy();
    expect(screen.getByText("Design console waits page").closest("li")?.getAttribute("data-focus")).toBeNull();
  });

  it("every jump link's target exists on the page", async () => {
    visit();
    const counts = await screen.findByRole("navigation", { name: "구획별 건수" });
    const links = within(counts).getAllByRole("link");
    expect(links.length).toBe(5);
    for (const link of links) {
      const target = link.getAttribute("href")?.slice(1);
      expect(target).toBeTruthy();
      expect(document.getElementById(target ?? "")).not.toBeNull();
    }
  });

  it("a truncated section with count 0 keeps its note instead of starting empty", async () => {
    const truncated = JSON.parse(JSON.stringify(waitsPayload)) as WaitsResponse;
    truncated.sections[1] = { key: "failed_start", count: 0, truncated: true, rows: [] };
    serve(truncated);
    visit();
    const failed = await screen.findByRole("region", { name: "시작에 실패해 멈춘 것" });
    expect(within(failed).getByText(/목록이 잘렸습니다/)).toBeTruthy();
  });

  it("puts the reason first among the facts of a row", async () => {
    visit();
    const needs = await screen.findByRole("region", { name: "운영자의 답변을 기다리는 것" });
    const firstRow = needs.querySelector(".wt-row") as HTMLElement;
    const facts = Array.from(firstRow.querySelectorAll(".wt-facts > .wt-fact"));
    expect(facts[0].classList.contains("wt-fact--reason")).toBe(true);
    expect(facts[0].querySelector("dt")?.textContent).toBe("사유");
    expect(facts[0].querySelector("dd")?.textContent).toBe("Which storage option should the waits page read?");
  });

  it("a malformed payload shows the error path and renders no section", async () => {
    serve({ ...waitsPayload, sections: undefined });
    visit();
    expect(await screen.findByRole("alert")).toBeTruthy();
    expect(screen.getByText(/데이터를 불러오지 못했습니다/)).toBeTruthy();
    expect(screen.queryByRole("heading", { name: "운영자의 답변을 기다리는 것" })).toBeNull();
    expect(screen.queryByText("없음")).toBeNull();
  });

  it("a payload with an unknown section key is malformed, not rendered as empty", async () => {
    serve({
      ...waitsPayload,
      sections: waitsPayload.sections.map((s, i) => (i === 1 ? { ...s, key: "mystery" } : s)),
    });
    visit();
    expect(await screen.findByRole("alert")).toBeTruthy();
    expect(screen.queryByRole("region", { name: "운영자의 답변을 기다리는 것" })).toBeNull();
  });
});
