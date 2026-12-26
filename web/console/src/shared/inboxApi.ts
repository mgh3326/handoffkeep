// The console's inbox triage writes (hk 3343): read/unread, done/undone and
// snooze for one item or a bulk selection, plus the undo of one earlier
// write. Same guards as the other operator writes: the header CSRF token from
// the shell's meta tag, a required idempotency key, and a strict response
// shape — a malformed answer is an error, never an empty result.

import { getJSON, postJSON, WriteError } from "./http";
import { isRecord } from "./payload";
import { STORE_FAILURE_MESSAGES } from "./writeMessages";

export type InboxItemState = {
  item_key: string;
  read: boolean;
  done: boolean;
  snoozed_until: string | null;
};

export type InboxFailure = { item_key: string; error: string };

/** Stored state plus whether a snooze has come due. */
export type InboxStateView = InboxItemState & { woken: boolean };

export type InboxWriteResult = {
  action: string;
  items: InboxItemState[];
  failed: InboxFailure[];
  skipped: number;
};

const INBOX_WRITE_MESSAGES: Record<string, string> = {
  ...STORE_FAILURE_MESSAGES,
  invalid_inbox_snooze: "다시 알림 시각이 올바르지 않습니다.",
  invalid_inbox_item: "알 수 없는 항목이라 처리하지 못했습니다.",
  decision_request_not_open: "이미 닫힌 결정이라 다시 알림을 걸지 못했습니다.",
  not_found: "항목을 찾지 못했습니다.",
  missing_csrf: "세션이 만료되었습니다. 새로고침한 뒤 다시 시도하세요.",
  csrf_rejected: "세션이 만료되었습니다. 새로고침한 뒤 다시 시도하세요.",
  origin_rejected: "허용되지 않은 요청입니다.",
  operator_only: "운영자만 사용할 수 있습니다.",
};

/** The Korean message for a refusal. The wire code itself is never shown. */
export function inboxWriteMessage(error: unknown): string {
  const code = error instanceof WriteError ? error.code : "";
  return INBOX_WRITE_MESSAGES[code] ?? "적용하지 못했습니다.";
}

function parseItem(raw: unknown): InboxItemState {
  if (
    !isRecord(raw) ||
    typeof raw.item_key !== "string" ||
    typeof raw.read !== "boolean" ||
    typeof raw.done !== "boolean" ||
    !(raw.snoozed_until === null || typeof raw.snoozed_until === "string")
  )
    throw new Error("malformed inbox item");
  return {
    item_key: raw.item_key,
    read: raw.read,
    done: raw.done,
    snoozed_until: raw.snoozed_until,
  };
}

function parseFailure(raw: unknown): InboxFailure {
  if (!isRecord(raw) || typeof raw.item_key !== "string" || typeof raw.error !== "string")
    throw new Error("malformed inbox failure");
  return { item_key: raw.item_key, error: raw.error };
}

/** Applies one action to one or more items. eventKey is the idempotency key:
 * send the same key again and the server replays instead of writing twice. */
export async function writeInbox(
  action: string,
  items: string[],
  eventKey: string,
  until?: string,
): Promise<InboxWriteResult> {
  const body: Record<string, unknown> = { action, items, event_key: eventKey };
  if (until !== undefined) body.until = until;
  const raw = await postJSON("/ui/api/inbox/state", body);
  if (
    !isRecord(raw) ||
    typeof raw.action !== "string" ||
    !Array.isArray(raw.items) ||
    !Array.isArray(raw.failed) ||
    typeof raw.skipped !== "number"
  )
    throw new Error("malformed inbox response");
  return {
    action: raw.action,
    items: raw.items.map(parseItem),
    failed: raw.failed.map(parseFailure),
    skipped: raw.skipped,
  };
}

export type InboxUndoResult = { items: InboxItemState[]; conflicted: string[] };

/** Restores every item of the write sent with eventKey. An item a later
 * write moved is reported in conflicted and left as that write left it. */
export async function undoInbox(eventKey: string): Promise<InboxUndoResult> {
  const raw = await postJSON("/ui/api/inbox/undo", { event_key: eventKey });
  if (!isRecord(raw) || !Array.isArray(raw.items) || !Array.isArray(raw.conflicted) || !raw.conflicted.every(key => typeof key === "string"))
    throw new Error("malformed inbox undo response");
  return { items: raw.items.map(parseItem), conflicted: raw.conflicted };
}

/** The stored triage state of keys, for a page that lists tasks without the
 * attention document (Work). */
export async function fetchInboxStates(keys: string[]): Promise<Map<string, InboxStateView>> {
  const out = new Map<string, InboxStateView>();
  if (keys.length === 0) return out;
  const raw = await getJSON<unknown>(`/ui/api/inbox/state?keys=${encodeURIComponent(keys.join(","))}`);
  if (!isRecord(raw) || !Array.isArray(raw.items)) throw new Error("malformed inbox states response");
  for (const item of raw.items) {
    const parsed = parseItem(item);
    if (!isRecord(item) || typeof item.woken !== "boolean") throw new Error("malformed inbox state");
    out.set(parsed.item_key, { ...parsed, woken: item.woken });
  }
  return out;
}
