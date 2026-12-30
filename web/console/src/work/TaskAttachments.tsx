// The task page's 첨부 section: images and videos shown in place (through
// /ui/files/<sha>?inline=1, which serves only an allowlisted media type
// inline), a side-by-side compare view for two or more chosen items, and a
// full-viewport enlarge view. Sounds play in a list of their own. Everything
// else stays a download link.
import { useCallback, useEffect, useRef, useState } from "react";
import type { BoardAttachment } from "../shared/boardTypes";
import { inlineSrc, isSound, MAX_INLINE_BYTES, mediaKind } from "../shared/media";
import type { MediaKind } from "../shared/media";
import { isTypingTarget } from "../shared/search";
import { formatMinuteKST } from "../shared/time";

// cited marks a file a service request's body names by sha256.
type TaskFile = BoardAttachment & { cited?: boolean };
type MediaItem = { attachment: TaskFile; kind: MediaKind };
// Which list the enlarge view steps over: the whole grid, or the chosen items
// the compare view shows.
type EnlargeScope = "grid" | "compare";
type Enlarged = { scope: EnlargeScope; index: number };

function CitedMark({ file }: { file: TaskFile }) {
  return file.cited ? <span className="work-cited">요청이 지정한 파일</span> : null;
}

function Media({ item }: { item: MediaItem }) {
  if (item.kind === "image") {
    return <img src={inlineSrc(item.attachment.sha256)} alt={item.attachment.original_name} loading="lazy" />;
  }
  return <video src={inlineSrc(item.attachment.sha256)} aria-label={item.attachment.original_name} controls preload="metadata" />;
}

function CompareView({ items, onEnlarge }: { items: MediaItem[]; onEnlarge: (index: number, opener: HTMLElement) => void }) {
  return (
    <section className="work-compare" aria-label="첨부 비교">
      <header className="work-compare-head"><h3>비교 · {items.length}개</h3></header>
      <div className="work-compare-grid">
        {items.map((item, index) => (
          <figure key={item.attachment.sha256} className="work-compare-item">
            <div className="work-compare-media"><Media item={item} /></div>
            <figcaption>
              <span>{item.attachment.original_name}</span>
              <button type="button" className="hk-button" aria-label={`${item.attachment.original_name} 크게 보기`} onClick={event => onEnlarge(index, event.currentTarget)}>크게 보기</button>
            </figcaption>
          </figure>
        ))}
      </div>
    </section>
  );
}

function EnlargeView({ items, index, onClose, onStep }: { items: MediaItem[]; index: number; onClose: () => void; onStep: (delta: number) => void }) {
  const item = items[index];
  const closeRef = useRef<HTMLButtonElement>(null);
  useEffect(() => { closeRef.current?.focus(); }, []);
  useEffect(() => {
    const onKey = (event: KeyboardEvent) => {
      if (isTypingTarget(event.target)) return;
      if (event.key === "Escape") {
        event.preventDefault();
        onClose();
      } else if (event.key === "ArrowLeft") {
        event.preventDefault();
        onStep(-1);
      } else if (event.key === "ArrowRight") {
        event.preventDefault();
        onStep(1);
      }
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [onClose, onStep]);
  return (
    <div
      className="work-enlarge"
      role="dialog"
      aria-modal="true"
      aria-label={`${item.attachment.original_name} 크게 보기`}
      onClick={event => { if (event.target === event.currentTarget) onClose(); }}
    >
      <div className="work-enlarge-bar">
        <button type="button" className="hk-button" aria-label="이전" onClick={() => onStep(-1)}>←</button>
        <span>{item.attachment.original_name} · {index + 1}/{items.length}</span>
        <button type="button" className="hk-button" aria-label="다음" onClick={() => onStep(1)}>→</button>
        <button ref={closeRef} type="button" className="hk-button" onClick={onClose}>닫기</button>
      </div>
      <div className="work-enlarge-media"><Media item={item} /></div>
    </div>
  );
}

export function TaskAttachments({ attachments }: { attachments: TaskFile[] }) {
  const [selected, setSelected] = useState<string[]>([]);
  const [enlarged, setEnlarged] = useState<Enlarged | null>(null);
  const opener = useRef<HTMLElement | null>(null);
  // An archived file has no hot copy, so it is never rendered in place: the
  // line below opens the copy in Google Drive, or names where the archive holds
  // it while the Drive link is unknown.
  const archived = attachments.filter(attachment => attachment.archive_location !== "");
  const live = attachments.filter(attachment => attachment.archive_location === "");
  // Above the threshold an image or video keeps the plain link line below.
  const items: MediaItem[] = live.flatMap(attachment => {
    const kind = mediaKind(attachment.mime);
    return kind !== null && attachment.size_bytes <= MAX_INLINE_BYTES ? [{ attachment, kind }] : [];
  });
  // Derived, so a list that reloads under a different task drops stale picks.
  const chosen = items.filter(item => selected.includes(item.attachment.sha256));
  const playable = (attachment: TaskFile) => mediaKind(attachment.mime) !== null || isSound(attachment.mime);
  const sounds = live.filter(attachment => isSound(attachment.mime) && attachment.size_bytes <= MAX_INLINE_BYTES);
  // Too large to show in place: the link and its size, nothing else.
  const oversized = live.filter(attachment => playable(attachment) && attachment.size_bytes > MAX_INLINE_BYTES);
  const links = live.filter(attachment => !playable(attachment));
  const toggle = (sha: string) => setSelected(old => old.includes(sha) ? old.filter(value => value !== sha) : [...old, sha]);
  const close = useCallback(() => {
    setEnlarged(null);
    opener.current?.focus();
    opener.current = null;
  }, []);
  const open = useCallback((scope: EnlargeScope, index: number, element: HTMLElement) => {
    opener.current = element;
    setEnlarged({ scope, index });
  }, []);
  // The grid steps over every item in the grid; the compare view keeps
  // stepping over the chosen ones only.
  const itemsLength = items.length;
  const chosenLength = chosen.length;
  const step = useCallback((delta: number) => {
    setEnlarged(current => {
      if (current === null) return null;
      const count = current.scope === "compare" ? chosenLength : itemsLength;
      return { ...current, index: (current.index + delta + count) % count };
    });
  }, [chosenLength, itemsLength]);
  const viewer = enlarged === null ? [] : enlarged.scope === "compare" ? chosen : items;
  if (!attachments.length) return <p>첨부 없음</p>;
  return (
    <>
      {items.length > 0 && (
        <div className="work-media">
          <p className="work-media-hint">이미지·동영상 {items.length}개 · 두 개 이상 고르면 나란히 비교합니다</p>
          <ul className="work-media-grid" aria-label="이미지·동영상 첨부">
            {items.map((item, index) => {
              const sha = item.attachment.sha256;
              const on = selected.includes(sha);
              const name = item.attachment.original_name;
              return (
                <li key={sha} className="work-media-item" data-selected={on ? "true" : undefined}>
                  <figure>
                    {item.kind === "image" ? (
                      <button type="button" className="work-media-open" aria-label={`${name} 크게 보기`} onClick={event => open("grid", index, event.currentTarget)}>
                        <Media item={item} />
                      </button>
                    ) : (
                      <Media item={item} />
                    )}
                    <figcaption><a href={`/ui/files/${sha}`}>{name}</a> · {item.attachment.size_bytes} bytes</figcaption>
                  </figure>
                  <CitedMark file={item.attachment} />
                  <div className="work-media-actions">
                    {item.kind === "video" && (
                      <button type="button" className="hk-button" aria-label={`${name} 크게 보기`} onClick={event => open("grid", index, event.currentTarget)}>크게 보기</button>
                    )}
                    <button type="button" className="hk-button work-media-select" aria-pressed={on} onClick={() => toggle(sha)}>
                      {on ? "비교 해제" : "비교 선택"}
                    </button>
                  </div>
                </li>
              );
            })}
          </ul>
        </div>
      )}
      {chosen.length >= 2 && <CompareView items={chosen} onEnlarge={(index, element) => open("compare", index, element)} />}
      {sounds.length > 0 && (
        <ul className="work-sounds" aria-label="소리 첨부">
          {sounds.map(attachment => (
            <li key={attachment.sha256} className="work-sound">
              <span className="work-sound-name"><a href={`/ui/files/${attachment.sha256}`}>{attachment.original_name}</a> · {attachment.size_bytes} bytes</span>
              <CitedMark file={attachment} />
              <audio src={inlineSrc(attachment.sha256)} aria-label={attachment.original_name} controls preload="metadata" />
            </li>
          ))}
        </ul>
      )}
      {oversized.map(attachment => <p key={attachment.sha256}><a href={`/ui/files/${attachment.sha256}`}>{attachment.original_name}</a> · {attachment.size_bytes} bytes <CitedMark file={attachment} /></p>)}
      {links.map(attachment => <p key={attachment.sha256}><a href={`/ui/files/${attachment.sha256}`}>{attachment.original_name}</a> · {attachment.size_bytes} bytes · {attachment.mime} · {formatMinuteKST(attachment.created_at)} · {attachment.created_by} <CitedMark file={attachment} /></p>)}
      {archived.map(attachment => <p key={attachment.sha256}><a href={`/ui/files/${attachment.sha256}`}>{attachment.original_name}</a> · {attachment.size_bytes} bytes · 보관됨 · {attachment.archive_url === ""
        ? attachment.archive_location
        : <a href={attachment.archive_url} target="_blank" rel="noopener noreferrer">구글 드라이브에서 열기</a>} <CitedMark file={attachment} /></p>)}
      {enlarged !== null && viewer[enlarged.index] && <EnlargeView items={viewer} index={enlarged.index} onClose={close} onStep={step} />}
    </>
  );
}
