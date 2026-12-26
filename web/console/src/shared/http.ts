// The one fetch layer for the console. A non-2xx read rejects with HttpError
// so callers branch on the status (404 → "없음", 403 → no permission) without
// parsing a message; a refused or failed write rejects with WriteError, which
// also carries the server's code. A malformed payload is the caller's shape
// check to reject (shared/payload.ts), never rendered as an empty result.

import { isRecord } from "./payload";

/** HTTP failure with the status preserved. */
export class HttpError extends Error {
  readonly status: number;
  constructor(status: number) {
    super(`request failed: ${status}`);
    this.name = "HttpError";
    this.status = status;
  }
}

/** GETs path and parses the JSON body; rejects with HttpError on non-2xx. */
export async function getJSON<T>(path: string, init?: RequestInit): Promise<T> {
  const response = await (init === undefined ? fetch(path) : fetch(path, init));
  if (!response.ok) {
    throw new HttpError(response.status);
  }
  return (await response.json()) as T;
}

/** A refused or failed write: the HTTP status (0 when no answer came) and the
 * server's error code. The code is empty when the answer carried none, e.g. an
 * auth gate's bare 401. "missing_csrf" and "network" are this client's own.
 * shared/writeMessages.ts turns a code into the Korean message. */
export class WriteError extends Error {
  readonly status: number;
  readonly code: string;
  constructor(status: number, code: string) {
    super(`write failed: ${status} ${code}`);
    this.name = "WriteError";
    this.status = status;
    this.code = code;
  }
}

/** The session CSRF token the page carries for its writes. The cookie it pairs
 * with is HttpOnly, so the page hands the token over in a meta tag; null when
 * the page has none. */
export function readCsrfToken(): string | null {
  const value =
    document.querySelector<HTMLMetaElement>('meta[name="hk-csrf"]')?.content ??
    "";
  return value === "" ? null : value;
}

/** A write's answer; data is undefined when the body was not JSON. */
export type WriteAnswer = { ok: boolean; status: number; data: unknown };

async function send(path: string, init: RequestInit): Promise<WriteAnswer> {
  let response: Response;
  try {
    response = await fetch(path, { method: "POST", credentials: "same-origin", ...init });
  } catch {
    throw new WriteError(0, "network");
  }
  const data: unknown = await response.json().catch(() => undefined);
  return { ok: response.ok, status: response.status, data };
}

function accepted(answer: WriteAnswer): unknown {
  if (answer.ok) return answer.data;
  const code = isRecord(answer.data) && typeof answer.data.error === "string" ? answer.data.error : "";
  throw new WriteError(answer.status, code);
}

/** POSTs a JSON body with the CSRF header and returns the answer whatever its
 * status, for a route whose refusals carry a result. Everything else uses
 * postJSON. */
export async function sendJSON(path: string, body: unknown, signal?: AbortSignal): Promise<WriteAnswer> {
  const csrf = readCsrfToken();
  if (!csrf) throw new WriteError(0, "missing_csrf");
  return send(path, {
    headers: { "Content-Type": "application/json", "X-CSRF-Token": csrf },
    body: JSON.stringify(body),
    signal,
  });
}

/** POSTs a JSON body with the CSRF header and returns the parsed answer, which
 * the caller checks; rejects with WriteError on anything but a 2xx. */
export async function postJSON(path: string, body: unknown): Promise<unknown> {
  return accepted(await sendJSON(path, body));
}

/** postJSON for the form-encoded routes, whose CSRF token is a field. */
export async function postForm(path: string, fields: Record<string, string>): Promise<unknown> {
  const csrf = readCsrfToken();
  if (!csrf) throw new WriteError(0, "missing_csrf");
  return accepted(await send(path, {
    headers: { "Content-Type": "application/x-www-form-urlencoded" },
    body: new URLSearchParams({ ...fields, csrf }).toString(),
  }));
}
