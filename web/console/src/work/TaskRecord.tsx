import { TranslatedText } from "../shared/translation";
import { useCallback, useEffect, useRef, useState, type FormEvent, type ReactNode } from "react";
import { CommentWriteError, fetchTaskDetail, fetchTaskComments, fetchTaskAttachments, fetchReferencedAttachments, HttpError, postTaskComment, readCsrfToken, taskActionMessage, type ReferencedAttachments } from "../shared/boardApi";
import type { BoardAttachment, BoardComment, BoardDetail, WorkChange, WorkDocument } from "../shared/boardTypes";
import { stateLabel } from "../shared/states";
import { readStored, STORAGE_KEYS, writeStored } from "../shared/storage";
import { formatAge, formatMinuteKST } from "../shared/time";
import { eventText } from "../shared/timeline";
import { TaskActions } from "../shared/actions/TaskActions";
import { JobRunView } from "./JobRunView";
import { MarkdownBody } from "./MarkdownBody";
import { SpawnBlock } from "../shared/SpawnBlock";
import { TaskAttachments } from "./TaskAttachments";
import { ReferencedFiles } from "./ReferencedFiles";
import "./work.css";

const TIMELINE_LIMIT = 20;
const LARGE_SECTION_THRESHOLD = 5;
// These sections start closed on a task that holds more than five items; the
// user's own open/closed choice overrides that default on every task.
const CLOSED_WHEN_LARGE: Record<string, true> = { "출처": true, "문서": true, "작업 실행": true };

/** A span in the console's age units (formatAge); an unknown span is "—". */
function duration(start?: string | null, end?: string | null): string {
  if (!start) return "—";
  const ms = (end ? Date.parse(end) : Date.now()) - Date.parse(start);
  if (!Number.isFinite(ms)) return "—";
  return formatAge(ms / 1000);
}

/** One change of the 변경 line: its PR, then only the values the change has,
 * joined by " · ". */
function ChangeLine({ change: c }: { change: WorkChange }) {
  const parts = [
    c.state,
    c.head_sha ? c.head_sha.slice(0, 7) : null,
    c.merged_at ? formatMinuteKST(c.merged_at) : null,
    c.hold_reason || null,
    c.depends_on_change_id ? `depends on #${c.depends_on_change_id} ${c.depends_on_state || ""}`.trimEnd() : null,
  ].filter((part): part is string => Boolean(part));
  return (
    <p>
      <a href={c.pr}>{c.pr}</a>
      {parts.map((part, index) => <span key={index}> · {part}</span>)}
    </p>
  );
}

function readSectionPrefs(): Record<string, boolean> {
  try {
    const parsed: unknown = JSON.parse(readStored(STORAGE_KEYS.taskSections) ?? "{}");
    if (!parsed || typeof parsed !== "object" || Array.isArray(parsed)) return {};
    const prefs: Record<string, boolean> = {};
    for (const [title, value] of Object.entries(parsed)) {
      if (typeof value === "boolean") prefs[title] = value;
    }
    return prefs;
  } catch {
    return {};
  }
}

function docHref(key: string): string {
  return `/ui/doc/${key.split("/").map(encodeURIComponent).join("/")}`;
}

function DocRow({ doc, reference = false }: { doc: WorkDocument; reference?: boolean }) {
  return <p><a href={docHref(doc.key)}>{doc.key}</a> · {doc.kind} · {reference ? "참조" : doc.origin_class || "미분류"}</p>;
}

/** Documents grouped by the first path segment of their key; groups are
 * sorted by name and each keeps the server's order inside the group. */
function groupDocuments(documents: WorkDocument[]): [string, WorkDocument[]][] {
  const groups = new Map<string, WorkDocument[]>();
  for (const doc of documents) {
    const name = doc.key.split("/")[0] || doc.key;
    const list = groups.get(name);
    if (list) list.push(doc);
    else groups.set(name, [doc]);
  }
  return [...groups.entries()].sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0));
}

type SectionSpec = {
  title: string;
  count?: number;
  truncated?: boolean;
  children: ReactNode;
};

function Section({ id, title, count, truncated, open, onOpenChange, children }: {
  id: string;
  title: string;
  count?: number;
  truncated?: boolean;
  open: boolean;
  onOpenChange: (open: boolean) => void;
  children: ReactNode;
}) {
  return (
    <section className="work-section">
      <details className="work-section-disclosure" open={open}>
        <summary
          className="work-section-summary"
          onClick={event => {
            // Drive the controlled disclosure from the click so the choice is
            // stored and survives re-renders and task switches.
            event.preventDefault();
            onOpenChange(!open);
          }}
        >
          <h2 id={id}>{title} {truncated && <small>100+</small>}</h2>
          {count !== undefined && <span className="work-section-count">{count}건</span>}
        </summary>
        {children}
      </details>
    </section>
  );
}

function commentErrorMessage(error: unknown): string {
  if (error instanceof CommentWriteError) {
    const message = taskActionMessage(error.code);
    return message === "저장하지 못했습니다." && error.code !== "" ? `${message} (${error.code})` : message;
  }
  return "저장하지 못했습니다. 잠시 후 다시 시도하세요.";
}

/** Adds a comment to the task's timeline. The button waits while a write is
 * in flight or the text is blank; a failed write keeps the text so it can be
 * retried after the error is read. */
function CommentForm({ id, onPosted }: { id: number; onPosted: () => void }) {
  const [text, setText] = useState("");
  const [sending, setSending] = useState(false);
  const [error, setError] = useState("");
  const submit = async (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (sending || text.trim() === "") return;
    const csrf = readCsrfToken();
    if (!csrf) {
      setError(taskActionMessage("missing_csrf"));
      return;
    }
    setSending(true);
    setError("");
    try {
      await postTaskComment(id, text, csrf);
      setText("");
      onPosted();
    } catch (err) {
      setError(commentErrorMessage(err));
    } finally {
      setSending(false);
    }
  };
  return (
    <form className="work-comment-form" onSubmit={event => void submit(event)}>
      <label htmlFor={`work-comment-${id}`}>코멘트</label>
      <textarea id={`work-comment-${id}`} className="hk-input" value={text} onChange={event => setText(event.target.value)} disabled={sending} />
      <button type="submit" className="hk-button hk-button--primary" disabled={sending || text.trim() === ""}>
        {sending ? "등록 중" : "코멘트 등록"}
      </button>
      {error && <p role="alert">{error}</p>}
    </form>
  );
}

export function TaskRecord({ id }: { id: number }) {
  const [comments, setComments] = useState<BoardComment[]>([]);
  const [attachments, setAttachments] = useState<BoardAttachment[]>([]);
  const [attachmentsLoaded, setAttachmentsLoaded] = useState(false);
  const [attachmentsTruncated, setAttachmentsTruncated] = useState(false);
  const [attachmentsError, setAttachmentsError] = useState(false);
  // null until the read settles; a failed read is referencedError, never empty.
  const [referenced, setReferenced] = useState<ReferencedAttachments | null>(null);
  const [referencedError, setReferencedError] = useState(false);
  const [commentsError, setCommentsError] = useState(false);
  const [data, setData] = useState<BoardDetail | null>(null);
  const [error, setError] = useState<number | null>(null);
  const [attempt, setAttempt] = useState(0);
  const [sectionPrefs, setSectionPrefs] = useState<Record<string, boolean>>(readSectionPrefs);
  const [timelineExpanded, setTimelineExpanded] = useState(false);
  const loadedID = useRef(0);
  const sectionsRef = useRef<{ id: string; title: string }[]>([]);
  const hashOpenedFor = useRef<number | null>(null);

  const setSectionOpen = useCallback((title: string, open: boolean) => {
    setSectionPrefs(old => {
      if (old[title] === open) return old;
      const next = { ...old, [title]: open };
      writeStored(STORAGE_KEYS.taskSections, JSON.stringify(next));
      return next;
    });
  }, []);

  useEffect(() => {
    let active = true;
    // A refresh after a write keeps the record mounted (focus, comments and
    // timeline stay); only a different task clears it.
    if (loadedID.current !== id) {
      loadedID.current = id;
      setData(null); setComments([]); setCommentsError(false); setAttachments([]);
      setTimelineExpanded(false);
      hashOpenedFor.current = null;
    }
    setCommentsError(false);
    setError(null);
    setAttachmentsLoaded(false); setAttachmentsTruncated(false); setAttachmentsError(false);
    setReferenced(null); setReferencedError(false);
    void fetchTaskDetail(id).then(value => { if (active) setData(value); }).catch((e: unknown) => { if (active) setError(e instanceof HttpError ? e.status : 500); });
    void fetchTaskComments(id).then(result => { if (active) setComments(result.comments); }).catch(() => { if (active) setCommentsError(true); });
    void fetchTaskAttachments(id).then(result => { if (active) { setAttachments(result.attachments); setAttachmentsTruncated(result.truncated); setAttachmentsError(false); setAttachmentsLoaded(true); } }).catch(() => { if (active) { setAttachmentsTruncated(false); setAttachmentsError(true); setAttachmentsLoaded(true); } });
    void fetchReferencedAttachments(id).then(result => { if (active) setReferenced(result); }).catch(() => { if (active) setReferencedError(true); });
    return () => { active = false; };
  }, [id, attempt]);

  // A hash link to a section opens it even when its default is closed. A
  // detail refresh must not reopen a section the user closed under the same
  // hash, so the initial hash applies once per task.
  const openHashTarget = useCallback(() => {
    const hash = window.location.hash.slice(1);
    const target = sectionsRef.current.find(section => section.id === hash);
    if (target) setSectionOpen(target.title, true);
  }, [setSectionOpen]);
  useEffect(() => {
    window.addEventListener("hashchange", openHashTarget);
    return () => window.removeEventListener("hashchange", openHashTarget);
  }, [openHashTarget]);
  useEffect(() => {
    if (!data || hashOpenedFor.current === id) return;
    hashOpenedFor.current = id;
    openHashTarget();
  }, [data, id, openHashTarget]);

  if (error === 404) return <p>#{id} 없음</p>;
  if (error !== null) return <p role="alert">불러오지 못함 <button onClick={() => setAttempt(n => n + 1)}>다시 시도</button></p>;
  if (!data) return <p role="status">Loading…</p>;
  const { task, origins, documents, changes, jobs } = data;
  // Documents this task cites by reference (hk 6125), listed after its bindings.
  const docRefs = data.doc_refs ?? [];
  const timeline = [
    ...data.events.map(event => ({ key: `e${event.id}`, at: event.at, actor: event.by, text: eventText(event), comment: null as BoardComment | null })),
    ...comments.map(comment => ({ key: `c${comment.id}`, at: comment.created_at, actor: comment.author, text: null as string | null, comment })),
  ].sort((a, b) => Date.parse(a.at) - Date.parse(b.at));
  const hiddenTimeline = !timelineExpanded && timeline.length > TIMELINE_LIMIT ? timeline.length - TIMELINE_LIMIT : 0;
  const visibleTimeline = hiddenTimeline > 0 ? timeline.slice(-TIMELINE_LIMIT) : timeline;
  const docGroups = groupDocuments(documents);
  const docCount = documents.length + docRefs.length;

  const specs: SectionSpec[] = [];
  if (data.body) specs.push({ title: "본문", children: <MarkdownBody original={data.body} korean={data.body_ko} stale={data.body_ko_stale} /> });
  if (data.orders?.length) specs.push({ title: "진행 지시", count: data.orders.length, children: <ul>{data.orders.map(order =>
    <li key={order.id}>{order.words}{order.target_service && <span> · 실행 서비스: {order.target_service}</span>}</li>
  )}</ul> });
  specs.push({ title: "종료 근거", children: task.refs.closure ? <p>{task.refs.closure.type} · {task.refs.closure.evidence}</p> : ["merged", "deployed", "completed", "dropped", "duplicate", "canceled"].includes(task.state) ? <p>종결 증거 없음</p> : <p>기록 없음</p> });
  specs.push({ title: "출처", count: origins.length, truncated: data.origins_truncated, children: origins.length ? origins.map((o, i) => <p key={i}>{o.provider} · {o.namespace} · {o.url ? <a href={o.url}>{o.display_ref || o.url}</a> : o.display_ref || "—"}</p>) : <p>기록 없음</p> });
  specs.push({ title: "문서", count: docCount, truncated: data.documents_truncated || data.doc_refs_truncated, children: docCount ? <>
    {docGroups.map(([name, items]) => (
      <div key={name} className="work-doc-group">
        <h3>{name} <span className="work-section-count">{items.length}개</span></h3>
        {items.map(d => <DocRow key={d.key} doc={d} />)}
      </div>
    ))}
    {docRefs.map(d => <DocRow key={`ref:${d.key}`} doc={d} reference />)}
  </> : <p>기록 없음</p> });
  const referencedCount = referenced?.groups.reduce((sum, group) => sum + group.attachments.length, 0);
  // A truncated answer with no file leaves the total unknown: no count, so the
  // section opens instead of reading as 0.
  const referencedUnknown = referenced?.truncated === true && referencedCount === 0;
  specs.push({ title: "첨부", count: attachmentsLoaded && !attachmentsError && referencedCount !== undefined && !referencedUnknown ? attachments.length + referencedCount : undefined, truncated: attachmentsTruncated, children: <>
    {attachmentsError ? <p role="alert">첨부를 불러오지 못했습니다.</p> : !attachmentsLoaded ? <p role="status">첨부 불러오는 중…</p> : <TaskAttachments attachments={attachments} />}
    {referencedError && <p role="alert">가리키는 작업의 파일을 불러오지 못했습니다.</p>}
    {referenced && <ReferencedFiles key={id} referenced={referenced} />}
  </> });
  specs.push({ title: "변경", count: changes.length, truncated: data.changes_truncated, children: changes.length ? changes.map(c => <div key={c.id}><ChangeLine change={c} />{c.reviews?.map(r => <p key={r.id}>{r.lens} · {r.round}/{r.pass} · {r.family}/{r.model} · {r.verdict} · c {r.critical ?? "?"} h {r.high ?? "?"} m {r.medium ?? "?"} l {r.low ?? "?"}</p>)}</div>) : <p>기록 없음</p> });
  if (data.spawn) specs.push({ title: "실행 요청", children: <SpawnBlock spawn={data.spawn} /> });
  specs.push({ title: "작업 실행", count: jobs.length, truncated: data.jobs_truncated, children: jobs.length ? jobs.map(j => <JobRunView key={j.job_id} job={j} pr={j.job_id === task.refs.job_id ? task.refs.pr : undefined} />) : <p>기록 없음</p> });
  specs.push({ title: "소요 시간", children: <><p>대기: {task.started_at ? duration(task.created_at, task.started_at) : "—"}</p><p>작업: {task.started_at ? `${task.completed_at || task.canceled_at ? "" : "진행 중 "}${duration(task.started_at, task.completed_at || task.canceled_at)}` : "—"}</p>{jobs.map(j => <p key={j.job_id}>{j.job_id}: 시작 → 준비 {j.ready_at ? duration(j.spawned_at, j.ready_at) : "—"} · 준비 → 종료 {j.ended_at ? duration(j.ready_at, j.ended_at) : "—"}</p>)}{data.dwell.length ? data.dwell.map(d => <p key={d.state}>{stateLabel(d.state)}: {formatAge(d.seconds)}</p>) : <p>상태 기록 없음</p>}</> });
  specs.push({ title: "타임라인", count: timeline.length, children: <>{commentsError && <p role="alert">댓글을 불러오지 못했습니다.</p>}{visibleTimeline.map(item => item.comment
    ? <div key={item.key} className="work-timeline-comment"><p className="work-timeline-meta">{formatMinuteKST(item.at)} · {item.actor}</p><MarkdownBody compact rawToggle={false} original={item.comment.body} korean={item.comment.body_ko} stale={item.comment.body_ko_stale} /></div>
    : <p key={item.key}>{formatMinuteKST(item.at)} · {item.actor} · {item.text}</p>)}{hiddenTimeline > 0 && <button type="button" className="hk-button work-timeline-more" onClick={() => setTimelineExpanded(true)}>이전 {hiddenTimeline}개 보기</button>}<CommentForm id={id} onPosted={() => setAttempt(n => n + 1)} /></> });

  const rendered = specs.map((spec, index) => ({ ...spec, id: `task-sec-${index + 1}` }));
  sectionsRef.current = rendered.map(({ id: sectionID, title }) => ({ id: sectionID, title }));
  const isOpen = (section: SectionSpec) => {
    const saved = sectionPrefs[section.title];
    if (saved !== undefined) return saved;
    // The timeline holds the comment form, so it always starts open.
    if (section.title === "타임라인") return true;
    // A count of exactly 0 starts closed; an unknown count (loading, or a
    // failed read) starts open.
    if (section.count === 0) return false;
    return !(CLOSED_WHEN_LARGE[section.title] && (section.count ?? 0) > LARGE_SECTION_THRESHOLD);
  };

  return <article className="work-record">
    <header data-action-task={task.id}><TaskActions target={task} onPriority={priority => setData(old => old ? { ...old, task: { ...old.task, priority } } : old)} onApplied={() => setAttempt(n => n + 1)} /><h1>#{task.id} <TranslatedText original={task.title} korean={task.title_ko} stale={task.title_ko_stale} /></h1><p>{stateLabel(task.state)} · {task.project || "—"} · {task.lane} · P{task.priority} · {task.kind}</p></header>
    {task.target_service && <p>수신 서비스: {task.target_service}</p>}
    <nav className="work-nav" aria-label="구획별 건수">
      {rendered.map(section => (
        <a key={section.id} href={`#${section.id}`} onClick={() => setSectionOpen(section.title, true)}>
          {section.count !== undefined ? `${section.title} ${section.count}건` : section.title}
        </a>
      ))}
    </nav>
    {rendered.map(section => (
      <Section
        key={section.id}
        id={section.id}
        title={section.title}
        count={section.count}
        truncated={section.truncated}
        open={isOpen(section)}
        onOpenChange={open => setSectionOpen(section.title, open)}
      >
        {section.children}
      </Section>
    ))}
  </article>;
}
