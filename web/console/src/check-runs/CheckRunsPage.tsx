import { useCallback, useState } from "react";
import { usePoll } from "../shared/usePoll";
import { formatMinuteKST, formatMinuteUTC } from "../shared/time";
import { loadCheckRuns } from "./api";
import { checkRunDuration } from "./duration";
import type { CheckRun, CheckRunsResponse } from "./types";
import "./check-runs.css";

const POLL_MS = 60_000;

function clock(iso: string): string {
  return formatMinuteKST(iso) ?? iso;
}

function duration(run: CheckRun): string | null {
  return checkRunDuration(run.started_at, run.ended_at);
}

function RunRow({ run }: { run: CheckRun }) {
  const passed = run.drives.filter((drive) => drive.verdict === "pass").length;
  const failed = run.drives.some((drive) => drive.verdict === "fail");
  const over = run.figures.filter((figure) => figure.limit !== undefined && figure.value > figure.limit).length;
  const length = duration(run);
  return (
    <li className={`cr-run${failed || over > 0 ? " cr-run--attention" : ""}`}>
      <a className="cr-run-link" href={`/ui/check-runs/${encodeURIComponent(run.project)}/${run.number}`}>
        <strong className="cr-run-title">{run.number}차 점검</strong>
        <span className="cr-run-meta">
          <time dateTime={run.started_at}>{clock(run.started_at)}</time>
          {length ? <span>소요 {length}</span> : null}
          <span>통과 {passed} / {run.drives.length}</span>
          <span>발견 {run.findings.length}건</span>
          <span>{over > 0 ? `한도 초과 ${over}건` : "한도 초과 없음"}</span>
        </span>
        {failed || over > 0 ? <span className="cr-attention-text">{[failed ? "실패한 주행 있음" : "", over > 0 ? `한도 초과 수치 ${over}개` : ""].filter(Boolean).join(" · ")}</span> : null}
      </a>
    </li>
  );
}

function Header({ data }: { data: CheckRunsResponse | null }) {
  return (
    <header className="cr-header">
      <h1 className="cr-title">점검 실행</h1>
      {data ? <p className="cr-as-of">기준 시각 <time dateTime={data.as_of} title={formatMinuteUTC(data.as_of) ?? data.as_of}>{clock(data.as_of)}</time></p> : null}
    </header>
  );
}

export function CheckRunsPage() {
  const [project] = useState(() => new URLSearchParams(window.location.search).get("project") ?? "");
  const load = useCallback(() => loadCheckRuns(project), [project]);
  const { data, failed } = usePoll(load, POLL_MS);
  const header = <Header data={data} />;
  if (failed && !data) return <main className="cr-root" aria-label="점검 실행">{header}<p className="cr-empty" role="alert">점검 실행 데이터를 불러오지 못했습니다. 잠시 후 다시 시도합니다.</p></main>;
  if (!data) return <main className="cr-root" aria-label="점검 실행">{header}<p className="cr-empty" role="status">점검 실행 불러오는 중…</p></main>;
  return (
    <main className="cr-root" aria-label="점검 실행">
      {header}
      {failed ? <p className="cr-notice" role="alert">갱신에 실패했습니다. 아래는 기준 시각 <time dateTime={data.as_of}>{clock(data.as_of)}</time>의 자료입니다.</p> : null}
      {data.project ? <h2 className="cr-project-heading">프로젝트 {data.project}</h2> : null}
      {data.projects.length > 1 ? <nav className="cr-projects" aria-label="점검 실행 프로젝트">{data.projects.filter((name) => name !== data.project).map((name) => <a key={name} href={`/ui/check-runs?project=${encodeURIComponent(name)}`}>{name}</a>)}</nav> : null}
      {data.runs.length === 0 ? <p className="cr-empty">{data.projects.length === 0 ? "등록된 점검 실행이 없습니다." : "이 프로젝트의 점검 실행이 없습니다."}</p> : <ul className="cr-list">{data.runs.map((run) => <RunRow key={`${run.project}-${run.number}`} run={run} />)}</ul>}
    </main>
  );
}
