import { afterEach, describe, expect, it, vi } from "vitest";
import { render, screen } from "@testing-library/react";
import { App } from "./App";
import { matchRoute, navKey } from "./routes";

// The doc viewer is a lazy chunk; these tests only need to know it is chosen.
vi.mock("./DocView", () => ({ default: ({ docKey }: { docKey: string }) => <p>doc view for {docKey}</p> }));

function visit(path: string) {
  vi.stubGlobal("matchMedia", () => ({ matches: false, addEventListener: () => {}, removeEventListener: () => {} }));
  window.history.pushState(null, "", path);
  return render(<App />);
}

/** The navigation label the shell marks as the current page. */
function currentNavLabel(): string | undefined {
  const link = Array.from(document.querySelectorAll<HTMLAnchorElement>(".hk-shell-nav a")).find(
    (a) => a.getAttribute("aria-current") === "page",
  );
  return link?.textContent?.trim();
}

const emptyAttention = {
  generated_at: "2026-11-05T05:00:00Z",
  decisions: { count: 0, overdue: 0, items: [] },
  tasks: { count: 0, awaiting_decision: 0, stalled: 0, items: [] },
  deploys: { count: 0, events_capped: false, items: [] },
};

afterEach(() => {
  vi.unstubAllGlobals();
  window.history.pushState(null, "", "/");
});

describe("shell router", () => {
  it.each(["/ui", "/ui/home"])("%s renders Home", async (path) => {
    vi.stubGlobal("fetch", vi.fn(async () => new Response(JSON.stringify(emptyAttention))));
    visit(path);
    expect(screen.getByRole("heading", { name: "나를 기다리는 일" })).toBeTruthy();
    expect(await screen.findByText("대기 중인 일 없음")).toBeTruthy();
  });

  it("/ui/work renders Work and keeps the URL", () => {
    visit("/ui/work");
    expect(screen.getByRole("heading", { name: "작업" })).toBeTruthy();
    expect(window.location.pathname).toBe("/ui/work");
  });

  it("/ui/work-status renders WorkStatusPage and keeps the URL", () => {
    visit("/ui/work-status");
    expect(screen.getByRole("heading", { name: "작업 현황" })).toBeTruthy();
    expect(window.location.pathname).toBe("/ui/work-status");
  });

  it("/ui/waits renders WaitsPage and keeps the URL", () => {
    vi.stubGlobal("fetch", vi.fn(() => new Promise(() => {})));
    visit("/ui/waits");
    expect(screen.getByRole("heading", { name: "운영자와 대기 상태" })).toBeTruthy();
    expect(window.location.pathname).toBe("/ui/waits");
  });

  it("/ui/milestones renders MilestonesPage and keeps the URL", () => {
    vi.stubGlobal("fetch", vi.fn(() => new Promise(() => {})));
    visit("/ui/milestones");
    expect(screen.getByRole("heading", { name: "마일스톤" })).toBeTruthy();
    expect(window.location.pathname).toBe("/ui/milestones");
    expect(currentNavLabel()).toBe("마일스톤");
  });

  it("/ui/milestones/12 renders MilestonePage under 마일스톤 and keeps the URL", () => {
    vi.stubGlobal("fetch", vi.fn(() => new Promise(() => {})));
    visit("/ui/milestones/12");
    expect(screen.getByRole("status").textContent).toBe("마일스톤 불러오는 중…");
    expect(window.location.pathname).toBe("/ui/milestones/12");
    expect(currentNavLabel()).toBe("마일스톤");
  });

  it.each([
    ["/ui/check-runs?project=demo", "프로젝트 demo"],
    ["/ui/check-runs/demo/12", "12차 점검"],
  ])("%s renders its check run page under 점검 실행 and keeps the URL", async (path, heading) => {
    const list = { as_of: "2026-12-30T03:00:00Z", projects: ["demo"], project: "demo", runs: [] };
    const detail = { as_of: "2026-12-30T03:00:00Z", run: { project: "demo", number: 12, started_at: "2026-12-30T03:00:00Z", where: "made-up-host", head: "abc123", drives: [], findings: [], figures: [] } };
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input);
      if (url === "/ui/api/attention") return new Response(JSON.stringify(emptyAttention));
      return new Response(JSON.stringify(url.includes("/12") ? detail : list));
    }));
    visit(path);
    expect(await screen.findByRole("heading", { name: heading })).toBeTruthy();
    expect(window.location.pathname + window.location.search).toBe(path);
    expect(currentNavLabel()).toBe("점검 실행");
  });

  it.each(["/ui/milestones/0", "/ui/milestones/x"])("%s is the moved page", (path) => {
    visit(path);
    expect(screen.getByText(/This page has moved/)).toBeTruthy();
  });

  it("/ui/queue renders Work and replaces the URL with /ui/work", () => {
    const length = window.history.length;
    visit("/ui/queue?view=all");
    expect(screen.getByRole("heading", { name: "작업" })).toBeTruthy();
    expect(window.location.pathname).toBe("/ui/work");
    expect(window.location.search).toBe("");
    expect(window.history.length).toBe(length + 1); // pushState in visit(), none from the replace
  });

  it("/ui/doc/{key} renders the document viewer with the decoded key", async () => {
    visit("/ui/doc/decision/2026-11-05/hk-console-rebuild");
    expect(await screen.findByText("doc view for decision/2026-11-05/hk-console-rebuild")).toBeTruthy();
  });

  it("/ui/tasks/{id} loads the task record", async () => {
    vi.stubGlobal("fetch", vi.fn(async () => new Response("", { status: 404 })));
    visit("/ui/tasks/42");
    expect(await screen.findByText("#42 없음")).toBeTruthy();
  });

  it.each(["/ui/fleet", "/ui/grades", "/ui/docs", "/ui/nope", "/ui/doc/", "/ui/tasks/0", "/ui/tasks/x"])(
    "%s renders the moved state with a link to Home",
    (path) => {
      visit(path);
      expect(screen.getByText(/has moved/)).toBeTruthy();
      expect(screen.getByRole("link", { name: "Go to Home" }).getAttribute("href")).toBe("/ui");
    },
  );

  it("marks the current destination only for Home and Work", () => {
    visit("/ui/work");
    const current = screen.getAllByRole("link").filter((a) => a.getAttribute("aria-current") === "page");
    expect(current.map((a) => a.textContent)).toEqual(["작업"]);
  });
});

describe("matchRoute", () => {
  it("tolerates a trailing slash and rejects a malformed escape in a doc key", () => {
    expect(matchRoute("/ui/work/")).toEqual({ view: "work" });
    expect(matchRoute("/ui/work-status")).toEqual({ view: "work-status" });
    expect(matchRoute("/ui/work-status/")).toEqual({ view: "work-status" });
    expect(matchRoute("/ui/doc/%E0%A4%A")).toEqual({ view: "moved" });
  });

  it("matches check run list and detail routes, and rejects zero or non-numeric numbers", () => {
    expect(matchRoute("/ui/check-runs")).toEqual({ view: "check-runs" });
    expect(matchRoute("/ui/web-builds")).toEqual({ view: "web-builds" });
    expect(navKey(matchRoute("/ui/web-builds"))).toBe("web-builds");
    expect(matchRoute("/ui/check-runs/demo%20project/12")).toEqual({ view: "check-run", project: "demo project", number: 12 });
    expect(matchRoute("/ui/check-runs/demo/0")).toEqual({ view: "moved" });
    expect(matchRoute("/ui/check-runs/demo/x")).toEqual({ view: "moved" });
  });
});
