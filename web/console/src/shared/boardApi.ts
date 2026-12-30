import type {
  BoardWorkBoard,
  BoardWorkSession,
  BoardComment,
  BoardAttachment,
  ReferencedAttachment,
  ReferencedGroup,
  BoardCommentsResponse,
  BoardDetail,
  BoardTask,
  BoardTasksResponse,
} from "./boardTypes";
import { getJSON, postForm, postJSON, WriteError } from "./http";
import { randomID } from "./id";
import { isRecord } from "./payload";
import { STORE_FAILURE_MESSAGES } from "./writeMessages";

export { HttpError } from "./http";

const PAGE_LIMIT = 500;

export type BoardData = {
  tasks: BoardTask[];
  states: string[];
  truncated: boolean;
  /** Server-side snapshot timestamp from the last page — the staleness "now". */
  generatedAt: string;
};

// Walks the after_id cursor until the server reports the set complete.
export async function fetchBoardTasks(project?: string, set?: "open" | "closed", isCurrent: () => boolean = () => true): Promise<BoardData> {
  const tasks: BoardTask[] = [];
  let states: string[] = [];
  let generatedAt = "";
  let afterID = 0;
  for (;;) {
    const params = new URLSearchParams({ limit: String(PAGE_LIMIT) });
    if (project) params.set("project", project);
    if (set) params.set("set", set);
    if (afterID > 0) {
      params.set("after_id", String(afterID));
    }
    const page = await getJSON<BoardTasksResponse>(
      `/ui/api/board/tasks?${params.toString()}`,
    );
    if (
      !page ||
      !Array.isArray(page.states) ||
      !page.states.every((s) => typeof s === "string") ||
      !Array.isArray(page.tasks) ||
      !page.tasks.every(validBoardTask) ||
      typeof page.generated_at !== "string" ||
      typeof page.truncated !== "boolean"
    )
      throw new Error("malformed board response");
    states = page.states;
    generatedAt = page.generated_at;
    tasks.push(...page.tasks);
    if (!isCurrent()) return { tasks, states, truncated: page.truncated, generatedAt };
    if (!page.truncated) {
      return { tasks, states, truncated: false, generatedAt };
    }
    const next = page.next_after_id ?? 0;
    if (!Number.isSafeInteger(next) || next <= afterID || page.tasks.length === 0) {
      // A cursor that does not advance would re-request the same page until
      // completion — reject loudly instead of looping on a server violation.
      throw new Error(
        `non-advancing board cursor: after_id=${afterID} next_after_id=${next}`,
      );
    }
    afterID = next;
  }
}

export async function fetchTaskDetail(id: number): Promise<BoardDetail> {
  const data = await getJSON<BoardDetail>(`/ui/api/board/tasks/${id}`);
  if (
    !data ||
    !validBoardTask(data.task) ||
    (data.orders !== undefined && (!Array.isArray(data.orders) || !data.orders.every(order =>
      isRecord(order) && typeof order.id === "string" && typeof order.words === "string" &&
      (order.target_service === undefined || typeof order.target_service === "string")
    ))) ||
    (data.body !== undefined && typeof data.body !== "string") ||
    (data.body_ko !== undefined && typeof data.body_ko !== "string") ||
    (data.body_ko_stale !== undefined && typeof data.body_ko_stale !== "boolean") ||
    !Array.isArray(data.events) ||
    !Array.isArray(data.dwell) ||
    !Array.isArray(data.documents) || !data.documents.every(d => isRecord(d) && typeof d.key === "string" && typeof d.kind === "string" && typeof d.origin_class === "string") ||
    typeof data.documents_truncated !== "boolean" ||
    (data.doc_refs !== undefined && (!Array.isArray(data.doc_refs) || !data.doc_refs.every(d => isRecord(d) && typeof d.key === "string" && typeof d.kind === "string" && typeof d.origin_class === "string"))) ||
    (data.doc_refs_truncated !== undefined && typeof data.doc_refs_truncated !== "boolean") ||
    !Array.isArray(data.origins) || !data.origins.every(validOrigin) ||
    !Array.isArray(data.changes) || !data.changes.every(validChange) ||
    !Array.isArray(data.jobs) || !data.jobs.every(validJob) ||
    typeof data.origins_truncated !== "boolean" || typeof data.changes_truncated !== "boolean" || typeof data.jobs_truncated !== "boolean"
  )
    throw new Error("malformed task detail");
  return data;
}

export type TaskComments = { comments: BoardComment[]; truncated: boolean };

export type BoardAttachments = { attachments: BoardAttachment[]; truncated: boolean };

export async function fetchTaskAttachments(id: number): Promise<BoardAttachments> {
  return readAttachments(`/ui/api/board/tasks/${id}/attachments`);
}

export async function fetchDocumentAttachments(key: string): Promise<BoardAttachments> {
  return readAttachments(`/ui/api/board/doc/attachments?key=${encodeURIComponent(key)}`);
}

function validAttachment(a: unknown): boolean {
  return isRecord(a) && typeof a.sha256 === "string" && typeof a.original_name === "string" && typeof a.size_bytes === "number" && typeof a.mime === "string" && typeof a.created_at === "string" && typeof a.created_by === "string" && (a.archived_at === null || typeof a.archived_at === "string") && typeof a.archive_location === "string" && typeof a.archive_url === "string";
}

async function readAttachments(path: string): Promise<BoardAttachments> {
  const data = await getJSON<{ attachments: BoardAttachment[]; truncated: boolean }>(path);
  if (!data || typeof data.truncated !== "boolean" || !Array.isArray(data.attachments) || !data.attachments.every(validAttachment)) throw new Error("malformed attachment response");
  return data;
}

export type ReferencedAttachments = { groups: ReferencedGroup[]; truncated: boolean };

/** The files a service request points at, grouped by the task holding them.
 * Any other task has no group. */
export async function fetchReferencedAttachments(id: number): Promise<ReferencedAttachments> {
  const data = await getJSON<ReferencedAttachments>(`/ui/api/board/tasks/${id}/referenced-attachments`);
  const validFile = (a: ReferencedAttachment) => validAttachment(a) && typeof a.cited === "boolean";
  if (!data || typeof data.truncated !== "boolean" || !Array.isArray(data.groups) || !data.groups.every(g => isRecord(g) && typeof g.task_id === "number" && typeof g.title === "string" && typeof g.truncated === "boolean" && Array.isArray(g.attachments) && g.attachments.every(validFile))) throw new Error("malformed referenced attachment response");
  return data;
}

/** Reads a task's comments in creation order, walking the after_id cursor.
 * A missing task rejects with HttpError(404). */
export async function fetchTaskComments(id: number): Promise<TaskComments> {
  const comments: BoardComment[] = [];
  let afterID = 0;
  for (;;) {
    const query = afterID > 0 ? `?after_id=${afterID}` : "";
    const page = await getJSON<BoardCommentsResponse>(
      `/ui/api/board/tasks/${id}/comments${query}`,
    );
    if (!page || !Array.isArray(page.comments) || typeof page.truncated !== "boolean" || !page.comments.every(c => isRecord(c) && typeof c.id === "number" && typeof c.task_id === "number" && typeof c.body === "string" && typeof c.author === "string" && typeof c.created_at === "string" && (c.body_ko === undefined || typeof c.body_ko === "string") && (c.body_ko_stale === undefined || typeof c.body_ko_stale === "boolean"))) throw new Error("malformed comments response");
    comments.push(...page.comments);
    if (!page.truncated) {
      return { comments, truncated: false };
    }
    const next = page.next_after_id ?? 0;
    if (!Number.isSafeInteger(next) || next <= afterID || page.comments.length === 0) {
      throw new Error(`non-advancing comments cursor: after_id=${afterID} next_after_id=${next}`);
    }
    afterID = next;
  }
}

/** Appends a comment through the console's form-write path — the same
 * authentication, origin and CSRF checks as the decision answers. Only the
 * body and the CSRF token are sent: the author is whoever is signed in. */
export async function postTaskComment(id: number, body: string): Promise<BoardComment> {
  const answer = await postForm(`/ui/tasks/${id}/comments`, { body });
  // A 2xx that is not this task's stored comment (an HTML page, a cut-off body,
  // another task's comment) does not show the write failed: it may be stored.
  if (!isStoredComment(answer, id)) throw new WriteError(0, "store_outcome_unknown");
  return answer;
}

function isStoredComment(value: unknown, taskID: number): value is BoardComment {
  return isRecord(value) && typeof value.id === "number" && value.task_id === taskID && typeof value.body === "string" && typeof value.author === "string" && typeof value.created_at === "string";
}

function validBoardTask(value: unknown): value is BoardTask {
  if (typeof value !== "object" || value === null) return false;
  return (
    "id" in value &&
    typeof value.id === "number" &&
    Number.isSafeInteger(value.id) &&
    value.id > 0 &&
    "title" in value &&
    typeof value.title === "string" &&
    (!("title_ko" in value) || typeof value.title_ko === "string") &&
    (!("title_ko_stale" in value) || typeof value.title_ko_stale === "boolean") &&
    "lane" in value &&
    typeof value.lane === "string" &&
    (!("target_service" in value) || typeof value.target_service === "string") &&
    "state" in value &&
    typeof value.state === "string" &&
    "priority" in value &&
    typeof value.priority === "number" &&
    "kind" in value &&
    typeof value.kind === "string" &&
    "created_by" in value &&
    typeof value.created_by === "string" &&
    "created_at" in value &&
    typeof value.created_at === "string" &&
    "updated_at" in value &&
    typeof value.updated_at === "string" &&
    "refs" in value &&
    typeof value.refs === "object" &&
    value.refs !== null &&
    (!("closure" in value.refs) || (isRecord(value.refs.closure) && typeof value.refs.closure.type === "string" && typeof value.refs.closure.evidence === "string")) &&
    (!("work_board" in value) || validWorkBoard(value.work_board)) &&
    (!("active_job" in value) || (isRecord(value.active_job) && [value.active_job.role, value.active_job.model, value.active_job.profile, value.active_job.host].every(v => typeof v === "string") && [value.active_job.harness, value.active_job.effort].every(v => v === null || typeof v === "string")))
  );
}

function validWorkBoard(value: unknown): value is BoardWorkBoard {
  if (typeof value !== "object" || value === null) return false;
  return (
    "primary_job_id" in value &&
    typeof value.primary_job_id === "string" &&
    "pr" in value &&
    typeof value.pr === "string" &&
    "head_sha" in value &&
    typeof value.head_sha === "string" &&
    "sessions" in value &&
    Array.isArray(value.sessions) &&
    value.sessions.every(validWorkSession)
  );
}
function validWorkSession(value: unknown): value is BoardWorkSession {
  if (typeof value !== "object" || value === null) return false;
  return (
    "job_id" in value &&
    typeof value.job_id === "string" &&
    "host" in value &&
    typeof value.host === "string" &&
    "family" in value &&
    typeof value.family === "string" &&
    "model" in value &&
    typeof value.model === "string" &&
    "role" in value &&
    typeof value.role === "string" &&
    "active" in value &&
    typeof value.active === "boolean" &&
    "at" in value &&
    typeof value.at === "string"
  );
}

/** One project's design session as the server resolves it. design_lane is the
 * stored owner ("" when unclaimed); effective_owner already applies the
 * operator-desk fallback, so the console never repeats that rule. */
export type ProjectOwner = {
  name: string;
  design_lane: string;
  effective_owner: string;
};

/** ProjectIndex is the one project selector payload: the vocabulary names and,
 * from a server that has the owner column, the resolved design session of each.
 * owners is empty on an older server, which just hides the owner line. */
export type ProjectIndex = { projects: string[]; owners: ProjectOwner[] };

export async function fetchProjectIndex(): Promise<ProjectIndex> {
  const data = await getJSON<{ projects: unknown; owners?: unknown }>("/ui/api/board/projects");
  if (!data || !Array.isArray(data.projects) || !data.projects.every((p) => typeof p === "string")) throw new Error("malformed projects");
  if (data.owners === undefined) return { projects: data.projects, owners: [] };
  if (!Array.isArray(data.owners) || !data.owners.every((o) => isRecord(o) && typeof o.name === "string" && typeof o.design_lane === "string" && typeof o.effective_owner === "string")) throw new Error("malformed project owners");
  return {
    projects: data.projects,
    owners: data.owners.map((o) => ({ name: o.name as string, design_lane: o.design_lane as string, effective_owner: o.effective_owner as string })),
  };
}

function optionalString(value: unknown): boolean { return value === undefined || value === null || typeof value === "string"; }
function optionalNumber(value: unknown): boolean { return value === undefined || value === null || typeof value === "number"; }
function validOrigin(value: unknown): boolean {
  return isRecord(value) && typeof value.provider === "string" && typeof value.namespace === "string" && optionalString(value.display_ref) && optionalString(value.url);
}
function validReview(value: unknown): boolean {
  return isRecord(value) && typeof value.id === "number" && typeof value.lens === "string" && typeof value.round === "number" && typeof value.pass === "number" && optionalString(value.family) && optionalString(value.model) && optionalString(value.verdict) && optionalNumber(value.critical) && optionalNumber(value.high) && optionalNumber(value.medium) && optionalNumber(value.low);
}
function validChange(value: unknown): boolean {
  return isRecord(value) && typeof value.id === "number" && typeof value.pr === "string" && typeof value.state === "string" && optionalString(value.head_sha) && optionalString(value.merged_at) && optionalString(value.hold_reason) && optionalNumber(value.depends_on_change_id) && optionalString(value.depends_on_state) && (value.tasks === null || Array.isArray(value.tasks)) && (value.reviews === null || (Array.isArray(value.reviews) && value.reviews.every(validReview)));
}
function validJob(value: unknown): boolean {
  if (!isRecord(value)) return false;
  const diff = value.diff_stat;
  return typeof value.job_id === "string" && typeof value.role === "string" && typeof value.state === "string" && typeof value.host === "string" && typeof value.family === "string" && typeof value.profile === "string" && typeof value.model === "string" && optionalString(value.harness) && optionalString(value.effort) && optionalString(value.claimed_at) && optionalString(value.spawned_at) && optionalString(value.ready_at) && optionalString(value.ended_at) && optionalString(value.end_reason) && (diff === null || (isRecord(diff) && typeof diff.files === "number" && typeof diff.insertions === "number" && typeof diff.deletions === "number")) && (value.skills_supported === null || typeof value.skills_supported === "boolean") && (value.skills === null || (Array.isArray(value.skills) && value.skills.every(s => isRecord(s) && typeof s.name === "string" && typeof s.calls === "number")));
}

const TASK_ACTION_MESSAGES: Record<string, string> = {
  ...STORE_FAILURE_MESSAGES,
  operator_only: "운영자만 실행할 수 있습니다.",
  origin_rejected: "다른 출처의 요청이라 거부했습니다.",
  csrf_rejected: "보안 토큰이 만료되었습니다. 새로고침한 뒤 다시 시도하세요.",
  event_key_required: "요청 키가 없습니다. 다시 시도하세요.",
  invalid_request: "입력값을 확인하세요.",
  invalid_context: "입력값을 확인하세요.",
  invalid_task_priority: "우선순위 값이 올바르지 않습니다.",
  order_invalid: "지시 내용을 확인하세요.",
  task_merge_path: "이 상태에서는 머지됨으로 닫을 수 없습니다.",
  task_conflict: "작업 상태가 바뀌어 실행할 수 없습니다. 새로고침한 뒤 다시 시도하세요.",
  task_terminal: "종결된 작업은 변경할 수 없습니다.",
  closure_invalid: "종료 근거가 올바르지 않습니다 (https URL 또는 hk:doc 키).",
  duplicate_of_required: "중복 대상 작업 번호를 입력하세요.",
  unknown_lane: "알 수 없는 레인입니다.",
  disposition_operator_only: "처분 항목은 콘솔에서 직접 변경할 수 없습니다.",
  decision_request_open: "열린 결정 요청을 먼저 해결하세요.",
  task_job_required: "작업 연결이 없어 실행할 수 없습니다.",
  order_task_started: "이미 시작된 작업은 진행시킬 수 없습니다.",
  order_no_lane: "지시를 보낼 레인이 없습니다. 작업의 레인이나 프로젝트 담당 레인을 먼저 정하세요.",
  order_key_conflict: "같은 요청 키로 다른 지시가 이미 기록되어 있습니다. 새로고침한 뒤 다시 시도하세요.",
  secret_like_content: "비밀 정보로 보이는 내용은 저장할 수 없습니다.",
  not_found: "작업을 찾을 수 없습니다.",
  relay_failed: "레인은 옮겼지만 레인 알림을 보내지 못했습니다.",
  missing_csrf: "보안 토큰이 없습니다. 새로고침한 뒤 다시 시도하세요.",
  comment_empty: "코멘트 내용이 필요합니다.",
  comment_too_long: "코멘트가 너무 깁니다.",
  invalid_comment: "코멘트를 저장할 수 없습니다.",
  internal_error: "저장하지 못했습니다. 잠시 후 다시 시도하세요.",
};

/** The Korean operator-facing message for a lifecycle write refusal. */
export function taskActionMessage(code: string): string {
  return TASK_ACTION_MESSAGES[code] ?? "저장하지 못했습니다.";
}

/** eventKey is minted once per user intent (when its dialog opens), so a
 * retry of a request whose response was lost replays the recorded write. */
async function postTaskAction<T>(id: number, action: string, body: Record<string, unknown>, eventKey: string): Promise<T> {
  return (await postJSON(`/ui/api/tasks/${id}/${action}`, { ...body, event_key: eventKey })) as T;
}

export type CloseMergedResult = { state: string; path: string[] };
export function closeTaskMerged(id: number, evidence: string, reason: string, eventKey: string): Promise<CloseMergedResult> {
  return postTaskAction<CloseMergedResult>(id, "close-merged", { evidence, reason }, eventKey);
}
export function closeTaskCompleted(id: number, evidence: string, reason: string, eventKey: string): Promise<{ state: string }> {
  return postTaskAction<{ state: string }>(id, "close-completed", { evidence, reason }, eventKey);
}
export type DropClosure = "cancelled" | "obsolete" | "superseded";
export function dropTask(id: number, closure: DropClosure, reason: string, duplicateOf: number, eventKey: string): Promise<{ state: string; closure_type: string }> {
  return postTaskAction<{ state: string; closure_type: string }>(id, "drop", { closure, reason, duplicate_of: duplicateOf }, eventKey);
}
export function holdTask(id: number, held: boolean, to: string, eventKey: string): Promise<{ previous: string; state: string }> {
  return postTaskAction<{ previous: string; state: string }>(id, "hold", { held, to }, eventKey);
}
export function reopenTask(id: number, reason: string, eventKey: string): Promise<{ state: string }> {
  return postTaskAction<{ state: string }>(id, "reopen", { reason }, eventKey);
}
export type OrderResult = { order: { id: string; target_lane: string; channel: string; verified: boolean }; duplicate: boolean };
/** The operator's "set going" for a task that has not started. words is the
 * operator's own text, recorded verbatim; the order approves nothing and
 * starts no worker (docs/task-orders.md). */
export function orderTask(id: number, words: string, eventKey: string, targetService?: string): Promise<OrderResult> {
  return postTaskAction<OrderResult>(id, "order", { words, target_service: targetService || undefined }, eventKey);
}
export type RelaneOutcome = { previous: string; lane: string; changed: boolean; relay: "sent" | "duplicate" | "unconfigured" | "failed" | "none" };
/** fromKey names the relane this write undoes; the store lets that undo
 * restore the lane the recorded move emptied. */
export function relaneTask(id: number, lane: string, reason: string, eventKey: string, fromKey = ""): Promise<RelaneOutcome> {
  return postTaskAction<RelaneOutcome>(id, "relane", { lane, reason, from_key: fromKey }, eventKey);
}

/** Every lane a relane may target (the store's known-lane union). */
export async function fetchLanes(): Promise<string[]> {
  const data = await getJSON<{ lanes: unknown }>("/ui/api/board/lanes");
  if (!data || !Array.isArray(data.lanes) || !data.lanes.every(lane => typeof lane === "string")) throw new Error("malformed lanes");
  return data.lanes;
}

type PriorityResult = { previous: number; priority: number };
/** eventKey is minted once per change; a replay with the same key returns the
 * recorded write instead of changing the priority twice. */
export async function setTaskPriority(id: number, priority: number, eventKey = randomID()): Promise<PriorityResult> {
  const data = await postTaskAction<unknown>(id, "priority", { priority }, eventKey);
  if (!isRecord(data) || typeof data.previous !== "number" || typeof data.priority !== "number") throw new WriteError(0, "malformed_response");
  return { previous: data.previous, priority: data.priority };
}
