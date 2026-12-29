// Payloads of GET /ui/api/milestones (every project, or ?project=<name>) and
// GET /ui/api/milestones/{id} (hk 11623). Read-only: the console writes nothing
// about a milestone.

/** How a milestone's tasks stand. Each task is in exactly one of open, merged
 * and dropped; blocked counts the open tasks that have an open blocker. */
export interface MilestoneCounts {
  open: number;
  blocked: number;
  merged: number;
  dropped: number;
}

/** One milestone with its counts, in the order the store returns. */
export interface Milestone {
  id: number;
  project: string;
  name: string;
  description: string;
  sort_order: number;
  tasks: MilestoneCounts;
}

export interface MilestonesResponse {
  /** Read time, RFC 3339. */
  as_of: string;
  milestones: Milestone[];
}

/** One task of a milestone. blocked_by holds the ids of its open blockers and
 * is empty when nothing blocks it. */
export interface MilestoneTask {
  id: number;
  title: string;
  title_ko?: string;
  title_ko_stale: boolean;
  state: string;
  awaiting_decision: boolean;
  stalled: boolean;
  updated_at: string;
  blocked_by: number[];
}

export interface MilestoneDetailResponse {
  as_of: string;
  milestone: Milestone;
  /** Unfinished tasks first, then merged, then dropped; by id within a state. */
  tasks: MilestoneTask[];
  /** True when the milestone holds more tasks than `tasks` carries. */
  truncated: boolean;
}

/** The detail read: found, or no milestone has this id. */
export type MilestoneLoad = { found: true; payload: MilestoneDetailResponse } | { found: false };
