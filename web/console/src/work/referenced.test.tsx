import { afterEach, describe, expect, it, vi } from "vitest";
import { act, fireEvent, render, screen, within } from "@testing-library/react";
import type { BoardTask, ReferencedAttachment } from "../shared/boardTypes";
import { STORAGE_KEYS } from "../shared/storage";
import { TaskRecord } from "./TaskRecord";

const task: BoardTask = { id: 101, title: "Review request", lane: "x", kind: "verify", state: "backlog", priority: 2, created_by: "operator", created_at: "2026-11-05T00:00:00Z", updated_at: "2026-11-05T01:00:00Z", refs: {}, project: "a" };
const detail = (id: number) => ({ task: { ...task, id }, events: [], dwell: [], participants: { task_ref: `hk:task/${id}`, coverage: "not_collected", segments: [] }, origins: [], documents: [], documents_truncated: false, changes: [], jobs: [], origins_truncated: false, changes_truncated: false, jobs_truncated: false });
const json = (data: unknown) => new Response(JSON.stringify(data), { status: 200, headers: { "Content-Type": "application/json" } });
const FAILURE = "가리키는 작업의 파일을 불러오지 못했습니다.";
const CITED = "요청이 지정한 파일";
const HEADING = "이 요청이 가리키는 작업의 파일";

function file(name: string, mime: string, digest: string, cited = false): ReferencedAttachment {
  return { sha256: digest.repeat(64), original_name: name, size_bytes: 1200, mime, created_at: "2026-11-05T00:00:00Z", created_by: "node", archived_at: null, archive_location: "", archive_url: "", cited };
}
const group = (task_id: number, title: string, attachments: ReferencedAttachment[], truncated = false) => ({ task_id, title, attachments, truncated });
const own = [file("own.txt", "text/plain", "0")];

type Reply = () => Response | Promise<Response>;
/** Serves a task record; referenced answers the new route. */
function stub(referenced: Reply, attachments: unknown[] = own) {
  const fetcher = vi.fn(async (input: RequestInfo | URL) => {
    const url = String(input);
    if (url.endsWith("/referenced-attachments")) return referenced();
    if (url.endsWith("/attachments")) return json({ attachments, truncated: false });
    if (url.endsWith("/comments")) return json({ comments: [], truncated: false });
    return json(detail(Number(url.match(/\/tasks\/(\d+)$/)?.[1] ?? 101)));
  });
  vi.stubGlobal("fetch", fetcher);
  return fetcher;
}

function section(): HTMLDetailsElement {
  return screen.getByRole("heading", { level: 2, name: /^첨부/ }).closest("details")!;
}

afterEach(() => { vi.unstubAllGlobals(); });

describe("files a service request points at", () => {
  it("groups them under the task's own files with headings, links, counts and the cited mark", async () => {
    const fetcher = stub(() => json({ groups: [
      group(10143, "영상 작업", [file("run.mp4", "video/mp4", "a", true), file("shot.png", "image/png", "b")], true),
      group(0, "", [file("loose.pdf", "application/pdf", "c", true)]),
      group(10264, "다른 작업", [file("other.mp4", "video/mp4", "d")]),
    ], truncated: true }));
    render(<TaskRecord id={101} />);

    expect(await screen.findByRole("heading", { name: HEADING })).toBeTruthy();
    const first = screen.getByRole("link", { name: "#10143 영상 작업" });
    expect(first.getAttribute("href")).toBe("/ui/tasks/10143");
    expect(screen.getByRole("link", { name: "#10264 다른 작업" }).getAttribute("href")).toBe("/ui/tasks/10264");
    const loose = screen.getByRole("heading", { level: 4, name: "작업에 묶이지 않은 파일" });
    expect(within(loose).queryByRole("link")).toBeNull();
    expect(screen.getByText("가리키는 작업이 더 있습니다")).toBeTruthy();
    expect(screen.getByText("파일 2개 · 일부만 표시")).toBeTruthy();
    expect(screen.getAllByText("파일 1개")).toHaveLength(2);

    // Own file first, then the heading.
    const ownLink = screen.getByRole("link", { name: "own.txt" });
    expect(ownLink.compareDocumentPosition(first) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();

    // The first group is open; its video has controls and carries the cited
    // mark, the uncited image does not.
    const video = screen.getByLabelText("run.mp4");
    expect(video.tagName).toBe("VIDEO");
    expect(video.hasAttribute("controls")).toBe(true);
    expect(within(video.closest("li")!).getByText(CITED)).toBeTruthy();
    expect(within(screen.getByRole("img", { name: "shot.png" }).closest("li")!).queryByText(CITED)).toBeNull();
    expect(screen.getAllByText(CITED)).toHaveLength(1);

    // Closed groups mount nothing until opened.
    expect(screen.queryByLabelText("other.mp4")).toBeNull();
    expect(screen.queryByRole("link", { name: "loose.pdf" })).toBeNull();
    fireEvent.click(screen.getAllByText("파일 1개")[1]);
    expect(screen.getByLabelText("other.mp4").tagName).toBe("VIDEO");
    fireEvent.click(screen.getAllByText("파일 1개")[0]);
    expect(within(screen.getByRole("link", { name: "loose.pdf" }).closest("p")!).getByText(CITED)).toBeTruthy();

    expect(within(section()).getByText("5건")).toBeTruthy();
    expect(screen.getByRole("link", { name: "첨부 5건" })).toBeTruthy();
    expect(fetcher.mock.calls.filter(call => String(call[0]).endsWith("/referenced-attachments"))).toHaveLength(1);
  });

  it("starts the section open for referenced files alone, and counts only once both reads settle", async () => {
    let resolve!: (response: Response) => void;
    stub(() => new Promise<Response>(done => { resolve = done; }), []);
    render(<TaskRecord id={101} />);
    expect(await screen.findByText("첨부 없음")).toBeTruthy();
    expect(section().querySelector(".work-section-count")).toBeNull();
    await act(async () => { resolve(json({ groups: [group(10143, "영상 작업", [file("run.mp4", "video/mp4", "a")])], truncated: false })); });
    expect(within(section()).getByText("1건")).toBeTruthy();
    expect(section().open).toBe(true);
  });

  it("looks as before when there is no group", async () => {
    stub(() => json({ groups: [], truncated: false }));
    render(<TaskRecord id={101} />);
    expect(await screen.findByRole("link", { name: "own.txt" })).toBeTruthy();
    expect(within(section()).getByText("1건")).toBeTruthy();
    expect(screen.queryByRole("heading", { name: HEADING })).toBeNull();
    expect(screen.queryByText("가리키는 작업이 더 있습니다")).toBeNull();
    expect(section().querySelector(".work-referenced")).toBeNull();
    expect(screen.queryByRole("alert")).toBeNull();
  });

  it("says more tasks are named even when none of those read has a file", async () => {
    stub(() => json({ groups: [], truncated: true }));
    render(<TaskRecord id={101} />);
    expect(await screen.findByText("가리키는 작업이 더 있습니다")).toBeTruthy();
    expect(screen.queryByRole("heading", { name: HEADING })).toBeNull();
  });

  it.each([
    ["a failed read", () => new Response("", { status: 500 })],
    ["a payload without groups", () => json({ truncated: false })],
    ["a group without a title", () => json({ groups: [{ task_id: 1, attachments: [], truncated: false }], truncated: false })],
    ["a file without the cited flag", () => json({ groups: [group(1, "t", [{ ...file("x.txt", "text/plain", "e"), cited: undefined as unknown as boolean }])], truncated: false })],
  ])("keeps the own files and says so on %s", async (_name, reply) => {
    stub(reply);
    render(<TaskRecord id={101} />);
    expect((await screen.findByRole("alert")).textContent).toBe(FAILURE);
    expect(screen.getByRole("link", { name: "own.txt" })).toBeTruthy();
    expect(screen.queryByRole("heading", { name: HEADING })).toBeNull();
    expect(section().querySelector(".work-section-count")).toBeNull();
    expect(section().open).toBe(true);
  });

  it("drops a late answer for another task", async () => {
    const late: ((response: Response) => void)[] = [];
    let calls = 0;
    stub(() => ++calls === 1 ? new Promise<Response>(done => { late.push(done); }) : json({ groups: [], truncated: false }));
    const { rerender } = render(<TaskRecord id={101} />);
    expect(await screen.findByRole("link", { name: "own.txt" })).toBeTruthy();
    rerender(<TaskRecord id={202} />);
    expect(await screen.findByRole("heading", { level: 1, name: /#202/ })).toBeTruthy();
    await act(async () => { late[0](json({ groups: [group(10143, "영상 작업", [file("run.mp4", "video/mp4", "a")])], truncated: false })); });
    expect(screen.queryByRole("heading", { name: HEADING })).toBeNull();
    expect(screen.queryByLabelText("run.mp4")).toBeNull();
    expect(within(section()).getByText("1건")).toBeTruthy();
  });
});

describe("an answer with no file", () => {
  afterEach(() => { localStorage.removeItem(STORAGE_KEYS.taskSections); });

  it("opens the section and shows no count when more tasks are named", async () => {
    stub(() => json({ groups: [], truncated: true }), []);
    render(<TaskRecord id={101} />);
    expect(await screen.findByText("가리키는 작업이 더 있습니다")).toBeTruthy();
    expect(section().open).toBe(true);
    expect(section().querySelector(".work-section-count")).toBeNull();
  });

  it("starts closed and shows 0 when the answer is complete and empty", async () => {
    stub(() => json({ groups: [], truncated: false }), []);
    render(<TaskRecord id={101} />);
    expect(await screen.findByText("첨부 없음")).toBeTruthy();
    expect(section().open).toBe(false);
    expect(within(section()).getByText("0건")).toBeTruthy();
  });

  it("keeps a saved closed choice for a truncated empty answer", async () => {
    localStorage.setItem(STORAGE_KEYS.taskSections, JSON.stringify({ 첨부: false }));
    stub(() => json({ groups: [], truncated: true }), []);
    render(<TaskRecord id={101} />);
    expect(await screen.findByText("가리키는 작업이 더 있습니다")).toBeTruthy();
    expect(section().open).toBe(false);
  });

  it("keeps a saved open choice for a complete empty answer", async () => {
    localStorage.setItem(STORAGE_KEYS.taskSections, JSON.stringify({ 첨부: true }));
    stub(() => json({ groups: [], truncated: false }), []);
    render(<TaskRecord id={101} />);
    expect(await screen.findByText("첨부 없음")).toBeTruthy();
    expect(section().open).toBe(true);
  });
});
