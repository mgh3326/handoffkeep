import { useEffect, useRef, type ReactNode } from "react";
import { DecisionChip, stateChip } from "./DecisionChip";
import type { Option } from "./types";

// The last check before a direct answer is sent (hk 10404). Escape and 수정
// both close the sheet and keep the choice and memo; the sheet never asks a
// browser confirm dialog. Only the body scrolls; the title and buttons stay.
export function ConfirmSheet({
  recordId,
  revision,
  state,
  option,
  optionLabel,
  question,
  text,
  defaultOption,
  onEdit,
  onConfirm,
}: {
  recordId: number;
  revision: number;
  state: string;
  option?: Option;
  optionLabel: string;
  question: ReactNode;
  text: string;
  defaultOption?: string;
  onEdit: () => void;
  onConfirm: () => void;
}) {
  const sheet = useRef<HTMLElement>(null);
  const edit = useRef<HTMLButtonElement>(null);
  useEffect(() => {
    edit.current?.focus();
  }, []);
  useEffect(() => {
    const onKey = (event: KeyboardEvent) => {
      if (event.key === "Escape") {
        event.preventDefault();
        onEdit();
      }
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [onEdit]);
  const trap = (event: React.KeyboardEvent) => {
    if (event.key !== "Tab") return;
    const buttons = Array.from(
      sheet.current?.querySelectorAll<HTMLElement>(
        "button:not([disabled]), a[href], summary",
      ) ?? [],
    );
    if (buttons.length === 0) return;
    const first = buttons[0];
    const last = buttons[buttons.length - 1];
    const active = document.activeElement;
    if (event.shiftKey) {
      if (active === first || !sheet.current?.contains(active)) {
        event.preventDefault();
        last.focus();
      }
    } else if (active === last || !sheet.current?.contains(active)) {
      event.preventDefault();
      first.focus();
    }
  };
  return (
    <div className="decision-scrim">
      <section
        className="decision-sheet"
        role="dialog"
        aria-modal="true"
        aria-label="답변 확인"
        ref={sheet}
        onKeyDown={trap}
      >
        <header className="decision-sheet-head">
          <div className="decision-sheet-title">
            <h2>답변 확인</h2>
            <span className="decision-sheet-ref">
              결정 #{recordId} · <span>revision {revision}</span>
            </span>
          </div>
          <div className="decision-sheet-status">
            <DecisionChip {...stateChip(state)} />
          </div>
        </header>
        <div className="decision-sheet-body">
          <div className="decision-sheet-block">
            <span className="decision-sheet-label">선택한 답</span>
            <div className="decision-sheet-pick">
              {option && (
                <span className="decision-option-key" aria-hidden="true">
                  {option.key}
                </span>
              )}
              <span className="decision-sheet-answer">{optionLabel}</span>
              {option?.recommended && (
                <DecisionChip group="done" label="권장" icon="check" />
              )}
              {option && defaultOption === option.key && (
                <DecisionChip group="neutral" label="미응답 시 기본값" />
              )}
            </div>
          </div>
          <div className="decision-sheet-block">
            <span className="decision-sheet-label">질문</span>
            <div className="decision-sheet-question">{question}</div>
          </div>
          <div className="decision-sheet-block">
            <span className="decision-sheet-label">메모</span>
            <p className="decision-sheet-memo">
              {text.trim() ? text : "없음"}
            </p>
          </div>
          <p className="decision-sheet-note">
            직접 답(operator_direct)으로 기록됩니다. 보낸 뒤에는 이 화면에서 답을
            바꿀 수 없습니다.
          </p>
        </div>
        <div className="decision-actions">
          <button type="button" className="hk-button" ref={edit} onClick={onEdit}>
            수정
          </button>
          <button
            type="button"
            className="hk-button hk-button--primary"
            onClick={onConfirm}
          >
            답변 보내기
          </button>
        </div>
      </section>
    </div>
  );
}
