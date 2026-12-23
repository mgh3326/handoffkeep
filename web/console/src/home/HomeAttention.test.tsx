import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { HomeAttention, summarizeQuestion } from "./HomeAttention";

const request = {
  key: "decision:request:41",
  source: "request",
  id: 41,
  lane: "desk",
  question: "Ship the console?",
  created_at: "2026-11-05T01:00:00Z",
  due_at: "2026-11-05T02:00:00Z",
  overdue: true,
  read: false,
  woken: false,
};
const laneEvent = {
  key: "decision:lane_event:907",
  source: "lane_event",
  id: 907,
  lane: "ops",
  question: "Which database?",
  created_at: "2026-11-05T03:00:00Z",
  due_at: null,
  overdue: false,
  read: false,
  woken: false,
};
const waitingTask = {
  key: "task:12",
  id: 12,
  title: "Review the plan",
  lane: "desk",
  state: "developing",
  priority: 2,
  reason: "awaiting_decision",
  since: "2026-11-04T10:00:00Z",
  read: false,
  woken: false,
};
const stalledTask = { ...waitingTask, key: "task:13", id: 13, title: "Idle build", reason: "stalled", state: "reviewing" };
const deploy = {
  key: "deploy:handoffkeep:77",
  service: "handoffkeep",
  task_id: 77,
  title: "Add the attention route",
  pr: "https://github.com/mgh3326/handoffkeep/pull/1",
  merged_at: "2026-11-05T04:00:00Z",
  read: false,
  woken: false,
};

function payload(overrides: Record<string, unknown> = {}) {
  return {
    generated_at: "2026-11-05T05:00:00Z",
    decisions: { count: 3, overdue: 1, items: [request, laneEvent] },
    tasks: { count: 2, awaiting_decision: 1, stalled: 1, items: [waitingTask, stalledTask] },
    deploys: { count: 1, events_capped: false, items: [deploy] },
    ...overrides,
  };
}

const defaultWorkStatus = {
  generated_at: "2026-11-05T05:00:00Z",
  summary: { total_open: 5, backlog: 2, in_work: 1, in_review: 1, waiting_deploy: 1, merged_no_deploy_project: 0, merged_before_deploy: 0, bundle_parents: 0 },
  projects: [],
  in_work: [],
  backlog: [],
  queued: [],
  movement: [],
};

function serve(body: unknown, workStatusBody: unknown = defaultWorkStatus) {
  vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => {
    const url = String(input);
    if (url.includes("/ui/api/work-status")) {
      return new Response(JSON.stringify(workStatusBody));
    }
    return new Response(JSON.stringify(body));
  }));
}

const stored = new Map<string, string>();

beforeEach(() => {
  stored.clear();
  vi.stubGlobal("localStorage", {
    getItem: (key: string) => stored.get(key) ?? null,
    setItem: (key: string, value: string) => {
      stored.set(key, value);
    },
    removeItem: (key: string) => {
      stored.delete(key);
    },
  });
});
afterEach(() => vi.unstubAllGlobals());

it("renders action and reference sections with newest and overdue ordering", async () => {
  serve(payload()); render(<HomeAttention />);
  const action = await screen.findByRole("region", { name: "지금 할 일" });
  const fyi = screen.getByRole("region", { name: "참고" });
  expect(screen.getByRole("heading", { name: "나를 기다리는 일" })).toBeTruthy();
  const links = within(action).getAllByRole("link");
  expect(links[0].getAttribute("href")).toBe("/ui/decisions/41");
  expect(links[1].getAttribute("href")).toBe("/ui/decisions");
  expect(within(action).getByText("기한 경과")).toBeTruthy();
  expect(within(fyi).getByRole("link").getAttribute("href")).toBe("/ui/tasks/77");
  expect(within(action).getByText("+1개 더 있음")).toBeTruthy();
});
it("offers an immediate retry after the first attention read fails", async () => {
  let calls = 0;
  vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => {
    if (String(input).includes("/ui/api/work-status")) return new Response(JSON.stringify(defaultWorkStatus));
    calls++;
    if (calls === 1) return new Response("{}", { status: 503 });
    return new Response(JSON.stringify(payload()));
  }));
  render(<HomeAttention />);
  const retry = await screen.findByRole("button", { name: "다시 시도" });
  expect(retry.closest("[role=alert]")?.textContent).toContain("1분마다 자동으로 다시 시도합니다.");
  fireEvent.click(retry);
  expect(await screen.findByText("Ship the console?")).toBeTruthy();
  expect(calls).toBe(2);
});
it("ignores a second retry press while the read is in flight", async () => {
  let calls = 0;
  let finish: ((response: Response) => void) | undefined;
  vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL) => {
    if (String(input).includes("/ui/api/work-status")) return Promise.resolve(new Response(JSON.stringify(defaultWorkStatus)));
    calls++;
    if (calls === 1) return Promise.resolve(new Response("{}", { status: 503 }));
    return new Promise<Response>(resolve => { finish = resolve; });
  }));
  render(<HomeAttention />);
  const retry = await screen.findByRole("button", { name: "다시 시도" });
  fireEvent.click(retry);
  expect(retry.hasAttribute("disabled")).toBe(true);
  fireEvent.click(retry);
  expect(calls).toBe(2);
  await act(async () => { finish?.(new Response(JSON.stringify(payload()))); });
  expect(await screen.findByText("Ship the console?")).toBeTruthy();
  expect(calls).toBe(2);
});
it("shows a two-line inbox row with kind, identifier, summary, chips and relative time", async () => {
  serve(payload()); render(<HomeAttention />);
  const summary = await screen.findByText("Ship the console?");
  const row = summary.closest("a");
  if (!row) throw new Error("missing row");
  expect(within(row).getByText("#41")).toBeTruthy();
  expect(within(row).getByText("요청")).toBeTruthy();
  expect(within(row).getByText("desk")).toBeTruthy();
  expect(within(row).getByText("4시간").getAttribute("title")).toBe("2026-11-05 01:00 UTC");
  expect(row.querySelector('[data-state-shape="awaiting_decision"]')).toBeTruthy();
  expect(row.getAttribute("data-inbox-key")).toBe("decision:request:41");
});
it("groups inbox items by local calendar date", async () => {
  serve(payload({ generated_at: "2026-11-08T05:00:00Z", decisions: { count: 1, overdue: 0, items: [{ ...request, overdue: false, created_at: "2026-11-08T01:00:00Z" }] }, tasks: { count: 1, awaiting_decision: 1, stalled: 0, items: [{ ...waitingTask, since: "2026-11-07T01:00:00Z" }] }, deploys: { count: 1, events_capped: false, items: [{ ...deploy, merged_at: "2026-10-01T01:00:00Z" }] } }));
  render(<HomeAttention />);
  expect(await screen.findByRole("heading", { name: "오늘" })).toBeTruthy();
  expect(screen.getByRole("heading", { name: "어제" })).toBeTruthy();
  expect(screen.getByRole("heading", { name: "이전" })).toBeTruthy();
});
it("places overdue decisions above chronological groups and labels decision and stalled rows", async () => {
  serve(payload({ generated_at: "2026-11-08T05:00:00Z", decisions: { count: 2, overdue: 1, items: [{ ...request, created_at: "2026-11-07T01:00:00Z" }, { ...laneEvent, created_at: "2026-11-08T01:00:00Z" }] }, tasks: { count: 1, awaiting_decision: 0, stalled: 1, items: [{ ...stalledTask, since: "2026-11-07T02:00:00Z" }] }, deploys: { count: 0, events_capped: false, items: [] } }));
  render(<HomeAttention />);
  const action = await screen.findByRole("region", { name: "지금 할 일" });
  expect(within(action).getAllByRole("heading", { level: 3 }).map(h => h.textContent)).toEqual(["기한 지남", "오늘", "어제"]);
  const decision = within(action).getByText("Which database?").closest("a");
  if (!decision) throw new Error("missing decision");
  expect(within(decision).getByText("알림")).toBeTruthy();
  expect(within(action).queryByText("레인 이벤트")).toBeNull();
  const stalled = within(action).getByText("Idle build").closest("a");
  if (!stalled) throw new Error("missing task");
  expect(within(stalled).getByText("멈춤")).toBeTruthy();
  expect(within(stalled).queryByText("검토 중")).toBeNull();
});
it("summarizes decisions at a sentence, colon, newline, or 90 graphemes", () => {
  expect(summarizeQuestion("**배포할까요?** 다음 문장입니다.")).toBe("배포할까요?");
  expect(summarizeQuestion("선택: 긴 설명")).toBe("선택");
  expect(summarizeQuestion("첫 줄\n둘째 줄")).toBe("첫 줄");
  expect(summarizeQuestion("가".repeat(91))).toBe("가".repeat(90) + "…");
});
it("renders the server's read state and marks a woken snooze", async () => {
  serve(payload({
    decisions: { count: 1, overdue: 0, items: [{ ...request, read: true, overdue: false }] },
    tasks: { count: 1, awaiting_decision: 1, stalled: 0, items: [{ ...waitingTask, woken: true }] },
    deploys: { count: 0, events_capped: false, items: [] },
  }));
  render(<HomeAttention />);
  const read = (await screen.findByText("Ship the console?")).closest("a");
  if (!read) throw new Error("missing read row");
  expect(within(read).getByText("읽음")).toBeTruthy();
  expect(read.closest("li")?.className).toContain("ha-item--seen");
  const woken = screen.getByText("Review the plan").closest("a");
  if (!woken) throw new Error("missing woken row");
  expect(within(woken).getByText("다시 알림")).toBeTruthy();
});
it("renders the centered empty state", async () => {
  serve(payload({ decisions: { count: 0, overdue: 0, items: [] }, tasks: { count: 0, awaiting_decision: 0, stalled: 0, items: [] }, deploys: { count: 0, events_capped: false, items: [] } }));
  render(<HomeAttention />);
  expect(await screen.findByText("대기 중인 일 없음")).toBeTruthy();
  expect(screen.queryByRole("region")).toBeNull();
});

async function expectErrorNotEmpty(body: unknown) {
  serve(body);
  render(<HomeAttention />);
  expect(await screen.findByRole("alert")).toBeTruthy();
  expect(screen.queryByText("대기 중인 일 없음")).toBeNull();
  expect(screen.queryByRole("region")).toBeNull();
}

it("shows the error state, not the empty state, when decisions is missing", async () => {
  const { decisions: _decisions, ...rest } = payload();
  await expectErrorNotEmpty(rest);
});

it("shows the error state, not the empty state, when tasks.count is a string", async () => {
  await expectErrorNotEmpty(
    payload({ tasks: { count: "0", awaiting_decision: 0, stalled: 0, items: [] } }),
  );
});

it("shows the error state, not the empty state, when an item has no id", async () => {
  const { id: _id, ...noId } = request;
  await expectErrorNotEmpty(payload({ decisions: { count: 1, overdue: 0, items: [noId] } }));
});

it("shows the error state when an item has no inbox key", async () => {
  const { key: _key, ...noKey } = request;
  await expectErrorNotEmpty(payload({ decisions: { count: 1, overdue: 0, items: [{ ...noKey, overdue: false }] } }));
});

it("shows the error state when the request fails", async () => {
  vi.stubGlobal("fetch", vi.fn(async () => new Response("{}", { status: 500 })));
  render(<HomeAttention />);
  expect(await screen.findByRole("alert")).toBeTruthy();
  expect(screen.queryByText("대기 중인 일 없음")).toBeNull();
});

it("migrates the browser-local seen list into the server once, then forgets it", async () => {
  const meta = document.createElement("meta");
  meta.name = "hk-csrf";
  meta.content = "token";
  document.head.append(meta);
  stored.set("hk-console:home-seen", JSON.stringify(["task:12", "task:13"]));
  const fetcher = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input);
    if (url === "/ui/api/inbox/state") {
      return new Response(JSON.stringify({ action: "read", items: [], failed: [], skipped: 0 }));
    }
    void init;
    return new Response(JSON.stringify(payload()));
  });
  vi.stubGlobal("fetch", fetcher);
  const view = render(<HomeAttention />);
  await waitFor(() => expect(fetcher.mock.calls.some(([input]) => String(input) === "/ui/api/inbox/state")).toBe(true));
  const call = fetcher.mock.calls.find(([input]) => String(input) === "/ui/api/inbox/state");
  if (!call) throw new Error("no migration request");
  const body = JSON.parse(String((call[1] as RequestInit).body));
  expect(body.action).toBe("read");
  expect(body.items).toEqual(["task:12", "task:13"]);
  expect(stored.get("hk-console:home-seen")).toBeUndefined();
  expect(stored.get("hk-console:home-seen-migrated")).toBe("1");
  view.unmount();
  render(<HomeAttention />);
  await screen.findByText("Ship the console?");
  expect(fetcher.mock.calls.filter(([input]) => String(input) === "/ui/api/inbox/state")).toHaveLength(1);
  document.querySelector('meta[name="hk-csrf"]')?.remove();
});

it("leaves the seen key alone when the migration write fails, so the next load retries", async () => {
  const meta = document.createElement("meta");
  meta.name = "hk-csrf";
  meta.content = "token";
  document.head.append(meta);
  stored.set("hk-console:home-seen", JSON.stringify(["task:12"]));
  const fetcher = vi.fn(async (input: RequestInfo | URL) => {
    if (String(input) === "/ui/api/inbox/state") return new Response("{}", { status: 500 });
    return new Response(JSON.stringify(payload()));
  });
  vi.stubGlobal("fetch", fetcher);
  render(<HomeAttention />);
  await waitFor(() => expect(fetcher.mock.calls.some(([input]) => String(input) === "/ui/api/inbox/state")).toBe(true));
  await screen.findByText("Ship the console?");
  expect(stored.get("hk-console:home-seen")).toBe(JSON.stringify(["task:12"]));
  expect(stored.get("hk-console:home-seen-migrated")).toBeUndefined();
  document.querySelector('meta[name="hk-csrf"]')?.remove();
});

it("shows a fresh Korean title for a deploy and can reveal the original", async () => {
  serve(payload({ deploys: { count: 1, events_capped: false, items: [{ ...deploy, title_ko: "배포 대기 작업" }] } }));
  render(<HomeAttention />);
  expect(await screen.findByText("배포 대기 작업")).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: "원문 보기" }));
  expect(await screen.findByText(deploy.title)).toBeTruthy();
});
it("preserves inbox selection and read state for a translated decision", async () => {
  serve(payload({ decisions: { count: 1, overdue: 0, items: [{ ...request, read: true, overdue: false, question_ko: "배포할까요?" }] }, tasks: { count: 0, awaiting_decision: 0, stalled: 0, items: [] }, deploys: { count: 0, events_capped: false, items: [] } }));
  render(<HomeAttention />);
  const row = (await screen.findByText("배포할까요?")).closest("li");
  if (!row) throw new Error("missing translated row");
  expect(within(row).getByText("읽음")).toBeTruthy();
  const select = within(row).getByRole("button", { name: "배포할까요? 선택", hidden: true });
  fireEvent.click(select);
  expect(select.getAttribute("aria-pressed")).toBe("true");
  fireEvent.click(within(row).getByRole("button", { name: "원문 보기" }));
  expect(await within(row).findByText("Ship the console?")).toBeTruthy();
});

it("draws the check mark only on a selected row", async () => {
  serve(payload({ decisions: { count: 1, overdue: 0, items: [{ ...request, read: true, overdue: false, question_ko: "배포할까요?" }] }, tasks: { count: 0, awaiting_decision: 0, stalled: 0, items: [] }, deploys: { count: 0, events_capped: false, items: [] } }));
  render(<HomeAttention />);
  const row = (await screen.findByText("배포할까요?")).closest("li");
  if (!row) throw new Error("missing row");
  const select = within(row).getByRole("button", { name: "배포할까요? 선택", hidden: true });
  expect(select.getAttribute("aria-pressed")).toBe("false");
  expect(select.textContent).toBe("");
  fireEvent.click(select);
  expect(select.getAttribute("aria-pressed")).toBe("true");
  expect(select.textContent).toBe("✓");
  fireEvent.click(select);
  expect(select.getAttribute("aria-pressed")).toBe("false");
  expect(select.textContent).toBe("");
});

it("links to work status page from open task summary count", async () => {
  serve(payload(), { ...defaultWorkStatus, summary: { ...defaultWorkStatus.summary, total_open: 42 } });
  render(<HomeAttention />);
  const link = await screen.findByRole("link", { name: "열린 작업 42" });
  expect(link.getAttribute("href")).toBe("/ui/work-status");
});

it("shows a deploy lag banner when a service is lagging", async () => {
  serve(
    payload({
      deploys: {
        count: 1,
        events_capped: false,
        items: [deploy],
        lagging: [{ service: "auto_trader", repo: "mgh3326/auto_trader", lag_count: 5 }],
      },
    }),
  );
  render(<HomeAttention />);
  const banner = await screen.findByTestId("home-lag-banner");
  expect(banner).toBeTruthy();
  expect(banner.textContent).toContain("배포 지연: auto_trader(main보다 5개 뒤처짐)");
  expect(banner.textContent).toContain("배포 관리");
});

it("keeps the deploy lag banner when a query matches no row (the lagging service has no row)", async () => {
  serve(
    payload({
      decisions: { count: 0, overdue: 0, items: [] },
      tasks: { count: 0, awaiting_decision: 0, stalled: 0, items: [] },
      deploys: {
        count: 0,
        events_capped: false,
        items: [],
        lagging: [{ service: "auto_trader", repo: "mgh3326/auto_trader", lag_count: 5 }],
      },
    }),
  );
  render(<HomeAttention />);
  expect((await screen.findByTestId("home-lag-banner")).textContent).toContain("auto_trader(main보다 5개 뒤처짐)");
  fireEvent.change(screen.getByLabelText("검색 쿼리"), { target: { value: '"auto_trader"' } });
  expect(await screen.findByText("조건에 맞는 항목이 없습니다.")).toBeTruthy();
  const banner = screen.getByTestId("home-lag-banner");
  expect(banner.textContent).toContain("배포 지연: auto_trader(main보다 5개 뒤처짐)");
  expect(banner.textContent).toContain("배포 관리");
});

const taskDetail = (id = 12, title = "Review the plan") => ({
  task: { id, title, lane: "desk", kind: "implement", state: "developing", priority: 2, created_by: "operator", created_at: "2026-11-05T00:00:00Z", updated_at: "2026-11-05T01:00:00Z", refs: {} },
  events: [], dwell: [], participants: { task_ref: `hk:task/${id}`, coverage: "not_collected", segments: [] },
  origins: [], documents: [], documents_truncated: false, changes: [], jobs: [], origins_truncated: false, changes_truncated: false, jobs_truncated: false,
});

function stubDetailFetch(detail: (url: string) => Promise<unknown> | unknown, body: unknown = payload()) {
  const detailUrls: string[] = [];
  vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => {
    const url = String(input);
    if (url.includes("/ui/api/work-status")) return new Response(JSON.stringify(defaultWorkStatus));
    if (/\/ui\/api\/board\/tasks\/\d+$/.test(url)) {
      detailUrls.push(url);
      const result = await detail(url);
      return result instanceof Response ? result : new Response(JSON.stringify(result));
    }
    return new Response(JSON.stringify(body));
  }));
  return detailUrls;
}

it("loads task detail only when a task row's action button is activated", async () => {
  const thirdTask = { ...waitingTask, key: "task:14", id: 14, title: "Third waiting task" };
  const detailUrls = stubDetailFetch(url => taskDetail(Number(url.split("/").pop())), payload({ tasks: { count: 3, awaiting_decision: 2, stalled: 1, items: [waitingTask, stalledTask, thirdTask] } }));
  render(<HomeAttention />);
  const row = (await screen.findByText("Review the plan")).closest("li");
  if (!row) throw new Error("missing task row");
  await waitFor(() => expect(screen.getAllByRole("button", { name: /^작업 #\d+ 메뉴$/ })).toHaveLength(3));
  expect(detailUrls).toEqual([]);
  fireEvent.click(within(row).getByRole("button", { name: "작업 #12 메뉴" }));
  await waitFor(() => expect(detailUrls).toEqual(["/ui/api/board/tasks/12"]));
  expect(await screen.findByRole("menu", { name: "작업 메뉴" })).toBeTruthy();
  fireEvent.click(within(row).getByRole("button", { name: "작업 #12 메뉴" }));
  expect(screen.queryByRole("menu", { name: "작업 메뉴" })).toBeNull();
  expect(detailUrls).toEqual(["/ui/api/board/tasks/12"]);
});

it("keeps focus on the task action button while loading and opens the menu when the detail arrives", async () => {
  let resolveDetail: (value: unknown) => void = () => {};
  const detailPromise = new Promise(resolve => { resolveDetail = resolve; });
  const detailUrls = stubDetailFetch(() => detailPromise);
  render(<HomeAttention />);
  const row = (await screen.findByText("Review the plan")).closest("li");
  if (!row) throw new Error("missing task row");
  const button = within(row).getByRole("button", { name: "작업 #12 메뉴" });
  expect(detailUrls).toEqual([]);
  button.focus();
  fireEvent.click(button);
  expect(document.activeElement).toBe(button);
  await waitFor(() => expect(detailUrls).toEqual(["/ui/api/board/tasks/12"]));
  expect(button.getAttribute("aria-busy")).toBe("true");
  expect(document.activeElement).toBe(button);
  expect(screen.queryByRole("menu", { name: "작업 메뉴" })).toBeNull();
  resolveDetail(taskDetail());
  await waitFor(() => expect(screen.getByRole("menu", { name: "작업 메뉴" })).toBeTruthy());
  expect(document.activeElement).toBe(button);
  expect(button.getAttribute("aria-busy")).toBeNull();
});

it.each([["Enter", "Enter"], ["Space", " "]])("opens the menu after the detail resolves when %s activates the task action button", async (_name, key) => {
  let resolveDetail: (value: unknown) => void = () => {};
  const detailPromise = new Promise(resolve => { resolveDetail = resolve; });
  const detailUrls = stubDetailFetch(() => detailPromise);
  render(<HomeAttention />);
  const row = (await screen.findByText("Review the plan")).closest("li");
  if (!row) throw new Error("missing task row");
  const button = within(row).getByRole("button", { name: "작업 #12 메뉴" });
  button.focus();
  fireEvent.keyDown(button, { key });
  expect(document.activeElement).toBe(button);
  await waitFor(() => expect(detailUrls).toEqual(["/ui/api/board/tasks/12"]));
  expect(button.getAttribute("aria-busy")).toBe("true");
  resolveDetail(taskDetail());
  await waitFor(() => expect(screen.getByRole("menu", { name: "작업 메뉴" })).toBeTruthy());
  expect(document.activeElement).toBe(button);
});

it("opens the priority picker when p is pressed on a focused row before the detail loads", async () => {
  let resolveDetail: (value: unknown) => void = () => {};
  const detailPromise = new Promise(resolve => { resolveDetail = resolve; });
  const detailUrls = stubDetailFetch(() => detailPromise);
  render(<HomeAttention />);
  const row = (await screen.findByText("Review the plan")).closest("li");
  if (!row) throw new Error("missing task row");
  const link = within(row).getByRole("link");
  expect(detailUrls).toEqual([]);
  link.focus();
  fireEvent.keyDown(link, { key: "p" });
  await waitFor(() => expect(detailUrls).toEqual(["/ui/api/board/tasks/12"]));
  expect(within(row).getByRole("button", { name: "작업 #12 메뉴" }).getAttribute("aria-busy")).toBe("true");
  expect(screen.queryByRole("menu", { name: "우선순위 선택" })).toBeNull();
  resolveDetail(taskDetail());
  expect(await screen.findByRole("menu", { name: "우선순위 선택" })).toBeTruthy();
  expect(screen.queryByRole("menu", { name: "작업 메뉴" })).toBeNull();
});

it("shows the alert when task detail fails and retries on the next activation", async () => {
  const detailUrls = stubDetailFetch(() => new Response("unavailable", { status: 503 }));
  render(<HomeAttention />);
  const row = (await screen.findByText("Review the plan")).closest("li");
  if (!row) throw new Error("missing task row");
  fireEvent.click(within(row).getByRole("button", { name: "작업 #12 메뉴" }));
  await waitFor(() => expect(detailUrls).toEqual(["/ui/api/board/tasks/12"]));
  expect((await within(row).findByRole("alert")).textContent).toBe("작업을 불러오지 못했습니다.");
  fireEvent.keyDown(within(row).getByRole("button", { name: "작업 #12 메뉴" }), { key: "Enter" });
  await waitFor(() => expect(detailUrls).toHaveLength(2));
});

it("refetches attention after hk-task-changed instead of serving the shared promise", async () => {
  let attentionCalls = 0;
  vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => {
    const url = String(input);
    if (url.includes("/ui/api/work-status")) return new Response(JSON.stringify(defaultWorkStatus));
    if (url === "/ui/api/attention") attentionCalls += 1;
    return new Response(JSON.stringify(payload()));
  }));
  render(<HomeAttention />);
  await screen.findByText("Review the plan");
  expect(attentionCalls).toBe(1);
  act(() => { window.dispatchEvent(new CustomEvent("hk-task-changed")); });
  await waitFor(() => expect(attentionCalls).toBe(2));
});
