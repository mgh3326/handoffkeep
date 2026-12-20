import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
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
      const offset = Number(url.searchParams.get("offset") ?? "0");
      const limit = Number(url.searchParams.get("limit") ?? "50");
      const filtered = backlogTasks.filter((task) =>
        project === "" ? true : project === "_none" ? !task.project : task.project === project,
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

function requestedUrls(fetcher: FetchMock): string[] {
  return fetcher.mock.calls.map((call) => String(call[0]));
}

function serve(body: unknown, status = 200) {
  vi.stubGlobal(
    "fetch",
    vi.fn(async () => new Response(JSON.stringify(body), { status })),
  );
}

describe("WorkStatusPage", () => {
  beforeEach(() => {
    stubApi();
  });

  afterEach(() => {
    vi.unstubAllGlobals();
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

  it("lists project options with backlog counts and maps the empty project to _none", async () => {
    const fetcher = stubApi();
    render(<WorkStatusPage />);
    const region = await screen.findByRole("region", { name: "대기 목록" });
    await within(region).findByText("Backlog item 1");
    const select = screen.getByLabelText("프로젝트 필터:") as HTMLSelectElement;
    expect(Array.from(select.options).map((o) => [o.value, o.textContent])).toEqual([
      ["", "전체 (3)"],
      ["_none", "(미지정) (1)"],
      ["handoffkeep", "handoffkeep (1)"],
      ["panewire", "panewire (1)"],
    ]);

    fireEvent.change(select, { target: { value: "panewire" } });
    await waitFor(() =>
      expect(requestedUrls(fetcher)).toContain("/ui/api/work-status/backlog?project=panewire&offset=0"),
    );
    await waitFor(() => expect(screen.queryByText("Backlog item 1")).toBeNull());
    expect(await screen.findByText("Panewire backlog item")).toBeTruthy();
    expect(screen.queryByText("Unassigned backlog item")).toBeNull();

    fireEvent.change(select, { target: { value: "_none" } });
    await waitFor(() =>
      expect(requestedUrls(fetcher)).toContain("/ui/api/work-status/backlog?project=_none&offset=0"),
    );
    expect(await screen.findByText("Unassigned backlog item")).toBeTruthy();
    await waitFor(() => expect(screen.queryByText("Panewire backlog item")).toBeNull());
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
});
