// Display helpers for the decision list: the groups and order of its rows, the
// question summary, the relative age and the remaining time to a due date. They
// are kept next to the pages that use them; "now" is always the server's
// generated_at, so two rows never disagree about the current time.

import type { DecisionRecord } from "./types";

const MAX_SUMMARY = 90;
const URGENT_WINDOW_MS = 24 * 60 * 60_000;

// The tsconfig lib is ES2020, which predates Intl.Segmenter; declare the part
// used here. Without it (an old browser) code points are the fallback.
type SegmenterCtor = new (
  locale: string,
  options: { granularity: "grapheme" },
) => { segment(text: string): Iterable<{ segment: string }> };

function graphemes(text: string): string[] {
  const Segmenter = (Intl as unknown as { Segmenter?: SegmenterCtor }).Segmenter;
  if (!Segmenter) return Array.from(text);
  return Array.from(new Segmenter("ko", { granularity: "grapheme" }).segment(text), (s) => s.segment);
}

function stripMarkdown(line: string): string {
  return line
    .replace(/!?\[([^\]]*)\]\([^)]*\)/g, "$1")
    .replace(/^\s{0,3}(#{1,6}\s+|>\s*|[-*+]\s+|\d+[.)]\s+)/, "")
    .replace(/[`*_~]+/g, "")
    .replace(/\s+/g, " ")
    .trim();
}

/** A question that carries a JSON object is its heading text followed by named
 * fields; any other question is all heading. The list shows the heading only,
 * the detail page both. */
export function parseQuestion(question: string): { heading: string; fields: [string, unknown][] } {
  const start = question.indexOf("{");
  if (start < 0) return { heading: question, fields: [] };
  try {
    const value: unknown = JSON.parse(question.slice(start));
    if (!value || typeof value !== "object" || Array.isArray(value)) throw new Error();
    const fields = Object.entries(value).flatMap(([key, item]): [string, unknown][] =>
      item && typeof item === "object" && !Array.isArray(item)
        ? Object.entries(item).map(([child, nested]) => [`${key}.${child}`, nested])
        : [[key, item]],
    );
    return { heading: question.slice(0, start).trim() || "질문", fields };
  } catch {
    return { heading: question, fields: [] };
  }
}

/** The first thing worth reading in a question: markdown marks removed, then
 * cut at the earliest of the first sentence end (`. ? !`, so "다." and "요?"
 * too), the first colon, or the first line end, and capped at 90 characters
 * with an ellipsis. The full text lives on the decision page. */
export function summarizeQuestion(text: string): string {
  const line = text
    .split(/\r?\n/)
    .map(stripMarkdown)
    .find((l) => l !== "");
  if (!line) return "";
  return cut(line);
}

function cut(whole: string): string {
  // A leading [decision-needed]-style mark is routing, not the question.
  const line = whole.replace(/^(\[[^\]]*\]\s*)+/, "") || whole;
  let end = line.length;
  const sentence = /[.?!](?=\s|$)/.exec(line);
  if (sentence) end = Math.min(end, sentence.index + 1);
  const colon = line.indexOf(":");
  if (colon > 0) end = Math.min(end, colon);
  const head = line.slice(0, end).trim() || line;
  const parts = graphemes(head);
  return parts.length > MAX_SUMMARY ? `${parts.slice(0, MAX_SUMMARY).join("").trimEnd()}…` : head;
}

function parse(iso: string | null | undefined): number | null {
  if (!iso) return null;
  const t = Date.parse(iso);
  return Number.isFinite(t) ? t : null;
}

/** "방금 / 12분 / 3시간 / 2일" between a past time and now; null when either
 * time cannot be read. */
export function formatAge(nowIso: string, iso: string): string | null {
  const now = parse(nowIso);
  const then = parse(iso);
  if (now === null || then === null) return null;
  const minutes = Math.floor((now - then) / 60_000);
  if (minutes < 1) return "방금";
  if (minutes < 60) return `${minutes}분`;
  const hours = Math.floor(minutes / 60);
  if (hours < 24) return `${hours}시간`;
  return `${Math.floor(hours / 24)}일`;
}

/** "5시간" left until a due time (rounded up), or null when it is already
 * past or unreadable. */
export function formatRemaining(nowIso: string, dueIso: string): string | null {
  const now = parse(nowIso);
  const due = parse(dueIso);
  if (now === null || due === null || due <= now) return null;
  const minutes = Math.ceil((due - now) / 60_000);
  if (minutes < 60) return `${minutes}분`;
  const hours = Math.ceil(minutes / 60);
  if (hours < 24) return `${hours}시간`;
  return `${Math.ceil(hours / 24)}일`;
}

/** How soon a decision still waiting for an answer needs one: "overdue", or
 * "soon" when its due time is at most 24 hours after generated_at. A closed
 * record is never urgent. */
export function urgency(x: DecisionRecord, generatedAt: string): "overdue" | "soon" | null {
  if (x.status !== "open") return null;
  if (x.overdue || x.request_state === "overdue") return "overdue";
  const due = parse(x.due_at);
  const now = parse(generatedAt);
  if (due === null || now === null || due - now > URGENT_WINDOW_MS) return null;
  return due <= now ? "overdue" : "soon";
}

export type GroupKey = "urgent" | "unseen" | "rest";
const GROUP_ORDER: GroupKey[] = ["urgent", "unseen", "rest"];

/** Due time ascending; rows without a readable one come after, newest first.
 * The id, descending, settles every tie, so input order never shows. */
function byDue(a: DecisionRecord, b: DecisionRecord): number {
  const dueA = parse(a.due_at);
  const dueB = parse(b.due_at);
  if (dueA !== null && dueB !== null) return dueA - dueB || b.id - a.id;
  if (dueA !== null) return -1;
  if (dueB !== null) return 1;
  const createdA = parse(a.created_at) ?? -Number.MAX_VALUE;
  const createdB = parse(b.created_at) ?? -Number.MAX_VALUE;
  return (createdA === createdB ? 0 : createdB - createdA) || b.id - a.id;
}

/** The open tab's groups: each row is in the first one that fits, urgent before
 * unseen (an id absent from the saved seen map) before the rest. Empty groups
 * are left out. */
export function groupDecisions(
  items: readonly DecisionRecord[],
  generatedAt: string,
  seen: Readonly<Record<string, number>>,
): { key: GroupKey; items: DecisionRecord[] }[] {
  const groups: Record<GroupKey, DecisionRecord[]> = { urgent: [], unseen: [], rest: [] };
  for (const x of items) {
    const key = urgency(x, generatedAt) ? "urgent" : seen[String(x.id)] === undefined ? "unseen" : "rest";
    groups[key].push(x);
  }
  return GROUP_ORDER.filter((key) => groups[key].length > 0).map((key) => ({ key, items: groups[key].sort(byDue) }));
}

/** A sound's time: "1.8초" for a sound under ten seconds, "42초", or "2:14"
 * from one minute. `total` picks the form, so both halves of "1.1초 / 1.8초"
 * match. */
export function formatSeconds(seconds: number, total: number): string {
  if (total < 10) return `${seconds.toFixed(1)}초`;
  const whole = Math.floor(seconds);
  if (total < 60) return `${whole}초`;
  return `${Math.floor(whole / 60)}:${String(whole % 60).padStart(2, "0")}`;
}

/** A file's type and size: "WAV · 58 KB". A part that is not known is left out. */
export function formatFile(mime?: string, bytes?: number): string {
  const type = (mime ?? "").split(";")[0].split("/")[1]?.trim().toUpperCase();
  const size =
    bytes === undefined || bytes <= 0
      ? ""
      : bytes < 1024 * 1024
        ? `${Math.max(1, Math.round(bytes / 1024))} KB`
        : `${(bytes / 1024 / 1024).toFixed(1)} MB`;
  return [type === "MPEG" ? "MP3" : type, size].filter(Boolean).join(" · ");
}
