export interface CheckDrive {
  name: string;
  verdict: "pass" | "fail";
  minutes?: number;
  note?: string;
}

export interface CheckFinding {
  task: number;
  note: string;
  title: string;
  title_ko?: string;
  title_ko_stale: boolean;
  state: string;
}

export interface CheckFigure {
  name: string;
  value: number;
  unit?: string;
  limit?: number;
  note?: string;
  previous?: number;
  previous_run?: number;
  change?: number;
}

export interface CheckRun {
  project: string;
  number: number;
  started_at: string;
  ended_at?: string;
  where: string;
  head: string;
  drives: CheckDrive[];
  findings: CheckFinding[];
  figures: CheckFigure[];
  note?: string;
}

export interface CheckRunsResponse {
  as_of: string;
  projects: string[];
  project: string;
  runs: CheckRun[];
}

export interface CheckRunDetailResponse {
  as_of: string;
  run: CheckRun;
}

export type CheckRunDetail = { found: true; payload: CheckRunDetailResponse } | { found: false };
