import { afterEach, describe, expect, it, vi } from "vitest";
import { fireEvent, render, screen, within } from "@testing-library/react";
import DocView from "./DocView";

const DOC_KEY = "tbls/oci/mysql/brewdial/doc";
const SCHEMA_KEY = "tbls/oci/mysql/brewdial/schema.json";
const SHA_A = "a".repeat(64);
const SHA_B = "b".repeat(64);

type Answer = { status: number; body?: unknown };

// Answers /ui/api/board/doc?key=… by the requested key, so each sibling can be
// present, missing or failing on its own.
function answers(byKey: Record<string, Answer>) {
  const fetchMock = vi.fn(async (url: string) => {
    const key = new URL(url, "http://console.test").searchParams.get("key") ?? "";
    const answer = byKey[key] ?? { status: 404, body: {} };
    return new Response(JSON.stringify(answer.body ?? {}), { status: answer.status });
  });
  vi.stubGlobal("fetch", fetchMock);
  return fetchMock;
}

function payload(key: string, sha256: string, extra: Record<string, unknown> = {}) {
  return {
    key,
    kind: "report",
    sha256,
    updated_at: "2026-11-05T01:02:03Z",
    bytes: 2,
    format: "markdown",
    body: "# Heading",
    ...extra,
  };
}

afterEach(() => {
  vi.unstubAllGlobals();
  window.history.pushState({}, "", "/");
});

// The full view of a tbls doc now lives behind ?full=1; the short view is
// the default. These tests exercise the full view, so they open it there.
function fullView() {
  window.history.pushState({}, "", `/ui/doc/${DOC_KEY}?full=1`);
}

describe("DocView schema.json beside a tbls doc", () => {
  it("links the sibling schema.json and shows both hashes and times, with no version verdict", async () => {
    fullView();
    answers({
      [DOC_KEY]: { status: 200, body: payload(DOC_KEY, SHA_A) },
      [SCHEMA_KEY]: {
        status: 200,
        body: payload(SCHEMA_KEY, SHA_B, {
          format: "unsupported",
          reason: "json",
          body: "{}",
          updated_at: "2026-11-06T04:05:06Z",
        }),
      },
    });
    render(<DocView docKey={DOC_KEY} />);
    const schema = await screen.findByRole("region", { name: "schema.json" });
    expect(within(schema).getByRole("link", { name: SCHEMA_KEY }).getAttribute("href")).toBe(`/ui/doc/${SCHEMA_KEY}`);
    expect(within(schema).getByText(/2026-11-05 10:02 KST/)).toBeTruthy();
    expect(within(schema).getByText(/2026-11-06 13:05 KST/)).toBeTruthy();
    expect(within(schema).getByText(SHA_A)).toBeTruthy();
    expect(within(schema).getByText(SHA_B)).toBeTruthy();
    expect(within(schema).queryByText(/버전/)).toBeNull();
    expect(within(schema).queryByText(/일치/)).toBeNull();
  });

  it("shows no version verdict even when the two sha256 values match", async () => {
    fullView();
    answers({
      [DOC_KEY]: { status: 200, body: payload(DOC_KEY, SHA_A) },
      [SCHEMA_KEY]: { status: 200, body: payload(SCHEMA_KEY, SHA_A, { format: "unsupported", reason: "json", body: "{}" }) },
    });
    render(<DocView docKey={DOC_KEY} />);
    expect(await screen.findByRole("link", { name: SCHEMA_KEY })).toBeTruthy();
    expect(screen.getAllByText(SHA_A)).toHaveLength(2);
    expect(screen.queryByText(/버전/)).toBeNull();
    expect(screen.queryByText(/일치/)).toBeNull();
  });

  it("shows no schema link when the sibling is missing", async () => {
    fullView();
    const fetchMock = answers({ [DOC_KEY]: { status: 200, body: payload(DOC_KEY, SHA_A) } });
    render(<DocView docKey={DOC_KEY} />);
    expect(await screen.findByRole("heading", { name: "Heading" })).toBeTruthy();
    expect(screen.queryByText(/스키마:/)).toBeNull();
    expect(screen.queryByRole("note")).toBeNull();
    expect(fetchMock).toHaveBeenCalledWith(`/ui/api/board/doc?key=${encodeURIComponent(SCHEMA_KEY)}`);
  });

  it("says so when the sibling check fails for another reason", async () => {
    fullView();
    answers({
      [DOC_KEY]: { status: 200, body: payload(DOC_KEY, SHA_A) },
      [SCHEMA_KEY]: { status: 500, body: {} },
    });
    render(<DocView docKey={DOC_KEY} />);
    expect((await screen.findByRole("note")).textContent).toMatch(/schema.json을 확인하지 못했습니다/);
  });

  it("retries the sibling schema with the document and clears the old schema error", async () => {
    fullView();
    let docCalls = 0;
    let schemaCalls = 0;
    vi.stubGlobal("fetch", vi.fn(async (url: string) => {
      const parsed = new URL(url, "http://console.test");
      if (parsed.pathname !== "/ui/api/board/doc") return new Response(JSON.stringify({ attachments: [], truncated: false }));
      const key = parsed.searchParams.get("key") ?? "";
      if (key === DOC_KEY && ++docCalls === 1) return new Response("{}", { status: 500 });
      if (key === SCHEMA_KEY && ++schemaCalls === 1) return new Response("{}", { status: 500 });
      const sha256 = key === DOC_KEY ? SHA_A : SHA_B;
      return new Response(JSON.stringify(payload(key, sha256, key === SCHEMA_KEY ? { format: "unsupported", reason: "json", body: "{}" } : {})));
    }));
    render(<DocView docKey={DOC_KEY} />);
    fireEvent.click(await screen.findByRole("button", { name: "다시 시도" }));
    expect(await screen.findByRole("heading", { name: "Heading" })).toBeTruthy();
    expect(screen.getByRole("link", { name: SCHEMA_KEY }).getAttribute("href")).toBe(`/ui/doc/${SCHEMA_KEY}`);
    expect(screen.getByText(SHA_A)).toBeTruthy();
    expect(screen.getByText(SHA_B)).toBeTruthy();
    expect(screen.queryByText(/버전/)).toBeNull();
    expect(screen.queryByText(/schema.json을 확인하지 못했습니다/)).toBeNull();
    expect(docCalls).toBe(2);
    expect(schemaCalls).toBe(2);
  });

  it("does not look for a sibling on a document whose key does not end in /doc", async () => {
    const fetchMock = answers({ "decision/2026-11-05/example": { status: 200, body: payload("decision/2026-11-05/example", SHA_A) } });
    render(<DocView docKey="decision/2026-11-05/example" />);
    expect(await screen.findByRole("heading", { name: "Heading" })).toBeTruthy();
    expect(fetchMock.mock.calls.some(([url]) => String(url).includes("schema.json"))).toBe(false);
  });
});

describe("DocView JSON download control", () => {
  it("offers a download of a JSON document's current body", async () => {
    answers({
      [SCHEMA_KEY]: { status: 200, body: payload(SCHEMA_KEY, SHA_A, { format: "unsupported", reason: "json", body: '{"a":1}' }) },
    });
    render(<DocView docKey={SCHEMA_KEY} />);
    const link = await screen.findByRole("link", { name: "JSON 다운로드" });
    expect(link.getAttribute("href")).toBe(`/ui/api/board/doc/download?key=${encodeURIComponent(SCHEMA_KEY)}`);
    expect(link.hasAttribute("download")).toBe(true);
  });

  it("offers no download for a document that is not JSON", async () => {
    fullView();
    answers({
      [DOC_KEY]: { status: 200, body: payload(DOC_KEY, SHA_A, { format: "unsupported", reason: "too_large", body: "x" }) },
    });
    render(<DocView docKey={DOC_KEY} />);
    expect(await screen.findByText(/문서가 너무 커서 텍스트로 표시합니다/)).toBeTruthy();
    expect(screen.queryByRole("link", { name: "JSON 다운로드" })).toBeNull();
  });
});
