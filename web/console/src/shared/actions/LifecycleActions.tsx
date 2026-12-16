import { useEffect, useRef, useState } from "react";
import {
  closeTaskCompleted, closeTaskMerged, dropTask, fetchLanes, holdTask, newEventKey, orderTask, relaneTask, reopenTask,
  TaskActionError, taskActionMessage,
} from "../boardApi";
import { MCP_SERVICES } from "../boardTypes";
import { stateLabel } from "../states";
import type { Action, ActionTarget } from "./index";
import { ActionDialog } from "./dialogs";

function announce(message: string) {
  window.dispatchEvent(new CustomEvent("hk-console-announce", { detail: message }));
}

function undoLater(message: string, undo: () => Promise<void>) {
  window.dispatchEvent(new CustomEvent("hk-lifecycle-undo", { detail: { message, undo } }));
}

function failed(error: unknown) {
  const code = error instanceof TaskActionError ? error.code : "network";
  window.dispatchEvent(new CustomEvent("hk-lifecycle-error", { detail: taskActionMessage(code) }));
}

/** Tells the lists that a task changed so they reload before the next poll. */
function changed(id: number) {
  window.dispatchEvent(new CustomEvent("hk-task-changed", { detail: { id } }));
}

/** Renders the dialog or the immediate action for one registry entry.
 * eventKey belongs to this user intent: a retried submit reuses it. */
export function LifecycleAction({ action, target, eventKey, close, onApplied }: { action: Action; target: ActionTarget; eventKey: string; close: () => void; onApplied: () => void }) {
  switch (action.id) {
    case "hold":
      return <HoldAction target={target} eventKey={eventKey} close={close} onApplied={onApplied} />;
    case "order":
      return <OrderDialog target={target} eventKey={eventKey} close={close} onApplied={onApplied} />;
    case "relane":
      return <RelaneDialog target={target} eventKey={eventKey} close={close} onApplied={onApplied} />;
    default:
      return <ConfirmAction action={action} target={target} eventKey={eventKey} close={close} onApplied={onApplied} />;
  }
}

function ConfirmAction({ action, target, eventKey, close, onApplied }: { action: Action; target: ActionTarget; eventKey: string; close: () => void; onApplied: () => void }) {
  const [pending, setPending] = useState(false);
  const [evidence, setEvidence] = useState(target.refs?.pr ?? "");
  const [reason, setReason] = useState("");
  const [closure, setClosure] = useState("cancelled");
  const [duplicateOf, setDuplicateOf] = useState("");
  // A key belongs to one submitted intent. Editing a field after a failed
  // attempt starts a new intent (and a new key); an unchanged retry replays.
  const [key, setKey] = useState(eventKey);
  const edit = (apply: () => void) => { apply(); setKey(newEventKey()); };
  const run = async (work: () => Promise<string>) => {
    setPending(true);
    try {
      const message = await work();
      close();
      announce(message);
      onApplied();
      changed(target.id);
    } catch (error) {
      // Keep the dialog and its event key: a retry after a lost response
      // replays the recorded write instead of hitting task_conflict.
      failed(error);
    } finally {
      setPending(false);
    }
  };
  const trimmedEvidence = evidence.trim();
  const trimmedReason = reason.trim();
  const superseded = closure === "superseded";
  const duplicateID = Number(duplicateOf.trim());
  if (action.id === "close-merged") {
    const path = target.state === "reviewing"
      ? `${stateLabel(target.state)} → ${stateLabel("merged")}`
      : `${stateLabel(target.state)} → ${stateLabel("reviewing")} → ${stateLabel("merged")}`;
    return <ActionDialog
      title="머지됨으로 닫기"
      effect="머지됨으로 닫기"
      close={close}
      pending={pending}
      confirm={() => void run(async () => {
        await closeTaskMerged(target.id, evidence, reason, key);
        return "머지됨으로 닫았습니다.";
      })}
    >
      <p>기록 경로: {path}</p>
      {target.state !== "reviewing" && <p>이 작업은 검토 중이 아니므로, 저장하면 검토 단계를 거쳐 한 번에 기록됩니다.</p>}
      <label>종료 근거 <input value={evidence} onChange={e => edit(() => setEvidence(e.target.value))} placeholder="PR 링크" /></label>
      <label>메모 (선택) <textarea value={reason} onChange={e => edit(() => setReason(e.target.value))} /></label>
    </ActionDialog>;
  }
  if (action.id === "close-completed") {
    return <ActionDialog
      title="완료로 닫기"
      effect="완료로 닫기"
      close={close}
      pending={pending}
      confirmDisabled={trimmedEvidence === ""}
      confirm={() => void run(async () => {
        await closeTaskCompleted(target.id, evidence, reason, key);
        return "완료로 닫았습니다.";
      })}
    >
      <p>decide·fix·ops·verify 작업만 완료로 닫을 수 있습니다.</p>
      {target.kind === "fix" && <p>자체 PR이 진행 중이거나 머지된 fix 작업은 머지됨/배포됨 경로로 닫아야 합니다.</p>}
      <label>결과 링크 <input value={evidence} onChange={e => edit(() => setEvidence(e.target.value))} placeholder="결과 링크 또는 hk:doc 키" /></label>
      <label>메모 (선택) <textarea value={reason} onChange={e => edit(() => setReason(e.target.value))} /></label>
    </ActionDialog>;
  }
  if (action.id === "drop") {
    return <ActionDialog
      title="드롭 / 중복"
      effect={superseded ? "중복으로 닫기" : "드롭하기"}
      close={close}
      pending={pending}
      confirmDisabled={trimmedReason === "" || (superseded && !(Number.isSafeInteger(duplicateID) && duplicateID > 0))}
      confirm={() => void run(async () => {
        await dropTask(target.id, superseded ? "superseded" : closure === "obsolete" ? "obsolete" : "cancelled", reason, superseded ? duplicateID : 0, key);
        return superseded ? "중복으로 닫았습니다." : "드롭했습니다.";
      })}
    >
      <fieldset>
        <legend>종료 유형</legend>
        <label><input type="radio" name={`closure-${target.id}`} checked={closure === "cancelled"} onChange={() => edit(() => setClosure("cancelled"))} /> 취소</label>
        <label><input type="radio" name={`closure-${target.id}`} checked={closure === "obsolete"} onChange={() => edit(() => setClosure("obsolete"))} /> 더 이상 필요 없음</label>
        <label><input type="radio" name={`closure-${target.id}`} checked={superseded} onChange={() => edit(() => setClosure("superseded"))} /> 대체됨 (중복)</label>
      </fieldset>
      {superseded && <label>대체 작업 번호 <input inputMode="numeric" value={duplicateOf} onChange={e => edit(() => setDuplicateOf(e.target.value))} placeholder="예: 3312" /></label>}
      <label>이유 <textarea value={reason} onChange={e => edit(() => setReason(e.target.value))} /></label>
    </ActionDialog>;
  }
  return <ActionDialog
    title="다시 열기"
    effect="다시 열기"
    close={close}
    pending={pending}
    confirmDisabled={trimmedReason === ""}
    confirm={() => void run(async () => {
      await reopenTask(target.id, reason, key);
      return "작업을 다시 열었습니다.";
    })}
  >
    <p>{stateLabel(target.state)} → {stateLabel("unstarted")}</p>
    <label>이유 <textarea value={reason} onChange={e => edit(() => setReason(e.target.value))} /></label>
  </ActionDialog>;
}

/** Hold and hold release take effect at once; the toast's undo restores the
 * exact state the task had before (a hold) or re-parks it (a release). */
function HoldAction({ target, eventKey, close, onApplied }: { target: ActionTarget; eventKey: string; close: () => void; onApplied: () => void }) {
  const started = useRef(false);
  useEffect(() => {
    if (started.current) return;
    started.current = true;
    const held = target.state !== "icebox";
    void holdTask(target.id, held, "", eventKey)
      .then(result => {
        close();
        announce(held ? "보류했습니다." : "보류를 해제했습니다.");
        const undoKey = newEventKey();
        undoLater(held ? "보류했습니다" : "보류를 해제했습니다", async () => {
          try {
            if (held) await holdTask(target.id, false, result.previous, undoKey);
            else await holdTask(target.id, true, "", undoKey);
            onApplied();
            changed(target.id);
          } catch (error) {
            failed(error);
          }
        });
        onApplied();
        changed(target.id);
      })
      .catch(error => { failed(error); close(); });
  }, [target.id, target.state, eventKey, close, onApplied]);
  return null;
}

function RelaneDialog({ target, eventKey, close, onApplied }: { target: ActionTarget; eventKey: string; close: () => void; onApplied: () => void }) {
  const [lanes, setLanes] = useState<string[] | null>(null);
  const [loadFailed, setLoadFailed] = useState(false);
  const [lane, setLane] = useState("");
  const [reason, setReason] = useState("");
  const [pending, setPending] = useState(false);
  const [key, setKey] = useState(eventKey);
  // A changed destination or reason is a new intent with a new key; an
  // unchanged retry replays the recorded move instead of applying a second.
  const edit = (apply: () => void) => { apply(); setKey(newEventKey()); };
  useEffect(() => {
    let active = true;
    void fetchLanes()
      .then(list => {
        if (!active) return;
        const choices = list.filter(name => name !== target.lane);
        setLanes(choices);
        setLane(choices[0] ?? "");
      })
      .catch(() => { if (active) setLoadFailed(true); });
    return () => { active = false; };
  }, [target.lane]);
  const confirm = () => {
    setPending(true);
    void relaneTask(target.id, lane, reason, key)
      .then(result => {
        close();
        announce(result.changed ? "레인을 옮겼습니다." : "이미 그 레인에 있습니다.");
        if (!result.changed) return;
        if (result.relay === "failed" || result.relay === "unconfigured") failed(new TaskActionError(0, "relay_failed"));
        const undoKey = newEventKey();
        undoLater("레인을 옮겼습니다", async () => {
          try {
            await relaneTask(target.id, result.previous, "레인 이동 실행 취소", undoKey, key);
            onApplied();
            changed(target.id);
          } catch (error) {
            failed(error);
          }
        });
        onApplied();
        changed(target.id);
      })
      .catch(error => { failed(error); })
      .finally(() => setPending(false));
  };
  return <ActionDialog
    title="레인 넘기기"
    effect="레인 옮기기"
    close={close}
    pending={pending}
    confirmDisabled={lane === ""}
    confirm={confirm}
  >
    <p>현재 레인: {target.lane ?? "기록 없음"}</p>
    {loadFailed && <p role="alert">레인 목록을 불러오지 못했습니다.</p>}
    {!loadFailed && lanes === null && <p role="status">레인 목록 불러오는 중…</p>}
    {lanes !== null && lanes.length === 0 && <p>옮길 다른 레인이 없습니다.</p>}
    {lanes !== null && lanes.length > 0 && <label>옮길 레인 <select value={lane} onChange={e => edit(() => setLane(e.target.value))}>{lanes.map(name => <option key={name} value={name}>{name}</option>)}</select></label>}
    <label>이유 (선택) <textarea value={reason} onChange={e => edit(() => setReason(e.target.value))} /></label>
  </ActionDialog>;
}

const ORDER_WORDS = "진행시켜";

/** The operator's "set going". The words are recorded verbatim as the
 * operator's instruction; the order approves no merge, deploy, spending,
 * secret or policy change, and hk starts no worker. */
function OrderDialog({ target, eventKey, close, onApplied }: { target: ActionTarget; eventKey: string; close: () => void; onApplied: () => void }) {
  const [words, setWords] = useState(ORDER_WORDS);
  const [targetService, setTargetService] = useState("");
  const [pending, setPending] = useState(false);
  // An edited order gets a new key. Retrying the same order keeps its key.
  const [key, setKey] = useState(eventKey);
  const confirm = () => {
    setPending(true);
    void orderTask(target.id, words, key, targetService)
      .then(result => {
        close();
        announce(result.duplicate ? "이미 기록된 지시입니다." : `${result.order.target_lane} 레인에 진행 지시를 보냈습니다.`);
        onApplied();
        changed(target.id);
      })
      .catch(error => { failed(error); })
      .finally(() => setPending(false));
  };
  return <ActionDialog
    title="진행시키기"
    effect="진행 지시 보내기"
    close={close}
    pending={pending}
    confirmDisabled={words.trim() === ""}
    confirm={confirm}
  >
    <p>{stateLabel(target.state)} 작업을 담당 레인에 진행하라고 지시합니다. 적은 말이 운영자의 지시로 그대로 기록됩니다.</p>
    <p>이 지시에는 머지·배포·비용·시크릿·정책 승인이 포함되지 않으며, hk는 작업자를 시작하지 않습니다.</p>
    <label>지시 <textarea value={words} onChange={e => { setWords(e.target.value); setKey(newEventKey()); }} /></label>
    <label>실행 서비스 <select value={targetService} onChange={e => { setTargetService(e.target.value); setKey(newEventKey()); }}>
      <option value="">없음</option>
      {MCP_SERVICES.map(service => <option key={service} value={service}>{service}</option>)}
    </select></label>
  </ActionDialog>;
}
