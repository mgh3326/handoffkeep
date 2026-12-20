import { readCsrfToken } from "../shared/boardApi";
import { getJSON } from "../shared/http";
import type {
  BatterySpawnResult,
  FleetStatusHost,
  FleetStatusActiveJob,
  FleetStatusParked,
  FleetStatusPlan,
  FleetStatusPower,
  FleetStatusPowerHost,
  FleetStatusQuota,
  FleetStatusResponse,
  FleetStatusSnapshot,
  FleetStatusWindow,
} from "./types";

/** The hub's parked-list contract: at most 50 entries, oldest first (hk 7317,
 * comment 40175). A longer list is refused, never cut. Same value as
 * fleetParkedMax in internal/ui/fleet_status.go. */
export const FLEET_PARKED_MAX = 50;

/** Cap on each string field of a parked entry, in code points. A console
 * bound, not a hub one. Same value as fleetParkedTextMax in
 * internal/ui/fleet_status.go. */
export const FLEET_PARKED_TEXT_MAX = 256;

/** The console's live-job page size: at most this many active jobs are sent,
 * and a longer list is refused rather than cut. Same value as
 * fleetActiveJobsMax in internal/ui/fleet_status.go. */
export const FLEET_ACTIVE_JOBS_MAX = 200;

function fail(path: string, what: string): never {
  throw new Error(`malformed fleet-status payload: ${path} ${what}`);
}

function object(value: unknown, path: string): Record<string, unknown> {
  if (typeof value !== "object" || value === null || Array.isArray(value)) {
    return fail(path, "is not an object");
  }
  return value as Record<string, unknown>;
}

function text(o: Record<string, unknown>, key: string, path: string): string {
  const value = o[key];
  return typeof value === "string" ? value : fail(`${path}.${key}`, "is not a string");
}

function optionalText(o: Record<string, unknown>, key: string): string | undefined {
  const value = o[key];
  return typeof value === "string" ? value : undefined;
}

/** Absent means undefined; a present value must be a string, null included. */
function optionalString(o: Record<string, unknown>, key: string, path: string): string | undefined {
  if (!(key in o) || o[key] === undefined) return undefined;
  const value = o[key];
  return typeof value === "string" ? value : fail(`${path}.${key}`, "is not a string");
}

function num(o: Record<string, unknown>, key: string, path: string): number {
  const value = o[key];
  return typeof value === "number" && Number.isFinite(value)
    ? value
    : fail(`${path}.${key}`, "is not a number");
}

function bool(o: Record<string, unknown>, key: string, path: string): boolean {
  const value = o[key];
  return typeof value === "boolean" ? value : fail(`${path}.${key}`, "is not a boolean");
}

/** Absent means undefined; a present value must be a boolean. */
function optionalBool(o: Record<string, unknown>, key: string, path: string): boolean | undefined {
  if (!(key in o) || o[key] === undefined) return undefined;
  return bool(o, key, path);
}

function nullableNum(o: Record<string, unknown>, key: string, path: string): number | null {
  const value = o[key];
  if (value === null || value === undefined) return null;
  return typeof value === "number" && Number.isFinite(value)
    ? value
    : fail(`${path}.${key}`, "is not a number");
}

function list<T>(value: unknown, path: string, parse: (raw: unknown, path: string) => T): T[] {
  if (!Array.isArray(value)) return fail(path, "is not an array");
  return value.map((item, i) => parse(item, `${path}[${i}]`));
}

function parseWindow(raw: unknown, path: string): FleetStatusWindow {
  const o = object(raw, path);
  return {
    window: text(o, "window", path),
    used_pct: nullableNum(o, "used_pct", path),
    resets_at: optionalText(o, "resets_at"),
  };
}

function parseHost(raw: unknown, path: string): FleetStatusHost {
  const o = object(raw, path);
  return {
    host: text(o, "host", path),
    connected: bool(o, "connected", path),
    version: optionalText(o, "version"),
    accepting: bool(o, "accepting", path),
    lanes_used: num(o, "lanes_used", path),
    lanes_cap: num(o, "lanes_cap", path),
  };
}

function parseQuota(raw: unknown, path: string): FleetStatusQuota {
  const o = object(raw, path);
  return {
    host: text(o, "host", path),
    pool: text(o, "pool", path),
    account: text(o, "account", path),
    windows: list(o.windows, `${path}.windows`, parseWindow),
    measured_at: text(o, "measured_at", path),
    age_s: num(o, "age_s", path),
    fresh_ttl_s: num(o, "fresh_ttl_s", path),
    fresh: bool(o, "fresh", path),
    free_state: optionalText(o, "free_state"),
  };
}

function parsePlan(raw: unknown, path: string): FleetStatusPlan {
  const o = object(raw, path);
  return {
    grade: text(o, "grade", path),
    t: text(o, "t", path),
    seat: optionalText(o, "seat"),
    host: optionalText(o, "host"),
    pool: optionalText(o, "pool"),
    account: optionalText(o, "account"),
    tier: optionalText(o, "tier"),
    outcome: text(o, "outcome", path),
  };
}

/** A string field of a parked entry: present, a string, and within the cap. */
function parkedText(o: Record<string, unknown>, key: string, path: string): string {
  const value = text(o, key, path);
  if ([...value].length > FLEET_PARKED_TEXT_MAX) {
    fail(`${path}.${key}`, `is longer than ${FLEET_PARKED_TEXT_MAX} code points`);
  }
  return value;
}

function parseParked(raw: unknown, path: string): FleetStatusParked {
  const o = object(raw, path);
  return {
    request_id: parkedText(o, "request_id", path),
    job: parkedText(o, "job", path),
    task_id: num(o, "task_id", path),
    owner_lane: parkedText(o, "owner_lane", path),
    host: parkedText(o, "host", path),
    reason: parkedText(o, "reason", path),
    since: text(o, "since", path),
    next_check_at: text(o, "next_check_at", path),
    urgent: bool(o, "urgent", path),
  };
}

/** Absent or null is the hub's "no parks reported yet" state; a present value
 * must be an array of at most FLEET_PARKED_MAX entries, and every entry must
 * match the wire shape. */
function parseParkedList(o: Record<string, unknown>, path: string): FleetStatusParked[] | null {
  const value = o.parked;
  if (value === undefined || value === null) return null;
  if (Array.isArray(value) && value.length > FLEET_PARKED_MAX) {
    fail(`${path}.parked`, `has more than ${FLEET_PARKED_MAX} entries`);
  }
  return list(value, `${path}.parked`, parseParked);
}

function parseSnapshot(raw: unknown, path: string): FleetStatusSnapshot {
  const o = object(raw, path);
  return {
    v: num(o, "v", path),
    at: text(o, "at", path),
    hosts: list(o.hosts, `${path}.hosts`, parseHost),
    quota: list(o.quota, `${path}.quota`, parseQuota),
    plan: list(o.plan, `${path}.plan`, parsePlan),
    parked: parseParkedList(o, path),
    parked_truncated: optionalBool(o, "parked_truncated", path),
  };
}

function parsePowerHost(raw: unknown, path: string): FleetStatusPowerHost {
  const o = object(raw, path);
  return {
    machine_id: text(o, "machine_id", path),
    laptop: bool(o, "laptop", path),
    power_source: text(o, "power_source", path),
    power_reported_at: optionalString(o, "power_reported_at", path),
    allow_on_battery: bool(o, "allow_on_battery", path),
    power_refusal: text(o, "power_refusal", path),
  };
}

function parsePower(raw: unknown, path: string): FleetStatusPower {
  const o = object(raw, path);
  return {
    ok: bool(o, "ok", path),
    error: optionalString(o, "error", path),
    hosts: list(o.hosts, `${path}.hosts`, parsePowerHost),
  };
}

function parseActiveJob(raw: unknown, path: string): FleetStatusActiveJob {
  const o = object(raw, path);
  const taskID = num(o, "task_id", path);
  if (!Number.isInteger(taskID) || taskID < 0) {
    fail(`${path}.task_id`, "is not a non-negative integer");
  }
  const state = text(o, "state", path);
  if (state !== "claimed" && state !== "spawned") {
    fail(`${path}.state`, "is not a live job state");
  }
  return {
    job_id: text(o, "job_id", path),
    task_id: taskID,
    task_title: text(o, "task_title", path),
    host: text(o, "host", path),
    role: text(o, "role", path),
    profile: text(o, "profile", path),
    model: text(o, "model", path),
    state,
    created_at: text(o, "created_at", path),
  };
}

function parseActiveJobs(o: Record<string, unknown>, path: string): FleetStatusActiveJob[] {
  const value = o.active_jobs;
  if (Array.isArray(value) && value.length > FLEET_ACTIVE_JOBS_MAX) {
    fail(`${path}.active_jobs`, `has more than ${FLEET_ACTIVE_JOBS_MAX} entries`);
  }
  return list(value, `${path}.active_jobs`, parseActiveJob);
}

export function parseFleetStatus(raw: unknown): FleetStatusResponse {
  const root = object(raw, "root");
  const snapshot = root.snapshot;
  return {
    snapshot: snapshot === null || snapshot === undefined ? null : parseSnapshot(snapshot, "root.snapshot"),
    updated_at: optionalText(root, "updated_at"),
    power: parsePower(root.power, "root.power"),
    active_jobs: parseActiveJobs(root, "root"),
    active_jobs_truncated: bool(root, "active_jobs_truncated", "root"),
    active_jobs_unavailable: optionalBool(root, "active_jobs_unavailable", "root"),
  };
}

export async function loadFleetStatus(): Promise<FleetStatusResponse> {
  const raw = await getJSON<unknown>("/ui/api/fleet-status");
  return parseFleetStatus(raw);
}

/** Failed battery-spawn write: status 0 is a network failure, otherwise the
 * console's error code (for example hub_unavailable or csrf_rejected). */
export class BatterySpawnError extends Error {
  readonly status: number;
  readonly code: string;
  constructor(status: number, code: string) {
    super(`battery spawn write failed: ${code}`);
    this.name = "BatterySpawnError";
    this.status = status;
    this.code = code;
  }
}

function parseBatterySpawn(raw: unknown, machine: string): BatterySpawnResult {
  const o = object(raw, "battery-spawn");
  const machineID = text(o, "machine_id", "battery-spawn");
  if (machineID !== machine) fail("battery-spawn.machine_id", "names another machine");
  return {
    machine_id: machineID,
    allow_on_battery: bool(o, "allow_on_battery", "battery-spawn"),
    changed: bool(o, "changed", "battery-spawn"),
  };
}

/** Sets one host's battery spawn switch through the console's operator write
 * path: the same origin and CSRF checks as the other console writes. */
export async function setBatterySpawn(machine: string, allow: boolean): Promise<BatterySpawnResult> {
  const csrf = readCsrfToken();
  if (!csrf) throw new BatterySpawnError(0, "missing_csrf");
  let response: Response;
  try {
    response = await fetch(`/ui/api/nodes/${encodeURIComponent(machine)}/battery-spawn`, {
      method: "POST",
      credentials: "same-origin",
      headers: { "Content-Type": "application/json", "X-CSRF-Token": csrf },
      body: JSON.stringify({ allow }),
    });
  } catch {
    throw new BatterySpawnError(0, "network");
  }
  const data: unknown = await response.json().catch(() => null);
  if (!response.ok) {
    const code =
      typeof data === "object" && data !== null && typeof (data as { error?: unknown }).error === "string"
        ? (data as { error: string }).error
        : "unknown";
    throw new BatterySpawnError(response.status, code);
  }
  return parseBatterySpawn(data, machine);
}
