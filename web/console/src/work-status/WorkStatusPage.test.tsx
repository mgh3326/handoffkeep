import { fireEvent, render, screen, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { WorkStatusPage } from "./WorkStatusPage";
import type { WorkStatusResponse } from "./types";

const mockWorkStatus: WorkStatusResponse = {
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
    {
      project: "handoffkeep",
      counts: {
        total_open: 4,
        backlog: 2,
        in_work: 1,
        in_review: 0,
        waiting_deploy: 1,
        merged_no_deploy_project: 0,
        merged_before_deploy: 0,
        bundle_parents: 1,
      },
    },
    {
      project: "panewire",
      counts: {
        total_open: 2,
        backlog: 1,
        in_work: 0,
        in_review: 1,
        waiting_deploy: 0,
        merged_no_deploy_project: 0,
        merged_before_deploy: 0,
        bundle_parents: 0,
      },
    },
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
  backlog: [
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
      id: 4271,
      title: "Backlog item 2",
      project: "handoffkeep",
      state: "queued",
      priority: 3,
      created_at: "2026-11-12T02:00:00Z",
      bundle_id: null,
      bundle_title: null,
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
  ],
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

function serve(body: unknown, status = 200) {
  vi.stubGlobal(
    "fetch",
    vi.fn(async () => new Response(JSON.stringify(body), { status })),
  );
}

describe("WorkStatusPage", () => {
  beforeEach(() => {
    vi.stubGlobal("fetch", vi.fn(async () => new Response(JSON.stringify(mockWorkStatus))));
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
    serve({ ...mockWorkStatus, queued: [] });
    render(<WorkStatusPage />);
    const region = await screen.findByRole("region", { name: "실행 요청 대기열" });
    expect(within(region).getByText("대기 중인 실행 요청이 없습니다.")).toBeTruthy();
  });

  it("shows KST times with the UTC instant in each title", async () => {
    serve({
      ...mockWorkStatus,
      generated_at: "2026-11-12T20:00:00Z",
      backlog: [{ ...mockWorkStatus.backlog[0], created_at: "2026-11-12T20:00:00Z" }, ...mockWorkStatus.backlog.slice(1)],
    });
    render(<WorkStatusPage />);
    const time = await screen.findByText("2026-11-13 05:00 KST");
    expect(time.tagName).toBe("TIME");
    expect(time.getAttribute("title")).toBe("2026-11-12 20:00 UTC");
    const backlog = screen.getByRole("region", { name: "대기 목록" });
    const day = within(backlog).getByText("2026-11-13");
    expect(day.tagName).toBe("TIME");
    expect(day.getAttribute("title")).toBe("2026-11-12 20:00 UTC");
    const inWork = screen.getByRole("region", { name: "진행 중인 작업 목록" });
    expect(within(inWork).getByText("1시간").getAttribute("title")).toBe("2026-11-12 09:00 UTC");
  });

  it("renders backlog list and filters by project", async () => {
    render(<WorkStatusPage />);
    expect(await screen.findByRole("region", { name: "대기 목록" })).toBeTruthy();
    expect(screen.getByText("Backlog item 1")).toBeTruthy();
    expect(screen.getByText("Panewire backlog item")).toBeTruthy();

    const bundleTag = screen.getByRole("link", { name: "번들 #4200" });
    expect(bundleTag.getAttribute("href")).toBe("/ui/tasks/4200");
    expect(bundleTag.getAttribute("title")).toBe("[bundle hk-core] Infrastructure epic");

    const select = screen.getByLabelText("프로젝트 필터:");
    fireEvent.change(select, { target: { value: "panewire" } });

    expect(screen.queryByText("Backlog item 1")).toBeNull();
    expect(screen.getByText("Panewire backlog item")).toBeTruthy();
  });
});
