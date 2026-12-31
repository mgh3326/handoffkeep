import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { WebBuildsPage } from "./WebBuildsPage";
import { parseWebBuilds } from "./api";
import { expiryText } from "./labels";
import type { WebBuild, WebBuildState } from "./types";

// Every value here is made up; the addresses are example.com.
function build(over: Partial<WebBuild> = {}): WebBuild {
  return {
    id: 10,
    game: "made-up-game",
    name: "Made-up game",
    version: "1.2.0",
    kind: "trial",
    repo: "example/made-up-game",
    commit_sha: "abcdef1234567890abcdef1234567890abcdef12",
    commit_url: "https://github.com/example/made-up-game/commit/abcdef1234567890abcdef1234567890abcdef12",
    task_id: 12134,
    host: "vercel",
    has_address: true,
    created_at: "2026-12-30T01:00:00Z",
    expired: false,
    state: "done",
    state_changed_at: "2026-12-30T01:00:00Z",
    changes: "made-up change",
    created_by: "tester",
    updated_by: "tester",
    ...over,
  };
}

/** The version of each row in a list, in the order the list shows them. */
function versionsIn(list: HTMLElement): string[] {
  return within(list).getAllByRole("listitem").map((item) => item.querySelector(".wb-version")?.textContent ?? "");
}

function listing(builds: WebBuild[]) {
  return new Response(JSON.stringify({ as_of: "2026-12-31T00:00:00Z", builds, next_after: null }));
}

async function settle() {
  await act(async () => {
    for (let i = 0; i < 20; i += 1) await Promise.resolve();
  });
}

function stubFetch(answer: (url: string) => Response | Promise<Response>) {
  const fetchMock = vi.fn(async (url: RequestInfo | URL) => answer(String(url)));
  vi.stubGlobal("fetch", fetchMock);
  return fetchMock;
}

beforeEach(() => {
  vi.spyOn(document, "hidden", "get").mockReturnValue(false);
});
afterEach(() => {
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

async function renderWith(builds: WebBuild[]) {
  stubFetch(() => listing(builds));
  render(<WebBuildsPage />);
  return screen.findByRole("list");
}

describe("web build page: cards", () => {
  it("writes each state as a word", async () => {
    const states: [WebBuildState, string][] = [
      ["first", "첫 판"],
      ["agent_review", "에이전트 검토 중"],
      ["fixing", "고치는 중"],
      ["your_turn", "볼 차례"],
      ["done", "끝남"],
      ["down", "내림"],
    ];
    const list = await renderWith(states.map(([state], i) => build({ id: 100 - i, name: `Game ${i}`, state, has_address: state !== "down" })));
    for (const [, label] of states) {
      expect(within(list).getAllByText(label).length).toBeGreaterThan(0);
    }
    const yourTurn = within(list).getByText("볼 차례").closest("li");
    expect((yourTurn)?.classList.contains("wb-card--your-turn")).toBe(true);
  });

  it("shows the kind, the version, the uploaded date in KST and the one line of change", async () => {
    const list = await renderWith([build({ kind: "release_candidate", version: "2.0.0-rc1", changes: "고친 점을 한 줄로" })]);
    expect(within(list).getByText("출시 후보")).toBeTruthy();
    expect(within(list).getByText("2.0.0-rc1")).toBeTruthy();
    expect(within(list).getByText("2026-12-30")).toBeTruthy();
    expect(within(list).getByText("고친 점을 한 줄로")).toBeTruthy();
  });

  it("links the hk task and the commit on GitHub", async () => {
    const list = await renderWith([build()]);
    expect((within(list).getByRole("link", { name: "작업 #12134" }))?.getAttribute("href")).toBe("/ui/tasks/12134");
    const commit = within(list).getByRole("link", { name: /example\/made-up-game · abcdef1/ });
    expect((commit)?.getAttribute("href")).toBe("https://github.com/example/made-up-game/commit/abcdef1234567890abcdef1234567890abcdef12");
    expect((commit)?.getAttribute("rel")).toBe("noopener noreferrer");
  });
});

describe("web build page: the open button", () => {
  it("is present for an open row with an expiry ahead", async () => {
    const list = await renderWith([build({ expires_at: "2027-01-07T00:00:00Z" })]);
    const open = within(list).getByRole("link", { name: /해 보기/ });
    expect((open)?.getAttribute("href")).toBe("/ui/web-builds/10/open");
    expect((open)?.getAttribute("target")).toBe("_blank");
    expect((open)?.getAttribute("rel")).toBe("noopener noreferrer");
    expect(within(list).getByText("기한 1월 7일까지")).toBeTruthy();
  });

  it("is present for a row with no expiry, and the card says nothing about expiry", async () => {
    const list = await renderWith([build()]);
    expect(within(list).getByRole("link", { name: /해 보기/ })).toBeTruthy();
    expect(within(list).queryByText(/기한/)).toBeNull();
  });

  it("is absent for an expired row, and the card says 기한 지남", async () => {
    const list = await renderWith([build({ expires_at: "2026-12-01T00:00:00Z", expired: true })]);
    expect(within(list).queryByRole("link", { name: /해 보기/ })).toBeNull();
    expect(within(list).getByText("기한 지남")).toBeTruthy();
  });

  it("is absent for a down row, and the card says 내림 exactly once, in its state badge", async () => {
    const list = await renderWith([build({ state: "down", has_address: false })]);
    expect(within(list).queryByRole("link", { name: /해 보기/ })).toBeNull();
    expect(within(list).getAllByText("내림")).toHaveLength(1);
    expect(within(list).queryByText("주소 없음")).toBeNull();
    expect(within(list).getByText("내림").classList.contains("wb-state")).toBe(true);
  });

  it("says 주소 없음 for a row that is not down and has no address, and has no 해 보기", async () => {
    const list = await renderWith([build({ state: "fixing", has_address: false })]);
    expect(within(list).getByText("주소 없음")).toBeTruthy();
    expect(within(list).queryByRole("link", { name: /해 보기/ })).toBeNull();
    expect(within(list).queryByText("내림")).toBeNull();
  });

  it("opens in a new tab with a screen-reader note", async () => {
    const list = await renderWith([build()]);
    expect(within(list).getByRole("link", { name: "해 보기 (새 탭)" })).toBeTruthy();
  });
});

describe("web build page: older versions", () => {
  it("has no button when the newest row has no previous_id", async () => {
    const list = await renderWith([build()]);
    expect(within(list).queryByRole("button", { name: "이전 버전 보기" })).toBeNull();
  });

  it("loads the game's older rows on tap, and only those", async () => {
    const fetchMock = stubFetch((url) => {
      if (url === "/ui/api/web-builds") return listing([build({ previous_id: 9 })]);
      return new Response(
        JSON.stringify({
          as_of: "2026-12-31T00:00:00Z",
          next_after: null,
          builds: [
            build({ id: 10, previous_id: 9 }),
            build({ id: 9, version: "1.1.0", state: "fixing", changes: "older change line", previous_id: undefined }),
          ],
        }),
      );
    });
    render(<WebBuildsPage />);
    const list = await screen.findByRole("list");
    expect(fetchMock).toHaveBeenCalledTimes(1);
    fireEvent.click(within(list).getByRole("button", { name: "이전 버전 보기" }));
    const older = await within(list).findByRole("list", { name: "Made-up game 이전 버전" });
    expect(within(older).getAllByRole("listitem")).toHaveLength(1);
    expect(within(older).getByText("older change line")).toBeTruthy();
    expect(within(older).getByText("고치는 중")).toBeTruthy();
    expect((within(older).getByRole("link", { name: /해 보기/ }))?.getAttribute("href")).toBe("/ui/web-builds/9/open");
    expect(fetchMock).toHaveBeenLastCalledWith("/ui/api/web-builds?game=made-up-game");
  });

  it("shows a failure with a retry when the older rows do not load", async () => {
    let calls = 0;
    stubFetch((url) => {
      if (url === "/ui/api/web-builds") return listing([build({ previous_id: 9 })]);
      calls += 1;
      if (calls === 1) return new Response("", { status: 503 });
      return new Response(JSON.stringify({ as_of: "2026-12-31T00:00:00Z", builds: [build()], next_after: null }));
    });
    render(<WebBuildsPage />);
    const list = await screen.findByRole("list");
    fireEvent.click(within(list).getByRole("button", { name: "이전 버전 보기" }));
    expect(await within(list).findByText(/이전 버전을 불러오지 못했습니다/)).toBeTruthy();
    fireEvent.click(within(list).getByRole("button", { name: "다시 시도" }));
    expect(await within(list).findByText("이전 버전이 없습니다.")).toBeTruthy();
  });
});

describe("web build page: older versions, pages and notes", () => {
  it("shows an older row's expiry and 주소 없음 as the card does, and no 해 보기 for it", async () => {
    stubFetch((url) => {
      if (url === "/ui/api/web-builds") return listing([build({ previous_id: 9 })]);
      return new Response(
        JSON.stringify({
          as_of: "2026-12-31T00:00:00Z",
          next_after: null,
          builds: [build({ id: 9, state: "fixing", has_address: false, expires_at: "2027-01-07T00:00:00Z", previous_id: undefined })],
        }),
      );
    });
    render(<WebBuildsPage />);
    const list = await screen.findByRole("list");
    fireEvent.click(within(list).getByRole("button", { name: "이전 버전 보기" }));
    const older = await within(list).findByRole("list", { name: "Made-up game 이전 버전" });
    expect(within(older).getByText("기한 1월 7일까지")).toBeTruthy();
    expect(within(older).getByText("주소 없음")).toBeTruthy();
    expect(within(older).queryByRole("link", { name: /해 보기/ })).toBeNull();
  });

  it("reads the second page on 더 보기: every row once, in order", async () => {
    const page = (builds: WebBuild[], next: number | null) =>
      new Response(JSON.stringify({ as_of: "2026-12-31T00:00:00Z", builds, next_after: next }));
    const fetchMock = stubFetch((url) => {
      if (url === "/ui/api/web-builds") return listing([build({ id: 10, previous_id: 9 })]);
      if (url.endsWith("&after=8")) return page([build({ id: 7, version: "0.7" }), build({ id: 6, version: "0.6" })], null);
      return page([build({ id: 10 }), build({ id: 9, version: "0.9" }), build({ id: 8, version: "0.8" })], 8);
    });
    render(<WebBuildsPage />);
    const list = await screen.findByRole("list");
    fireEvent.click(within(list).getByRole("button", { name: "이전 버전 보기" }));
    let older = await within(list).findByRole("list", { name: "Made-up game 이전 버전" });
    expect(versionsIn(older)).toEqual(["0.9", "0.8"]);
    fireEvent.click(within(list).getByRole("button", { name: "더 보기" }));
    older = await within(list).findByRole("list", { name: "Made-up game 이전 버전" });
    await waitFor(() => expect(versionsIn(older)).toEqual(["0.9", "0.8", "0.7", "0.6"]));
    expect(fetchMock).toHaveBeenLastCalledWith("/ui/api/web-builds?game=made-up-game&after=8");
    expect(within(list).queryByRole("button", { name: "더 보기" })).toBeNull();
  });

  it("keeps the rows already shown when a further page fails, and retries that page", async () => {
    let further = 0;
    const page = (builds: WebBuild[], next: number | null) =>
      new Response(JSON.stringify({ as_of: "2026-12-31T00:00:00Z", builds, next_after: next }));
    stubFetch((url) => {
      if (url === "/ui/api/web-builds") return listing([build({ id: 10, previous_id: 9 })]);
      if (url.endsWith("&after=8")) {
        further += 1;
        if (further === 1) return new Response("", { status: 503 });
        return page([build({ id: 7, version: "0.7" })], null);
      }
      return page([build({ id: 10 }), build({ id: 9, version: "0.9" }), build({ id: 8, version: "0.8" })], 8);
    });
    render(<WebBuildsPage />);
    const list = await screen.findByRole("list");
    fireEvent.click(within(list).getByRole("button", { name: "이전 버전 보기" }));
    await within(list).findByRole("list", { name: "Made-up game 이전 버전" });
    fireEvent.click(within(list).getByRole("button", { name: "더 보기" }));
    expect(await within(list).findByText(/이전 버전을 불러오지 못했습니다/)).toBeTruthy();
    const older = within(list).getByRole("list", { name: "Made-up game 이전 버전" });
    expect(versionsIn(older)).toEqual(["0.9", "0.8"]);
    fireEvent.click(within(list).getByRole("button", { name: "다시 시도" }));
    await waitFor(() => expect(versionsIn(within(list).getByRole("list", { name: "Made-up game 이전 버전" }))).toEqual(["0.9", "0.8", "0.7"]));
    expect(within(list).queryByText(/이전 버전을 불러오지 못했습니다/)).toBeNull();
    expect(further).toBe(2);
  });
});

describe("web build page: empty, failure and malformed", () => {
  it("says there is no web build when the list is empty", async () => {
    stubFetch(() => listing([]));
    render(<WebBuildsPage />);
    expect(await screen.findByText("올려 둔 웹 빌드가 없습니다.")).toBeTruthy();
  });

  it("shows the failure with a retry, never an empty list, and retries on tap", async () => {
    let calls = 0;
    stubFetch(() => {
      calls += 1;
      return calls === 1 ? new Response("", { status: 503 }) : listing([build({ name: "Back again" })]);
    });
    render(<WebBuildsPage />);
    expect((await screen.findByRole("alert")).textContent).toContain("목록을 불러오지 못했습니다");
    expect(screen.queryByText("올려 둔 웹 빌드가 없습니다.")).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "다시 시도" }));
    expect(await screen.findByText("Back again")).toBeTruthy();
  });

  it("shows a malformed payload as a failure, not as an empty list", async () => {
    stubFetch(() => new Response(JSON.stringify({ as_of: "2026-12-31T00:00:00Z", builds: [{ id: 1 }] })));
    render(<WebBuildsPage />);
    expect((await screen.findByRole("alert")).textContent).toContain("목록을 불러오지 못했습니다");
    expect(screen.queryByText("올려 둔 웹 빌드가 없습니다.")).toBeNull();
  });

  it("refuses a state the page does not know", () => {
    expect(() =>
      parseWebBuilds({ as_of: "2026-12-31T00:00:00Z", builds: [{ ...build(), state: "archived" }] }),
    ).toThrow(/web build state/);
  });
});

describe("web build page: long text and polling", () => {
  it("renders a 60-character name and a 200-character change line", async () => {
    const name = "가".repeat(30) + "a".repeat(30);
    const changes = "b".repeat(200);
    const list = await renderWith([build({ name, changes })]);
    expect((within(list).getByText(name))?.classList.contains("wb-name")).toBe(true);
    expect((within(list).getByText(changes))?.classList.contains("wb-changes")).toBe(true);
  });

  it("reads the list again on the poll interval", async () => {
    vi.spyOn(document, "hidden", "get").mockReturnValue(false);
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
    try {
      let calls = 0;
      vi.stubGlobal("fetch", vi.fn(async () => {
        calls += 1;
        const payload = { as_of: "2026-12-31T00:00:00Z", builds: [build({ name: calls === 1 ? "First read" : "Second read" })], next_after: null };
        return { ok: true, status: 200, json: async () => payload } as Response;
      }));
      render(<WebBuildsPage />);
      await settle();
      expect(screen.getByText("First read")).toBeTruthy();
      await act(async () => { vi.advanceTimersByTime(60_000); });
      await settle();
      expect(calls).toBe(2);
      expect(screen.getByText("Second read")).toBeTruthy();
    } finally {
      vi.useRealTimers();
    }
  });
});

describe("expiry text", () => {
  it("is null without an expiry and 기한 지남 once past", () => {
    expect(expiryText(build())).toBeNull();
    expect(expiryText(build({ expired: true, expires_at: "2026-12-01T00:00:00Z" }))).toBe("기한 지남");
  });
});
