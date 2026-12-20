// Global task/document search (hk 9478): Cmd+K / Ctrl+K from any page opens
// one dialog over GET /ui/api/search. The input debounces 250 ms, searches at
// two characters, groups results 작업 / 문서, and opens the focused row with
// ArrowUp/ArrowDown + Enter. Escape closes and restores the previous focus.

import { useCallback, useEffect, useRef, useState, type KeyboardEvent, type RefObject } from "react";
import { fetchSearch } from "./api";
import type { SearchResult } from "./types";
import "./search.css";

const DEBOUNCE_MS = 250;
const MIN_QUERY_LENGTH = 2;

type SearchState = {
  results: SearchResult[];
  truncated: boolean;
  partial: boolean;
  error: boolean;
  searched: boolean;
  pending: boolean;
};

const EMPTY_STATE: SearchState = {
  results: [],
  truncated: false,
  partial: false,
  error: false,
  searched: false,
  pending: false,
};

function docHref(key: string): string {
  return `/ui/doc/${key.split("/").map(encodeURIComponent).join("/")}`;
}

/** The console URL for one search hit: task key is the task id, document key
 * is the document path (each segment encoded as the doc viewer expects). */
export function searchResultHref(result: SearchResult): string {
  return result.scope === "tasks"
    ? `/ui/tasks/${encodeURIComponent(result.key)}`
    : docHref(result.key);
}

function optionId(index: number): string {
  return `hk-search-option-${index}`;
}

type GlobalSearchProps = {
  /** Test seam; production assigns the tab to the URL. */
  navigate?: (href: string) => void;
};

export function GlobalSearch({ navigate = (href: string) => window.location.assign(href) }: GlobalSearchProps) {
  const [open, setOpen] = useState(false);
  const previousFocus = useRef<HTMLElement | null>(null);
  const inputRef = useRef<HTMLInputElement>(null);

  useEffect(() => {
    const onKey = (event: globalThis.KeyboardEvent) => {
      if (event.isComposing) return;
      if (open && (event.metaKey || event.ctrlKey) && event.shiftKey && !event.altKey && event.key.toLowerCase() === "k") {
        event.preventDefault();
        event.stopPropagation();
        return;
      }
      if (!(event.metaKey || event.ctrlKey) || event.altKey || event.shiftKey || event.key.toLowerCase() !== "k") return;
      event.preventDefault();
      event.stopPropagation();
      if (open) {
        inputRef.current?.focus();
        return;
      }
      const active = document.activeElement;
      previousFocus.current = active instanceof HTMLElement ? active : null;
      setOpen(true);
    };
    window.addEventListener("keydown", onKey, true);
    return () => window.removeEventListener("keydown", onKey, true);
  }, [open]);

  useEffect(() => {
    if (open) inputRef.current?.focus();
  }, [open]);

  const close = useCallback(() => {
    setOpen(false);
    const target = previousFocus.current;
    previousFocus.current = null;
    if (target && target.isConnected) target.focus();
  }, []);

  if (!open) return null;
  return <SearchDialog inputRef={inputRef} onClose={close} navigate={navigate} />;
}

function SearchDialog({ inputRef, onClose, navigate }: {
  inputRef: RefObject<HTMLInputElement>;
  onClose: () => void;
  navigate: (href: string) => void;
}) {
  const [query, setQuery] = useState("");
  const [state, setState] = useState<SearchState>(EMPTY_STATE);
  const [active, setActive] = useState(0);
  const request = useRef(0);
  const activeOptionRef = useRef<HTMLButtonElement>(null);

  useEffect(() => {
    const q = query.trim();
    const sequence = ++request.current;
    if (Array.from(q).length < MIN_QUERY_LENGTH) {
      setState(EMPTY_STATE);
      setActive(0);
      return;
    }
    setState(EMPTY_STATE);
    setActive(0);
    const timer = window.setTimeout(() => {
      setState(current => ({ ...current, pending: true }));
      void fetchSearch(q)
        .then(response => {
          if (request.current !== sequence) return;
          setState({
            results: response.results,
            truncated: response.truncated,
            partial: response.partial,
            error: false,
            searched: true,
            pending: false,
          });
          setActive(0);
        })
        .catch(() => {
          if (request.current !== sequence) return;
          setState({ ...EMPTY_STATE, error: true, searched: true });
        });
    }, DEBOUNCE_MS);
    return () => {
      window.clearTimeout(timer);
      if (request.current === sequence) request.current += 1;
    };
  }, [query]);

  useEffect(() => {
    const onKey = (event: globalThis.KeyboardEvent) => {
      if (event.key !== "Escape" || event.defaultPrevented || event.isComposing) return;
      event.preventDefault();
      onClose();
    };
    document.addEventListener("keydown", onKey);
    return () => document.removeEventListener("keydown", onKey);
  }, [onClose]);

  let cursor = 0;
  const groups = (["tasks", "docs"] as const).map(scope => {
    const items = state.results
      .filter(result => result.scope === scope)
      .map(result => ({ result, index: cursor++ }));
    return { scope, title: scope === "tasks" ? "작업" : "문서", items };
  }).filter(group => group.items.length > 0);
  const flat = groups.flatMap(group => group.items.map(item => item.result));
  const activeIndex = flat.length === 0 ? -1 : Math.min(active, flat.length - 1);
  const activeResult = activeIndex >= 0 ? flat[activeIndex] : null;

  useEffect(() => {
    activeOptionRef.current?.scrollIntoView?.({ block: "nearest" });
  }, [activeIndex, flat.length]);

  const openResult = (result: SearchResult) => {
    const href = searchResultHref(result);
    onClose();
    navigate(href);
  };

  const onInputKeyDown = (event: KeyboardEvent<HTMLInputElement>) => {
    if (event.nativeEvent.isComposing) return;
    if (event.key === "ArrowDown" || event.key === "ArrowUp") {
      if (flat.length === 0) return;
      event.preventDefault();
      event.stopPropagation();
      const delta = event.key === "ArrowDown" ? 1 : -1;
      setActive(current => {
        const base = current >= 0 && current < flat.length ? current : 0;
        return (base + delta + flat.length) % flat.length;
      });
      return;
    }
    if (event.key === "Enter") {
      if (!activeResult) return;
      event.preventDefault();
      event.stopPropagation();
      openResult(activeResult);
    }
  };

  const onDialogKeyDown = (event: KeyboardEvent<HTMLDivElement>) => {
    if (event.key === "Tab") {
      event.preventDefault();
      inputRef.current?.focus();
    }
  };

  return (
    <div
      className="hk-search-backdrop"
      onMouseDown={event => {
        if (event.target === event.currentTarget) onClose();
      }}
    >
      <div
        className="hk-search-dialog"
        role="dialog"
        aria-modal="true"
        aria-label="전역 검색"
        onKeyDown={onDialogKeyDown}
      >
        <label className="hk-search-label" htmlFor="hk-search-input">검색</label>
        <input
          id="hk-search-input"
          ref={inputRef}
          className="hk-search-input"
          type="text"
          role="combobox"
          aria-label="검색"
          aria-expanded={flat.length > 0}
          aria-controls={flat.length > 0 ? "hk-search-results" : undefined}
          aria-activedescendant={activeResult ? optionId(activeIndex) : undefined}
          aria-autocomplete="list"
          autoComplete="off"
          placeholder="작업·문서 검색 (2자 이상)"
          value={query}
          onChange={event => setQuery(event.target.value)}
          onKeyDown={onInputKeyDown}
        />
        {state.error && (
          <p className="hk-search-alert" role="alert">검색하지 못했습니다. 잠시 후 다시 시도하세요.</p>
        )}
        {state.pending && <p className="hk-search-status" role="status">검색 중…</p>}
        {!state.error && !state.pending && state.searched && flat.length === 0 && (
          <p className="hk-search-status">검색 결과가 없습니다.</p>
        )}
        {flat.length > 0 && (
          <div id="hk-search-results" className="hk-search-results" role="listbox" aria-label="검색 결과">
            {groups.map(group => (
              <div
                key={group.scope}
                className="hk-search-group"
                role="group"
                aria-labelledby={`hk-search-group-${group.scope}`}
              >
                <h2 id={`hk-search-group-${group.scope}`} className="hk-search-group-title">{group.title}</h2>
                {group.items.map(item => (
                  <button
                    key={item.index}
                    ref={item.index === activeIndex ? activeOptionRef : undefined}
                    type="button"
                    role="option"
                    id={optionId(item.index)}
                    className="hk-search-option"
                    aria-selected={item.index === activeIndex}
                    tabIndex={-1}
                    onMouseDown={event => event.preventDefault()}
                    onMouseEnter={() => setActive(item.index)}
                    onClick={() => openResult(item.result)}
                  >
                    <span className="hk-search-option-title">
                      {item.result.scope === "tasks" && (
                        <span className="hk-search-option-id">#{item.result.key}</span>
                      )}{" "}
                      {item.result.title}
                    </span>
                    {item.result.snippet && item.result.snippet !== item.result.title && (
                      <span className="hk-search-option-snippet">{item.result.snippet}</span>
                    )}
                  </button>
                ))}
              </div>
            ))}
          </div>
        )}
        {state.truncated && <p className="hk-search-note">결과가 더 있습니다</p>}
        {state.partial && <p className="hk-search-note">일부 검색 소스가 시간 초과되었습니다.</p>}
      </div>
    </div>
  );
}
