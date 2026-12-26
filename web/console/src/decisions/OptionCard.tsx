import { useState, type ReactNode } from "react";
import { Icon } from "../shared/Icon";
import { inlineSrc, isSound, MAX_INLINE_BYTES, mediaKind } from "../shared/media";
import { DecisionChip } from "./DecisionChip";
import { SoundRow, stopOtherMedia } from "./SoundRow";
import type { Option, OptionAttachment } from "./types";

type InlineMedia = {
  attachment: OptionAttachment;
  kind: "image" | "video";
  url: string;
  caption: string;
};
type LinkMedia = { attachment: OptionAttachment; url: string; caption: string };

function captionOf(attachment: OptionAttachment): string {
  return (
    attachment.caption ||
    attachment.original_name ||
    `${attachment.sha256.slice(0, 12)}…`
  );
}
function tooLarge(attachment: OptionAttachment): boolean {
  return (
    attachment.size_bytes !== undefined &&
    attachment.size_bytes > MAX_INLINE_BYTES
  );
}
function inlineKind(attachment: OptionAttachment): "image" | "video" | null {
  return tooLarge(attachment) ? null : mediaKind(attachment.mime);
}
function splitMedia(attachments?: OptionAttachment[]): {
  inline: InlineMedia[];
  sounds: LinkMedia[];
  links: LinkMedia[];
} {
  const inline: InlineMedia[] = [];
  const sounds: LinkMedia[] = [];
  const links: LinkMedia[] = [];
  for (const attachment of attachments ?? []) {
    const url = inlineSrc(attachment.sha256);
    const caption = captionOf(attachment);
    const kind = inlineKind(attachment);
    if (kind) inline.push({ attachment, kind, url, caption });
    else if (isSound(attachment.mime) && !tooLarge(attachment))
      sounds.push({ attachment, url, caption });
    else links.push({ attachment, url, caption });
  }
  return { inline, sounds, links };
}

/** A picture or video option card uses the picture layout (hk 10404). */
export function hasInlineMedia(option: Option): boolean {
  return (option.attachments ?? []).some(
    (attachment) => inlineKind(attachment) !== null,
  );
}

// A picture that cannot load is replaced by a text line; the card stays a
// selectable option and the caption below stays visible.
function Picture({ media }: { media: InlineMedia }) {
  const [failed, setFailed] = useState(false);
  if (media.kind === "video")
    return (
      <figure className="decision-pic-video">
        <video
          controls
          preload="metadata"
          src={media.url}
          aria-label={media.caption}
          onClick={(event) => event.stopPropagation()}
          onPlay={(event) => stopOtherMedia(event.currentTarget)}
        />
      </figure>
    );
  return (
    <a
      className="decision-pic-link"
      href={media.url}
      target="_blank"
      rel="noreferrer"
      aria-label={`${media.caption} 원본 크게 보기`}
      onClick={(event) => event.stopPropagation()}
    >
      <span className="decision-pic-fig">
        {failed ? (
          <span className="decision-pic-fallback">그림을 불러오지 못했습니다</span>
        ) : (
          <img
            src={media.url}
            alt={media.caption}
            loading="lazy"
            onError={() => setFailed(true)}
          />
        )}
      </span>
    </a>
  );
}

function OptionChips({
  option,
  defaultOption,
  note,
}: {
  option: Option;
  defaultOption?: string;
  note?: ReactNode;
}) {
  if (!note && !option.recommended && defaultOption !== option.key) return null;
  return (
    <span className="hk-chips">
      {note}
      {option.recommended && (
        <DecisionChip group="done" label="권장" icon="check" />
      )}
      {defaultOption === option.key && (
        <DecisionChip group="neutral" label="미응답 시 기본값" />
      )}
    </span>
  );
}

// One option of a decision, as a card: its key, its label and chips, and the
// pictures, videos and sounds the operator compares it by (hk 4788). A text
// option is a radio button; a picture option is a radio that holds a link to
// each picture, so opening the picture does not pick the option (hk 10404).
// Sounds and other files follow the radio, outside it (hk 10825).
export function OptionCard({
  option,
  index,
  label,
  answerable,
  selected,
  editable,
  defaultOption,
  note,
  onSelect,
}: {
  option: Option;
  index: number;
  label: string;
  answerable: boolean;
  selected: boolean;
  editable: boolean;
  defaultOption?: string;
  note?: ReactNode;
  onSelect?: () => void;
}) {
  const { inline, sounds, links } = splitMedia(option.attachments);
  const mediaCard = inline.length > 0;
  const chips = (
    <OptionChips option={option} defaultOption={defaultOption} note={note} />
  );
  const labelText = `${index + 1}. ${label}`;
  const mark =
    !answerable && !selected ? null : (
      <span className="decision-option-mark" aria-hidden="true">
        {selected && <Icon name="check" />}
      </span>
    );
  const content = (
    <>
      <span className="decision-option-top">
        <span className="decision-option-key" aria-hidden="true">
          {option.key}
        </span>
        {!mediaCard && chips}
        {mark}
      </span>
      {inline.map((media) => (
        <Picture key={media.attachment.sha256} media={media} />
      ))}
      <span className="decision-option-label">{labelText}</span>
      {mediaCard && chips}
      {inline.map((media) => (
        <span
          key={`${media.attachment.sha256}-caption`}
          className="decision-pic-desc"
        >
          <span className="decision-pic-cap">{media.caption}</span>
          <a
            className="decision-pic-big"
            href={media.url}
            target="_blank"
            rel="noreferrer"
            onClick={(event) => event.stopPropagation()}
          >
            <Icon name="arrow-square-out" />
            <span>크게 보기</span>
          </a>
        </span>
      ))}
    </>
  );
  const linkNodes = links.map((link) => (
    <a
      key={link.attachment.sha256}
      className="decision-option-link"
      href={link.url}
      target="_blank"
      rel="noreferrer"
      onClick={(event) => event.stopPropagation()}
    >
      {link.caption}
    </a>
  ));
  const files = (
    <>
      {sounds.map((sound) => (
        <SoundRow
          key={sound.attachment.sha256}
          url={sound.url}
          caption={sound.caption}
          mime={sound.attachment.mime}
          size={sound.attachment.size_bytes}
        />
      ))}
      {linkNodes}
    </>
  );
  const cardClass = `decision-option-card${mediaCard ? " decision-option-card--media" : ""}`;
  const cardAttrs = {
    "data-option-key": option.key,
    "data-selected": selected ? "true" : undefined,
    "data-answerable": answerable ? "true" : undefined,
  };
  if (!answerable)
    return (
      <div className={cardClass} {...cardAttrs}>
        <div className="decision-option">{content}</div>
        {files}
      </div>
    );
  if (mediaCard) {
    const selectable = editable;
    return (
      <div
        className={cardClass}
        {...cardAttrs}
        onClick={(event) => {
          if (!selectable) return;
          if ((event.target as Element).closest("a, video, .decision-sound"))
            return;
          onSelect?.();
        }}
      >
        <div
          className="decision-option"
          role="radio"
          tabIndex={selectable ? 0 : undefined}
          aria-checked={selected}
          aria-disabled={selectable ? undefined : true}
          onKeyDown={(event) => {
            if (!selectable || event.target !== event.currentTarget) return;
            if (event.key === " " || event.key === "Enter") {
              event.preventDefault();
              onSelect?.();
            }
          }}
        >
          {content}
        </div>
        {files}
      </div>
    );
  }
  return (
    <div className={cardClass} {...cardAttrs}>
      <button
        type="button"
        role="radio"
        aria-checked={selected}
        disabled={!editable}
        className="decision-option"
        onClick={onSelect}
      >
        {content}
      </button>
      {files}
    </div>
  );
}
