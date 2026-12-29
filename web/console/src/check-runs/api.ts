import { getJSON, HttpError } from "../shared/http";
import { fail, list, num, object, optionalText, parsePayload, text, type Fields } from "../shared/payload";
import type { CheckDrive, CheckFigure, CheckFinding, CheckRun, CheckRunDetailResponse, CheckRunsResponse } from "./types";

function optionalNum(o: Fields, key: string, path: string): number | undefined {
  return o[key] === null || o[key] === undefined ? undefined : num(o, key, path);
}

function drive(raw: unknown, path: string): CheckDrive {
  const o = object(raw, path);
  const verdict = text(o, "verdict", path);
  if (verdict !== "pass" && verdict !== "fail") return fail(`${path}.verdict`, "is not a verdict");
  return { name: text(o, "name", path), verdict, minutes: optionalNum(o, "minutes", path), note: optionalText(o, "note", path) };
}

function finding(raw: unknown, path: string): CheckFinding {
  const o: Fields = object(raw, path);
  const task = num(o, "task", path);
  if (!Number.isSafeInteger(task) || task < 1) return fail(`${path}.task`, "is not a task id");
  return {
    task,
    note: text(o, "note", path),
    title: text(o, "title", path),
    title_ko: optionalText(o, "title_ko", path),
    title_ko_stale: o.title_ko_stale === undefined ? false : typeof o.title_ko_stale === "boolean" ? o.title_ko_stale : fail(`${path}.title_ko_stale`, "is not a boolean"),
    state: text(o, "state", path),
  };
}

function figure(raw: unknown, path: string): CheckFigure {
  const o = object(raw, path);
  const previousRun = optionalNum(o, "previous_run", path);
  if (previousRun !== undefined && (!Number.isSafeInteger(previousRun) || previousRun < 1)) return fail(`${path}.previous_run`, "is not a run number");
  return {
    name: text(o, "name", path),
    value: num(o, "value", path),
    unit: optionalText(o, "unit", path),
    limit: optionalNum(o, "limit", path),
    note: optionalText(o, "note", path),
    previous: optionalNum(o, "previous", path),
    previous_run: previousRun,
    change: optionalNum(o, "change", path),
  };
}

function run(raw: unknown, path: string): CheckRun {
  const o = object(raw, path);
  const number = num(o, "number", path);
  if (!Number.isSafeInteger(number) || number < 1) return fail(`${path}.number`, "is not a run number");
  return {
    project: text(o, "project", path),
    number,
    started_at: text(o, "started_at", path),
    ended_at: optionalText(o, "ended_at", path),
    where: text(o, "where", path),
    head: text(o, "head", path),
    drives: list(o.drives, `${path}.drives`, drive),
    findings: o.findings === undefined ? [] : list(o.findings, `${path}.findings`, finding),
    figures: o.figures === undefined ? [] : list(o.figures, `${path}.figures`, figure),
    note: optionalText(o, "note", path),
  };
}

export function parseCheckRuns(raw: unknown): CheckRunsResponse {
  return parsePayload("check runs", () => {
    const root = object(raw, "root");
    return {
      as_of: text(root, "as_of", "root"),
      projects: list(root.projects, "root.projects", (v, p) => typeof v === "string" ? v : fail(p, "is not text")),
      project: text(root, "project", "root"),
      runs: list(root.runs, "root.runs", run),
    };
  });
}

export function parseCheckRunDetail(raw: unknown): CheckRunDetailResponse {
  return parsePayload("check run", () => {
    const root = object(raw, "root");
    return { as_of: text(root, "as_of", "root"), run: run(root.run, "root.run") };
  });
}

export async function loadCheckRuns(project: string): Promise<CheckRunsResponse> {
  const query = project ? `?project=${encodeURIComponent(project)}` : "";
  return parseCheckRuns(await getJSON<unknown>(`/ui/api/check-runs${query}`));
}

export async function loadCheckRun(project: string, number: number): Promise<{ found: true; payload: CheckRunDetailResponse } | { found: false }> {
  try {
    const payload = parseCheckRunDetail(await getJSON<unknown>(`/ui/api/check-runs/${encodeURIComponent(project)}/${number}`));
    return { found: true, payload };
  } catch (error) {
    if (error instanceof HttpError && error.status === 404) return { found: false };
    throw error;
  }
}
