import { Icon, type IconName } from "../shared/Icon";
import { inlineSrc, isSound, mediaKind } from "../shared/media";
import { Chip } from "../shared/ui/Chip";
import { formatFile } from "./format";
import type { Pointer, PointerLink, Request } from "./types";

export const MATERIALS_ID = "decision-materials";

/** What the request points at, one entry per line, its document first. A
 * response without `pointers` still shows every line. */
export function pointersOf(request: Request): Pointer[] {
  if (request.pointers) return request.pointers;
  const lines = (request.refs ?? []).map((text) => ({ text, links: [] }));
  if (!request.doc) return lines;
  const url = `/ui/doc/${request.doc}`;
  const doc: PointerLink = { kind: "document", ref: request.doc, url };
  return [{ text: request.doc, links: [doc] }, ...lines];
}

const kinds: Record<PointerLink["kind"], { label: string; icon: IconName }> = {
  task: { label: "작업", icon: "check-square" },
  document: { label: "문서", icon: "file-text" },
  attachment: { label: "첨부", icon: "paperclip" },
};
const missing: Record<PointerLink["kind"], string> = {
  task: "찾을 수 없는 작업입니다",
  document: "찾을 수 없는 문서입니다",
  attachment: "찾을 수 없는 첨부입니다",
};

function titleOf(link: PointerLink, original: boolean): string {
  if (link.kind === "task") {
    const translated = !original && !link.title_ko_stale && link.title_ko;
    return translated || link.title || `작업 ${link.ref}`;
  }
  return link.title || link.ref;
}
// A file the server shows in place opens there; any other one downloads.
function hrefOf(link: PointerLink): string | undefined {
  return link.kind === "attachment" && (mediaKind(link.mime) || isSound(link.mime))
    ? inlineSrc(link.ref)
    : link.url;
}

// True when the line holds nothing but its one link: "hk 12", "hk:doc a/b".
// "a/b#part" says more: the link's title does not name the section.
function restates(pointer: Pointer): boolean {
  if (pointer.links.length !== 1) return false;
  const { ref } = pointer.links[0];
  const text = pointer.text.trim();
  if (!text.endsWith(ref)) return false;
  const before = text.slice(0, text.length - ref.length);
  return /^(hk)?[\s:=/#]*(task|doc|attachment)?[\s:=/#]*$/i.test(before);
}

function MaterialLink({
  link,
  own,
  original,
}: {
  link: PointerLink;
  /** The request's own document, as the request names it. */
  own?: string;
  original: boolean;
}) {
  const kind = kinds[link.kind];
  if (link.missing || !link.url)
    return (
      <span className="decision-material">
        <Icon name="warning" />
        <span className="decision-material-text">
          <span className="decision-material-title">
            {link.kind === "task" ? `작업 ${link.ref}` : link.ref}
          </span>
          <span className="decision-material-meta">{missing[link.kind]}</span>
        </span>
      </span>
    );
  const file = link.kind === "attachment" ? formatFile(link.mime, link.size_bytes) : "";
  return (
    <a
      className="decision-material"
      href={hrefOf(link)}
      {...(link.kind === "attachment" && { target: "_blank", rel: "noreferrer" })}
    >
      <Icon name={kind.icon} />
      <span className="decision-material-text">
        <span className="decision-material-title">{own ? "요청 문서" : titleOf(link, original)}</span>
        <span className="decision-material-meta">
          <span>
            {own ?? kind.label}
            {link.kind === "task" && ` ${link.ref}`}
            {file && ` · ${file}`}
          </span>
          {link.kind === "task" && link.state && (
            <Chip kind="status" state={link.state} />
          )}
        </span>
      </span>
      <Icon name="arrow-square-out" />
    </a>
  );
}

// Every line a request points at, unfolded, with a link to each task, document
// and attachment it names (hk 10825). A line that names none stays text, and
// the line itself is shown whenever the link does not already say it.
export function Materials({
  pointers,
  doc,
  original,
}: {
  pointers: Pointer[];
  doc?: string;
  original: boolean;
}) {
  if (pointers.length === 0) return null;
  return (
    <section className="decision-materials" aria-labelledby={MATERIALS_ID}>
      <h2 id={MATERIALS_ID} tabIndex={-1}>자료 {pointers.length}개</h2>
      <ul>
        {pointers.map((pointer, index) => {
          const own = index === 0 && doc && pointer.text === doc ? doc : undefined;
          return (
            <li key={index}>
              {pointer.links.map((link) => (
                <MaterialLink
                  key={`${link.kind}:${link.ref}:${link.url ?? ""}`}
                  link={link}
                  own={own}
                  original={original}
                />
              ))}
              {pointer.links.length === 0 ? (
                <span className="decision-material">
                  <Icon name="text-align-left" />
                  <span className="decision-material-title">{pointer.text}</span>
                </span>
              ) : (
                !(own && !pointer.links[0].missing) &&
                !restates(pointer) && (
                  <p className="decision-material-line">{pointer.text}</p>
                )
              )}
            </li>
          );
        })}
      </ul>
    </section>
  );
}
