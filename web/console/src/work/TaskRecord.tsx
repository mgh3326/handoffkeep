import { TranslatedText } from "../shared/translation";
import { useEffect, useRef, useState, type FormEvent } from "react";
import { CommentWriteError, fetchTaskDetail, fetchTaskComments, fetchTaskAttachments, HttpError, postTaskComment, readCsrfToken, taskActionMessage } from "../shared/boardApi";
import type { BoardAttachment, BoardComment, BoardDetail } from "../shared/boardTypes";
import { stateLabel } from "../shared/states";
import { formatMinuteKST } from "../shared/time";
import { eventText } from "../shared/timeline";
import { TaskActions } from "../shared/actions/TaskActions";
import { JobRunView } from "./JobRunView";
import { MarkdownBody } from "./MarkdownBody";
import { SpawnBlock } from "../shared/SpawnBlock";
import { TaskAttachments } from "./TaskAttachments";
import "./work.css";

function duration(start?: string | null, end?: string | null): string {
  if (!start) return "—";
  const ms = (end ? Date.parse(end) : Date.now()) - Date.parse(start);
  if (!Number.isFinite(ms)) return "—";
  const mins = Math.max(0, Math.floor(ms / 60000));
  return `${Math.floor(mins / 60)}h ${mins % 60}m`;
}
function Section({ title, truncated, children }: { title: string; truncated?: boolean; children: React.ReactNode }) {
  return <section className="work-section"><h2>{title} {truncated && <small>100+</small>}</h2>{children}</section>;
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
  const [commentsError, setCommentsError] = useState(false);
  const [data, setData] = useState<BoardDetail | null>(null);
  const [error, setError] = useState<number | null>(null);
  const [attempt, setAttempt] = useState(0);
  const loadedID = useRef(0);
  useEffect(() => {
    let active = true;
    // A refresh after a write keeps the record mounted (focus, comments and
    // timeline stay); only a different task clears it.
    if (loadedID.current !== id) {
      loadedID.current = id;
      setData(null); setComments([]); setCommentsError(false); setAttachments([]); setAttachmentsLoaded(false); setAttachmentsTruncated(false); setAttachmentsError(false);
    }
    setCommentsError(false);
    setError(null);
    void fetchTaskDetail(id).then(value => { if (active) { setData(value); setAttachmentsLoaded(false); setAttachmentsTruncated(false); setAttachmentsError(false); void fetchTaskComments(id).then(result => { if (active) setComments(result.comments); }).catch(() => { if (active) setCommentsError(true); }); void fetchTaskAttachments(id).then(result => { if (active) { setAttachments(result.attachments); setAttachmentsTruncated(result.truncated); setAttachmentsError(false); setAttachmentsLoaded(true); } }).catch(() => { if (active) { setAttachmentsTruncated(false); setAttachmentsError(true); setAttachmentsLoaded(true); } }); } }).catch((e: unknown) => { if (active) setError(e instanceof HttpError ? e.status : 500); });
    return () => { active = false; };
  }, [id, attempt]);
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
  return <article className="work-record">
    <header data-action-task={task.id}><TaskActions target={task} onPriority={priority => setData(old => old ? { ...old, task: { ...old.task, priority } } : old)} onApplied={() => setAttempt(n => n + 1)} /><h1>#{task.id} <TranslatedText original={task.title} korean={task.title_ko} stale={task.title_ko_stale} /></h1><p>{stateLabel(task.state)} · {task.project || "—"} · {task.lane} · P{task.priority} · {task.kind}</p></header>
    {task.target_service && <p>수신 서비스: {task.target_service}</p>}
    {data.body && <Section title="본문"><MarkdownBody original={data.body} korean={data.body_ko} stale={data.body_ko_stale} /></Section>}
    {!!data.orders?.length && <Section title="진행 지시"><ul>{data.orders.map(order =>
      <li key={order.id}>{order.words}{order.target_service && <span> · 실행 서비스: {order.target_service}</span>}</li>
    )}</ul></Section>}
    <Section title="종료 근거">{task.refs.closure ? <p>{task.refs.closure.type} · {task.refs.closure.evidence}</p> : ["merged", "deployed", "completed", "dropped", "duplicate", "canceled"].includes(task.state) ? <p>종결 증거 없음</p> : <p>기록 없음</p>}</Section>
    <Section title="출처" truncated={data.origins_truncated}>{origins.length ? origins.map((o, i) => <p key={i}>{o.provider} · {o.namespace} · {o.url ? <a href={o.url}>{o.display_ref || o.url}</a> : o.display_ref || "—"}</p>) : <p>기록 없음</p>}</Section>
    <Section title="문서" truncated={data.documents_truncated || data.doc_refs_truncated}>{documents.length || docRefs.length ? <>{documents.map(d => <p key={d.key}><a href={`/ui/doc/${d.key.split("/").map(encodeURIComponent).join("/")}`}>{d.key}</a> · {d.kind} · {d.origin_class || "미분류"}</p>)}{docRefs.map(d => <p key={`ref:${d.key}`}><a href={`/ui/doc/${d.key.split("/").map(encodeURIComponent).join("/")}`}>{d.key}</a> · {d.kind} · 참조</p>)}</> : <p>기록 없음</p>}</Section>
    <Section title="첨부" truncated={attachmentsTruncated}>{attachmentsError ? <p role="alert">첨부를 불러오지 못했습니다.</p> : !attachmentsLoaded ? <p role="status">첨부 불러오는 중…</p> : <TaskAttachments attachments={attachments} />}</Section>
    <Section title="변경" truncated={data.changes_truncated}>{changes.length ? changes.map(c => <div key={c.id}><p><a href={c.pr}>{c.pr}</a> · {c.state} · {c.head_sha?.slice(0, 7)} · {c.merged_at && formatMinuteKST(c.merged_at)} · {c.hold_reason} {c.depends_on_change_id && `depends on #${c.depends_on_change_id} ${c.depends_on_state || ""}`}</p>{c.reviews?.map(r => <p key={r.id}>{r.lens} · {r.round}/{r.pass} · {r.family}/{r.model} · {r.verdict} · c {r.critical ?? "?"} h {r.high ?? "?"} m {r.medium ?? "?"} l {r.low ?? "?"}</p>)}</div>) : <p>기록 없음</p>}</Section>
    {data.spawn && <Section title="실행 요청"><SpawnBlock spawn={data.spawn} /></Section>}
    <Section title="작업 실행" truncated={data.jobs_truncated}>{jobs.length ? jobs.map(j => <JobRunView key={j.job_id} job={j} pr={j.job_id === task.refs.job_id ? task.refs.pr : undefined} />) : <p>기록 없음</p>}</Section>
    <Section title="소요 시간"><p>대기: {task.started_at ? duration(task.created_at, task.started_at) : "—"}</p><p>작업: {task.started_at ? `${task.completed_at || task.canceled_at ? "" : "진행 중 "}${duration(task.started_at, task.completed_at || task.canceled_at)}` : "—"}</p>{jobs.map(j => <p key={j.job_id}>{j.job_id}: spawned → ready {j.ready_at ? duration(j.spawned_at, j.ready_at) : "—"} · ready → ended {j.ended_at ? duration(j.ready_at, j.ended_at) : "—"}</p>)}{data.dwell.length ? data.dwell.map(d => <p key={d.state}>{stateLabel(d.state)}: {Math.floor(d.seconds / 60)}m</p>) : <p>상태 기록 없음</p>}</Section>
    <Section title="타임라인">{commentsError && <p role="alert">댓글을 불러오지 못했습니다.</p>}{timeline.map(item => item.comment
      ? <div key={item.key} className="work-timeline-comment"><p className="work-timeline-meta">{formatMinuteKST(item.at)} · {item.actor}</p><MarkdownBody compact rawToggle={false} original={item.comment.body} korean={item.comment.body_ko} stale={item.comment.body_ko_stale} /></div>
      : <p key={item.key}>{formatMinuteKST(item.at)} · {item.actor} · {item.text}</p>)}<CommentForm id={id} onPosted={() => setAttempt(n => n + 1)} /></Section>
  </article>;
}
