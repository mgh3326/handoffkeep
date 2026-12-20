// Wire types for GET /ui/api/fleet-status: the panewire hub's fleet status
// snapshot (hk doc fleet/status/latest), mirrored from panewire's
// docs/fleet-status.md. An account appears only as the shared quota cache's
// <pool>:<16-hex> fingerprint; the document carries no credential.

export interface FleetStatusHost {
  host: string;
  connected: boolean;
  version?: string;
  accepting: boolean;
  lanes_used: number;
  lanes_cap: number;
}

export interface FleetStatusWindow {
  window: string;
  used_pct: number | null;
  resets_at?: string;
}

export interface FleetStatusQuota {
  host: string;
  pool: string;
  account: string;
  windows: FleetStatusWindow[];
  measured_at: string;
  age_s: number;
  fresh_ttl_s: number;
  fresh: boolean;
  free_state?: string;
}

export interface FleetStatusPlan {
  grade: string;
  t: string;
  seat?: string;
  host?: string;
  pool?: string;
  account?: string;
  tier?: string;
  outcome: string;
}

// One spawn request parked for a reason that needs a person (hk 7317's class
// needs_person). task_id is 0 when the request has no hk task; host is "" when
// no pinned host or refusal names the cause.
export interface FleetStatusParked {
  request_id: string;
  job: string;
  task_id: number;
  owner_lane: string;
  host: string;
  reason: string;
  since: string;
  next_check_at: string;
  urgent: boolean;
}

export interface FleetStatusSnapshot {
  v: number;
  at: string;
  hosts: FleetStatusHost[];
  quota: FleetStatusQuota[];
  plan: FleetStatusPlan[];
  // null when the hub does not report parks yet (the snapshot predates hk
  // 7317); an array, empty or not, once it does. The page shows the absent
  // state separately from "present and empty".
  parked?: FleetStatusParked[] | null;
  parked_truncated?: boolean;
}

// The hub's live power state per node (hk 7278 wire shape), read on every
// request. ok false means the read failed: error names why and hosts is empty,
// so a power field is never shown from an earlier read.
export interface FleetStatusPowerHost {
  machine_id: string;
  laptop: boolean;
  power_source: string;
  power_reported_at?: string;
  allow_on_battery: boolean;
  power_refusal: string;
}

export interface FleetStatusPower {
  ok: boolean;
  error?: string;
  hosts: FleetStatusPowerHost[];
}

export interface FleetStatusResponse {
  snapshot: FleetStatusSnapshot | null;
  updated_at?: string;
  power: FleetStatusPower;
  active_jobs: FleetStatusActiveJob[];
  active_jobs_truncated: boolean;
  active_jobs_unavailable?: boolean;
}

// One live job on the Fleet page. task_id is 0 and task_title empty when the
// job has no task; created_at is the job's UTC creation time.
export interface FleetStatusActiveJob {
  job_id: string;
  task_id: number;
  task_title: string;
  host: string;
  role: string;
  profile: string;
  model: string;
  state: string;
  created_at: string;
}

// Answer to POST /ui/api/nodes/{machine}/battery-spawn.
export interface BatterySpawnResult {
  machine_id: string;
  allow_on_battery: boolean;
  changed: boolean;
}
