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

export interface FleetStatusSnapshot {
  v: number;
  at: string;
  hosts: FleetStatusHost[];
  quota: FleetStatusQuota[];
  plan: FleetStatusPlan[];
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
}

// Answer to POST /ui/api/nodes/{machine}/battery-spawn.
export interface BatterySpawnResult {
  machine_id: string;
  allow_on_battery: boolean;
  changed: boolean;
}
