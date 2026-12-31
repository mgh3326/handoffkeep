// The web build register as the console's /ui/api/web-builds answers it. No
// answer carries an address: has_address says whether one is there.

export type WebBuildState = "first" | "agent_review" | "fixing" | "your_turn" | "done" | "down";
export type WebBuildKind = "trial" | "review" | "release_candidate";

export interface WebBuild {
  id: number;
  game: string;
  name: string;
  version: string;
  kind: WebBuildKind;
  repo: string;
  commit_sha: string;
  commit_url: string;
  task_id: number;
  host: string;
  has_address: boolean;
  sha256?: string;
  size_bytes?: number;
  created_at: string;
  expires_at?: string;
  expired: boolean;
  state: WebBuildState;
  state_changed_at: string;
  changes: string;
  previous_id?: number;
  created_by: string;
  updated_by: string;
}

/** The newest row of every game, newest first. */
export interface WebBuildsResponse {
  as_of: string;
  builds: WebBuild[];
}

/** One game's rows, newest first; next_after pages the rest. */
export interface WebBuildGameResponse {
  as_of: string;
  builds: WebBuild[];
  next_after: number | null;
}
