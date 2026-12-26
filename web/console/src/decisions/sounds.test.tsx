import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { act, fireEvent, render, screen, within } from "@testing-library/react";
import { DecisionPage } from "./DecisionPage";
import { formatFile, formatSeconds } from "./format";

// hk 10825: an option's sound plays in place, apart from picking the option,
// and what the request points at is a list of links that is never folded.
const sha = (c: string) => c.repeat(64);
const sound = (c: string, caption: string) => ({
  sha256: sha(c), caption, mime: "audio/wav", original_name: `${caption}.wav`, size_bytes: 58_000,
});
const request = {
  id: "dr-7-1",
  revision: 1,
  state: "open",
  question: "Which door?",
  options: [
    { key: "A", label: "low door", recommended: true, attachments: [sound("a", "wood")] },
    { key: "B", label: "light door", attachments: [
      sound("b", "slide"),
      { sha256: sha("c"), caption: "frame", mime: "image/png", original_name: "f.png" },
    ] },
    { key: "C", label: "no sound" },
  ],
  allow_free: true,
  default_action: "자동 적용 없음",
  human_only: true,
  answer_policy: "operator_direct",
};
const detail = {
  generated_at: "2026-12-26T08:00:00Z",
  record: {
    id: 42, source: "task_request", source_ref: "dr-7-1", task_id: 7, lane: "example",
    question: "Which door?", due_at: null, overdue: false, status: "open",
    created_at: "2026-12-26T01:00:00Z", answered_at: null, superseded_by: "", answer: "",
  },
  task: { id: 7, title: "Pick a door", state: "developing", lane: "example" },
  request,
  history: [],
  attempts: [],
  answerable: true,
  disabled_reason: "",
};
let play: ReturnType<typeof vi.fn>;
let pause: ReturnType<typeof vi.fn>;
beforeEach(() => {
  localStorage.clear();
  history.replaceState(null, "", "/ui/decisions/42");
  const meta = document.createElement("meta");
  meta.name = "hk-csrf";
  meta.content = "fixture";
  document.head.append(meta);
  const setPaused = (el: HTMLMediaElement, value: boolean) =>
    Object.defineProperty(el, "paused", { value, configurable: true });
  play = vi.fn(function (this: HTMLMediaElement) { setPaused(this, false); return Promise.resolve(); });
  pause = vi.fn(function (this: HTMLMediaElement) { setPaused(this, true); fireEvent.pause(this); });
  vi.spyOn(HTMLMediaElement.prototype, "play").mockImplementation(play as never);
  vi.spyOn(HTMLMediaElement.prototype, "pause").mockImplementation(pause as never);
  vi.spyOn(HTMLMediaElement.prototype, "load").mockImplementation(() => {});
});
afterEach(() => {
  document.querySelector('meta[name="hk-csrf"]')?.remove();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});
async function start(over: object = {}, page: object = {}) {
  const body = { ...detail, ...page, request: { ...request, ...over } };
  vi.stubGlobal("fetch", vi.fn(async () => new Response(JSON.stringify(body))));
  render(<DecisionPage id="42" />);
  await screen.findByRole("heading", { name: "Which door?" });
}
const button = (name: RegExp) => screen.getByRole("button", { name });
const audio = (c: string) =>
  document.querySelector<HTMLAudioElement>(`audio[src="/ui/files/${sha(c)}?inline=1"]`)!;
const checked = () =>
  screen.getAllByRole("radio").map((x) => x.getAttribute("aria-checked"));

it("a sound plays in place, outside the radio, and nothing plays on open", async () => {
  await start();
  expect(document.querySelectorAll("audio")).toHaveLength(2);
  expect(document.querySelector("audio[autoplay]")).toBeNull();
  expect(play).not.toHaveBeenCalled();
  for (const radio of screen.getAllByRole("radio"))
    expect(radio.querySelector("audio, .decision-sound")).toBeNull();
  expect(button(/wood 재생/).textContent).toContain("WAV · 57 KB");
});

it("playing never picks an option and picking never plays", async () => {
  await start();
  fireEvent.click(button(/wood 재생/));
  fireEvent.click(button(/slide 재생/)); // on a picture card, whose whole area picks
  expect(play).toHaveBeenCalledTimes(2);
  expect(checked()).toEqual(["false", "false", "false"]);
  fireEvent.click(screen.getByRole("radio", { name: /low door/ }));
  fireEvent.click(screen.getByText("2. light door"));
  expect(checked()).toEqual(["false", "true", "false"]);
  expect(play).toHaveBeenCalledTimes(2);
});

it("a sound stops the others once it is heard, and one that fails does not", async () => {
  await start();
  fireEvent.click(button(/wood 재생/));
  fireEvent.playing(audio("a"));
  expect(button(/wood 멈추기/).textContent).toContain("재생 중");
  pause.mockClear();
  fireEvent.click(button(/slide 재생/));
  fireEvent.error(audio("b"));
  expect(pause).not.toHaveBeenCalled();
  expect(button(/wood 멈추기/)).toBeTruthy();
  const failed = button(/slide 다시 시도/);
  expect(failed.textContent).toContain("불러오지 못했습니다");
  expect(screen.getByRole("link", { name: "파일 열기" }).getAttribute("href")).toContain(sha("b"));
  failed.focus();
  fireEvent.click(failed);
  fireEvent.playing(audio("b"));
  expect(document.activeElement).toBe(button(/slide 멈추기/));
  expect(button(/wood 재생/)).toBeTruthy();
});

it("a sound asked for later is not dropped by an earlier one that starts late", async () => {
  await start();
  fireEvent.click(button(/wood 재생/));
  fireEvent.click(button(/slide 재생/));
  expect(audio("a").paused).toBe(true); // still loading, so it gives way at once
  expect(button(/wood 재생/)).toBeTruthy();
  fireEvent.playing(audio("a")); // queued before it was stopped
  expect(button(/wood 재생/)).toBeTruthy();
  fireEvent.playing(audio("b"));
  expect(audio("b").paused).toBe(false);
  expect(button(/slide 멈추기/).textContent).toContain("재생 중");
});

it("a sound that resumes after a stall does not drop the one being loaded", async () => {
  await start();
  fireEvent.click(button(/wood 재생/));
  fireEvent.playing(audio("a"));
  fireEvent.click(button(/slide 재생/));
  expect(audio("a").paused).toBe(false); // heard until the next one is
  fireEvent.playing(audio("a"));
  expect(audio("b").paused).toBe(false);
  expect(button(/slide 멈추기/).textContent).toContain("불러오는 중");
  fireEvent.playing(audio("b"));
  expect(audio("a").paused).toBe(true);
});

it("a sound says it was heard only after it ended, until it plays again", async () => {
  await start();
  Object.defineProperty(audio("a"), "duration", { value: 1.8, configurable: true });
  fireEvent.loadedMetadata(audio("a"));
  const row = () => button(/wood/).textContent;
  expect(row()).toContain("1.8초");
  fireEvent.click(button(/wood 재생/));
  fireEvent.playing(audio("a"));
  audio("a").currentTime = 1.1;
  fireEvent.timeUpdate(audio("a"));
  expect(row()).toContain("재생 중 1.1초 / 1.8초");
  fireEvent.click(button(/wood 멈추기/));
  expect(row()).toContain("멈춤 1.1초 / 1.8초");
  fireEvent.ended(audio("a"));
  expect(row()).toContain("들음 · 1.8초");
  fireEvent.click(button(/wood 재생/));
  expect(row()).not.toContain("들음");
});

it("a refused play is not shown as a broken file", async () => {
  await start();
  play.mockImplementation(() => Promise.reject(new DOMException("no", "NotAllowedError")));
  await act(async () => { fireEvent.click(button(/wood 재생/)); });
  expect(button(/wood 재생/).textContent).not.toContain("불러오지");
});

it("opening the confirmation stops the sound", async () => {
  await start();
  fireEvent.click(screen.getByRole("radio", { name: /low door/ }));
  fireEvent.click(button(/wood 재생/));
  fireEvent.playing(audio("a"));
  fireEvent.click(button(/답변 확인/));
  expect(pause).toHaveBeenCalled();
});
it("a closed record keeps its sounds", async () => {
  await start({ state: "answered", resolution: { kind: "answered", option: "A" } }, { answerable: false });
  expect(screen.queryByRole("radio")).toBeNull();
  fireEvent.click(button(/wood 재생/));
  expect(play).toHaveBeenCalledTimes(1);
});

const pointers = [
  { text: "demo/doc#two", links: [{ kind: "document", ref: "demo/doc", url: "/ui/doc/demo/doc#two" }] },
  { text: "hk 12 and hk 13", links: [
    { kind: "task", ref: "12", url: "/ui/tasks/12", title: "Record a door", title_ko: "문 녹음", state: "developing" },
    { kind: "task", ref: "13", missing: true },
  ] },
  { text: `hk:attachment/${sha("d")}`, links: [
    { kind: "attachment", ref: sha("d"), url: `/ui/files/${sha("d")}`, title: "table.png", mime: "image/png", size_bytes: 219_000 },
  ] },
  { text: "example commit 1a2b3c", links: [] },
];
it("every named target is a visible link and the rest stays text", async () => {
  await start({ doc: "demo/doc#two", refs: ["x"], pointers });
  const list = screen.getByRole("region", { name: "자료 4개" });
  expect(list.closest("details")).toBeNull();
  const links = within(list).getAllByRole("link");
  expect(links.map((x) => x.getAttribute("href"))).toEqual([
    "/ui/doc/demo/doc#two", "/ui/tasks/12", `/ui/files/${sha("d")}?inline=1`,
  ]);
  expect(links[0].textContent).toContain("요청 문서");
  expect(links[1].textContent).toContain("문 녹음");
  expect(links[1].textContent).toContain("작업 12");
  expect(links[2].textContent).toContain("첨부 · PNG · 214 KB");
  expect(within(list).getByText("찾을 수 없는 작업입니다")).toBeTruthy();
  // A line is repeated only when it says more than its link.
  expect(within(list).getByText("hk 12 and hk 13")).toBeTruthy();
  expect(within(list).queryByText(/hk:attachment/)).toBeNull();
  expect(within(list).getByText("example commit 1a2b3c").closest("a")).toBeNull();
  expect(screen.getByRole("link", { name: "자료 4개" }).getAttribute("href")).toBe("#decision-materials");
});
it("a section the link's title leaves out stays readable", async () => {
  const link = { kind: "document", ref: "notes/guide", url: "/ui/doc/notes/guide#task", title: "Guide" };
  await start({ pointers: [
    { text: "notes/guide#task", links: [link] },
    { text: "hk:doc notes/guide", links: [{ ...link, url: "/ui/doc/notes/guide" }] },
  ] });
  expect(screen.getByText("notes/guide#task")).toBeTruthy();
  expect(screen.queryByText("hk:doc notes/guide")).toBeNull();
});
it("eleven lines are all shown, and none leaves no list", async () => {
  await start({ pointers: Array.from({ length: 11 }, (_, i) => ({ text: `line ${i}`, links: [] })) });
  expect(document.querySelectorAll(".decision-materials li")).toHaveLength(11);
});
it("no pointer leaves no list and no jump", async () => {
  await start({ pointers: [] });
  expect(document.querySelector(".decision-materials, .decision-materials-jump")).toBeNull();
});
it("a malformed pointer is refused, not drawn as empty", async () => {
  const body = { ...detail, request: { ...request, pointers: [{ text: "x" }] } };
  vi.stubGlobal("fetch", vi.fn(async () => new Response(JSON.stringify(body))));
  render(<DecisionPage id="42" />);
  await vi.waitFor(() => expect(fetch).toHaveBeenCalled());
  await act(async () => {});
  expect(screen.queryByText("low door")).toBeNull();
});

it("formats times and files", () => {
  expect([formatSeconds(1.1, 1.8), formatSeconds(42.6, 50), formatSeconds(65, 134)]).toEqual(["1.1초", "42초", "1:05"]);
  expect([formatFile("audio/mpeg", 3_500_000), formatFile("image/png"), formatFile(undefined, 10)]).toEqual(["MP3 · 3.3 MB", "PNG", "1 KB"]);
});
