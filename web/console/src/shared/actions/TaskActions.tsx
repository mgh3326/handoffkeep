import { useEffect, useRef, useState, type RefObject } from "react";
import { setTaskPriority } from "../boardApi";
import { randomID } from "../id";
import { isTypingTarget } from "../search";
import { priorityLabel } from "../command/grammar";
import { actions, type Action, type ActionTarget } from "./index";
import { UndoToast } from "./dialogs";
import { LifecycleAction } from "./LifecycleActions";
import "./actions.css";

export { ConfirmDialog, UndoToast } from "./dialogs";

type UndoEntry = { id: number; previous: number; current: number; onPriority: (priority: number) => void };
type LifecycleNote = { message: string; undo: () => Promise<void> };
type Running = { action: Action; key: string };

export function ActionNotices() {
  const [entry, setEntry] = useState<UndoEntry | null>(null);
  const [error, setError] = useState(false);
  const [note, setNote] = useState<LifecycleNote | null>(null);
  const [noteError, setNoteError] = useState<string | null>(null);
  useEffect(() => {
    // One undo at a time: the newest action owns the toast, so one "z" cannot
    // reverse two different writes.
    const success = (e: Event) => { if (e instanceof CustomEvent) { setError(false); setNote(null); setEntry(e.detail); } };
    const failed = () => { setEntry(null); setNote(null); setError(true); };
    const noteUndo = (e: Event) => { if (e instanceof CustomEvent) { setEntry(null); setNote(e.detail); } };
    const noteFailed = (e: Event) => { if (e instanceof CustomEvent) { setEntry(null); setNote(null); setNoteError(String(e.detail)); } };
    window.addEventListener("hk-priority-undo", success); window.addEventListener("hk-priority-error", failed);
    window.addEventListener("hk-lifecycle-undo", noteUndo); window.addEventListener("hk-lifecycle-error", noteFailed);
    return () => {
      window.removeEventListener("hk-priority-undo", success); window.removeEventListener("hk-priority-error", failed);
      window.removeEventListener("hk-lifecycle-undo", noteUndo); window.removeEventListener("hk-lifecycle-error", noteFailed);
    };
  }, []);
  useEffect(() => {
    if (!noteError) return;
    const timer = window.setTimeout(() => setNoteError(null), 10000);
    return () => window.clearTimeout(timer);
  }, [noteError]);
  const undo = () => { if (!entry) return; const saved = entry; setEntry(null); saved.onPriority(saved.previous); void setTaskPriority(saved.id, saved.previous).then(result => saved.onPriority(result.priority)).catch(() => { saved.onPriority(saved.current); setError(true); }); };
  const undoNote = () => { if (!note) return; const saved = note; setNote(null); void saved.undo().catch(() => setNoteError("실행 취소하지 못했습니다.")); };
  return <>
    {entry && <UndoToast undo={undo} close={() => setEntry(null)} />}
    {note && <UndoToast message={note.message} undo={undoNote} close={() => setNote(null)} />}
    {error && <div role="alert" className="action-toast action-toast-error">우선순위를 변경하지 못했습니다.</div>}
    {noteError && <div role="alert" className="action-toast action-toast-error">{noteError}</div>}
  </>;
}

// hk priority is any integer from 0 to MAX_PRIORITY (store.SetTaskPriority), so the
// picker offers the presets, the task's current value when it is not one of them,
// and a typed value.
const PRESET_PRIORITIES = [1, 2, 3, 4, 0];
const MAX_PRIORITY = 2147483647;
function parseCustomPriority(text: string): number | null {
  const digits = text.trim();
  if (!/^\d+$/.test(digits)) return null;
  const value = Number(digits);
  return value <= MAX_PRIORITY ? value : null;
}
export function PriorityEntry({ apply }: { apply: (value: number) => void }) {
  const [draft, setDraft] = useState("");
  const value = parseCustomPriority(draft);
  const submit = () => { if (value !== null) apply(value); };
  return <span className="priority-entry">
    <input type="number" aria-label="직접 입력" min={0} max={MAX_PRIORITY} step={1} placeholder="0 이상의 정수" value={draft} onChange={e => setDraft(e.target.value)} onKeyDown={e => { if (e.key === "Enter") { e.preventDefault(); submit(); } }} />
    <button type="button" disabled={value === null} onClick={submit}>적용</button>
  </span>;
}

type OpenRequest = "menu" | "priority";
export function TaskActions({
  target,
  taskId,
  onPriority,
  onApplied,
  compact = false,
  busy = false,
  onLoad,
  openOnMount = null,
  onOpenMountHandled,
}: {
  target: ActionTarget | null;
  taskId?: number;
  onPriority: (priority: number) => void;
  onApplied?: () => void;
  compact?: boolean;
  busy?: boolean;
  onLoad?: (open: OpenRequest) => void;
  openOnMount?: OpenRequest | null;
  onOpenMountHandled?: () => void;
}) {
  const [open, setOpen] = useState(false); const [palette, setPalette] = useState(false); const [query, setQuery] = useState("");
  const [menu, setMenu] = useState(false);
  const [running, setRunning] = useState<Running | null>(null);
  const [pending, setPending] = useState(false);
  const root = useRef<HTMLSpanElement>(null);
  const handledOpen = useRef<OpenRequest | null>(null);
  useEffect(() => {
    if (openOnMount === null) { handledOpen.current = null; return; }
    if (!target || handledOpen.current === openOnMount) return;
    handledOpen.current = openOnMount;
    if (openOnMount === "priority") { if (!actions[0].disabledReason(target)) setOpen(true); } else setMenu(true);
    onOpenMountHandled?.();
  }, [target, openOnMount, onOpenMountHandled]);
  const id = target?.id ?? taskId;
  const change = async (value: number) => {
    if (!target) return;
    const before = target.priority; setPending(true); setOpen(false); setPalette(false); onPriority(value);
    try { const result = await setTaskPriority(target.id, value); onPriority(result.priority); window.dispatchEvent(new CustomEvent("hk-priority-undo", { detail: { id: target.id, previous: result.previous, current: result.priority, onPriority } })); }
    catch { onPriority(before); window.dispatchEvent(new Event("hk-priority-error")); } finally { setPending(false); }
  };
  const launch = (action: Action) => { setMenu(false); setPalette(false); if (action.id === "priority") setOpen(true); else setRunning({ action, key: randomID() }); };
  const closeAll = () => { setOpen(false); setPalette(false); setMenu(false); };
  const activate = () => {
    if (!target) { onLoad?.("menu"); return; }
    setMenu(!menu);
  };
  const activateKey = (e: React.KeyboardEvent<HTMLButtonElement>) => {
    if (target || (e.key !== "Enter" && e.key !== " ")) return;
    e.preventDefault();
    activate();
  };
  return <span ref={root} className="task-actions" onKeyDown={e => { if (e.key === "Escape") closeAll(); }}>
    <button className={compact ? "action-menu-button" : undefined} aria-haspopup="menu" aria-expanded={target ? menu : false} aria-busy={busy || undefined} aria-label={`작업 #${id} 메뉴`} title="작업 메뉴" disabled={pending} onClick={e => { if (!target) e.currentTarget.focus(); activate(); }} onKeyDown={activateKey}>{compact ? <span aria-hidden="true">⋯</span> : "작업 메뉴"}</button>
    {menu && target && <span className="action-menu" role="menu" aria-label="작업 메뉴">{actions.filter(a => a.applicable(target)).map(a => { const reason = a.disabledReason(target); return <button key={a.id} role="menuitem" disabled={!!reason} title={reason ?? a.label} onClick={() => launch(a)}>{a.label}{reason && <small>{reason}</small>}</button>; })}</span>}
    {open && target && <span className="priority-menu" role="menu" aria-label="우선순위 선택" onKeyDown={e => { if (e.target instanceof HTMLInputElement) return; if (!e.metaKey && !e.ctrlKey && !e.altKey && /^[0-4]$/.test(e.key)) { e.preventDefault(); void change(Number(e.key)); } }}><span className="priority-menu-heading">우선순위 선택</span>{(PRESET_PRIORITIES.includes(target.priority) ? PRESET_PRIORITIES : [...PRESET_PRIORITIES, target.priority]).map((p, i) => <button key={p} autoFocus={i === 0} role="menuitemradio" aria-checked={target.priority === p} onClick={() => void change(p)}><span>{priorityLabel(p)}{target.priority === p ? " · 현재" : ""}</span>{p <= 4 && <kbd>{p}</kbd>}</button>)}<PriorityEntry apply={value => void change(value)} /></span>}
    {palette && target && <span className="action-palette" role="dialog" aria-label="명령 팔레트"><label>작업 #{target.id} 명령 <input autoFocus value={query} onChange={e => setQuery(e.target.value)} placeholder="명령 검색" /></label>{actions.filter(a => a.applicable(target) && [a.label, ...a.keywords].some(word => word.toLowerCase().includes(query.toLowerCase()))).map(a => <button key={a.id} disabled={!!a.disabledReason(target)} title={a.disabledReason(target) ?? ""} onClick={() => launch(a)}>{a.label}{a.shortcut ? ` · ${a.shortcut}` : ""}</button>)}</span>}
    {running && target && <LifecycleAction action={running.action} target={target} eventKey={running.key} close={() => setRunning(null)} onApplied={() => onApplied?.()} />}
    <ActionKeys root={root} target={target} onLoad={onLoad} open={() => setOpen(true)} palette={() => setPalette(true)} />
  </span>;
}
function ActionKeys({ root, target, onLoad, open, palette }: { root: RefObject<HTMLSpanElement>; target: ActionTarget | null; onLoad?: (open: OpenRequest) => void; open: () => void; palette: () => void }) {
  useEffect(() => { const key = (e: KeyboardEvent) => { const el = document.activeElement; if (!(el instanceof Element) || !root.current?.closest("[data-action-task]")?.contains(el) || isTypingTarget(e.target)) return; if ((e.metaKey || e.ctrlKey) && e.shiftKey && !e.altKey && e.key.toLowerCase() === "k") { if (!target) return; e.preventDefault(); palette(); } else if (!e.metaKey && !e.ctrlKey && !e.altKey && e.key === "p" && (target ? !actions[0].disabledReason(target) : !!onLoad)) { e.preventDefault(); if (target) open(); else onLoad?.("priority"); } }; window.addEventListener("keydown", key); return () => window.removeEventListener("keydown", key); }, [root, target, onLoad, open, palette]); return null;
}
