import { getJSON, HttpError } from "../shared/http";
import { bool, fail, list, num, object, optionalBool, optionalText, parsePayload, text, type Fields } from "../shared/payload";
import type {
  Milestone,
  MilestoneCounts,
  MilestoneDetailResponse,
  MilestoneLoad,
  MilestoneTask,
  MilestonesResponse,
} from "./types";

function counts(raw: unknown, path: string): MilestoneCounts {
  const o = object(raw, path);
  return {
    open: num(o, "open", path),
    blocked: num(o, "blocked", path),
    merged: num(o, "merged", path),
    dropped: num(o, "dropped", path),
  };
}

function milestone(raw: unknown, path: string): Milestone {
  const o = object(raw, path);
  return {
    id: num(o, "id", path),
    project: text(o, "project", path),
    name: text(o, "name", path),
    description: text(o, "description", path),
    sort_order: num(o, "sort_order", path),
    tasks: counts(o.tasks, `${path}.tasks`),
  };
}

function id(raw: unknown, path: string): number {
  return typeof raw === "number" && Number.isSafeInteger(raw) && raw > 0 ? raw : fail(path, "is not a task id");
}

function task(raw: unknown, path: string): MilestoneTask {
  const o: Fields = object(raw, path);
  return {
    id: num(o, "id", path),
    title: text(o, "title", path),
    title_ko: optionalText(o, "title_ko", path),
    title_ko_stale: optionalBool(o, "title_ko_stale", path) ?? false,
    state: text(o, "state", path),
    awaiting_decision: bool(o, "awaiting_decision", path),
    stalled: bool(o, "stalled", path),
    updated_at: text(o, "updated_at", path),
    blocked_by: list(o.blocked_by, `${path}.blocked_by`, id),
  };
}

/** Checks the list payload's shape. A malformed payload throws; it is never
 * rendered as an empty list. */
export function parseMilestones(raw: unknown): MilestonesResponse {
  return parsePayload("milestones", () => {
    const root = object(raw, "root");
    return {
      as_of: text(root, "as_of", "root"),
      milestones: list(root.milestones, "root.milestones", milestone),
    };
  });
}

/** Checks the detail payload's shape. */
export function parseMilestoneDetail(raw: unknown): MilestoneDetailResponse {
  return parsePayload("milestone", () => {
    const root = object(raw, "root");
    return {
      as_of: text(root, "as_of", "root"),
      milestone: milestone(root.milestone, "root.milestone"),
      tasks: list(root.tasks, "root.tasks", task),
      truncated: bool(root, "truncated", "root"),
    };
  });
}

export async function loadMilestones(): Promise<MilestonesResponse> {
  return parseMilestones(await getJSON<unknown>("/ui/api/milestones"));
}

/** Loads one milestone. A 404 is an answer, not a failure: the page says the
 * milestone is not there. Any other failure rejects. */
export async function loadMilestone(milestoneId: number): Promise<MilestoneLoad> {
  try {
    const payload = parseMilestoneDetail(await getJSON<unknown>(`/ui/api/milestones/${milestoneId}`));
    return { found: true, payload };
  } catch (error) {
    if (error instanceof HttpError && error.status === 404) return { found: false };
    throw error;
  }
}
