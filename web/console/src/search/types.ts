// Global search wire types: GET /ui/api/search returns store.SearchResult rows
// with task keys (task ids as strings) and document keys.

export type SearchScope = "tasks" | "docs";

export type SearchResult = {
  scope: SearchScope;
  key: string;
  title: string;
  snippet: string;
  truncated?: boolean;
  partial?: boolean;
  timed_out?: boolean;
};

export type SearchResponse = {
  results: SearchResult[];
  truncated: boolean;
  partial: boolean;
};
