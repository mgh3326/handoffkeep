import { afterEach, describe, expect, it, vi } from "vitest";
import { act, fireEvent, render, screen } from "@testing-library/react";
import DocView from "./DocView";

const valid = {
  key: "decision/2026-11-05/example",
  kind: "decision",
  sha256: "0".repeat(64),
  updated_at: "2026-11-05T01:02:03Z",
  bytes: 24,
  format: "markdown",
  body: "# Heading\n\nbody **text**",
};

function answer(status: number, body?: unknown) {
  const fetchMock = vi.fn(async () => new Response(JSON.stringify(body ?? {}), { status }));
  vi.stubGlobal("fetch", fetchMock);
  return fetchMock;
}

afterEach(() => vi.unstubAllGlobals());

describe("DocView", () => {
  it("renders a valid document's body and asks for the encoded key", async () => {
    const fetchMock = answer(200, valid);
    render(<DocView docKey={valid.key} />);
    expect(await screen.findByRole("heading", { name: "Heading" })).toBeTruthy();
    expect(screen.getByText("text").tagName).toBe("STRONG");
    expect(fetchMock).toHaveBeenCalledWith("/ui/api/board/doc?key=decision%2F2026-11-05%2Fexample");
  });

  it("never renders raw HTML or a script link from the document body", async () => {
    answer(200, { ...valid, body: "# T\n\n<script>window.__x = 1</script>\n\n[go](javascript:alert(1))" });
    const { container } = render(<DocView docKey={valid.key} />);
    expect(await screen.findByRole("heading", { name: "T" })).toBeTruthy();
    expect(container.querySelector("script")).toBeNull();
    expect(container.querySelector('a[href^="javascript"]')).toBeNull();
  });

  it("shows an unsupported document as plain text with the reason", async () => {
    answer(200, { ...valid, format: "unsupported", reason: "json", body: '{"a":1}' });
    render(<DocView docKey={valid.key} />);
    expect(await screen.findByText('{"a":1}')).toBeTruthy();
    expect(screen.getByText(/JSON 문서를 텍스트로 표시합니다/)).toBeTruthy();
  });

  it.each(["body", "key", "kind", "format", "updated_at", "sha256"])(
    "a payload missing %s shows the error state, not an empty page",
    async (field) => {
      const bad: Record<string, unknown> = { ...valid };
      delete bad[field];
      answer(200, bad);
      render(<DocView docKey={valid.key} />);
      expect((await screen.findByRole("alert")).textContent).toMatch(/문서를 불러오지 못했습니다/);
      expect(screen.queryByRole("article")).toBeNull();
    },
  );

  it("a payload with a mistyped field is malformed", async () => {
    answer(200, { ...valid, body: 7 });
    render(<DocView docKey={valid.key} />);
    expect((await screen.findByRole("alert")).textContent).toMatch(/문서를 불러오지 못했습니다/);
  });

  it("404 shows the Korean not found message", async () => {
    answer(404);
    render(<DocView docKey={valid.key} />);
    expect((await screen.findByRole("alert")).textContent).toBe("문서를 찾을 수 없습니다.");
  });

  it("any other failure shows the error line", async () => {
    answer(500);
    render(<DocView docKey={valid.key} />);
    expect((await screen.findByRole("alert")).textContent).toContain("문서를 불러오지 못했습니다.");
  });

  it("shows the KST date across midnight and keeps the UTC time in the title", async () => {
    answer(200, { ...valid, updated_at: "2026-11-05T16:30:00Z" });
    render(<DocView docKey={valid.key} />);
    await screen.findByRole("heading", { name: "Heading" });
    const metadata = screen.getByText((_content, element) => element?.tagName === "P" && element.textContent?.startsWith("decision · 수정") === true);
    expect(metadata.textContent).toBe("decision · 수정 2026-11-06 01:30 KST");
    expect(metadata.getAttribute("title")).toBe("2026-11-05 16:30 UTC");
  });

  it("retries a failed document read", async () => {
    let docCalls = 0;
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => {
      if (!String(input).includes("/ui/api/board/doc?")) return new Response("{}", { status: 200 });
      return ++docCalls === 1 ? new Response("{}", { status: 503 }) : new Response(JSON.stringify(valid));
    }));
    render(<DocView docKey={valid.key} />);
    fireEvent.click(await screen.findByRole("button", { name: "다시 시도" }));
    expect(await screen.findByRole("heading", { name: "Heading" })).toBeTruthy();
    expect(docCalls).toBe(2);
  });

  it("shows a Korean loading message while the first read is pending", async () => {
    let finish: ((response: Response) => void) | undefined;
    vi.stubGlobal("fetch", vi.fn(() => new Promise<Response>(resolve => { finish = resolve; })));
    render(<DocView docKey={valid.key} />);
    expect(screen.getByRole("status").textContent).toBe("문서를 불러오는 중…");
    await act(async () => { finish?.(new Response(JSON.stringify(valid))); });
    expect(await screen.findByRole("heading", { name: "Heading" })).toBeTruthy();
  });
});
