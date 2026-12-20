import type { TaskSpawn } from "../shared/spawn";

export interface WorkStatusCounts {
  backlog: number;
  in_work: number;
  in_review: number;
  waiting_deploy: number;
  merged_no_deploy_project: number;
  merged_before_deploy: number;
  total_open: number;
  bundle_parents: number;
}

export interface WorkStatusProject {
  project: string;
  counts: WorkStatusCounts;
}

export interface WorkStatusSummary {
  total_open: number;
  backlog: number;
  in_work: number;
  in_review: number;
  waiting_deploy: number;
  merged_no_deploy_project: number;
  merged_before_deploy: number;
  bundle_parents: number;
}

export interface WorkStatusInWorkTask {
  id: number;
  title: string;
  project?: string | null;
  state: string;
  job_id?: string | null;
  job_state?: string | null;
  host?: string | null;
  pr?: string | null;
  since?: string | null;
  age_seconds: number;
}

export interface WorkStatusBacklogTask {
  id: number;
  title: string;
  project?: string | null;
  state: string;
  priority: number;
  created_at: string;
  parent_id?: number | null;
  bundle_id?: number | null;
  bundle_title?: string | null;
}

/** An open task whose spawn request has not ended (hk 4377). */
export interface WorkStatusQueuedTask {
  id: number;
  title: string;
  project?: string | null;
  state: string;
  spawn: TaskSpawn;
}

export interface WorkStatusMovementDay {
  date: string;
  created: number;
  closed: number;
}

export interface WorkStatusResponse {
  generated_at: string;
  summary: WorkStatusSummary;
  projects: WorkStatusProject[];
  in_work: WorkStatusInWorkTask[];
  backlog: WorkStatusBacklogTask[];
  queued: WorkStatusQueuedTask[];
  movement: WorkStatusMovementDay[];
}

/** GET /ui/api/work-status?view=summary: just the console-wide summary. */
export interface WorkStatusSummaryResponse {
  generated_at: string;
  summary: WorkStatusSummary;
}

/** GET /ui/api/work-status?view=status: full page without backlog rows. */
export interface WorkStatusPageResponse extends WorkStatusResponse {
  backlog_total: number;
}

/** GET /ui/api/work-status/backlog: one page of the backlog list. */
export interface WorkStatusBacklogResponse {
  generated_at: string;
  total: number;
  offset: number;
  tasks: WorkStatusBacklogTask[];
  next_offset: number | null;
}

/** The selected backlog filter: all rows, rows without a project, or one
 * real project name. */
export type WorkStatusBacklogSelection =
  | { kind: "all" }
  | { kind: "unassigned" }
  | { kind: "project"; name: string };
