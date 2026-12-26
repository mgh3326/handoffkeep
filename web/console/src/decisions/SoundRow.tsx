import { useId, useRef, useState } from "react";
import { Icon } from "../shared/Icon";
import { formatFile, formatSeconds } from "./format";

type Phase = "idle" | "loading" | "playing" | "paused" | "failed";

/** Pauses every other sound and video that is playing. A sound goes back to its
 * start, so each comparison begins at the same place; a video keeps its place,
 * and so does a sound the operator paused by hand. */
export function stopOtherMedia(current: HTMLMediaElement | null): void {
  for (const media of document.querySelectorAll<HTMLMediaElement>(
    ".decision-page audio, .decision-page video",
  )) {
    if (media === current || media.paused) continue;
    media.pause();
    if (media instanceof HTMLAudioElement) media.currentTime = 0;
  }
}

// The sound asked for last, and the sounds asked for but not heard yet.
let latest: HTMLMediaElement | null = null;
const waiting = new WeakSet<HTMLMediaElement>();

// Asking for a sound drops the ones still loading; one that is heard goes on
// until this one is heard.
function ask(current: HTMLAudioElement): void {
  for (const other of document.querySelectorAll<HTMLAudioElement>(
    ".decision-page audio",
  )) {
    if (other === current || !waiting.delete(other)) continue;
    other.pause();
    other.currentTime = 0;
  }
  latest = current;
  waiting.add(current);
}

// `playing` also fires when an earlier sound resumes after a stall. Only the
// sound asked for last may stop the others (hk 10891).
function hear(current: HTMLAudioElement): void {
  waiting.delete(current);
  if (current === latest) stopOtherMedia(current);
}

// One sound of a decision option: a row that is one play button (hk 10825).
// It sits beside the option's radio, never inside it, so playing does not pick
// the option and picking does not play. The other sounds stop only once this
// one is heard, so a file that cannot load leaves them playing.
export function SoundRow({
  url,
  caption,
  mime,
  size,
}: {
  url: string;
  caption: string;
  mime?: string;
  size?: number;
}) {
  const audio = useRef<HTMLAudioElement>(null);
  const [phase, setPhase] = useState<Phase>("idle");
  const [heard, setHeard] = useState(false);
  const [time, setTime] = useState(0);
  const [length, setLength] = useState<number | null>(null);
  const statusId = useId();

  const total = length === null ? "" : formatSeconds(length, length);
  const at = `${formatSeconds(time, length ?? time)}${total && ` / ${total}`}`;
  const status = {
    idle: heard
      ? `들음${total && ` · ${total}`}`
      : total || formatFile(mime, size),
    loading: "불러오는 중",
    playing: `재생 중 ${at}`,
    paused: `멈춤 ${at}`,
    failed: "불러오지 못했습니다",
  }[phase];
  const on = phase === "playing" || phase === "loading";
  const action = phase === "failed" ? "다시 시도" : on ? "멈추기" : "재생";
  const progress =
    (phase === "playing" || phase === "paused") && length
      ? Math.min(1, time / length)
      : 0;

  function toggle() {
    const el = audio.current;
    if (!el) return;
    if (on) {
      el.pause();
      if (phase === "loading") setPhase("idle");
      return;
    }
    ask(el);
    if (phase === "failed") el.load();
    setHeard(false);
    setPhase("loading");
    // A file that cannot load also fires `error`; a pause during the load
    // rejects with AbortError and is not a failure.
    el.play()?.catch((error: unknown) => {
      const name = error instanceof DOMException ? error.name : "";
      if (name === "AbortError") return;
      setPhase(name === "NotSupportedError" ? "failed" : "idle");
    });
  }

  return (
    <div className="decision-sound" data-phase={phase}>
      <button
        type="button"
        className="decision-sound-play"
        aria-label={`${caption} ${action}`}
        aria-describedby={statusId}
        onClick={toggle}
      >
        <span className="decision-sound-mark">
          <Icon name={phase === "failed" ? "warning" : on ? "pause" : "play"} />
        </span>
        <span className="decision-sound-text">
          <span className="decision-sound-caption">{caption}</span>
          <span className="decision-sound-status" id={statusId}>
            {phase === "idle" && heard && <Icon name="check" />}
            {status}
            {phase === "failed" && (
              <span className="decision-sound-retry">다시 시도</span>
            )}
          </span>
        </span>
        <span
          className="decision-sound-progress"
          aria-hidden="true"
          style={{ transform: `scaleX(${progress})` }}
        />
      </button>
      {phase === "failed" && (
        <a
          className="decision-option-link"
          href={url}
          target="_blank"
          rel="noreferrer"
        >
          파일 열기
        </a>
      )}
      {/* Only a result is announced: never the running time. */}
      <span className="hk-sr-only" role="status">
        {phase === "failed"
          ? `${caption} 불러오지 못했습니다`
          : phase === "idle" && heard
            ? `${caption} 끝까지 재생됨`
            : ""}
      </span>
      <audio
        ref={audio}
        src={url}
        preload="metadata"
        onLoadedMetadata={(event) => {
          const seconds = event.currentTarget.duration;
          setLength(Number.isFinite(seconds) ? seconds : null);
        }}
        onPlaying={(event) => {
          // Queued before a pause that has already stopped this sound.
          if (event.currentTarget.paused) return;
          hear(event.currentTarget);
          setPhase("playing");
        }}
        onTimeUpdate={(event) => setTime(event.currentTarget.currentTime)}
        onPause={(event) => {
          const el = event.currentTarget;
          waiting.delete(el);
          if (el.ended) return;
          setTime(el.currentTime);
          // At 0 it was stopped for another sound, not paused by hand.
          setPhase((was) =>
            was === "failed" ? was : el.currentTime === 0 ? "idle" : "paused",
          );
        }}
        onEnded={() => {
          setHeard(true);
          setPhase("idle");
        }}
        onError={(event) => {
          waiting.delete(event.currentTarget);
          setPhase("failed");
        }}
      />
    </div>
  );
}
