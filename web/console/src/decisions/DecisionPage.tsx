import { useShowOriginal } from "../shared/translation";
import { useCallback, useEffect, useRef, useState } from "react";
import { readCsrfToken } from "../shared/boardApi";
import { isTypingTarget } from "../shared/search";
import { formatMinuteKST } from "../shared/time";
import { Chip } from "../shared/ui/Chip";
import { Mono } from "../shared/ui/Mono";
import { stateLabel } from "../shared/states";
import { StateIcon } from "../shared/StateIcon";
import { formatAge, formatRemaining } from "./format";
import { loadDetail, postResolve } from "./api";
import { Icon } from "../shared/Icon";
import { ConfirmSheet } from "./ConfirmSheet";
import { DecisionChip, stateChip, stateShape } from "./DecisionChip";
import { OptionCard, hasInlineMedia } from "./OptionCard";
import { readDraft, saveDraft, type Draft } from "./drafts";
import { ResultBadge, resultLabel } from "./ResultBadge";
import type {
  Detail,
  Option,
  RecordState,
  ResolveBody,
  ScreenState,
  SubmitResult,
} from "./types";
import "./decisions.css";

const states: Record<RecordState, string> = {
  open: "열림 · 응답 대기",
  overdue: "기한 경과 · 기본값 미적용",
  uncleaned: "미정리 요청 · 종료된 태스크",
  answered: "답변됨",
  default_applied: "기본값 적용됨",
  withdrawn: "철회됨",
  superseded: "대체됨",
  unrecorded: "미기록",
  unknown: "지원되지 않는 상태",
};
function label(raw: string): string {
  if (raw === "unknown") return `${states.unknown} ${raw}`;
  return Object.prototype.hasOwnProperty.call(states, raw)
    ? states[raw as RecordState]
    : `${states.unknown} ${raw}`;
}
const policies: Record<string, string> = {
  operator_direct: "직접 답만",
  operator_relay_allowed: "중계 답 허용",
};
function policyLabel(raw: string): string {
  return Object.prototype.hasOwnProperty.call(policies, raw) ? policies[raw] : raw;
}
// The same relative-time functions as the list, so a row and its page agree.
function deadline(iso: string) {
  const now = new Date().toISOString();
  const left = formatRemaining(now, iso);
  const past = left === null ? formatAge(now, iso) : null;
  const ms = Date.parse(iso) - Date.now();
  const rel = left !== null ? `${left} 남음` : past !== null ? `${past} 경과` : "";
  return `${formatMinuteKST(iso) ?? iso}${rel ? ` · ${rel}` : ""}${ms >= 0 && ms <= 2 * 60 * 60_000 ? " · 임박" : ""}`;
}
function parseQuestion(question: string): { heading: string; fields: [string, unknown][] } {
  const start = question.indexOf("{");
  if (start < 0) return { heading: question, fields: [] };
  try {
    const value: unknown = JSON.parse(question.slice(start));
    if (!value || typeof value !== "object" || Array.isArray(value)) throw new Error();
    const fields = Object.entries(value).flatMap(([key, item]): [string, unknown][] =>
      item && typeof item === "object" && !Array.isArray(item)
        ? Object.entries(item).map(([child, nested]) => [`${key}.${child}`, nested])
        : [[key, item]],
    );
    return { heading: question.slice(0, start).trim() || "질문", fields };
  } catch {
    return { heading: question, fields: [] };
  }
}
function QuestionValue({ value }: { value: unknown }) {
  if (Array.isArray(value)) return <ul>{value.map((item, i) => <li key={i}><QuestionValue value={item} /></li>)}</ul>;
  const text = typeof value === "string" ? value : JSON.stringify(value);
  if (typeof text === "string" && /^[a-f\d]{13,}$/i.test(text))
    return <details className="decision-long-id"><summary title={text}>{text.slice(0, 12)}…</summary><span>{text}</span></details>;
  return <>{text}</>;
}
function QuestionFields({ fields }: { fields: [string, unknown][] }) {
  if (fields.length === 0) return null;
  return (
    <dl className="decision-question-fields">
      {fields.map(([key, value]) => (
        <div key={key}>
          <dt>{key}</dt>
          <dd><QuestionValue value={value} /></dd>
        </div>
      ))}
    </dl>
  );
}
const attemptResults: Record<string, string> = {
  answered: "답변됨",
  pending_confirmation: "접수 · 확인 대기",
  conflict: "다른 답이 먼저 기록됨",
  stale_revision: "이전 revision · 다시 확인 필요",
  expired: "기본값 적용 후 도착",
  superseded: "대체된 요청",
};
function attemptResult(raw: string): string {
  return attemptResults[raw] ?? raw;
}
type ClosedReason = {
  title: string;
  description?: string;
  link?: { href: string; label: string };
};
// The reason a decision cannot be answered here (hk 10404, #25): answered,
// superseded (with a link to the new decision), answered elsewhere, closed,
// and the reasons this page already named stay a text.
function closedReason(detail: Detail, state: string): ClosedReason | null {
  const reason = detail.disabled_reason;
  if (reason === "source_elsewhere") {
    if (state === "answered")
      return {
        title: "다른 곳에서 답함",
        description:
          "다른 경로에서 이미 답한 결정입니다. 이 페이지에서 답할 수 없습니다.",
      };
    return {
      title: "이 페이지에서 답할 수 없음",
      description:
        "이 결정은 다른 경로에서 다룹니다. 이 페이지에서는 답할 수 없습니다.",
    };
  }
  if (state === "superseded" || reason === "superseded") {
    const id = detail.record.superseded_record_id;
    return {
      title: "대체됨",
      description: id
        ? `새 결정 #${id}로 대체되었습니다. 새 결정에서 답해 주세요.`
        : "대체된 요청입니다",
      link: id ? { href: `/ui/decisions/${id}`, label: `새 결정 #${id} 보기` } : undefined,
    };
  }
  if (state === "answered")
    return {
      title: "답변됨",
      description: "이미 답변을 마친 결정입니다. 여기서는 다시 답할 수 없습니다.",
      link: { href: "#decision-history", label: "이력 보기" },
    };
  if (reason === "closed")
    return {
      title: "닫힌 요청입니다",
      link: { href: "#decision-history", label: "이력 보기" },
    };
  if (reason) return { title: `지원되지 않는 사유 ${reason}` };
  if (!Object.prototype.hasOwnProperty.call(states, state) || state === "unknown")
    return { title: `${states.unknown} ${state}` };
  return null;
}
export function DecisionPage({ id }: { id: string }) {
  const globalOriginal = useShowOriginal();
  const [detailOriginal, setDetailOriginal] = useState<boolean | null>(null);
  useEffect(() => setDetailOriginal(null), [globalOriginal]);
  const [detail, setDetail] = useState<Detail | null>(null);
  const [screen, setScreen] = useState<ScreenState>("loading");
  const [option, setOption] = useState("");
  const [text, setText] = useState("");
  const [result, setResult] = useState<SubmitResult | null>(null);
  const [rawResult, setRawResult] = useState("");
  const [error, setError] = useState("");
  const [stale, setStale] = useState(false);
  const [body, setBody] = useState<ResolveBody | null>(null);
  const [checked, setChecked] = useState(false);
  const [sentAt, setSentAt] = useState("");
  const [memoFocus, setMemoFocus] = useState(false);
  const [narrow, setNarrow] = useState(
    () =>
      typeof matchMedia === "function" &&
      matchMedia("(max-width: 767.98px)").matches,
  );
  const busy = useRef(false);
  const opener = useRef<HTMLButtonElement>(null);
  const editable = screen === "editing" || screen === "send_failed";
  useEffect(() => {
    if (typeof matchMedia !== "function") return;
    const mq = matchMedia("(max-width: 767.98px)");
    const update = () => setNarrow(mq.matches);
    mq.addEventListener?.("change", update);
    return () => mq.removeEventListener?.("change", update);
  }, []);
  useEffect(() => {
    document.documentElement.classList.toggle("decision-memo-focus", memoFocus);
    return () =>
      document.documentElement.classList.remove("decision-memo-focus");
  }, [memoFocus]);
  useEffect(() => {
    if (result)
      window.dispatchEvent(
        new CustomEvent("hk-console-announce", {
          detail: resultLabel(result, rawResult),
        }),
      );
  }, [result, rawResult]);
  useEffect(() => {
    if (screen === "unconfirmed")
      window.dispatchEvent(
        new CustomEvent("hk-console-announce", {
          detail: resultLabel("unconfirmed"),
        }),
      );
  }, [screen]);
  const fetchDetail = useCallback(async () => {
    const next = await loadDetail(id);
    setDetail(next);
    return next;
  }, [id]);
  useEffect(() => {
    let active = true;
    setScreen("loading");
    loadDetail(id)
      .then((d) => {
        if (!active) return;
        setDetail(d);
        const draft = d.request ? readDraft(id, d.request.id) : null;
        setOption(draft?.option ?? "");
        setText(draft?.text ?? "");
        if (draft?.event_key && d.request) {
          setBody({
            request_id: d.request.id,
            option: draft.option,
            text: draft.text,
            event_key: draft.event_key,
          });
          setSentAt(draft.saved_at);
          setScreen("unconfirmed");
        } else setScreen("editing");
      })
      .catch(() => {
        if (active) setScreen("read_failed");
      });
    return () => {
      active = false;
    };
  }, [id]);
  useEffect(() => {
    if (
      !detail?.request ||
      screen === "loading" ||
      screen === "unconfirmed" ||
      screen === "sending"
    )
      return;
    saveDraft(id, detail.request.id, {
      option,
      text,
      saved_at: new Date().toISOString(),
    });
  }, [detail, id, option, text, screen]);
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (
        e.isComposing ||
        isTypingTarget(e.target) ||
        !editable ||
        !detail?.answerable ||
        !detail.request
      )
        return;
      const options = detail.request.options;
      const numeric = Number(e.key);
      if (Number.isInteger(numeric) && numeric > 0 && numeric <= options.length) {
        setOption(options[numeric - 1].key);
        setStale(false);
        return;
      }
      if (
        ["ArrowDown", "ArrowRight", "ArrowUp", "ArrowLeft"].includes(e.key) &&
        e.target instanceof Element &&
        e.target.closest('[role="radio"]')
      ) {
        const radios = Array.from(
          document.querySelectorAll<HTMLElement>('.decision-options [role="radio"]'),
        );
        const index = radios.indexOf(e.target as HTMLElement);
        if (index < 0) return;
        const step =
          e.key === "ArrowDown" || e.key === "ArrowRight" ? 1 : -1;
        const next = (index + step + options.length) % options.length;
        e.preventDefault();
        setOption(options[next].key);
        setStale(false);
        radios[next]?.focus();
      }
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [detail, editable]);
  const close = () => {
    setScreen("editing");
    opener.current?.focus();
  };
  async function send(payload: ResolveBody) {
    setScreen("sending");
    try {
      const response = await postResolve(payload);
      const knownConflict =
        response.status === 409 &&
        ["conflict", "stale_revision", "expired", "superseded"].includes(
          response.result,
        );
      const accepted =
        (response.status === 200 && response.result === "answered") ||
        (response.status === 202 && response.result === "pending_confirmation");
      if (accepted) {
        window.dispatchEvent(new CustomEvent("hk-task-changed"));
      }
      if (knownConflict || accepted) await fetchDetail();
      setResult(response.result);
      setRawResult(response.raw);
      if (accepted || knownConflict) {
        setOption("");
        setText("");
        setScreen("editing");
        saveDraft(id, payload.request_id, {
          option: "",
          text: "",
          saved_at: new Date().toISOString(),
        });
      } else if (response.status >= 200 && response.status < 300) {
        setScreen("unconfirmed");
        setChecked(false);
      } else {
        saveDraft(id, payload.request_id, {
          option: payload.option,
          text: payload.text,
          saved_at: new Date().toISOString(),
        });
        setError(response.raw);
        setScreen("send_failed");
      }
    } catch {
      setScreen("unconfirmed");
      setChecked(false);
    } finally {
      busy.current = false;
    }
  }
  async function confirm() {
    if (busy.current || !detail?.request) return;
    busy.current = true;
    setScreen("sending");
    try {
      const next = await fetchDetail();
      if (
        !next.answerable ||
        next.request?.id !== detail.request.id ||
        next.request.revision !== detail.request.revision
      ) {
        setStale(true);
        setOption("");
        setText("");
        setScreen("editing");
        busy.current = false;
        return;
      }
      const payload = {
        request_id: detail.request.id,
        option,
        text,
        event_key: `console:${id}:${detail.request.id}:${crypto.randomUUID()}`,
      };
      const at = new Date().toISOString();
      setBody(payload);
      setSentAt(at);
      saveDraft(id, payload.request_id, {
        option,
        text,
        event_key: payload.event_key,
        saved_at: at,
      });
      await send(payload);
    } catch {
      setError("현재 요청을 확인하지 못했습니다");
      setScreen("read_failed");
      busy.current = false;
    }
  }
  async function checkResult() {
    try {
      const d = await fetchDetail();
      if (!d.answerable || d.request?.id !== body?.request_id) {
        if (body)
          saveDraft(id, body.request_id, {
            option: "",
            text: "",
            saved_at: new Date().toISOString(),
          });
        setScreen("editing");
        return;
      }
      setChecked(true);
    } catch {
      setError("불러오지 못함");
    }
  }
  if (screen === "loading") return <p role="status">불러오는 중</p>;
  if (!detail)
    return (
      <article className="decision-page">
        <p role="alert">
          불러오지 못함{" "}
          <button type="button" className="hk-button" onClick={() => location.reload()}>
            다시 시도
          </button>
        </p>
      </article>
    );
  const req = detail.request;
  const state = req?.state ?? detail.record.status;
  const knownState =
    Object.prototype.hasOwnProperty.call(states, state) && state !== "unknown";
  const latestAttempt =
    req && detail.attempts.find((a) => a.revision_request_id === req.id);
  const pending =
    detail.answerable && latestAttempt?.result === "pending_confirmation"
      ? latestAttempt
      : null;
  const original = detailOriginal ?? globalOriginal;
  const question = parseQuestion(!original && (req?.question_ko ?? detail.record.question_ko) && !(req?.question_ko_stale ?? detail.record.question_ko_stale) ? (req?.question_ko ?? detail.record.question_ko ?? "") : (req?.question ?? detail.record.question));
  const hasTranslation = Boolean(
    ((req?.question_ko ?? detail.record.question_ko) && !(req?.question_ko_stale ?? detail.record.question_ko_stale)) ||
      (req?.options_ko && !req.options_ko_stale),
  );
  const optionLabel = (o: Option) =>
    !original && req?.options_ko && !req.options_ko_stale
      ? req.options_ko.find((translated) => translated.key === o.key)?.label ?? o.label
      : o.label;
  const recommended = req?.options.find((o) => o.recommended);
  const recommendedLabel = recommended ? optionLabel(recommended) : "";
  const answerAttempt = req && detail.attempts.find((a) => a.revision_request_id === req.id && a.result === "answered");
  const oldDrafts: { request: string; draft: Draft }[] = detail.history
    .filter((h) => h.id !== req?.id)
    .flatMap((h) => {
      const draft = readDraft(id, h.id);
      return draft && (draft.option || draft.text || draft.event_key)
        ? [{ request: h.id, draft }]
        : [];
    });
  const chosenIndex = req ? req.options.findIndex((o) => o.key === option) : -1;
  const chosen = chosenIndex >= 0 ? req?.options[chosenIndex] : undefined;
  const chosenLabel = chosen ? `${chosenIndex + 1}. ${optionLabel(chosen)}` : "";
  const chosenFirstLine = chosenLabel.split(/\r?\n/)[0];
  const memoPresent = text.trim() !== "";
  const freeMemo = Boolean(req?.allow_free && memoPresent);
  const barLine1 = chosen
    ? `${chosen.key} 선택됨`
    : `선택지 ${req?.options.length ?? 0}개 중 아직 고르지 않음`;
  const barLine2 = chosen
    ? `${chosenFirstLine}${memoPresent ? " · 메모 있음" : ""}`
    : memoPresent
      ? "메모 있음"
      : "답변 확인을 누르면 한 번 더 묻습니다";
  const answerDisabled =
    !readCsrfToken() ||
    screen === "sending" ||
    !req ||
    !knownState ||
    (!chosen && !freeMemo);
  const closed = detail.answerable ? null : closedReason(detail, state);
  const hasPictures = Boolean(req?.options.some(hasInlineMedia));
  const overdueNote = state === "overdue" ? " · 기본값 미적용" : "";
  const optionClass = (base: string) =>
    `${base}${hasPictures ? " decision-options--pics" : ""}`;
  return (
    <article className="decision-page">
      <a className="decision-back" href={"/ui/decisions" + location.search}>
        <Icon name="caret-down" className="decision-back-icon" />
        결정 목록
      </a>
      <header className="decision-head">
        <p className="decision-title-line">
          <span className="decision-number">결정 #{detail.record.id}</span>
          <span className="decision-state">
            <DecisionChip {...stateChip(state)} label={label(state)} />
          </span>
          {req && (
            <span className="decision-ref">
              <Mono>{req.id}</Mono> · revision {req.revision} · {policyLabel(req.answer_policy)}
            </span>
          )}
        </p>
        <div className="decision-question-heading">
          <h1 className="decision-question">
            {question.heading}
            {(req?.question_ko_stale ?? detail.record.question_ko_stale) && (
              <small className="hk-translation-stale"> 갱신 필요</small>
            )}
          </h1>
          {hasTranslation && (
            <button
              className="hk-detail-original"
              type="button"
              aria-pressed={original}
              onClick={() => setDetailOriginal(!original)}
            >
              <Icon name="arrow-square-out" />
              원문 보기
            </button>
          )}
        </div>
      </header>
      <QuestionFields fields={question.fields} />
      {pending && (
        <section>
          {result !== "pending_confirmation" && (
            <ResultBadge result="pending_confirmation" />
          )}
          <p>
            중계 답 접수 · 운영자 확인 대기 — {pending.actor} ·{" "}
            {pending.channel} · {pending.received_at}. 기한은 계속 진행됩니다.
          </p>
        </section>
      )}
      {stale && (
        <p role="alert">요청 revision이 바뀌었습니다. 다시 확인하세요.</p>
      )}
      {req && (
        <>
          {req.options_ko_stale && <small className="hk-translation-stale">갱신 필요</small>}
          <div className="decision-meta">
            <p>
              기한: {req.due_at ? `${deadline(req.due_at)}${overdueNote}` : "없음"}
            </p>
            <p>
              답이 없으면 {req.default_action === "Wait" ? "대기" : req.default_action} (
              {req.default_trigger || "기록된 트리거 없음"})
            </p>
            {state === "default_applied" && req.resolution?.receipt && (
              <p>기본값 적용됨 {req.resolution.receipt}</p>
            )}
          </div>
          {detail.answerable ? (
            <div
              role="radiogroup"
              aria-label="선택지"
              aria-describedby={error ? "decision-error" : undefined}
              className={optionClass("decision-options")}
            >
              {req.options.map((o, i) => (
                <OptionCard
                  key={o.key}
                  option={o}
                  index={i}
                  label={optionLabel(o)}
                  answerable
                  selected={option === o.key}
                  editable={editable}
                  defaultOption={req.default_option}
                  onSelect={() => { setOption(o.key); setStale(false); }}
                />
              ))}
            </div>
          ) : (
            <ul
              className={optionClass("decision-options decision-options-readonly")}
              aria-label="선택지"
            >
              {req.options.map((o, i) => {
                const picked = req.resolution?.option === o.key;
                return (
                  <li
                    key={o.key}
                    aria-current={picked ? "true" : undefined}
                    data-selected={picked ? "true" : undefined}
                  >
                    <OptionCard
                      option={o}
                      index={i}
                      label={optionLabel(o)}
                      answerable={false}
                      selected={picked}
                      editable={false}
                      defaultOption={req.default_option}
                      note={
                        picked && (
                          <span>
                            선택됨
                            {answerAttempt && (
                              <>
                                {" "}· {answerAttempt.actor} · {answerAttempt.channel} ·{" "}
                                {formatMinuteKST(answerAttempt.received_at) ?? answerAttempt.received_at}
                              </>
                            )}
                          </span>
                        )
                      }
                    />
                  </li>
                );
              })}
            </ul>
          )}
        </>
      )}
      {detail.task ? (
        <>
          <p className="decision-task-link">
            {detail.task.project ?? detail.record.lane}{" "}
            ·{" "}
            <a href={`/ui/tasks/${detail.task.id}`}>
              {!globalOriginal && detail.task.title_ko && !detail.task.title_ko_stale
                ? detail.task.title_ko
                : detail.task.title}
              {detail.task.title_ko_stale && (
                <small className="hk-translation-stale"> 갱신 필요</small>
              )}
            </a>
            <Icon name="arrow-square-out" />
          </p>
          <p className="decision-task-state">
            작업 상태: <Chip kind="status" state={detail.task.state} />
          </p>
        </>
      ) : (
        <p className="decision-task-link">{detail.record.lane}</p>
      )}
      {closed && (
        <section className="decision-closed-note">
          <p className="decision-closed-title">
            <StateIcon state={stateShape(state)} />
            <span>{closed.title}</span>
          </p>
          {closed.description && (
            <p className="decision-closed-desc">{closed.description}</p>
          )}
          {closed.link && <a href={closed.link.href}>{closed.link.label}</a>}
        </section>
      )}
      {state === "uncleaned" && (
        <p className="decision-uncleaned">
          종료된 태스크에 남은 미정리 요청입니다.{" "}
          <a href="#decision-history">이력 보기</a>
        </p>
      )}
      {req && (
        <>
          <section className="decision-recommendation" aria-label="권고">
            <p>{recommended ? <>권고: {recommendedLabel}{req.reason && <> — {req.reason}</>}</> : "권고 없음 — 요청자가 권고를 주지 않았습니다"}</p>
            {req.recommendation_reason && <p className="decision-recommendation-reason">{req.recommendation_reason}</p>}
          </section>
          {req.unverified && req.unverified.length > 0 && (
            <section className="decision-unverified">
              <h2>검증 안 된 것</h2>
              <ul>{req.unverified.map((item) => <li key={item}>{item}</li>)}</ul>
            </section>
          )}
          {req.one_fix && (
            <section className="decision-one-fix">
              <h2>고칠 점 하나</h2>
              <p>{req.one_fix}</p>
            </section>
          )}
          {req.grounds && req.grounds.length > 0 && (
            <section className="decision-grounds">
              <h2>근거</h2>
              <ul>{req.grounds.map((item) => <li key={item}>{item}</li>)}</ul>
            </section>
          )}
          {detail.answerable && req.allow_free && (
            <label className="decision-memo">
              메모 · 한 가지 고칠 점
              <textarea
                className="hk-input"
                value={text}
                disabled={!editable}
                onFocus={() => setMemoFocus(true)}
                onBlur={() => setMemoFocus(false)}
                onChange={(e) => { setText(e.target.value); setStale(false); }}
              />
            </label>
          )}
          {!detail.answerable && req.resolution?.text && <p>메모: {req.resolution.text}</p>}
          <details>
            <summary>맥락</summary>
            <p>
              {detail.task?.title} · {detail.task ? stateLabel(detail.task.state) : ""}
            </p>
            {req.doc && <a href={`/ui/doc/${req.doc}`}>{req.doc}</a>}
            {req.refs?.map((ref) => (
              <p key={ref}>{ref}</p>
            ))}
          </details>
          <details id="decision-history">
            <summary>이력</summary>
            {detail.history.map((h) => (
              <div key={h.id} className="decision-history-item">
                <span className="decision-history-main">
                  {h.id} · revision {h.revision} · {label(h.state)}
                </span>
                <span className="decision-history-sub">
                  {parseQuestion(!original && h.question_ko && !h.question_ko_stale ? h.question_ko : h.question).heading}
                </span>
              </div>
            ))}
            {detail.attempts.map((a) => (
              <div key={a.id} className="decision-history-item">
                <span className="decision-history-main">
                  {attemptResult(a.result)} · {a.actor} · {a.channel}
                </span>
                <span className="decision-history-sub">
                  {formatMinuteKST(a.received_at) ?? a.received_at}
                </span>
              </div>
            ))}
          </details>
          {oldDrafts.map((d) => (
            <aside key={d.request}>
              이전 revision 초안 ({d.request}): {d.draft.option} {d.draft.text}
            </aside>
          ))}
        </>
      )}
      {detail.answerable && (
        <div
          className="decision-cta"
          data-memo-focus={memoFocus ? "true" : undefined}
          hidden={narrow && memoFocus ? true : undefined}
        >
          {screen === "unconfirmed" ? (
            <>
              <ResultBadge result="unconfirmed" />
              <p>
                {body?.request_id} · {body?.event_key} · {sentAt}
              </p>
              <button type="button" className="hk-button" onClick={checkResult}>
                결과 확인
              </button>
              {checked && body && (
                <button
                  type="button"
                  className="hk-button hk-button--primary"
                  disabled={!readCsrfToken()}
                  onClick={() => {
                    if (!busy.current) {
                      busy.current = true;
                      void send(body);
                    }
                  }}
                >
                  다시 보내기
                </button>
              )}
              {!readCsrfToken() && (
                <p>
                  로그인을 다시 확인하려면 새로고침하세요{" "}
                  <a href={location.pathname + location.search}>새로고침</a>
                </p>
              )}
            </>
          ) : (
            <>
              <span className="decision-cta-state">
                <span
                  className="decision-cta-line1"
                  data-chosen={chosen ? "true" : undefined}
                >
                  {barLine1}
                </span>
                <span className="decision-cta-line2">{barLine2}</span>
              </span>
              <button
                ref={opener}
                type="button"
                className="hk-button hk-button--primary decision-answer"
                disabled={answerDisabled}
                onClick={() => {
                  if (!chosen && !freeMemo) {
                    setError("선택지 또는 메모를 입력하세요");
                    return;
                  }
                  setError("");
                  setScreen("confirming");
                }}
              >
                {screen === "sending" ? "전송 중" : "답변 확인"}
              </button>
              {!readCsrfToken() && (
                <p>
                  로그인을 다시 확인하려면 새로고침하세요{" "}
                  <a href={location.pathname + location.search}>새로고침</a>
                </p>
              )}
            </>
          )}
          {error && (
            <p id="decision-error" role="alert">
              {error}
            </p>
          )}
        </div>
      )}
      {!detail.answerable && error && (
        <p id="decision-error" role="alert">
          {error}
        </p>
      )}
      {screen === "confirming" && req && (
        <ConfirmSheet
          recordId={detail.record.id}
          revision={req.revision}
          state={state}
          option={chosen}
          optionLabel={chosen ? chosenLabel : "직접 입력"}
          question={
            <>
              <span className="decision-sheet-question-heading">
                {question.heading}
              </span>
              <QuestionFields fields={question.fields} />
            </>
          }
          text={text}
          defaultOption={req.default_option}
          onEdit={close}
          onConfirm={() => void confirm()}
        />
      )}
      {result && <ResultBadge result={result} raw={rawResult} />}
    </article>
  );
}
