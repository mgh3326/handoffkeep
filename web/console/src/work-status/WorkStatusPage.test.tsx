import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { WorkStatusPage } from "./WorkStatusPage";
import type { WorkStatusBacklogTask, WorkStatusPageResponse } from "./types";

const counts = (backlog: number, in_work: number, in_review: number, waiting_deploy: number, total_open: number, bundle_parents = 0) => ({
  backlog,
  in_work,
  in_review,
  waiting_deploy,
  merged_no_deploy_project: 0,
  merged_before_deploy: 0,
  total_open,
  bundle_parents,
});

const mockBacklogTasks: WorkStatusBacklogTask[] = [
  {
    id: 4270,
    title: "Backlog item 1",
    project: "handoffkeep",
    state: "drafting",
    priority: 1,
    created_at: "2026-11-12T01:00:00Z",
    bundle_id: 4200,
    bundle_title: "[bundle hk-core] Infrastructure epic",
  },
  {
    id: 4280,
    title: "Panewire backlog item",
    project: "panewire",
    state: "queued",
    priority: 2,
    created_at: "2026-11-12T03:00:00Z",
    bundle_id: null,
    bundle_title: null,
  },
  {
    id: 4290,
    title: "Unassigned backlog item",
    project: null,
    state: "queued",
    priority: 3,
    created_at: "2026-11-12T04:00:00Z",
    bundle_id: null,
    bundle_title: null,
  },
];

const mockWorkStatus: WorkStatusPageResponse = {
  generated_at: "2026-11-12T10:00:00Z",
  summary: {
    total_open: 6,
    backlog: 3,
    in_work: 1,
    in_review: 1,
    waiting_deploy: 1,
    merged_no_deploy_project: 0,
    merged_before_deploy: 0,
    bundle_parents: 1,
  },
  projects: [
    { project: "", counts: counts(1, 0, 0, 0, 1) },
    { project: "handoffkeep", counts: counts(1, 1, 0, 1, 3, 1) },
    { project: "panewire", counts: counts(1, 0, 1, 0, 2) },
  ],
  in_work: [
    {
      id: 4265,
      title: "Console work status page",
      project: "handoffkeep",
      state: "developing",
      since: "2026-11-12T09:00:00Z",
      age_seconds: 3600,
      job_id: "job-101",
      job_state: "spawned",
      host: "instance-1",
      pr: "https://github.com/example/repo/pull/4265",
    },
    {
      id: 4267,
      title: "Finished job task",
      project: "handoffkeep",
      state: "developing",
      since: "2026-11-12T08:00:00Z",
      age_seconds: 7200,
      job_id: "job-done",
      job_state: "completed",
      host: "mac-done",
      pr: null,
    },
    {
      id: 4266,
      title: "Review work status page",
      project: "panewire",
      state: "reviewing",
      since: "2026-11-12T09:30:00Z",
      age_seconds: 1800,
      job_id: null,
      host: null,
      pr: null,
    },
  ],
  backlog: [],
  backlog_total: 3,
  queued: [
    {
      id: 4300,
      title: "Queued spawn for handoffkeep",
      project: "handoffkeep",
      state: "developing",
      spawn: {
        request_id: "req-4300",
        job: "hk4300-queued",
        role: "worker",
        state: "waiting",
        reason: "waits for the blocking task",
        attempt: 1,
        host: "m1b",
        next_check_at: null,
        expires_at: null,
        updated_at: "2026-11-12T08:00:00Z",
        start_condition: { task_id: 4265, until: "merged", task_state: "developing", met: false },
      },
    },
  ],
  movement: [
    { date: "2026-11-11", created: 5, closed: 3 },
    { date: "2026-11-12", created: 2, closed: 4 },
  ],
};

interface ApiOptions {
  page?: WorkStatusPageResponse;
  backlogTasks?: WorkStatusBacklogTask[];
  backlogFailure?: boolean;
  generatedAt?: string;
}

function stubApi(options: ApiOptions = {}) {
  const {
    page = mockWorkStatus,
    backlogTasks = mockBacklogTasks,
    backlogFailure = false,
    generatedAt = mockWorkStatus.generated_at,
  } = options;
  const fetcher = vi.fn(async (input: RequestInfo | URL) => {
    const url = new URL(String(input), "http://localhost");
    if (url.pathname === "/ui/api/work-status") {
      return new Response(JSON.stringify(page), { status: 200 });
    }
    if (url.pathname === "/ui/api/work-status/backlog") {
      if (backlogFailure) {
        return new Response(JSON.stringify({ error: "server error" }), { status: 500 });
      }
      const project = url.searchParams.get("project") ?? "";
      const unassigned = url.searchParams.get("unassigned") === "true";
      const offset = Number(url.searchParams.get("offset") ?? "0");
      const limit = Number(url.searchParams.get("limit") ?? "50");
      const filtered = backlogTasks.filter((task) =>
        unassigned ? !task.project : project === "" ? true : task.project === project,
      );
      const tasks = filtered.slice(offset, offset + limit);
      const nextOffset = offset + limit < filtered.length ? offset + limit : null;
      return new Response(
        JSON.stringify({
          generated_at: generatedAt,
          total: filtered.length,
          offset,
          tasks,
          next_offset: nextOffset,
        }),
        { status: 200 },
      );
    }
    throw new Error(`unexpected fetch: ${url.pathname}${url.search}`);
  });
  vi.stubGlobal("fetch", fetcher);
  return fetcher;
}

interface FetchMock {
  mock: { calls: unknown[][] };
}

function stubWorkStatusFetch(
  backlog: (url: URL) => Response | Promise<Response>,
  getPage: () => WorkStatusPageResponse = () => mockWorkStatus,
) {
  const fetcher = vi.fn(async (input: RequestInfo | URL) => {
    const url = new URL(String(input), "http://localhost");
    if (url.pathname === "/ui/api/work-status") {
      return new Response(JSON.stringify(getPage()), { status: 200 });
    }
    if (url.pathname === "/ui/api/work-status/backlog") {
      return backlog(url);
    }
    throw new Error(`unexpected fetch: ${url.pathname}${url.search}`);
  });
  vi.stubGlobal("fetch", fetcher);
  return fetcher;
}

function requestedUrls(fetcher: FetchMock): string[] {
  return fetcher.mock.calls.map((call) => String(call[0]));
}

function backlogResponse(
  tasks: WorkStatusBacklogTask[],
  offset: number,
  total: number,
  nextOffset: number | null,
): Response {
  return new Response(
    JSON.stringify({
      generated_at: mockWorkStatus.generated_at,
      total,
      offset,
      tasks,
      next_offset: nextOffset,
    }),
    { status: 200 },
  );
}

function serve(body: unknown, status = 200) {
  vi.stubGlobal(
    "fetch",
    vi.fn(async () => new Response(JSON.stringify(body), { status })),
  );
}

// jsdom has no matchMedia; the page reads "(max-width: 767.98px)" for its
// phone layout. The stub answers every query with one switchable value and
// records the change listeners so a test can flip the viewport.
function stubViewportNarrow(initial: boolean) {
  let matches = initial;
  const listeners = new Set<() => void>();
  vi.stubGlobal("matchMedia", (query: string) => ({
    get matches() {
      return matches;
    },
    media: query,
    onchange: null,
    addListener() {},
    removeListener() {},
    addEventListener: (_type: string, listener: () => void) => listeners.add(listener),
    removeEventListener: (_type: string, listener: () => void) => listeners.delete(listener),
    dispatchEvent: () => false,
  }));
  return {
    setNarrow(value: boolean) {
      matches = value;
      listeners.forEach((listener) => listener());
    },
  };
}

const NARROW_ORDER = [
  null,
  "요약 지표",
  "진행 중인 작업 목록",
  "실행 요청 대기열",
  "이동 현황 (최근 7일 및 오늘)",
  "프로젝트별 작업 건수",
  "대기 목록",
];
const WIDE_ORDER = [
  null,
  "요약 지표",
  "이동 현황 (최근 7일 및 오늘)",
  "프로젝트별 작업 건수",
  "진행 중인 작업 목록",
  "실행 요청 대기열",
  "대기 목록",
];

function sectionOrder(root: Element): (string | null)[] {
  return Array.from(root.children).map((el) => el.getAttribute("aria-label"));
}

describe("WorkStatusPage", () => {
  beforeEach(() => {
    stubApi();
  });

  afterEach(() => {
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
  });

  it("renders loading status initially", () => {
    vi.stubGlobal("fetch", vi.fn(() => new Promise(() => {})));
    render(<WorkStatusPage />);
    expect(screen.getByRole("status").textContent).toContain("작업 현황 불러오는 중");
  });

  it("renders error alert on fetch failure", async () => {
    serve({ error: "server error" }, 500);
    render(<WorkStatusPage />);
    expect(await screen.findByRole("alert")).toBeTruthy();
    expect(screen.getByText(/데이터를 불러오지 못했습니다/)).toBeTruthy();
  });

  it("renders summary cards with counts", async () => {
    render(<WorkStatusPage />);
    const region = await screen.findByRole("region", { name: "요약 지표" });
    expect(within(region).getByText("전체 열린 작업")).toBeTruthy();
    expect(within(region).getByText("6")).toBeTruthy();
    expect(within(region).getByText("머지됨 (프로젝트 배포 기록 없음)")).toBeTruthy();
    expect(within(region).getByText("머지됨 (마지막 배포 이전)")).toBeTruthy();
    expect(within(region).getByText("번들 (작업 제외)")).toBeTruthy();
  });

  it("renders project table and summary footer", async () => {
    render(<WorkStatusPage />);
    const region = await screen.findByRole("region", { name: "프로젝트별 작업 건수" });
    expect(within(region).getByText("handoffkeep")).toBeTruthy();
    expect(within(region).getByText("panewire")).toBeTruthy();
    expect(within(region).getByText("합계")).toBeTruthy();
  });

  it("renders movement stats", async () => {
    render(<WorkStatusPage />);
    const region = await screen.findByRole("region", { name: "이동 현황 (최근 7일 및 오늘)" });
    expect(within(region).getByText("11-11")).toBeTruthy();
    expect(within(region).getByText("+5")).toBeTruthy();
    expect(within(region).getByText("-3")).toBeTruthy();
    expect(within(region).getAllByTitle("순 증감").length).toBe(2);
  });

  it("renders in-work list with metadata, job host, and PR link", async () => {
    render(<WorkStatusPage />);
    const region = await screen.findByRole("region", { name: "진행 중인 작업 목록" });
    expect(within(region).getByText("Console work status page")).toBeTruthy();
    expect(within(region).getByText("instance-1 · job-101 · 실행 중")).toBeTruthy();
    expect(within(region).getByText("mac-done · job-done · 완료")).toBeTruthy();
    expect(within(region).queryByText(/mac-done · job-done · 실행 중/)).toBeNull();
    const prLink = within(region).getByRole("link", { name: "PR ↗" });
    expect(prLink.getAttribute("href")).toBe("https://github.com/example/repo/pull/4265");
    expect(within(region).getByText("1시간")).toBeTruthy();
  });

  it("renders the queued spawn requests with state, reason and start condition", async () => {
    render(<WorkStatusPage />);
    const region = await screen.findByRole("region", { name: "실행 요청 대기열" });
    expect(within(region).getByText("Queued spawn for handoffkeep")).toBeTruthy();
    expect(within(region).getByText("조건 대기")).toBeTruthy();
    expect(within(region).getByText("waits for the blocking task")).toBeTruthy();
    expect(within(region).getByText("#4265 (개발 중) 머지 후 시작 · 미충족")).toBeTruthy();
    expect(within(region).getByText("m1b · hk4300-queued")).toBeTruthy();
  });

  it("shows an empty queue as empty, not as missing", async () => {
    stubApi({ page: { ...mockWorkStatus, queued: [] } });
    render(<WorkStatusPage />);
    const region = await screen.findByRole("region", { name: "실행 요청 대기열" });
    expect(within(region).getByText("대기 중인 실행 요청이 없습니다.")).toBeTruthy();
  });

  it("shows KST times with the UTC instant in each title", async () => {
    const generated_at = "2026-11-12T20:00:00Z";
    stubApi({
      page: { ...mockWorkStatus, generated_at },
      generatedAt: generated_at,
      backlogTasks: [
        { ...mockBacklogTasks[0], created_at: generated_at },
        ...mockBacklogTasks.slice(1),
      ],
    });
    render(<WorkStatusPage />);
    const time = await screen.findByText("2026-11-13 05:00 KST");
    expect(time.tagName).toBe("TIME");
    expect(time.getAttribute("title")).toBe("2026-11-12 20:00 UTC");
    const backlog = screen.getByRole("region", { name: "대기 목록" });
    const day = await within(backlog).findByText("2026-11-13");
    expect(day.tagName).toBe("TIME");
    expect(day.getAttribute("title")).toBe("2026-11-12 20:00 UTC");
    const inWork = screen.getByRole("region", { name: "진행 중인 작업 목록" });
    expect(within(inWork).getByText("1시간").getAttribute("title")).toBe("2026-11-12 09:00 UTC");
  });

  it("renders the first 50 backlog rows and appends the next page", async () => {
    const many = Array.from({ length: 55 }, (_, i) => ({
      id: 5000 + i,
      title: `Paged task ${i + 1}`,
      project: "handoffkeep",
      state: "backlog",
      priority: 1,
      created_at: "2026-11-12T01:00:00Z",
      bundle_id: null,
      bundle_title: null,
    }));
    const fetcher = stubApi({ backlogTasks: many });
    render(<WorkStatusPage />);
    const region = await screen.findByRole("region", { name: "대기 목록" });
    await waitFor(() => expect(within(region).getAllByRole("listitem")).toHaveLength(50));
    expect(within(region).getByText("대기 목록 (50 / 55)")).toBeTruthy();
    expect(within(region).getByText("Paged task 1")).toBeTruthy();
    expect(within(region).queryByText("Paged task 51")).toBeNull();
    expect(requestedUrls(fetcher)).toContain("/ui/api/work-status/backlog?offset=0");

    fireEvent.click(within(region).getByRole("button", { name: "더 보기" }));
    await waitFor(() => expect(within(region).getAllByRole("listitem")).toHaveLength(55));
    expect(within(region).getByText("대기 목록 (55 / 55)")).toBeTruthy();
    expect(within(region).getByText("Paged task 55")).toBeTruthy();
    expect(within(region).queryByRole("button", { name: "더 보기" })).toBeNull();
    expect(requestedUrls(fetcher)).toContain("/ui/api/work-status/backlog?offset=50");
  });

  it("lists project options and filters by project and unassigned", async () => {
    const fetcher = stubApi();
    render(<WorkStatusPage />);
    const region = await screen.findByRole("region", { name: "대기 목록" });
    await within(region).findByText("Backlog item 1");
    const select = screen.getByLabelText("프로젝트 필터:") as HTMLSelectElement;
    expect(Array.from(select.options).map((o) => o.textContent)).toEqual([
      "전체 (3)",
      "(미지정) (1)",
      "handoffkeep (1)",
      "panewire (1)",
    ]);
    for (const option of Array.from(select.options)) {
      expect(option.value).not.toMatch(/^[A-Za-z0-9._-]+$/);
    }
    const optionValue = (label: string) => {
      const option = Array.from(select.options).find((o) => o.textContent === label);
      if (!option) throw new Error(`missing option ${label}`);
      return option.value;
    };
    const panewireValue = optionValue("panewire (1)");

    fireEvent.change(select, { target: { value: panewireValue } });
    await waitFor(() =>
      expect(requestedUrls(fetcher)).toContain("/ui/api/work-status/backlog?project=panewire&offset=0"),
    );
    await waitFor(() => expect(screen.queryByText("Backlog item 1")).toBeNull());
    expect(await screen.findByText("Panewire backlog item")).toBeTruthy();
    expect(screen.queryByText("Unassigned backlog item")).toBeNull();
    expect(select.value).toBe(panewireValue);

    fireEvent.change(select, { target: { value: optionValue("(미지정) (1)") } });
    await waitFor(() =>
      expect(requestedUrls(fetcher)).toContain("/ui/api/work-status/backlog?unassigned=true&offset=0"),
    );
    expect(await screen.findByText("Unassigned backlog item")).toBeTruthy();
    await waitFor(() => expect(screen.queryByText("Panewire backlog item")).toBeNull());
  });

  it("keeps a project named _none distinct from the unassigned option", async () => {
    const namedNoneTask: WorkStatusBacklogTask = {
      id: 4291,
      title: "Named _none item",
      project: "_none",
      state: "queued",
      priority: 3,
      created_at: "2026-11-12T05:00:00Z",
      bundle_id: null,
      bundle_title: null,
    };
    const page: WorkStatusPageResponse = {
      ...mockWorkStatus,
      backlog_total: 2,
      projects: [
        { project: "", counts: counts(1, 0, 0, 0, 1) },
        { project: "_none", counts: counts(1, 0, 0, 0, 1) },
      ],
    };
    const fetcher = stubApi({ page, backlogTasks: [mockBacklogTasks[2], namedNoneTask] });
    render(<WorkStatusPage />);
    const region = await screen.findByRole("region", { name: "대기 목록" });
    await within(region).findByText("Unassigned backlog item");
    const select = screen.getByLabelText("프로젝트 필터:") as HTMLSelectElement;
    expect(Array.from(select.options).map((o) => o.textContent)).toEqual([
      "전체 (2)",
      "(미지정) (1)",
      "_none (1)",
    ]);
    const optionValue = (label: string) => {
      const option = Array.from(select.options).find((o) => o.textContent === label);
      if (!option) throw new Error(`missing option ${label}`);
      return option.value;
    };
    const unassignedValue = optionValue("(미지정) (1)");
    const namedNoneValue = optionValue("_none (1)");
    expect(unassignedValue).not.toBe(namedNoneValue);
    expect(unassignedValue).not.toBe(namedNoneTask.project);
    expect(namedNoneValue).not.toBe(namedNoneTask.project);
    expect(unassignedValue).not.toMatch(/^[A-Za-z0-9._-]+$/);
    expect(namedNoneValue).not.toMatch(/^[A-Za-z0-9._-]+$/);

    fireEvent.change(select, { target: { value: unassignedValue } });
    await waitFor(() =>
      expect(requestedUrls(fetcher)).toContain("/ui/api/work-status/backlog?unassigned=true&offset=0"),
    );
    expect(await within(region).findByText("Unassigned backlog item")).toBeTruthy();
    expect(within(region).queryByText("Named _none item")).toBeNull();

    fireEvent.change(select, { target: { value: namedNoneValue } });
    await waitFor(() =>
      expect(requestedUrls(fetcher)).toContain("/ui/api/work-status/backlog?project=_none&offset=0"),
    );
    expect(await within(region).findByText("Named _none item")).toBeTruthy();
    await waitFor(() => expect(within(region).queryByText("Unassigned backlog item")).toBeNull());
  });

  it("resets to all and refetches offset 0 when a poll drops the selected project or unassigned rows", async () => {
    let page: WorkStatusPageResponse = { ...mockWorkStatus };
    const fetcher = stubWorkStatusFetch((url) => {
      const project = url.searchParams.get("project") ?? "";
      const unassigned = url.searchParams.get("unassigned") === "true";
      const offset = Number(url.searchParams.get("offset") ?? "0");
      const limit = Number(url.searchParams.get("limit") ?? "50");
      const filtered = mockBacklogTasks.filter((task) =>
        unassigned ? !task.project : project === "" ? true : task.project === project,
      );
      return backlogResponse(
        filtered.slice(offset, offset + limit),
        offset,
        filtered.length,
        offset + limit < filtered.length ? offset + limit : null,
      );
    }, () => page);
    render(<WorkStatusPage />);
    const region = await screen.findByRole("region", { name: "대기 목록" });
    await within(region).findByText("Backlog item 1");
    const select = screen.getByLabelText("프로젝트 필터:") as HTMLSelectElement;
    const optionValue = (label: string) => {
      const option = Array.from(select.options).find((o) => o.textContent === label);
      if (!option) throw new Error(`missing option ${label}`);
      return option.value;
    };
    const allValue = Array.from(select.options)[0].value;
    const allRequests = () =>
      requestedUrls(fetcher).filter((url) => url === "/ui/api/work-status/backlog?offset=0").length;
    expect(allRequests()).toBe(1);

    fireEvent.change(select, { target: { value: optionValue("panewire (1)") } });
    expect(await within(region).findByText("Panewire backlog item")).toBeTruthy();
    expect(select.value).not.toBe(allValue);

    page = {
      ...page,
      projects: page.projects.map((p) =>
        p.project === "panewire" ? { ...p, counts: { ...p.counts, backlog: 0 } } : p,
      ),
    };
    await act(async () => {
      document.dispatchEvent(new Event("visibilitychange"));
    });
    await waitFor(() => expect(allRequests()).toBe(2));
    await waitFor(() => expect(select.value).toBe(allValue));
    expect(await within(region).findByText("Backlog item 1")).toBeTruthy();
    expect(within(region).getByText("Panewire backlog item")).toBeTruthy();

    fireEvent.change(select, { target: { value: optionValue("(미지정) (1)") } });
    expect(await within(region).findByText("Unassigned backlog item")).toBeTruthy();
    page = {
      ...page,
      projects: page.projects.map((p) =>
        p.project === "" ? { ...p, counts: { ...p.counts, backlog: 0 } } : p,
      ),
    };
    await act(async () => {
      document.dispatchEvent(new Event("visibilitychange"));
    });
    await waitFor(() => expect(allRequests()).toBe(3));
    await waitFor(() => expect(select.value).toBe(allValue));
    expect(await within(region).findByText("Backlog item 1")).toBeTruthy();
  });

  it("shows a loading line instead of the empty text and count before the first page resolves", async () => {
    let resolveBacklog!: (response: Response) => void;
    const backlog = new Promise<Response>((resolve) => {
      resolveBacklog = resolve;
    });
    stubWorkStatusFetch(() => backlog);
    render(<WorkStatusPage />);
    const region = await screen.findByRole("region", { name: "대기 목록" });
    expect(within(region).getByRole("status").textContent).toContain("대기 목록 불러오는 중");
    expect(within(region).queryByText("대기 중인 작업이 없습니다.")).toBeNull();
    expect(within(region).queryByText(/0 \/ 0/)).toBeNull();
    expect(within(region).getByRole("heading", { name: "대기 목록" })).toBeTruthy();

    await act(async () => {
      resolveBacklog(backlogResponse(mockBacklogTasks, 0, mockBacklogTasks.length, null));
    });
    expect(await within(region).findByText("Backlog item 1")).toBeTruthy();
    expect(within(region).queryByRole("status")).toBeNull();
    expect(within(region).getByText("대기 목록 (3 / 3)")).toBeTruthy();
  });

  it("ignores a stale first-page response after the project changes", async () => {
    let resolveAll!: (response: Response) => void;
    let resolvePanewire!: (response: Response) => void;
    const allPage = new Promise<Response>((resolve) => {
      resolveAll = resolve;
    });
    const panewirePage = new Promise<Response>((resolve) => {
      resolvePanewire = resolve;
    });
    stubWorkStatusFetch((url) => {
      const project = url.searchParams.get("project") ?? "";
      if (project === "") return allPage;
      if (project === "panewire") return panewirePage;
      throw new Error(`unexpected project ${project}`);
    });
    render(<WorkStatusPage />);
    const region = await screen.findByRole("region", { name: "대기 목록" });
    const select = screen.getByLabelText("프로젝트 필터:") as HTMLSelectElement;
    const panewireValue = Array.from(select.options).find((o) => o.textContent === "panewire (1)")!.value;
    fireEvent.change(select, { target: { value: panewireValue } });

    await act(async () => {
      resolvePanewire(
        backlogResponse(mockBacklogTasks.filter((task) => task.project === "panewire"), 0, 1, null),
      );
    });
    expect(await within(region).findByText("Panewire backlog item")).toBeTruthy();

    await act(async () => {
      resolveAll(backlogResponse(mockBacklogTasks, 0, mockBacklogTasks.length, null));
    });
    await waitFor(() => expect(within(region).queryByText("Backlog item 1")).toBeNull());
    expect(within(region).getByText("Panewire backlog item")).toBeTruthy();
    expect(within(region).queryByText("Unassigned backlog item")).toBeNull();
    expect(within(region).getByText("대기 목록 (1 / 1)")).toBeTruthy();
  });

  it("skips an id repeated in 더 보기 and disables the button while loading", async () => {
    const many = Array.from({ length: 55 }, (_, i) => ({
      id: 5000 + i,
      title: `Paged task ${i + 1}`,
      project: "handoffkeep",
      state: "backlog",
      priority: 1,
      created_at: "2026-11-12T01:00:00Z",
      bundle_id: null,
      bundle_title: null,
    }));
    let resolveMore!: (response: Response) => void;
    const morePage = new Promise<Response>((resolve) => {
      resolveMore = resolve;
    });
    stubWorkStatusFetch((url) => {
      const offset = Number(url.searchParams.get("offset") ?? "0");
      if (offset === 0) return backlogResponse(many.slice(0, 50), 0, 55, 50);
      if (offset === 50) return morePage;
      throw new Error(`unexpected offset ${offset}`);
    });
    const errorSpy = vi.spyOn(console, "error").mockImplementation(() => {});
    render(<WorkStatusPage />);
    const region = await screen.findByRole("region", { name: "대기 목록" });
    await waitFor(() => expect(within(region).getAllByRole("listitem")).toHaveLength(50));
    const more = within(region).getByRole("button", { name: "더 보기" }) as HTMLButtonElement;
    fireEvent.click(more);
    expect(more.disabled).toBe(true);

    await act(async () => {
      resolveMore(backlogResponse(many.slice(49), 50, 55, null));
    });
    await waitFor(() => expect(within(region).getAllByRole("listitem")).toHaveLength(55));
    expect(within(region).getByText("대기 목록 (55 / 55)")).toBeTruthy();
    expect(within(region).getAllByText("Paged task 50")).toHaveLength(1);
    expect(within(region).getByText("Paged task 55")).toBeTruthy();
    const keyWarnings = errorSpy.mock.calls.filter((args) =>
      args.map(String).join(" ").match(/same key|duplicate key|two children/i),
    );
    expect(keyWarnings).toEqual([]);
  });

  it("shows the section alert and keeps the rows when 더 보기 fails", async () => {
    const many = Array.from({ length: 55 }, (_, i) => ({
      id: 5000 + i,
      title: `Paged task ${i + 1}`,
      project: "handoffkeep",
      state: "backlog",
      priority: 1,
      created_at: "2026-11-12T01:00:00Z",
      bundle_id: null,
      bundle_title: null,
    }));
    stubWorkStatusFetch((url) => {
      const offset = Number(url.searchParams.get("offset") ?? "0");
      if (offset === 0) return backlogResponse(many.slice(0, 50), 0, 55, 50);
      if (offset === 50) return new Response(JSON.stringify({ error: "server_error" }), { status: 500 });
      throw new Error(`unexpected offset ${offset}`);
    });
    render(<WorkStatusPage />);
    const region = await screen.findByRole("region", { name: "대기 목록" });
    await waitFor(() => expect(within(region).getAllByRole("listitem")).toHaveLength(50));
    fireEvent.click(within(region).getByRole("button", { name: "더 보기" }));
    const alert = await within(region).findByRole("alert");
    expect(alert.textContent).toContain("대기 목록을 불러오지 못했습니다");
    expect(within(region).getAllByRole("listitem")).toHaveLength(50);
    expect(within(region).getByText("Paged task 1")).toBeTruthy();
    expect(within(region).getByText("대기 목록 (50 / 55)")).toBeTruthy();
    const more = within(region).getByRole("button", { name: "더 보기" }) as HTMLButtonElement;
    expect(more.disabled).toBe(false);
  });

  it("renders backlog bundle metadata and reloads the first page on refresh", async () => {
    const fetcher = stubApi();
    render(<WorkStatusPage />);
    const region = await screen.findByRole("region", { name: "대기 목록" });
    expect(await within(region).findByText("Backlog item 1")).toBeTruthy();
    const bundleTag = within(region).getByRole("link", { name: "번들 #4200" });
    expect(bundleTag.getAttribute("href")).toBe("/ui/tasks/4200");
    expect(bundleTag.getAttribute("title")).toBe("[bundle hk-core] Infrastructure epic");

    const before = requestedUrls(fetcher).filter((url) => url === "/ui/api/work-status/backlog?offset=0").length;
    fireEvent.click(within(region).getByRole("button", { name: "새로고침" }));
    await waitFor(() =>
      expect(
        requestedUrls(fetcher).filter((url) => url === "/ui/api/work-status/backlog?offset=0").length,
      ).toBe(before + 1),
    );
    expect(within(region).getByText("대기 목록 (3 / 3)")).toBeTruthy();
  });

  it("shows a backlog failure alert in that section while the rest renders", async () => {
    stubApi({ backlogFailure: true });
    render(<WorkStatusPage />);
    const summary = await screen.findByRole("region", { name: "요약 지표" });
    expect(within(summary).getByText("전체 열린 작업")).toBeTruthy();
    const backlog = screen.getByRole("region", { name: "대기 목록" });
    const alert = await within(backlog).findByRole("alert");
    expect(alert.textContent).toContain("대기 목록을 불러오지 못했습니다");
    expect(screen.queryByText(/작업 현황 데이터를 불러오지 못했습니다/)).toBeNull();
    expect(screen.getByRole("region", { name: "진행 중인 작업 목록" })).toBeTruthy();
  });

  it("leads with the live sections and puts 전체 열린 작업 second on a narrow viewport", async () => {
    stubViewportNarrow(true);
    const { container } = render(<WorkStatusPage />);
    const root = container.querySelector(".ws-root")!;
    await within(root as HTMLElement).findByRole("region", { name: "대기 목록" });
    expect(sectionOrder(root)).toEqual(NARROW_ORDER);

    const table = root.querySelector(".ws-table")!;
    const heads = Array.from(table.querySelectorAll("thead th")).map((c) => c.textContent);
    expect(heads).toEqual([
      "프로젝트",
      "전체 열린 작업",
      "대기",
      "진행 중",
      "검토 중",
      "배포 대기",
      "기록 없음",
      "배포 이전",
      "번들",
    ]);
    const hkRow = Array.from(table.querySelectorAll("tbody tr")).find((r) =>
      r.textContent?.includes("handoffkeep"),
    )!;
    expect(Array.from(hkRow.querySelectorAll("td")).map((c) => c.textContent)).toEqual([
      "handoffkeep",
      "3",
      "1",
      "1",
      "0",
      "1",
      "0",
      "0",
      "1",
    ]);
    const footRow = table.querySelector("tfoot tr")!;
    expect(Array.from(footRow.querySelectorAll("td")).map((c) => c.textContent)).toEqual([
      "합계",
      "6",
      "3",
      "1",
      "1",
      "1",
      "0",
      "0",
      "1",
    ]);
  });

  it("keeps today's section order and column layout on a wide viewport", async () => {
    stubViewportNarrow(false);
    const { container } = render(<WorkStatusPage />);
    const root = container.querySelector(".ws-root")!;
    await within(root as HTMLElement).findByRole("region", { name: "대기 목록" });
    expect(sectionOrder(root)).toEqual(WIDE_ORDER);
    const heads = Array.from(root.querySelectorAll(".ws-table thead th")).map((c) => c.textContent);
    expect(heads[7]).toBe("전체 열린 작업");
    expect(heads).toHaveLength(9);
  });

  it("keeps today's order and columns when matchMedia is missing", async () => {
    const { container } = render(<WorkStatusPage />);
    const root = container.querySelector(".ws-root")!;
    await within(root as HTMLElement).findByRole("region", { name: "대기 목록" });
    expect(sectionOrder(root)).toEqual(WIDE_ORDER);
    const heads = Array.from(root.querySelectorAll(".ws-table thead th")).map((c) => c.textContent);
    expect(heads[7]).toBe("전체 열린 작업");
  });

  it("switches the section order on a viewport change without refetching or losing the filter", async () => {
    const viewport = stubViewportNarrow(true);
    const fetcher = stubApi();
    const { container } = render(<WorkStatusPage />);
    const root = container.querySelector(".ws-root")!;
    const backlog = await within(root as HTMLElement).findByRole("region", { name: "대기 목록" });
    await within(backlog).findByText("Backlog item 1");
    const select = screen.getByLabelText("프로젝트 필터:") as HTMLSelectElement;
    const panewireValue = Array.from(select.options).find((o) => o.textContent === "panewire (1)")!.value;
    fireEvent.change(select, { target: { value: panewireValue } });
    expect(await within(backlog).findByText("Panewire backlog item")).toBeTruthy();
    const callsBefore = fetcher.mock.calls.length;
    expect(sectionOrder(root)).toEqual(NARROW_ORDER);

    act(() => viewport.setNarrow(false));
    await waitFor(() => expect(sectionOrder(root)).toEqual(WIDE_ORDER));
    expect(select.value).toBe(panewireValue);
    expect(within(backlog).getByText("Panewire backlog item")).toBeTruthy();
    expect(within(backlog).queryByText("Backlog item 1")).toBeNull();
    expect(fetcher.mock.calls.length).toBe(callsBefore);
  });

  it("marks only priority 1 backlog rows urgent", async () => {
    render(<WorkStatusPage />);
    const backlog = await screen.findByRole("region", { name: "대기 목록" });
    const urgentRow = (await within(backlog).findByText("Backlog item 1")).closest(".ws-item")!;
    expect(urgentRow.querySelector(".hk-chip--priority-urgent")).toBeTruthy();
    const plainRow = within(backlog).getByText("Panewire backlog item").closest(".ws-item")!;
    expect(plainRow.querySelector(".hk-chip--priority")).toBeTruthy();
    expect(plainRow.querySelector(".hk-chip--priority-urgent")).toBeNull();
    const lowRow = within(backlog).getByText("Unassigned backlog item").closest(".ws-item")!;
    expect(lowRow.querySelector(".hk-chip--priority-urgent")).toBeNull();
  });
});
