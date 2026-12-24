import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { DecisionList } from "./DecisionList";
const item = {
  id: 42,
  source: "task_flag",
  source_ref: "7/1",
  task_id: 7,
  lane: "example",
  question: "Ship?",
  due_at: null,
  overdue: false,
  status: "open",
  request_state: "",
  request_id: "",
  revision: 0,
  created_at: "now",
  answered_at: null,
  superseded_by: "",
  answer: "",
};
let rows: Record<string, unknown>[] = [item];
let wide = true;
const response = (v: unknown) => new Response(JSON.stringify(v));
beforeEach(() => {
  rows = [item];
  wide = true;
  localStorage.clear();
  sessionStorage.clear();
  history.replaceState(null, "", "/ui/decisions?tab=overdue");
  vi.stubGlobal("matchMedia", () => ({
    get matches() {
      return wide;
    },
    addEventListener() {},
    removeEventListener() {},
  }));
  vi.stubGlobal("scrollTo", vi.fn());
  vi.stubGlobal(
    "fetch",
    vi.fn(async (path: string) => {
      if (path === "/ui/api/decisions/42")
        return response({
          generated_at: "now",
          record: item,
          task: { id: 7, title: "Task", state: "developing", lane: "example" },
          request: null,
          history: [],
          attempts: [],
          answerable: false,
          disabled_reason: "source_elsewhere",
        });
      const tab =
        new URL(path, "http://localhost").searchParams.get("tab") ?? "open";
      return response({
        generated_at: "now",
        tab,
        counts: { open: 6, overdue: 2 },
        truncated: false,
        items: rows,
      });
    }),
  );
});
afterEach(() => {
  vi.unstubAllGlobals();
  history.replaceState(null, "", "/");
});
it("A12 uses the deep-linked tab and restores selection on back", async () => {
  render(<DecisionList />);
  expect(await screen.findByRole("link", { name: /#42 Ship/ })).toBeTruthy();
  expect(
    screen
      .getByRole("link", { name: /기한 경과/ })
      .getAttribute("aria-current"),
  ).toBe("page");
  expect(fetch).toHaveBeenCalledWith("/ui/api/decisions?tab=overdue");
  fireEvent.click(screen.getByRole("link", { name: /#42 Ship/ }));
  expect(location.pathname).toBe("/ui/decisions/42");
  expect(sessionStorage.getItem("hk-decisions:selected")).toBe("42");
  expect(await screen.findByRole("heading", { name: "Ship?" })).toBeTruthy();
  sessionStorage.setItem("hk-decisions:scroll", "120");
  history.replaceState(null, "", "/ui/decisions?tab=overdue");
  fireEvent(window, new PopStateEvent("popstate"));
  expect(window.scrollTo).toHaveBeenCalledWith(0, 120);
  expect(
    screen.getByRole("link", { name: /#42 Ship/ }).getAttribute("aria-current"),
  ).toBe("true");
});
it("A12 narrow rows link to a full detail page", async () => {
  wide = false;
  render(<DecisionList />);
  expect(
    (await screen.findByRole("link", { name: /#42 Ship/ })).getAttribute(
      "href",
    ),
  ).toBe("/ui/decisions/42?tab=overdue");
  expect(screen.queryByRole("heading", { name: "Ship?" })).toBeNull();
});
it("A19 mark seen persists the current id and revision", async () => {
  render(<DecisionList />);
  await screen.findByRole("link", { name: /#42 Ship/ });
  expect(screen.getByText("새 항목")).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: "모두 확인" }));
  expect(
    JSON.parse(localStorage.getItem("hk-console:decisions-seen") ?? "{}"),
  ).toEqual({ "42": 0 });
  await waitFor(() => expect(screen.queryByText("새 항목")).toBeNull());
});

it("reloads the list after a successful answer without advancing the clock", async () => {
  const meta = document.createElement("meta");
  meta.name = "hk-csrf";
  meta.content = "fixture";
  document.head.append(meta);
  vi.useFakeTimers();
  let listLoads = 0;
  const request = {
    id: "dr-7-2",
    revision: 2,
    state: "open",
    question: "Ship?",
    options: [
      { key: "A", label: "Wait" },
      { key: "B", label: "Ship", recommended: true },
    ],
    allow_free: true,
    default_action: "Wait",
    default_option: "A",
    default_trigger: "deadline",
    due_at: "2026-11-06T09:00:00Z",
    human_only: true,
    answer_policy: "operator_direct",
  };
  vi.stubGlobal(
    "fetch",
    vi.fn(async (path: string, init?: RequestInit) => {
      if (init?.method === "POST") return response({ result: "answered" });
      if (path === "/ui/api/decisions/42")
        return response({
          generated_at: "now",
          record: item,
          task: { id: 7, title: "Task", state: "developing", lane: "example" },
          request,
          history: [],
          attempts: [],
          answerable: true,
          disabled_reason: "",
        });
      listLoads += 1;
      return response({
        generated_at: "now",
        tab: "overdue",
        counts: { open: 6, overdue: 2 },
        truncated: false,
        items: rows,
      });
    }),
  );
  history.replaceState(null, "", "/ui/decisions/42?tab=overdue");
  sessionStorage.setItem("hk-decisions:selected", "42");
  try {
    render(<DecisionList />);
    await act(async () => { await vi.advanceTimersByTimeAsync(0); });
    expect(listLoads).toBe(1);
    expect(screen.getByRole("heading", { name: "Ship?" })).toBeTruthy();
    fireEvent.click(screen.getByRole("radio", { name: /Ship/ }));
    fireEvent.click(screen.getByRole("button", { name: "답변 확인" }));
    fireEvent.click(screen.getByRole("button", { name: "답변 보내기" }));
    await act(async () => { await vi.advanceTimersByTimeAsync(0); });
    expect(listLoads).toBe(2);
  } finally {
    document.querySelector('meta[name="hk-csrf"]')?.remove();
    vi.useRealTimers();
  }
});
it("A19 a poll keeps the server's order and marks new records and revisions", async () => {
  render(<DecisionList />);
  await screen.findByRole("link", { name: /#42 Ship/ });
  fireEvent.click(screen.getByRole("button", { name: "모두 확인" }));
  rows = [
    { ...item, id: 43, question: "New?" },
    { ...item, revision: 1 },
  ];
  fireEvent(document, new Event("visibilitychange"));
  expect(await screen.findByRole("link", { name: /#43 New/ })).toBeTruthy();
  expect(await screen.findByText("새 revision")).toBeTruthy();
  const names = screen
    .getAllByRole("link")
    .filter((x) => x.className.includes("decision-row"))
    .map((x) => x.textContent);
  expect(names[0]).toContain("#43");
  expect(names[1]).toContain("#42");
  expect(screen.getByText("새 항목")).toBeTruthy();
});
it("A14 list distinguishes empty, partial, failure and unknown status", async () => {
  const page = (items: unknown[], truncated: boolean) =>
    response({
      generated_at: "now",
      tab: "overdue",
      counts: { open: 6, overdue: 2 },
      truncated,
      items,
    });
  vi.mocked(fetch).mockResolvedValue(page([], false));
  let view = render(<DecisionList />);
  expect(await screen.findByText("기한이 지난 결정이 없어요")).toBeTruthy();
  view.unmount();
  vi.mocked(fetch).mockResolvedValue(page([], true));
  view = render(<DecisionList />);
  expect(await screen.findByText("0건만 로드")).toBeTruthy();
  expect(screen.queryByText("기한이 지난 결정이 없어요")).toBeNull();
  view.unmount();
  vi.mocked(fetch).mockRejectedValue(new Error("offline"));
  view = render(<DecisionList />);
  expect(await screen.findByText("불러오지 못함")).toBeTruthy();
  view.unmount();
  vi.mocked(fetch).mockResolvedValue(
    page([{ ...item, status: "future" }], false),
  );
  render(<DecisionList />);
  expect(await screen.findByText(/지원되지 않는 상태 future/)).toBeTruthy();
});

// ---- hk 3286 (D4): the redesigned list ------------------------------------

import { readFileSync } from "node:fs";
const css = readFileSync("src/decisions/decisions.css", "utf8");
const rule = (selector: string) => {
  const start = css.indexOf(`${selector} {`);
  expect(start).toBeGreaterThanOrEqual(0);
  return css.slice(start, css.indexOf("}", start));
};

it("D4 tabs are one segmented row with counts and aria-current links", async () => {
  history.replaceState(null, "", "/ui/decisions?tab=open");
  render(<DecisionList />);
  const nav = await screen.findByRole("navigation", { name: "결정 탭" });
  await waitFor(() => expect(nav.textContent).toContain("6"));
  const links = Array.from(nav.querySelectorAll("a"));
  expect(links.map((a) => a.textContent)).toEqual(["열림6", "기한 경과2", "답변 기록", "정리 필요"]);
  expect(links.map((a) => a.getAttribute("aria-current"))).toEqual(["page", null, null, null]);
  // One row at any width: no wrapping, sideways scroll past the edge, and a
  // fade on phones. jsdom has no layout, so the rules are read from the CSS.
  expect(rule(".decision-tabs")).toContain("flex-wrap: nowrap");
  expect(rule(".decision-tabs")).toContain("overflow-x: auto");
  expect(css).toMatch(/max-width: 767\.98px\) \{\s*\.decision-tabs \{[^}]*mask-image/);
  // The mark-seen action sits beside the tabs; it is not a fifth tab.
  expect(nav.querySelector("button")).toBeNull();
  expect(screen.getByRole("button", { name: "모두 확인" })).toBeTruthy();
});

it("D4 choosing a tab keeps the URL and reloads that tab", async () => {
  history.replaceState(null, "", "/ui/decisions?tab=open");
  render(<DecisionList />);
  await screen.findByRole("link", { name: /#42 Ship/ });
  fireEvent.click(screen.getByRole("link", { name: /기한 경과/ }));
  expect(location.search).toBe("?tab=overdue");
  await waitFor(() => expect(fetch).toHaveBeenCalledWith("/ui/api/decisions?tab=overdue"));
  expect(screen.getByRole("link", { name: /기한 경과/ }).getAttribute("aria-current")).toBe("page");
});

it("D4 a row carries a two-line summary and its chips, the due chip first", async () => {
  rows = [
    {
      ...item,
      source: "task_request",
      lane: "billing-lane",
      due_at: "2026-11-06T17:00:00Z",
      created_at: "2026-11-06T09:00:00Z",
      question: "## 배포 승인\n\n**v2 배포를 진행할까요?** 이어지는 긴 설명은 상세 페이지에 있습니다.",
    },
  ];
  vi.mocked(fetch).mockImplementation(
    async () =>
      response({
        generated_at: "2026-11-06T12:00:00Z",
        tab: "overdue",
        counts: { open: 6, overdue: 2 },
        truncated: false,
        items: rows,
      }),
  );
  render(<DecisionList />);
  const row = await screen.findByRole("link", { name: /#42/ });
  expect(row.querySelector("[data-state-shape]")).toBeNull();
  expect(row.querySelector(".decision-summary")?.textContent).toBe("배포 승인");
  const chips = Array.from(row.querySelectorAll(".hk-chip")).map((c) => c.textContent);
  expect(chips).toEqual(["기한 5시간 남음", "새 항목", "요청", "billing-lane"]);
  expect(row.querySelector("time")?.textContent).toBe("3시간");
  expect(rule(".decision-row-title")).toContain("-webkit-line-clamp: 2");
  expect(css).not.toMatch(/\.decision-(summary|row-title) \{[^}]*white-space: nowrap/);
});

it("D4 an overdue row names the state in a chip with an icon", async () => {
  rows = [{ ...item, overdue: true }];
  render(<DecisionList />);
  const row = await screen.findByRole("link", { name: /#42/ });
  const chip = row.querySelector("[data-group='failed']");
  expect(chip?.textContent).toContain("기한 경과 · 기본값 미적용");
  expect(chip?.querySelector("svg")).toBeTruthy();
});

it("D4 an unseen decision is bolder than a seen one", async () => {
  rows = [item, { ...item, id: 43, question: "Seen?" }];
  localStorage.setItem("hk-console:decisions-seen", JSON.stringify({ "43": 0 }));
  render(<DecisionList />);
  const unseen = await screen.findByRole("link", { name: /#42/ });
  const seen = await screen.findByRole("link", { name: /#43/ });
  expect(unseen.className).toContain("decision-row--new");
  expect(seen.className).not.toContain("decision-row--new");
  expect(rule(".decision-list .decision-row--new")).toContain("font-weight: var(--hk-weight-strong)");
  // Not by weight alone: assistive technology hears it too.
  expect(unseen.textContent).toContain("안 읽음");
  expect(seen.textContent).not.toContain("안 읽음");
});

it.each([
  ["open", "답할 결정이 없어요", "답변 기록 보기", "answered"],
  ["overdue", "기한이 지난 결정이 없어요", "열린 결정 보기", "open"],
  ["answered", "아직 답변한 결정이 없어요", "열린 결정 보기", "open"],
  ["cleanup", "정리할 요청이 없어요", "열린 결정 보기", "open"],
])("D4 the %s tab has its own empty state", async (tab, text, next, target) => {
  history.replaceState(null, "", `/ui/decisions?tab=${tab}`);
  rows = [];
  render(<DecisionList />);
  expect(await screen.findByText(text)).toBeTruthy();
  expect(screen.queryByText("0건")).toBeNull();
  expect(screen.getByRole("link", { name: next }).getAttribute("href")).toBe(`/ui/decisions?tab=${target}`);
  const empty = rule(".decision-empty");
  expect(empty).toContain("align-items: center");
  expect(empty).toContain("gap: var(--hk-space-6)");
  expect(empty).toContain("text-align: center");
});

it("D4 an empty state's link opens the tab it names", async () => {
  history.replaceState(null, "", "/ui/decisions?tab=open");
  rows = [];
  render(<DecisionList />);
  fireEvent.click(await screen.findByRole("link", { name: "답변 기록 보기" }));
  expect(location.search).toBe("?tab=answered");
});

it("D4 the page uses tokens only: no hex colors, no inline styles", () => {
  expect(css).not.toMatch(/#[0-9a-fA-F]{3,8}\b/);
  for (const file of ["DecisionList", "DecisionPage", "ConfirmSheet", "DecisionChip", "ResultBadge"]) {
    expect(readFileSync(`src/decisions/${file}.tsx`, "utf8")).not.toMatch(/style=\{/);
  }
});

it("D4 a lane event reads as 알림 and its [decision-needed] mark is not shown", async () => {
  rows = [{ ...item, source: "lane_event", question: "[decision-needed] 재시도 간격을 늘려도 될까요?" }];
  render(<DecisionList />);
  const row = await screen.findByRole("link", { name: /#42/ });
  expect(row.querySelector("[data-chip='source']")?.textContent).toBe("알림");
  expect(row.querySelector(".decision-summary")?.textContent).toBe("재시도 간격을 늘려도 될까요?");
  expect(row.textContent).not.toContain("decision-needed");
  expect(row.textContent).not.toContain("레인 이벤트");
});

it("D4 a zero count is neutral, a non-zero one keeps its tab color", async () => {
  history.replaceState(null, "", "/ui/decisions?tab=open");
  vi.mocked(fetch).mockImplementation(async () =>
    response({ generated_at: "now", tab: "open", counts: { open: 6, overdue: 0 }, truncated: false, items: rows }),
  );
  render(<DecisionList />);
  const nav = await screen.findByRole("navigation", { name: "결정 탭" });
  await waitFor(() => expect(nav.querySelector("[data-tab='open'] .decision-tab-count")).toBeTruthy());
  expect(nav.querySelector("[data-tab='overdue'] .decision-tab-count")?.getAttribute("data-zero")).toBe("true");
  expect(nav.querySelector("[data-tab='open'] .decision-tab-count")?.getAttribute("data-zero")).toBeNull();
  expect(rule('.decision-tab .decision-tab-count[data-zero="true"]')).toContain("var(--hk-badge-fill)");
});

// ---- hk 10049: 모두 확인 placement and the empty panel --------------------

it("10049 모두 확인 sits at the right end of the 새 항목 heading when a row is new", async () => {
  history.replaceState(null, "", "/ui/decisions?tab=open");
  render(<DecisionList />);
  const head = (await screen.findByRole("heading", { name: /새 항목/ })).closest(".decision-group-head")!;
  expect(within(head as HTMLElement).getByRole("button", { name: "모두 확인" })).toBeTruthy();
  expect(head.lastElementChild?.textContent).toBe("모두 확인");
  expect(rule(".decision-group-head")).toContain("justify-content: space-between");
});

it("10049 no 모두 확인 when every row is seen at its revision, and none on an empty list", async () => {
  localStorage.setItem("hk-console:decisions-seen", JSON.stringify({ "42": 0 }));
  const view = render(<DecisionList />);
  await screen.findByRole("link", { name: /#42 Ship/ });
  expect(screen.queryByRole("button", { name: "모두 확인" })).toBeNull();
  view.unmount();
  rows = [];
  render(<DecisionList />);
  await screen.findByText("기한이 지난 결정이 없어요");
  expect(screen.queryByRole("button", { name: "모두 확인" })).toBeNull();
});

it("10049 모두 확인 sits alone right-aligned above the first row when only a revision changed", async () => {
  localStorage.setItem("hk-console:decisions-seen", JSON.stringify({ "42": 0 }));
  rows = [{ ...item, revision: 1 }];
  render(<DecisionList />);
  const row = await screen.findByRole("link", { name: /#42 Ship/ });
  expect(await screen.findByText("새 revision")).toBeTruthy();
  expect(screen.queryByText("새 항목")).toBeNull();
  const button = screen.getByRole("button", { name: "모두 확인" });
  const seenRow = button.closest(".decision-seen-row")!;
  expect(seenRow).toBeTruthy();
  expect(seenRow.compareDocumentPosition(row) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
});

it("10049 a press writes the same seen map, removes the button and focuses the current tab", async () => {
  render(<DecisionList />);
  await screen.findByRole("link", { name: /#42 Ship/ });
  const focus = vi.spyOn(HTMLElement.prototype, "focus");
  fireEvent.click(screen.getByRole("button", { name: "모두 확인" }));
  expect(JSON.parse(localStorage.getItem("hk-console:decisions-seen") ?? "{}")).toEqual({ "42": 0 });
  // The button can sit far down the list, so the page must stay where it is.
  expect(focus.mock.calls).toEqual([[{ preventScroll: true }]]);
  focus.mockRestore();
  await waitFor(() => expect(screen.queryByRole("button", { name: "모두 확인" })).toBeNull());
  expect(document.activeElement).toBe(document.querySelector(".decision-tab[aria-current='page']"));
});

it("10049 from 1024px the panel shows one muted line until a decision is chosen", async () => {
  render(<DecisionList />);
  await screen.findByRole("link", { name: /#42 Ship/ });
  expect(screen.getByText("왼쪽에서 결정을 고르면 여기에 열립니다.")).toBeTruthy();
});

it("10049 the panel line hides with a selection, an empty list or a failed read", async () => {
  const hint = "왼쪽에서 결정을 고르면 여기에 열립니다.";
  sessionStorage.setItem("hk-decisions:selected", "42");
  const selected = render(<DecisionList />);
  await screen.findByRole("heading", { name: "Ship?" });
  expect(screen.queryByText(hint)).toBeNull();
  selected.unmount();
  sessionStorage.clear();
  rows = [];
  const empty = render(<DecisionList />);
  await screen.findByText("기한이 지난 결정이 없어요");
  expect(screen.queryByText(hint)).toBeNull();
  empty.unmount();
  rows = [item];
  vi.mocked(fetch).mockRejectedValue(new Error("offline"));
  render(<DecisionList />);
  await screen.findByText("불러오지 못함");
  expect(screen.queryByText(hint)).toBeNull();
});

// ---- hk 10406: the list of draft 2 ----------------------------------------

const NOW = "2026-11-06T12:00:00Z";
const later = (hours: number) => new Date(Date.parse(NOW) + hours * 3_600_000).toISOString();
const row = (id: number, over: Record<string, unknown> = {}) => ({
  ...item,
  id,
  source: "task_request",
  question: `질문 ${id}?`,
  created_at: later(-3),
  ...over,
});
// Serves whatever `rows` holds, under the tab that was asked for.
function serve(detail?: Record<string, unknown>) {
  vi.mocked(fetch).mockImplementation(async (path) => {
    if (String(path).startsWith("/ui/api/decisions/"))
      return response({
        generated_at: NOW,
        record: detail ?? item,
        task: null,
        request: null,
        history: [],
        attempts: [],
        answerable: false,
        disabled_reason: "source_elsewhere",
      });
    const tab = new URL(String(path), "http://localhost").searchParams.get("tab") ?? "open";
    return response({ generated_at: NOW, tab, counts: { open: 6, overdue: 2 }, truncated: false, items: rows });
  });
}
const openTab = () => history.replaceState(null, "", "/ui/decisions?tab=open");
const poll = () => act(async () => void fireEvent(document, new Event("visibilitychange")));
const see = (ids: number[]) =>
  localStorage.setItem("hk-console:decisions-seen", JSON.stringify(Object.fromEntries(ids.map((id) => [id, 0]))));
const link = (id: number) => screen.getByRole("link", { name: new RegExp(`#${id} `) });
/** The headings and row ids as the list shows them, top to bottom. */
const layout = () =>
  Array.from(document.querySelectorAll(".decision-group-title, .decision-row .decision-id"), (x) => x.textContent);
const follows = (first: Node, second: Node) =>
  Boolean(first.compareDocumentPosition(second) & Node.DOCUMENT_POSITION_FOLLOWING);

it("10406 열림 shows its three groups in order with their counts", async () => {
  openTab();
  serve();
  rows = [
    row(1),
    row(2, { due_at: later(72) }),
    row(3),
    row(4, { due_at: later(2) }),
    row(5, { due_at: later(-30), overdue: true }),
  ];
  see([1, 2]);
  render(<DecisionList />);
  await screen.findByRole("link", { name: /#1 / });
  expect(layout()).toEqual(["먼저 답할 것 2", "#5", "#4", "새 항목 1", "#3", "그 밖에 2", "#2", "#1"]);
});

it("10406 열림 draws no heading for an empty group", async () => {
  openTab();
  serve();
  rows = [row(1), row(2)];
  see([1, 2]);
  render(<DecisionList />);
  await screen.findByRole("link", { name: /#1 / });
  expect(layout()).toEqual(["그 밖에 2", "#2", "#1"]);
  expect(screen.queryByRole("heading", { name: /먼저 답할 것|새 항목/ })).toBeNull();
});

it.each(["overdue", "answered", "cleanup"])(
  "10406 the %s tab keeps the server's order, has no group heading and puts the button above the first row",
  async (tab) => {
    history.replaceState(null, "", `/ui/decisions?tab=${tab}`);
    serve();
    rows = [row(1), row(2, { due_at: later(-1), overdue: true }), row(3, { due_at: later(1) })];
    render(<DecisionList />);
    await screen.findByRole("link", { name: /#1 / });
    expect(layout()).toEqual(["#1", "#2", "#3"]);
    expect(document.querySelector(".decision-group-head")).toBeNull();
    const button = screen.getByRole("button", { name: "모두 확인" });
    expect(button.closest(".decision-seen-row")).toBeTruthy();
    expect(follows(button, link(1))).toBe(true);
  },
);

it("10406 모두 확인 stands alone above the first row when the 새 항목 group is empty", async () => {
  openTab();
  serve();
  // The only unseen row is urgent, so there is no 새 항목 group.
  rows = [row(1, { due_at: later(1) }), row(2)];
  see([2]);
  render(<DecisionList />);
  await screen.findByRole("link", { name: /#1 / });
  const button = screen.getByRole("button", { name: "모두 확인" });
  expect(button.closest(".decision-seen-row")).toBeTruthy();
  expect(button.closest(".decision-group-head")).toBeNull();
  expect(follows(button, screen.getByRole("heading", { name: /먼저 답할 것/ }))).toBe(true);
  expect(screen.getAllByRole("button", { name: "모두 확인" })).toHaveLength(1);
});

it("10406 모두 확인 is absent with nothing unseen or changed", async () => {
  openTab();
  serve();
  rows = [row(1, { due_at: later(1) }), row(2)];
  see([1, 2]);
  render(<DecisionList />);
  await screen.findByRole("link", { name: /#1 / });
  expect(screen.queryByRole("button", { name: "모두 확인" })).toBeNull();
});

it("10406 a press saves every loaded row and focuses the current tab", async () => {
  openTab();
  serve();
  rows = [row(1, { due_at: later(1) }), row(2), row(3, { revision: 4 })];
  see([3]);
  render(<DecisionList />);
  await screen.findByRole("link", { name: /#1 / });
  const head = screen.getByRole("heading", { name: /새 항목/ }).closest(".decision-group-head") as HTMLElement;
  fireEvent.click(within(head).getByRole("button", { name: "모두 확인" }));
  expect(JSON.parse(localStorage.getItem("hk-console:decisions-seen") ?? "{}")).toEqual({ "1": 0, "2": 0, "3": 4 });
  expect(document.activeElement).toBe(document.querySelector(".decision-tab[aria-current='page']"));
  expect(screen.queryByRole("button", { name: "모두 확인" })).toBeNull();
  expect(screen.queryByRole("heading", { name: /새 항목/ })).toBeNull();
});

it.each([
  // [focused row, due times after the poll]: the row that becomes urgent, and a
  // row that slides down because another one became urgent.
  [3, { 3: 1 }, ["먼저 답할 것 1", "#3", "그 밖에 2", "#2", "#1"]],
  [2, { 1: 1 }, ["먼저 답할 것 1", "#1", "그 밖에 2", "#3", "#2"]],
])("10406 a poll regroups the rows and focus stays on row %s", async (focused, due, want) => {
  openTab();
  serve();
  rows = [row(1, { due_at: later(96) }), row(2, { due_at: later(72) }), row(3, { due_at: later(48) })];
  see([1, 2, 3]);
  render(<DecisionList />);
  await screen.findByRole("link", { name: /#1 / });
  expect(layout()).toEqual(["그 밖에 3", "#3", "#2", "#1"]);
  const node = link(focused as number);
  node.focus();
  rows = rows.map((x) => {
    const hours = (due as Record<number, number>)[x.id as number];
    return hours === undefined ? x : { ...x, due_at: later(hours) };
  });
  await poll();
  await waitFor(() => expect(layout()).toEqual(want));
  expect(link(focused as number)).toBe(node);
  expect(document.activeElement).toBe(node);
});

it("10406 a row has no state icon and words its urgency before the question", async () => {
  openTab();
  serve();
  rows = [
    row(1, { due_at: later(-1), overdue: true }),
    row(2, { due_at: later(2), revision: 1 }),
    row(3),
    row(4, { due_at: later(80) }),
  ];
  see([2, 4]);
  render(<DecisionList />);
  await screen.findByRole("link", { name: /#1 / });
  expect(document.querySelector(".decision-row [data-state-shape]")).toBeNull();
  for (const [id, words] of [[1, "기한 경과 · 기본값 미적용"], [2, "기한 2시간 남음"], [4, "기한 4일 남음"]] as const) {
    const chip = within(link(id)).getByText(words);
    expect(follows(chip, link(id).querySelector(".decision-summary")!)).toBe(true);
  }
  expect(link(1).className).toContain("decision-row--overdue");
  expect(link(2).className).toContain("decision-row--soon");
  expect(link(3).className).not.toMatch(/decision-row--(overdue|soon)/);
  expect(link(4).className).not.toMatch(/decision-row--(overdue|soon)/);
  // Unseen and urgent: the chip says new. In the 새 항목 group the heading does.
  expect(within(link(1)).getByText("새 항목")).toBeTruthy();
  expect(within(link(3)).queryByText("새 항목")).toBeNull();
  expect(link(3).textContent).toContain("안 읽음");
  expect(within(link(2)).queryByText("새 항목")).toBeNull();
  expect(within(link(2)).getByText("새 revision").getAttribute("data-group")).toBe("neutral");
  // The two rows share a fill rule; each has its own edge colour.
  expect(css).toContain(".decision-list .decision-row--overdue {\n  box-shadow: inset var(--hk-space-1) 0 0 var(--hk-danger);");
  expect(css).toContain(".decision-list .decision-row--soon {\n  box-shadow: inset var(--hk-space-1) 0 0 var(--hk-warning);");
  expect(rule('.decision-list .decision-row[aria-current="true"] .hk-chip')).toContain("var(--hk-border-control)");
});

it("10406 other tabs mark an unseen row and keep its other state below the question", async () => {
  history.replaceState(null, "", "/ui/decisions?tab=cleanup");
  serve();
  rows = [row(1, { due_at: later(-1), overdue: true, request_state: "uncleaned" })];
  render(<DecisionList />);
  const found = await screen.findByRole("link", { name: /#1 / });
  const question = found.querySelector(".decision-summary")!;
  expect(follows(within(found).getByText("기한 경과 · 기본값 미적용"), question)).toBe(true);
  expect(follows(within(found).getByText("새 항목"), question)).toBe(true);
  expect(follows(question, within(found).getByText("미정리 요청"))).toBe(true);
});

it("10406 an answered record is not urgent, whatever its due time was", async () => {
  history.replaceState(null, "", "/ui/decisions?tab=answered");
  serve();
  rows = [row(1, { due_at: later(-1), status: "answered", request_state: "answered" })];
  render(<DecisionList />);
  const found = await screen.findByRole("link", { name: /#1 / });
  expect(found.className).not.toMatch(/decision-row--(overdue|soon)/);
  expect(found.textContent).not.toMatch(/기한/);
  expect(follows(found.querySelector(".decision-summary")!, within(found).getByText("답변됨"))).toBe(true);
});

it("10406 a JSON question shows its heading in the list; the detail page keeps its fields", async () => {
  openTab();
  const question = 'Set the batch rule {"scope":{"target":"all"},"count":3}';
  const question_ko = '배치 기준을 정합니다 {"범위":{"대상":"전체"},"수":3}';
  const json = row(1, { question, question_ko });
  serve(json);
  rows = [json];
  render(<DecisionList />);
  const found = await screen.findByRole("link", { name: /#1 / });
  expect(found.querySelector(".decision-summary")?.textContent).toBe("배치 기준을 정합니다");
  expect(found.textContent).not.toContain("{");
  fireEvent.click(screen.getByRole("button", { name: "원문 보기" }));
  expect(document.querySelector(".hk-original-text")?.textContent).toBe(question);
  fireEvent.click(found);
  const panel = await waitFor(() => {
    const title = document.querySelector(".decision-panel .decision-question");
    expect(title?.textContent).toBe("배치 기준을 정합니다");
    return title!.closest(".decision-page")!;
  });
  const fields = Array.from(panel.querySelectorAll(".decision-question-fields > div"), (x) => [
    x.querySelector("dt")?.textContent,
    x.querySelector("dd")?.textContent,
  ]);
  expect(fields).toEqual([["범위.대상", "전체"], ["수", "3"]]);
});

it("10406 only the tab row is sticky, with an opaque background", () => {
  const toolbar = rule(".decision-toolbar");
  expect(toolbar).toContain("position: sticky");
  expect(toolbar).toContain("top: 0");
  expect(toolbar).toContain("background: var(--hk-surface-0)");
  expect(rule("html:has(.decision-toolbar)")).toContain("scroll-padding-top");
  // The other sticky element is the detail page's answer bar.
  expect(css.match(/position: sticky/g)).toHaveLength(2);
  expect(rule(".decision-cta")).toContain("position: sticky");
});

it("10421 the option card's top row wraps and its chips can shrink", () => {
  expect(rule(".decision-option-top")).toContain("flex-wrap: wrap");
  expect(rule(".decision-option-card .hk-chips > *")).toContain("min-width: 0");
  expect(rule(".decision-option-card .hk-chip")).toContain("white-space: normal");
});
