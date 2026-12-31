import { getJSON } from "../shared/http";
import { fail, bool, list, num, object, optionalText, parsePayload, text, type Fields } from "../shared/payload";
import type { WebBuild, WebBuildGameResponse, WebBuildKind, WebBuildState, WebBuildsResponse } from "./types";

const STATES: readonly WebBuildState[] = ["first", "agent_review", "fixing", "your_turn", "done", "down"];
const KINDS: readonly WebBuildKind[] = ["trial", "review", "release_candidate"];
const REPO = /^[A-Za-z0-9_.-]+\/[A-Za-z0-9_.-]+$/;
const COMMIT = /^[0-9a-f]{7,64}$/;

function build(raw: unknown, path: string): WebBuild {
  const o: Fields = object(raw, path);
  const id = num(o, "id", path);
  if (!Number.isSafeInteger(id) || id < 1) return fail(`${path}.id`, "is not a row id");
  const taskId = num(o, "task_id", path);
  if (!Number.isSafeInteger(taskId) || taskId < 1) return fail(`${path}.task_id`, "is not a task id");
  const state = text(o, "state", path);
  if (!STATES.includes(state as WebBuildState)) return fail(`${path}.state`, "is not a web build state");
  const kind = text(o, "kind", path);
  if (!KINDS.includes(kind as WebBuildKind)) return fail(`${path}.kind`, "is not a web build kind");
  const repo = text(o, "repo", path);
  if (!REPO.test(repo)) return fail(`${path}.repo`, "is not a repository");
  const commit = text(o, "commit_sha", path);
  if (!COMMIT.test(commit)) return fail(`${path}.commit_sha`, "is not a commit");
  const previous = o.previous_id === undefined ? undefined : num(o, "previous_id", path);
  return {
    id,
    game: text(o, "game", path),
    name: text(o, "name", path),
    version: text(o, "version", path),
    kind: kind as WebBuildKind,
    repo,
    commit_sha: commit,
    commit_url: text(o, "commit_url", path),
    task_id: taskId,
    host: text(o, "host", path),
    has_address: bool(o, "has_address", path),
    created_at: text(o, "created_at", path),
    expires_at: optionalText(o, "expires_at", path),
    expired: bool(o, "expired", path),
    state: state as WebBuildState,
    state_changed_at: text(o, "state_changed_at", path),
    changes: text(o, "changes", path),
    previous_id: previous,
    created_by: text(o, "created_by", path),
    updated_by: text(o, "updated_by", path),
  };
}

function builds(root: Fields, path: string): WebBuild[] {
  return list(root.builds, `${path}.builds`, build);
}

export function parseWebBuilds(raw: unknown): WebBuildsResponse {
  return parsePayload("web builds", () => {
    const root = object(raw, "root");
    return { as_of: text(root, "as_of", "root"), builds: builds(root, "root") };
  });
}

export function parseWebBuildGame(raw: unknown): WebBuildGameResponse {
  return parsePayload("web build game", () => {
    const root = object(raw, "root");
    const next = root.next_after;
    const nextAfter = next === null || next === undefined ? null : num(root, "next_after", "root");
    return { as_of: text(root, "as_of", "root"), builds: builds(root, "root"), next_after: nextAfter };
  });
}

/** Each game's newest row, newest first. */
export async function loadWebBuilds(): Promise<WebBuildsResponse> {
  return parseWebBuilds(await getJSON<unknown>("/ui/api/web-builds"));
}

/** One game's rows, newest first: the first page, or the page after `after`. */
export async function loadWebBuildGame(game: string, after?: number): Promise<WebBuildGameResponse> {
  const cursor = after === undefined ? "" : `&after=${after}`;
  return parseWebBuildGame(await getJSON<unknown>(`/ui/api/web-builds?game=${encodeURIComponent(game)}${cursor}`));
}
