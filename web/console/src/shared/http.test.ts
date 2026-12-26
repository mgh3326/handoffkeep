import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { postForm, postJSON, sendJSON, WriteError } from "./http";

function answer(status: number, body: string) {
  const fetcher = vi.fn(async (_path: string, _init: RequestInit) => new Response(body, { status }));
  vi.stubGlobal("fetch", fetcher);
  return fetcher;
}

beforeEach(() => {
  document.head.innerHTML = '<meta name="hk-csrf" content="token">';
});
afterEach(() => {
  document.head.innerHTML = "";
  vi.unstubAllGlobals();
});

describe("console writes", () => {
  it("sends JSON with the CSRF header and returns the parsed answer", async () => {
    const fetcher = answer(200, '{"ok":true}');
    await expect(postJSON("/ui/api/x", { a: 1 })).resolves.toEqual({ ok: true });
    expect(fetcher).toHaveBeenCalledWith("/ui/api/x", expect.objectContaining({
      method: "POST",
      credentials: "same-origin",
      headers: { "Content-Type": "application/json", "X-CSRF-Token": "token" },
      body: '{"a":1}',
    }));
  });

  it("sends a form with the CSRF token as a field", async () => {
    const fetcher = answer(201, '{"id":1}');
    await expect(postForm("/ui/x", { body: "가 &" })).resolves.toEqual({ id: 1 });
    const sent = new URLSearchParams(String(fetcher.mock.calls[0][1].body));
    expect(Object.fromEntries(sent)).toEqual({ body: "가 &", csrf: "token" });
  });

  it.each([
    [409, '{"error":"task_conflict"}', "task_conflict"],
    [401, "", ""],
    [502, "<html>", ""],
    [503, '{"error":"store_outcome_unknown"}', "store_outcome_unknown"],
  ])("rejects a %i with the server's code", async (status, body, code) => {
    answer(status, body);
    const failure = await postJSON("/ui/api/x", {}).catch((error: unknown) => error);
    expect(failure).toBeInstanceOf(WriteError);
    expect(failure).toMatchObject({ status, code });
  });

  it("names its own failures", async () => {
    vi.stubGlobal("fetch", vi.fn(async () => { throw new TypeError("offline"); }));
    await expect(postJSON("/ui/api/x", {})).rejects.toMatchObject({ status: 0, code: "network" });
    document.head.innerHTML = "";
    await expect(postJSON("/ui/api/x", {})).rejects.toMatchObject({ status: 0, code: "missing_csrf" });
    await expect(postForm("/ui/x", {})).rejects.toMatchObject({ status: 0, code: "missing_csrf" });
  });

  it("sendJSON hands back a refusal, and undefined for a body that is not JSON", async () => {
    answer(409, '{"result":"conflict"}');
    await expect(sendJSON("/ui/api/x", {})).resolves.toEqual({ ok: false, status: 409, data: { result: "conflict" } });
    answer(502, "<html>");
    await expect(sendJSON("/ui/api/x", {})).resolves.toEqual({ ok: false, status: 502, data: undefined });
  });
});
