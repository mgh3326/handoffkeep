// The console's global search client. Reads /ui/api/search through the shared
// fetch layer and validates the payload shape; a malformed answer throws so the
// dialog shows an error instead of an empty result list.

import { getJSON } from "../shared/http";
import type { SearchResponse, SearchResult, SearchScope } from "./types";

/** Search results shown per page; the server's own default and limit cap. */
export const SEARCH_LIMIT = 20;

function isScope(value: unknown): value is SearchScope {
  return value === "tasks" || value === "docs";
}

function optionalBool(value: unknown): boolean | undefined {
  if (value === undefined) return undefined;
  if (typeof value !== "boolean") throw new Error("malformed search result flag");
  return value;
}

function parseResult(value: unknown): SearchResult {
  if (typeof value !== "object" || value === null || Array.isArray(value))
    throw new Error("malformed search result");
  const fields = value as Record<string, unknown>;
  if (!isScope(fields.scope) || typeof fields.key !== "string" || fields.key === "" ||
    typeof fields.title !== "string" || typeof fields.snippet !== "string")
    throw new Error("malformed search result");
  if (fields.scope === "tasks" && !/^[1-9][0-9]{0,14}$/.test(fields.key))
    throw new Error("malformed task search key");
  return {
    scope: fields.scope,
    key: fields.key,
    title: fields.title,
    snippet: fields.snippet,
    truncated: optionalBool(fields.truncated),
    partial: optionalBool(fields.partial),
    timed_out: optionalBool(fields.timed_out),
  };
}

export function parseSearchResponse(value: unknown): SearchResponse {
  if (typeof value !== "object" || value === null || Array.isArray(value))
    throw new Error("malformed search response");
  const fields = value as Record<string, unknown>;
  if (!Array.isArray(fields.results) ||
    typeof fields.truncated !== "boolean" || typeof fields.partial !== "boolean")
    throw new Error("malformed search response");
  return {
    results: fields.results.map(parseResult),
    truncated: fields.truncated,
    partial: fields.partial,
  };
}

export async function fetchSearch(query: string): Promise<SearchResponse> {
  const params = new URLSearchParams({ q: query, scope: "all", limit: String(SEARCH_LIMIT) });
  const raw = await getJSON<unknown>(`/ui/api/search?${params.toString()}`);
  return parseSearchResponse(raw);
}
