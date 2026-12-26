import { TranslationIndicator, translationAction, useShowOriginal } from "../shared/translation";
import { useCallback, useEffect, useRef, useState, type ReactNode } from "react";
import { Icon } from "../shared/Icon";
import { readStored, writeStored } from "../shared/storage";
import { Chip } from "../shared/ui/Chip";
import { Mono } from "../shared/ui/Mono";
import { usePoll } from "../shared/usePoll";
import { loadList } from "./api";
import { DecisionChip, sourceLabel, stateChip } from "./DecisionChip";
import { DecisionPage } from "./DecisionPage";
import {
  formatRemaining,
  groupDecisions,
  parseQuestion,
  summarizeQuestion,
  urgency,
  type GroupKey,
} from "./format";
import type { DecisionRecord, Tab } from "./types";
import "./decisions.css";
import { formatAgeShort, formatMinuteKST } from "../shared/time";
const tabs: { id: Tab; label: string }[] = [
  { id: "open", label: "열림" },
  { id: "overdue", label: "기한 경과" },
  { id: "answered", label: "답변 기록" },
  { id: "cleanup", label: "정리 필요" },
];
const groupLabels: Record<GroupKey, string> = {
  urgent: "먼저 답할 것",
  unseen: "새 항목",
  rest: "그 밖에",
};
const seenKey = "hk-console:decisions-seen";
function initialTab(): Tab {
  const tab = new URLSearchParams(location.search).get("tab");
  return tabs.find((x) => x.id === tab)?.id ?? "open";
}
function readSeen(): Record<string, number> {
  try {
    const v: unknown = JSON.parse(readStored(seenKey) ?? "{}");
    if (
      typeof v === "object" &&
      v !== null &&
      !Array.isArray(v) &&
      Object.values(v).every((x) => typeof x === "number")
    )
      return v as Record<string, number>;
  } catch {
    /* no saved set */
  }
  return {};
}
function itemState(x: DecisionRecord): string {
  return (
    x.request_state || (x.status === "open" && x.overdue ? "overdue" : x.status)
  );
}
/** One line of guidance per tab, and where to go next. */
const empty: Record<Tab, { text: string; next: Tab; nextLabel: string }> = {
  open: { text: "답할 결정이 없어요", next: "answered", nextLabel: "답변 기록 보기" },
  overdue: { text: "기한이 지난 결정이 없어요", next: "open", nextLabel: "열린 결정 보기" },
  answered: { text: "아직 답변한 결정이 없어요", next: "open", nextLabel: "열린 결정 보기" },
  cleanup: { text: "정리할 요청이 없어요", next: "open", nextLabel: "열린 결정 보기" },
};
const plainClick = (e: React.MouseEvent) =>
  !e.metaKey && !e.ctrlKey && !e.shiftKey && !e.altKey && e.button === 0;
export function DecisionList() {
  const showOriginal = useShowOriginal();
  const [originalItems, setOriginalItems] = useState<Record<number, boolean>>({});
  useEffect(() => setOriginalItems({}), [showOriginal]);
  const [tab, setTab] = useState<Tab>(initialTab);
  const [selected, setSelected] = useState<string | null>(() =>
    readStored("hk-decisions:selected", sessionStorage),
  );
  const [wide, setWide] = useState(
    () => matchMedia("(min-width: 1024px)").matches,
  );
  const [seen, setSeen] = useState(readSeen);
  const currentTabRef = useRef<HTMLAnchorElement>(null);
  const [refresh, setRefresh] = useState(0);
  const load = useCallback(() => loadList(tab), [tab, refresh]);
  const { data, failed, at } = usePoll(load, 60_000);
  useEffect(() => {
    const onChange = () => setRefresh((value) => value + 1);
    window.addEventListener("hk-task-changed", onChange);
    return () => window.removeEventListener("hk-task-changed", onChange);
  }, []);
  useEffect(() => {
    const saved = readStored("hk-decisions:scroll", sessionStorage);
    if (saved !== null && Number.isFinite(Number(saved)))
      window.scrollTo(0, Number(saved));
  }, []);
  useEffect(() => {
    const m = matchMedia("(min-width: 1024px)");
    const change = () => setWide(m.matches);
    m.addEventListener("change", change);
    return () => m.removeEventListener("change", change);
  }, []);
  useEffect(() => {
    const back = () => {
      setTab(initialTab());
      const match = /^\/ui\/decisions\/([1-9][0-9]*)$/.exec(location.pathname);
      setSelected(
        match?.[1] ?? readStored("hk-decisions:selected", sessionStorage),
      );
      const y = Number(readStored("hk-decisions:scroll", sessionStorage));
      if (Number.isFinite(y)) window.scrollTo(0, y);
    };
    window.addEventListener("popstate", back);
    return () => window.removeEventListener("popstate", back);
  }, []);
  const chooseTab = (t: Tab) => {
    setTab(t);
    history.pushState(null, "", `/ui/decisions?tab=${t}`);
  };
  const choose = (id: number, event: React.MouseEvent<HTMLAnchorElement>) => {
    writeStored("hk-decisions:scroll", String(window.scrollY), sessionStorage);
    writeStored("hk-decisions:selected", String(id), sessionStorage);
    if (
      wide &&
      !event.metaKey &&
      !event.ctrlKey &&
      !event.shiftKey &&
      !event.altKey
    ) {
      event.preventDefault();
      setSelected(String(id));
      history.pushState(null, "", `/ui/decisions/${id}?tab=${tab}`);
    }
  };
  // Only this tab's response: the previous tab's rows never show under it.
  const loaded = data?.tab === tab;
  const items = loaded ? data.items : [];
  const now = data?.generated_at ?? "";
  const markSeen = () => {
    const next = { ...seen };
    items.forEach((x) => {
      next[String(x.id)] = x.revision;
    });
    setSeen(next);
    writeStored(seenKey, JSON.stringify(next));
    // The button unmounts with the last unmarked row, so focus lands on the
    // current tab link instead of falling to the page. The button may sit far
    // down the list, so the focus must not scroll the reader back to the top.
    currentTabRef.current?.focus({ preventScroll: true });
  };
  const hasNew = items.some((x) => seen[String(x.id)] === undefined);
  const hasChanged = items.some((x) => {
    const marked = seen[String(x.id)];
    return marked !== undefined && marked !== x.revision;
  });
  const markAllButton = hasNew || hasChanged ? (
    <button type="button" className="hk-button" onClick={markSeen}>
      모두 확인
    </button>
  ) : null;
  const counts = data?.counts;
  // Only the open tab is grouped; the others keep the server's order.
  const groups = tab === "open" ? groupDecisions(items, now, seen) : null;
  const buttonInHeading = groups?.some((group) => group.key === "unseen") ?? false;
  const row = (x: DecisionRecord, inUnseenGroup: boolean) => {
    const marked = seen[String(x.id)];
    const isNew = marked === undefined;
    const state = itemState(x);
    const age = formatAgeShort(now, x.created_at);
    const urgent = urgency(x, now);
    const remaining = x.status === "open" && urgent !== "overdue" && x.due_at ? formatRemaining(now, x.due_at) : null;
    const due: ReactNode =
      urgent === "overdue" || state === "overdue" ? (
        <DecisionChip {...stateChip("overdue")} />
      ) : remaining ? (
        <DecisionChip group="input" label={`기한 ${remaining} 남음`} />
      ) : null;
    const newChip = isNew && !inUnseenGroup;
    const translated = translationAction.applicable(x.question_ko, x.question_ko_stale);
    const question = translated ? x.question_ko ?? x.question : x.question;
    return (
      <div key={x.id} className="decision-item">
        <div className="decision-translation-row">
          <a
            href={`/ui/decisions/${x.id}?tab=${tab}`}
            className={`decision-row${isNew ? " decision-row--new" : ""}${urgent ? ` decision-row--${urgent}` : ""}`}
            aria-current={selected === String(x.id) ? "true" : undefined}
            onClick={(event) => choose(x.id, event)}
          >
            <span className="decision-row-main">
              {(due || newChip) && (
                <span className="hk-chips">
                  {due}
                  {newChip && <DecisionChip group="neutral" label="새 항목" />}
                </span>
              )}
              <span className="decision-row-title">
                {isNew && <span className="hk-sr-only">안 읽음 </span>}
                <Mono className="decision-id">#{x.id}</Mono>{" "}
                <span className="decision-summary">
                  {summarizeQuestion(parseQuestion(question).heading)}
                  {x.question_ko_stale && <small className="hk-translation-stale"> 갱신 필요</small>}
                </span>
              </span>
              <span className="hk-chips">
                <span className="hk-chip hk-chip--neutral" data-chip="source">
                  {sourceLabel(x.source)}
                </span>
                {state !== "open" && state !== "overdue" && <DecisionChip {...stateChip(state)} />}
                {!isNew && marked !== x.revision && <DecisionChip group="neutral" label="새 revision" />}
                {x.lane && <Chip kind="lane" lane={x.lane} />}
                {age && (
                  <time
                    className="decision-age"
                    dateTime={x.created_at}
                    title={formatMinuteKST(x.created_at) ?? undefined}
                  >
                    {age}
                  </time>
                )}
              </span>
            </span>
          </a>
          {translated && (
            <>
              <TranslationIndicator
                expanded={originalItems[x.id] ?? showOriginal}
                onChange={(expanded) => setOriginalItems((all) => ({ ...all, [x.id]: expanded }))}
              />
              {(originalItems[x.id] ?? showOriginal) && <span className="hk-original-text">{x.question}</span>}
            </>
          )}
        </div>
        {x.superseded_record_id && (
          <a className="decision-superseded" href={`/ui/decisions/${x.superseded_record_id}`}>
            대체 요청 {x.superseded_by}
          </a>
        )}
      </div>
    );
  };
  return (
    <div className="decision-list-layout">
      <section className="decision-list">
        <h1>결정</h1>
        <div className="decision-toolbar">
          <nav aria-label="결정 탭" className="decision-tabs">
            {tabs.map((x) => {
              const count = x.id === "open" || x.id === "overdue" ? counts?.[x.id] : undefined;
              return (
                <a
                  key={x.id}
                  ref={x.id === tab ? currentTabRef : undefined}
                  href={`/ui/decisions?tab=${x.id}`}
                  className="decision-tab"
                  data-tab={x.id}
                  aria-current={tab === x.id ? "page" : undefined}
                  onClick={(event) => {
                    if (!plainClick(event)) return;
                    event.preventDefault();
                    chooseTab(x.id);
                  }}
                >
                  {x.label}
                  {count !== undefined && (
                    <span className="decision-tab-count" data-zero={count === 0 ? "true" : undefined}>
                      {count}
                    </span>
                  )}
                </a>
              );
            })}
          </nav>
        </div>
        {failed && !loaded && (
          <p role="alert" className="decision-note">
            불러오지 못함
          </p>
        )}
        {failed && loaded && (
          <p className="decision-note">
            마지막 확인 {formatMinuteKST(at ? new Date(at).toISOString() : data.generated_at)}
          </p>
        )}
        {loaded && data.truncated && (
          <p className="decision-note">{items.length}건만 로드</p>
        )}
        {loaded && !data.truncated && !items.length && (
          <div className="decision-empty">
            <Icon name="check" className="decision-empty-icon" />
            <p className="decision-empty-text">{empty[tab].text}</p>
            <a
              href={`/ui/decisions?tab=${empty[tab].next}`}
              onClick={(event) => {
                if (!plainClick(event)) return;
                event.preventDefault();
                chooseTab(empty[tab].next);
              }}
            >
              {empty[tab].nextLabel}
            </a>
          </div>
        )}
        {!buttonInHeading && markAllButton && (
          <div className="decision-seen-row">{markAllButton}</div>
        )}
        {/* Headings and rows are siblings in one keyed list, so a row that
            changes group keeps its element, and with it the focus. */}
        {groups
          ? groups.flatMap((group) => [
              <div key={`group-${group.key}`} className="decision-group-head" data-group={group.key}>
                <h2 className="decision-group-title">
                  {groupLabels[group.key]} <span className="decision-group-count">{group.items.length}</span>
                </h2>
                {group.key === "unseen" && markAllButton}
              </div>,
              ...group.items.map((x) => row(x, group.key === "unseen")),
            ])
          : items.map((x) => row(x, false))}
      </section>
      {wide && selected ? (
        <aside className="decision-panel">
          <DecisionPage key={selected} id={selected} />
        </aside>
      ) : wide && loaded && !failed && items.length > 0 ? (
        <aside className="decision-panel">
          <p className="decision-panel-hint">왼쪽에서 결정을 고르면 여기에 열립니다.</p>
        </aside>
      ) : null}
    </div>
  );
}
