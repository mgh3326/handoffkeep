import { useCallback, useState } from "react";
import { usePoll } from "../shared/usePoll";
import { formatDayKST } from "../shared/time";
import { loadWebBuildGame, loadWebBuilds } from "./api";
import { canOpen, closedText, expiryText, KIND_LABEL, shortCommit, STATE_LABEL } from "./labels";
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

/** The older rows of one game, loaded when the card's button is pressed. */
function PreviousVersions({ build }: { build: WebBuild }) {
  const [older, setOlder] = useState<{ status: "idle" } | { status: "loading" } | { status: "failed" } | { status: "loaded"; rows: WebBuild[] }>({ status: "idle" });
  const open = useCallback(async () => {
    setOlder({ status: "loading" });
    try {
      const page = await loadWebBuildGame(build.game);
      setOlder({ status: "loaded", rows: page.builds.filter((row) => row.id < build.id) });
    } catch {
      setOlder({ status: "failed" });
    }
  }, [build.game, build.id]);
  if (older.status === "idle") {
    return <button type="button" className="wb-older-toggle" onClick={() => void open()}>이전 버전 보기</button>;
  }
  if (older.status === "loading") return <p role="status" className="wb-older-note">이전 버전 불러오는 중…</p>;
  if (older.status === "failed") {
    return (
      <p role="alert" className="wb-older-note">
        이전 버전을 불러오지 못했습니다. <button type="button" className="wb-older-toggle" onClick={() => void open()}>다시 시도</button>
      </p>
    );
  }
  if (older.rows.length === 0) return <p className="wb-older-note">이전 버전이 없습니다.</p>;
  return (
    <ul className="wb-older" aria-label={`${build.name} 이전 버전`}>
      {older.rows.map((row) => (
        <li key={row.id} className="wb-older-row">
          <div className="wb-older-head">
            <span className="wb-version">{row.version}</span>
            <span className={`wb-state wb-state--${row.state}`}>{STATE_LABEL[row.state]}</span>
            <time dateTime={row.created_at}>{formatDayKST(row.created_at)}</time>
          </div>
          <p className="wb-changes">{row.changes}</p>
          {canOpen(row) ? <OpenLink build={row} /> : null}
        </li>
      ))}
    </ul>
  );
}

function Card({ build }: { build: WebBuild }) {
  const expiry = expiryText(build);
  const closed = closedText(build);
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
        {expiry ? <span>{expiry}</span> : null}
        {closed ? <span className="wb-closed">{closed}</span> : null}
      </p>
      <p className="wb-changes">{build.changes}</p>
      <p className="wb-links">
        <a href={`/ui/tasks/${build.task_id}`}>작업 #{build.task_id}</a>
        <a href={`https://github.com/${build.repo}/commit/${build.commit_sha}`} target="_blank" rel="noopener noreferrer">
          {build.repo} · {shortCommit(build.commit_sha)}
        </a>
      </p>
      {canOpen(build) ? <OpenLink build={build} /> : null}
      {build.previous_id !== undefined ? <PreviousVersions build={build} /> : null}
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
          목록을 불러오지 못했습니다 · 1분마다 자동으로 다시 시도합니다. <button type="button" className="wb-older-toggle" onClick={retry}>다시 시도</button>
        </p>
      ) : null}
      {!data && !failed ? <p className="wb-empty" role="status">불러오는 중…</p> : null}
      {failed && data ? (
        <p className="wb-notice" role="alert">
          갱신에 실패했습니다. 아래는 마지막으로 불러온 자료입니다. <button type="button" className="wb-older-toggle" onClick={retry}>다시 시도</button>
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
