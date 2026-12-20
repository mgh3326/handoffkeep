import { act, fireEvent, render, screen, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { Shell } from "../app/Shell";
import { TaskActions } from "../shared/actions/TaskActions";
import { WorkPage } from "../work/WorkPage";
import { GlobalSearch } from "./GlobalSearch";

const attentionBody = {
  generated_at: "2026-12-21T00:00:00Z",
  decisions: { count: 0, overdue: 0, items: [] },
  tasks: { count: 0, awaiting_decision: 0, stalled: 0, items: [] },
  deploys: { count: 0, events_capped: false, items: [] },
};

function searchBody(
  results: Record<string, unknown>[],
  flags: { truncated?: boolean; partial?: boolean } = {},
) {
  return JSON.stringify({
    results,
    truncated: flags.truncated ?? false,
    partial: flags.partial ?? false,
  });
}

function taskResult(key: string, title: string) {
  return { scope: "tasks", key, title, snippet: `${title} body` };
}

function docResult(key: string, title = key) {
  return { scope: "docs", key, title, snippet: `${title} body` };
}

function searchResponse(results: Record<string, unknown>[], flags: { truncated?: boolean; partial?: boolean } = {}) {
  return new Response(searchBody(results, flags), { status: 200 });
}

async function flush() {
  await act(async () => {
    for (let i = 0; i < 8; i++) await Promise.resolve();
  });
}

async function typeAndSearch(input: HTMLElement, value: string) {
  fireEvent.change(input, { target: { value } });
  await act(async () => {
    await vi.advanceTimersByTimeAsync(250);
  });
  await flush();
}

function openSearch() {
  fireEvent.keyDown(document.body, { key: "k", metaKey: true });
  return screen.getByLabelText("검색");
}

beforeEach(() => {
  vi.useFakeTimers();
});

afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
  window.history.replaceState(null, "", "/ui");
});

describe("Shell global search shortcut", () => {
  it("opens on Cmd+K and Ctrl+K from a typing field, and Escape restores focus", () => {
    vi.useRealTimers();
    vi.stubGlobal("fetch", vi.fn(async () => new Response(JSON.stringify(attentionBody))));
    render(
      <Shell current="home">
        <input aria-label="page field" />
        <p>page body</p>
      </Shell>,
    );
    const field = screen.getByLabelText("page field");
    field.focus();
    fireEvent.keyDown(field, { key: "k", metaKey: true });
    let dialog = screen.getByRole("dialog", { name: "전역 검색" });
    expect(dialog.getAttribute("aria-modal")).toBe("true");
    expect(document.activeElement).toBe(within(dialog).getByRole("combobox", { name: "검색" }));
    fireEvent.keyDown(document.activeElement!, { key: "Escape" });
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(document.activeElement).toBe(field);

    fireEvent.keyDown(field, { key: "k", ctrlKey: true });
    dialog = screen.getByRole("dialog", { name: "전역 검색" });
    expect(document.activeElement).toBe(within(dialog).getByRole("combobox", { name: "검색" }));
    fireEvent.keyDown(document.activeElement!, { key: "Escape" });
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(document.activeElement).toBe(field);
  });

  it("keeps both shortcuts reachable under Shell/WorkPage: Cmd+K global search, Cmd+Shift+K command palette", async () => {
    vi.useRealTimers();
    vi.stubGlobal("matchMedia", () => ({ matches: false, addEventListener() {}, removeEventListener() {} }));
    const task = {
      id: 101,
      title: "Task one",
      lane: "x",
      kind: "implement",
      state: "developing",
      priority: 2,
      created_by: "test",
      created_at: "2026-01-01T00:00:00Z",
      updated_at: "2026-01-01T00:00:00Z",
      refs: {},
      project: "a",
    };
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => {
      const path = new URL(String(input), "http://console.test").pathname;
      if (path === "/ui/api/attention") return new Response(JSON.stringify(attentionBody));
      if (path === "/ui/api/board/projects") return new Response(JSON.stringify({ projects: ["a"], owners: [{ name: "a", design_lane: "a-design", effective_owner: "a-design" }] }));
      if (path === "/ui/api/board/tasks") return new Response(JSON.stringify({ tasks: [task], states: ["developing"], generated_at: "now", truncated: false }));
      if (path === "/ui/api/inbox/state") return new Response(JSON.stringify({ items: [] }));
      if (path === "/ui/api/search") return new Response(JSON.stringify({ results: [], truncated: false, partial: false }));
      return new Response("", { status: 404 });
    }));
    window.history.replaceState(null, "", "/ui/work?project=a&view=active");
    render(
      <Shell current="work">
        <WorkPage />
      </Shell>,
    );
    expect(await screen.findByText("Task one")).toBeTruthy();

    fireEvent.keyDown(document.body, { key: "k", metaKey: true });
    expect(screen.getByRole("dialog", { name: "전역 검색" })).toBeTruthy();
    expect(screen.queryByRole("dialog", { name: "명령 팔레트" })).toBeNull();
    fireEvent.keyDown(document.activeElement!, { key: "Escape" });
    expect(screen.queryByRole("dialog", { name: "전역 검색" })).toBeNull();

    fireEvent.keyDown(document.body, { key: "k", metaKey: true, shiftKey: true });
    expect(screen.getByRole("dialog", { name: "명령 팔레트" })).toBeTruthy();
    expect(screen.queryByRole("dialog", { name: "전역 검색" })).toBeNull();
  });

  it("keeps a focused task-row palette reachable with Ctrl+Shift+K under Shell", () => {
    vi.useRealTimers();
    vi.stubGlobal("fetch", vi.fn(async () => new Response(JSON.stringify(attentionBody))));
    render(
      <Shell current={null}>
        <div data-action-task="7">
          <button type="button">row action</button>
          <TaskActions target={{ id: 7, state: "developing", priority: 2 }} onPriority={() => {}} />
        </div>
      </Shell>,
    );
    const row = screen.getByRole("button", { name: "row action" });
    row.focus();
    fireEvent.keyDown(row, { key: "k", ctrlKey: true });
    const searchInput = screen.getByRole("combobox", { name: "검색" });
    expect(screen.getByRole("dialog", { name: "전역 검색" })).toBeTruthy();
    fireEvent.keyDown(searchInput, { key: "k", ctrlKey: true, shiftKey: true });
    expect(screen.queryByRole("dialog", { name: "명령 팔레트" })).toBeNull();
    expect(document.activeElement).toBe(searchInput);
    fireEvent.keyDown(searchInput, { key: "Escape" });
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(document.activeElement).toBe(row);

    row.focus();
    fireEvent.keyDown(row, { key: "k", ctrlKey: true, shiftKey: true });
    expect(screen.getByRole("dialog", { name: "명령 팔레트" }).textContent).toContain("우선순위 변경");
    expect(screen.queryByRole("dialog", { name: "전역 검색" })).toBeNull();
  });
});

describe("GlobalSearch dialog", () => {
  it("waits 250 ms and at least two characters before searching", async () => {
    const fetchMock = vi.fn(async (_input: RequestInfo | URL) => searchResponse([]));
    vi.stubGlobal("fetch", fetchMock);
    render(<GlobalSearch navigate={() => {}} />);
    const input = openSearch();

    fireEvent.change(input, { target: { value: "a" } });
    await act(async () => { await vi.advanceTimersByTimeAsync(250); });
    expect(fetchMock).not.toHaveBeenCalled();

    fireEvent.change(input, { target: { value: "ab" } });
    await act(async () => { await vi.advanceTimersByTimeAsync(249); });
    expect(fetchMock).not.toHaveBeenCalled();
    await act(async () => { await vi.advanceTimersByTimeAsync(1); });
    expect(fetchMock).toHaveBeenCalledTimes(1);
    const request = new URL(String(fetchMock.mock.calls[0][0]), "http://console.test");
    expect(request.pathname).toBe("/ui/api/search");
    expect(request.searchParams.get("q")).toBe("ab");
    expect(request.searchParams.get("scope")).toBe("all");
    expect(request.searchParams.get("limit")).toBe("20");
  });

  it("groups results 작업 / 문서 and exposes the highlighted row through aria-activedescendant", async () => {
    vi.stubGlobal("fetch", vi.fn(async () => searchResponse([taskResult("42", "Queue task"), docResult("notes/guide", "notes/guide")])));
    render(<GlobalSearch navigate={() => {}} />);
    const input = openSearch();
    await typeAndSearch(input, "queue");

    const dialog = screen.getByRole("dialog", { name: "전역 검색" });
    expect(within(dialog).getByRole("heading", { name: "작업" })).toBeTruthy();
    expect(within(dialog).getByRole("heading", { name: "문서" })).toBeTruthy();
    const options = within(dialog).getAllByRole("option");
    expect(options).toHaveLength(2);
    expect(options[0].textContent).toContain("#42 Queue task");
    expect(options[0].getAttribute("aria-selected")).toBe("true");
    expect(input.getAttribute("aria-activedescendant")).toBe(options[0].id);
  });

  it("moves with ArrowDown/ArrowUp and opens a task on Enter", async () => {
    const navigate = vi.fn();
    vi.stubGlobal("fetch", vi.fn(async () => searchResponse([taskResult("42", "Queue task")])));
    render(<GlobalSearch navigate={navigate} />);
    const input = openSearch();
    await typeAndSearch(input, "queue");
    fireEvent.keyDown(input, { key: "Enter" });
    expect(navigate).toHaveBeenCalledWith("/ui/tasks/42");
    expect(screen.queryByRole("dialog")).toBeNull();
  });

  it("opens a document result with each key segment encoded", async () => {
    const navigate = vi.fn();
    vi.stubGlobal("fetch", vi.fn(async () => searchResponse([taskResult("42", "Queue task"), docResult("notes/draft#1", "notes/draft#1")])));
    render(<GlobalSearch navigate={navigate} />);
    const input = openSearch();
    await typeAndSearch(input, "queue");

    const dialog = screen.getByRole("dialog", { name: "전역 검색" });
    const options = within(dialog).getAllByRole("option");
    fireEvent.keyDown(input, { key: "ArrowDown" });
    expect(input.getAttribute("aria-activedescendant")).toBe(options[1].id);
    expect(options[1].getAttribute("aria-selected")).toBe("true");
    fireEvent.keyDown(input, { key: "ArrowUp" });
    expect(input.getAttribute("aria-activedescendant")).toBe(options[0].id);
    fireEvent.keyDown(input, { key: "ArrowDown" });
    fireEvent.keyDown(input, { key: "Enter" });
    expect(navigate).toHaveBeenCalledWith("/ui/doc/notes/draft%231");
  });

  it("ignores a stale response for an older query", async () => {
    const pending: ((response: Response) => void)[] = [];
    const fetchMock = vi.fn(() => new Promise<Response>(resolve => { pending.push(resolve); }));
    vi.stubGlobal("fetch", fetchMock);
    render(<GlobalSearch navigate={() => {}} />);
    const input = openSearch();

    fireEvent.change(input, { target: { value: "first" } });
    await act(async () => { await vi.advanceTimersByTimeAsync(250); });
    await flush();
    expect(pending).toHaveLength(1);

    fireEvent.change(input, { target: { value: "second" } });
    await act(async () => { await vi.advanceTimersByTimeAsync(250); });
    await flush();
    expect(pending).toHaveLength(2);

    pending[1](searchResponse([taskResult("7", "second result")]));
    await flush();
    expect(screen.getAllByText(/second result/).length).toBeGreaterThan(0);

    pending[0](searchResponse([taskResult("6", "first result")]));
    await flush();
    expect(screen.queryAllByText(/first result/)).toHaveLength(0);
    expect(screen.getAllByText(/second result/).length).toBeGreaterThan(0);
  });

  it("shows an alert on a failed request and on a malformed payload", async () => {
    let respond: () => Response = () => new Response(JSON.stringify({ error: "internal_error" }), { status: 500 });
    vi.stubGlobal("fetch", vi.fn(async () => respond()));
    render(<GlobalSearch navigate={() => {}} />);
    let input = openSearch();
    await typeAndSearch(input, "query");
    expect(screen.getByRole("alert").textContent).toContain("검색하지 못했습니다");

    fireEvent.keyDown(document.activeElement!, { key: "Escape" });
    respond = () => new Response(JSON.stringify({ results: "not-an-array", truncated: false, partial: false }), { status: 200 });
    input = openSearch();
    await typeAndSearch(input, "query");
    expect(screen.getByRole("alert").textContent).toContain("검색하지 못했습니다");
  });

  it("reports truncated and partial pages", async () => {
    vi.stubGlobal("fetch", vi.fn(async () => searchResponse([taskResult("42", "Queue task")], { truncated: true, partial: true })));
    render(<GlobalSearch navigate={() => {}} />);
    const input = openSearch();
    await typeAndSearch(input, "queue");
    expect(screen.getByText("결과가 더 있습니다")).toBeTruthy();
    expect(screen.getByText(/시간 초과/)).toBeTruthy();
  });

  it("keeps the dialog open when Escape ends IME composition", () => {
    vi.stubGlobal("fetch", vi.fn(async () => searchResponse([])));
    render(<GlobalSearch navigate={() => {}} />);
    openSearch();
    act(() => {
      document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", isComposing: true, bubbles: true }));
    });
    expect(screen.getByRole("dialog", { name: "전역 검색" })).toBeTruthy();
  });

  it("scrolls the highlighted result into view when keyboard moves it", async () => {
    const scrollIntoView = vi.fn();
    const original = HTMLElement.prototype.scrollIntoView;
    Object.defineProperty(HTMLElement.prototype, "scrollIntoView", { configurable: true, writable: true, value: scrollIntoView });
    try {
      vi.stubGlobal("fetch", vi.fn(async () => searchResponse([taskResult("42", "Queue task"), docResult("notes/guide", "notes/guide")])));
      render(<GlobalSearch navigate={() => {}} />);
      const input = openSearch();
      await typeAndSearch(input, "queue");
      scrollIntoView.mockClear();
      fireEvent.keyDown(input, { key: "ArrowDown" });
      expect(scrollIntoView).toHaveBeenCalledWith({ block: "nearest" });
    } finally {
      if (original === undefined) Reflect.deleteProperty(HTMLElement.prototype, "scrollIntoView");
      else HTMLElement.prototype.scrollIntoView = original;
    }
  });
});
