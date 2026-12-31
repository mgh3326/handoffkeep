import { useCallback, useState } from "react";
import { usePoll } from "../shared/usePoll";
import { formatDayKST } from "../shared/time";
import { loadWebBuildGame, loadWebBuilds } from "./api";
import { canOpen, expiryText, KIND_LABEL, noAddressText, shortCommit, STATE_LABEL } from "./labels";
import type { WebBuild } from "./types";
import "./web-builds.css";

const POLL_MS = 60_000;

function OpenLink({ build }: { build: WebBuild }) {
  return (
    <a className="wb-open" href={`/ui/web-builds/${build.id}/open`} target="_blank" rel="noopener noreferrer">
      해 보기<span className="hk-sr-only"> (새 탭)</span>
    </a>
  );
}

/** The expiry and no-address words of a row, as spans of its meta line. */
function NoteSpans({ build }: { build: WebBuild }) {
  const expiry = expiryText(build);
  const missing = noAddressText(build);
  return (
    <>
      {expiry ? <span>{expiry}</span> : null}
      {missing ? <span className="wb-closed">{missing}</span> : null}
    </>
  );
}

/** The older rows of one game, read a page at a time. `rows` are the rows
 * shown so far; `after` is the cursor of the page being read or retried, and
 * `next` the cursor of the page after the last one read (null when none). */
type Older =
  | { phase: "idle" }
  | { phase: "loading"; rows: WebBuild[]; after: number | null }
  | { phase: "failed"; rows: WebBuild[]; after: number | null }
  | { phase: "ready"; rows: WebBuild[]; next: number | null };

function useOlderVersions(build: WebBuild) {
  const [older, setOlder] = useState<Older>({ phase: "idle" });
  const readPage = useCallback(
    async (rows: WebBuild[], after: number | null) => {
      setOlder({ phase: "loading", rows, after });
      try {
        const page = await loadWebBuildGame(build.game, after ?? undefined);
        // Rows already shown stay, and no row is shown twice; the card's own row
        // is not an older one.
        const seen = new Set(rows.map((row) => row.id));
        const fresh = page.builds.filter((row) => row.id < build.id && !seen.has(row.id));
        setOlder({ phase: "ready", rows: [...rows, ...fresh], next: page.next_after });
      } catch {
        setOlder({ phase: "failed", rows, after });
      }
    },
    [build.game, build.id],
  );
  return { older, readPage };
}

function OlderRow({ row }: { row: WebBuild }) {
  return (
    <li className="wb-older-row">
      <div className="wb-older-head">
        <span className="wb-version">{row.version}</span>
        <span className={`wb-state wb-state--${row.state}`}>{STATE_LABEL[row.state]}</span>
        <time dateTime={row.created_at}>{formatDayKST(row.created_at)}</time>
        <NoteSpans build={row} />
      </div>
      <p className="wb-changes">{row.changes}</p>
      {canOpen(row) ? <OpenLink build={row} /> : null}
    </li>
  );
}

function OlderVersions({
  build,
  older,
  readPage,
}: {
  build: WebBuild;
  older: Older;
  readPage: (rows: WebBuild[], after: number | null) => Promise<void>;
}) {
  if (older.phase === "idle") return null;
  const { rows } = older;
  return (
    <div className="wb-older-block">
      {rows.length > 0 ? (
        <ul className="wb-older" aria-label={`${build.name} 이전 버전`}>
          {rows.map((row) => (
            <OlderRow key={row.id} row={row} />
          ))}
        </ul>
      ) : null}
      {older.phase === "loading" ? <p role="status" className="wb-older-note">이전 버전 불러오는 중…</p> : null}
      {older.phase === "failed" ? (
        <p role="alert" className="wb-older-note">
          이전 버전을 불러오지 못했습니다.{" "}
          <button type="button" className="wb-secondary" onClick={() => void readPage(rows, older.after)}>
            다시 시도
          </button>
        </p>
      ) : null}
      {older.phase === "ready" && rows.length === 0 ? <p className="wb-older-note">이전 버전이 없습니다.</p> : null}
      {older.phase === "ready" && older.next !== null ? (
        <button type="button" className="wb-secondary wb-more" onClick={() => void readPage(rows, older.next)}>
          더 보기
        </button>
      ) : null}
    </div>
  );
}

function Card({ build }: { build: WebBuild }) {
  const { older, readPage } = useOlderVersions(build);
  const hasOlder = build.previous_id !== undefined;
  return (
    <li className={`wb-card${build.state === "your_turn" ? " wb-card--your-turn" : ""}`}>
      <div className="wb-card-head">
        <h2 className="wb-name">{build.name}</h2>
        <span className={`wb-state wb-state--${build.state}`}>{STATE_LABEL[build.state]}</span>
      </div>
      <p className="wb-meta">
        <span className="wb-version">{build.version}</span>
        <span>{KIND_LABEL[build.kind]}</span>
        <span>
          올린 날 <time dateTime={build.created_at}>{formatDayKST(build.created_at)}</time>
        </span>
        <NoteSpans build={build} />
      </p>
      <p className="wb-changes">{build.changes}</p>
      <p className="wb-links">
        <a href={`/ui/tasks/${build.task_id}`}>작업 #{build.task_id}</a>
        <a href={build.commit_url} target="_blank" rel="noopener noreferrer">
          {build.repo} · {shortCommit(build.commit_sha)}
        </a>
      </p>
      <div className="wb-actions">
        {canOpen(build) ? <OpenLink build={build} /> : null}
        {hasOlder && older.phase === "idle" ? (
          <button type="button" className="wb-secondary" onClick={() => void readPage([], null)}>
            이전 버전 보기
          </button>
        ) : null}
      </div>
      {hasOlder ? <OlderVersions build={build} older={older} readPage={readPage} /> : null}
    </li>
  );
}

export function WebBuildsPage() {
  const [attempt, setAttempt] = useState(0);
  const load = useCallback(() => loadWebBuilds(), [attempt]);
  const { data, failed } = usePoll(load, POLL_MS);
  const retry = () => setAttempt((n) => n + 1);
  return (
    <main className="wb-root" aria-label="웹 빌드">
      <h1 className="wb-title">웹 빌드</h1>
      {failed && !data ? (
        <p className="wb-notice" role="alert">
          목록을 불러오지 못했습니다 · 1분마다 자동으로 다시 시도합니다. <button type="button" className="wb-secondary" onClick={retry}>다시 시도</button>
        </p>
      ) : null}
      {!data && !failed ? <p className="wb-empty" role="status">불러오는 중…</p> : null}
      {failed && data ? (
        <p className="wb-notice" role="alert">
          갱신에 실패했습니다. 아래는 마지막으로 불러온 자료입니다. <button type="button" className="wb-secondary" onClick={retry}>다시 시도</button>
        </p>
      ) : null}
      {data ? (
        data.builds.length === 0 ? (
          <p className="wb-empty">올려 둔 웹 빌드가 없습니다.</p>
        ) : (
          <ul className="wb-list">
            {data.builds.map((build) => (
              <Card key={build.id} build={build} />
            ))}
          </ul>
        )
      ) : null}
    </main>
  );
}
