import { getJSON, sendJSON } from "../shared/http";
import { isRecord } from "../shared/payload";
import type {
  DecisionListData,
  Detail,
  ResolveBody,
  SubmitResult,
  Tab,
} from "./types";

function str(v: unknown): v is string {
  return typeof v === "string";
}
function num(v: unknown): v is number {
  return typeof v === "number" && Number.isFinite(v);
}
function nullableString(v: unknown): boolean {
  return v === null || str(v);
}
function optionalString(v: unknown): boolean {
  return v === undefined || str(v);
}
function attachment(v: unknown): boolean {
  return (
    isRecord(v) &&
    str(v.sha256) &&
    optionalString(v.caption) &&
    optionalString(v.mime) &&
    optionalString(v.original_name)
  );
}
function option(v: unknown): boolean {
  return (
    isRecord(v) &&
    str(v.key) &&
    str(v.label) &&
    (v.recommended === undefined || typeof v.recommended === "boolean") &&
    (v.attachments === undefined ||
      (Array.isArray(v.attachments) && v.attachments.every(attachment)))
  );
}
function pointerLink(v: unknown): boolean {
  return (
    isRecord(v) &&
    (v.kind === "task" || v.kind === "document" || v.kind === "attachment") &&
    str(v.ref) &&
    [v.url, v.title, v.title_ko, v.state, v.mime].every(optionalString) &&
    (v.missing === undefined || typeof v.missing === "boolean") &&
    (v.title_ko_stale === undefined || typeof v.title_ko_stale === "boolean") &&
    (v.size_bytes === undefined || num(v.size_bytes))
  );
}
function pointer(v: unknown): boolean {
  return (
    isRecord(v) && str(v.text) && Array.isArray(v.links) && v.links.every(pointerLink)
  );
}
function record(v: unknown): boolean {
  return (
    isRecord(v) &&
    num(v.id) &&
    str(v.source) &&
    str(v.source_ref) &&
    (v.task_id === null || num(v.task_id)) &&
    str(v.lane) &&
    str(v.question) &&
    optionalString(v.question_ko) &&
    (v.question_ko_stale === undefined || typeof v.question_ko_stale === "boolean") &&
    nullableString(v.due_at) &&
    typeof v.overdue === "boolean" &&
    str(v.status) &&
    str(v.created_at) &&
    nullableString(v.answered_at) &&
    str(v.superseded_by) &&
    str(v.answer) &&
    (v.superseded_record_id === undefined ||
      v.superseded_record_id === null ||
      num(v.superseded_record_id))
  );
}
function request(v: unknown): boolean {
  return (
    isRecord(v) &&
    str(v.id) &&
    num(v.revision) &&
    str(v.state) &&
    str(v.question) &&
    optionalString(v.reason) &&
    optionalString(v.recommendation_reason) &&
    (v.unverified === undefined ||
      (Array.isArray(v.unverified) && v.unverified.every(str))) &&
    optionalString(v.one_fix) &&
    optionalString(v.question_ko) &&
    (v.question_ko_stale === undefined || typeof v.question_ko_stale === "boolean") &&
    Array.isArray(v.options) &&
    v.options.every(option) &&
    (v.options_ko === undefined || (Array.isArray(v.options_ko) && v.options_ko.every(option))) &&
    (v.options_ko_stale === undefined || typeof v.options_ko_stale === "boolean") &&
    typeof v.allow_free === "boolean" &&
    str(v.default_action) &&
    [
      v.default_option,
      v.default_trigger,
      v.due_at,
      v.doc,
      v.superseded_by,
    ].every(optionalString) &&
    (v.refs === undefined || (Array.isArray(v.refs) && v.refs.every(str))) &&
    (v.pointers === undefined ||
      v.pointers === null ||
      (Array.isArray(v.pointers) && v.pointers.every(pointer))) &&
    (v.resolution === undefined ||
      (isRecord(v.resolution) &&
        str(v.resolution.kind) &&
        [v.resolution.option, v.resolution.text, v.resolution.receipt].every(
          optionalString,
        )))
  );
}
export async function loadList(tab: Tab): Promise<DecisionListData> {
  const v = await getJSON<unknown>(`/ui/api/decisions?tab=${tab}`);
  if (
    !isRecord(v) ||
    !str(v.generated_at) ||
    v.tab !== tab ||
    !isRecord(v.counts) ||
    !num(v.counts.open) ||
    !num(v.counts.overdue) ||
    typeof v.truncated !== "boolean" ||
    !Array.isArray(v.items) ||
    !v.items.every(
      (x) =>
        record(x) &&
        isRecord(x) &&
        str(x.request_state) &&
        str(x.request_id) &&
        num(x.revision),
    )
  )
    throw new Error("malformed decision list");
  return v as DecisionListData;
}
export async function loadDetail(id: string): Promise<Detail> {
  const v = await getJSON<unknown>(
    `/ui/api/decisions/${encodeURIComponent(id)}`,
  );
  if (
    !isRecord(v) ||
    !str(v.generated_at) ||
    !record(v.record) ||
    !(
      v.task === null ||
      (isRecord(v.task) &&
        num(v.task.id) &&
        str(v.task.title) &&
        optionalString(v.task.title_ko) &&
        (v.task.title_ko_stale === undefined || typeof v.task.title_ko_stale === "boolean") &&
        str(v.task.state) &&
        str(v.task.lane) &&
        (v.task.project === undefined || nullableString(v.task.project)))
    ) ||
    !(
      v.request === null ||
      (request(v.request) &&
        isRecord(v.request) &&
        typeof v.request.human_only === "boolean" &&
        str(v.request.answer_policy))
    ) ||
    !Array.isArray(v.history) ||
    !v.history.every(request) ||
    !Array.isArray(v.attempts) ||
    !v.attempts.every(
      (x) =>
        isRecord(x) &&
        num(x.id) &&
        str(x.channel) &&
        str(x.provenance) &&
        str(x.actor) &&
        str(x.result) &&
        str(x.revision_request_id) &&
        num(x.question_revision) &&
        str(x.received_at),
    ) ||
    typeof v.answerable !== "boolean" ||
    !str(v.disabled_reason) ||
    (v.answerable && (v.request === null || v.disabled_reason !== ""))
  )
    throw new Error("malformed decision detail");
  return v as Detail;
}
export async function postResolve(
  body: ResolveBody,
): Promise<{ status: number; result: SubmitResult; raw: string }> {
  const controller = new AbortController();
  const timer = window.setTimeout(() => controller.abort(), 15_000);
  try {
    const { status, data: v } = await sendJSON("/ui/api/decision-requests/resolve", body, controller.signal);
    // Without a readable answer the write's outcome is unknown.
    if (v === undefined) throw new Error("unreadable resolve answer");
    if (!isRecord(v) || !str(v.result))
      return {
        status,
        result: "unknown",
        raw: isRecord(v) && str(v.error) ? v.error : "unknown",
      };
    const known: string[] = [
      "answered",
      "conflict",
      "stale_revision",
      "pending_confirmation",
      "expired",
      "superseded",
    ];
    return {
      status,
      result: known.includes(v.result) ? (v.result as SubmitResult) : "unknown",
      raw: v.result,
    };
  } finally {
    window.clearTimeout(timer);
  }
}
