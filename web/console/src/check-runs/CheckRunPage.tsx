import { useCallback } from "react";
import { formatMinuteKST, formatMinuteUTC } from "../shared/time";
import { stateLabel } from "../shared/states";
import { translationAction } from "../shared/translation";
import { usePoll } from "../shared/usePoll";
import { loadCheckRun } from "./api";
import type { CheckDrive, CheckFigure, CheckRun } from "./types";
import "./check-runs.css";

const POLL_MS = 60_000;
const clock = (iso: string) => formatMinuteKST(iso) ?? iso;
const compact = (n: number) => String(n);

function DriveRow({ drive }: { drive: CheckDrive }) {
  return <li className={`cr-drive${drive.verdict === "fail" ? " cr-drive--failed" : ""}`}>
    <div className="cr-row-head"><strong>{drive.name}</strong><span className="cr-verdict">{drive.verdict === "pass" ? "통과" : "실패"}</span></div>
    {drive.minutes !== undefined ? <p className="cr-row-meta">소요 {compact(drive.minutes)}분</p> : null}
    {drive.note ? <p className="cr-preserve-text">{drive.note}</p> : null}
  </li>;
}

function FigureRow({ figure }: { figure: CheckFigure }) {
  const over = figure.limit !== undefined && figure.value > figure.limit;
  let change = "이전 값 없음";
  if (figure.change !== undefined) {
    if (figure.change === 0) change = "변화 없음";
    else {
      change = `${figure.change > 0 ? "+" : ""}${compact(figure.change)}`;
      if (figure.previous_run !== undefined) change += ` (${figure.previous_run}차 대비)`;
    }
  }
  return <li className="cr-figure">
    <div className="cr-figure-name">{figure.name}</div>
    <div className="cr-figure-value">{compact(figure.value)}{figure.unit ? ` ${figure.unit}` : ""}</div>
    {figure.limit !== undefined ? <div className="cr-figure-limit">한도 {compact(figure.limit)}{figure.unit ? ` ${figure.unit}` : ""}{over ? <strong className="cr-over">한도 초과</strong> : null}</div> : null}
    <div className="cr-figure-change">{change}</div>
    {figure.note ? <p className="cr-preserve-text">{figure.note}</p> : null}
  </li>;
}

function RunDetail({ run }: { run: CheckRun }) {
  const minutes = run.ended_at ? Math.max(0, (Date.parse(run.ended_at) - Date.parse(run.started_at)) / 60_000) : null;
  const drives = [...run.drives].sort((a, b) => Number(b.verdict === "fail") - Number(a.verdict === "fail"));
  return <>
    <p className="cr-back"><a href={`/ui/check-runs?project=${encodeURIComponent(run.project)}`}>← {run.project} 점검 실행</a></p>
    <header className="cr-header cr-detail-header">
      <h1 className="cr-title">{run.number}차 점검</h1><p className="cr-project-name">프로젝트 {run.project}</p>
      <p className="cr-run-meta"><time dateTime={run.started_at}>{clock(run.started_at)}</time>{run.ended_at ? <> – <time dateTime={run.ended_at}>{clock(run.ended_at)}</time></> : null}{minutes !== null ? ` · 소요 ${compact(minutes)}분` : ""}</p>
      <p className="cr-run-meta">위치 {run.where} · 커밋 {run.head}</p>
    </header>
    <section className="cr-section" aria-labelledby="cr-drives"><h2 className="cr-section-title" id="cr-drives">주행</h2>
      {drives.length ? <ul className="cr-list">{drives.map((drive, i) => <DriveRow key={`${drive.name}-${i}`} drive={drive} />)}</ul> : <p className="cr-empty">주행 기록이 없습니다.</p>}
    </section>
    <section className="cr-section" aria-labelledby="cr-findings"><h2 className="cr-section-title" id="cr-findings">발견 사항</h2>
      {run.findings.length ? <ul className="cr-list">{run.findings.map((finding, i) => {
        const translated = translationAction.applicable(finding.title_ko, finding.title_ko_stale);
        return <li className="cr-finding" key={`${finding.task}-${i}`}><a href={`/ui/tasks/${finding.task}`}><strong>{translated ? finding.title_ko : finding.title}</strong>{finding.title_ko_stale ? <small className="hk-translation-stale"> 갱신 필요</small> : null}<span className="cr-finding-state">{stateLabel(finding.state)}</span></a><p className="cr-preserve-text">{finding.note}</p></li>;
      })}</ul> : <p className="cr-empty">발견 사항이 없습니다.</p>}
    </section>
    <section className="cr-section" aria-labelledby="cr-figures"><h2 className="cr-section-title" id="cr-figures">수치</h2>
      {run.figures.length ? <ul className="cr-figure-list">{run.figures.map((figure, i) => <FigureRow key={`${figure.name}-${i}`} figure={figure} />)}</ul> : <p className="cr-empty">기록된 수치가 없습니다.</p>}
    </section>
    {run.note ? <section className="cr-section" aria-labelledby="cr-note"><h2 className="cr-section-title" id="cr-note">메모</h2><p className="cr-preserve-text cr-note">{run.note}</p></section> : null}
    <p className="cr-back"><a href={`/ui/check-runs?project=${encodeURIComponent(run.project)}`}>← 점검 실행 목록으로</a></p>
  </>;
}

export function CheckRunPage({ project, number }: { project: string; number: number }) {
  const load = useCallback(() => loadCheckRun(project, number), [project, number]);
  const { data, failed } = usePoll(load, POLL_MS);
  if (failed && !data) return <main className="cr-root" aria-label="점검 실행"><p className="cr-back"><a href="/ui/check-runs">점검 실행 목록</a></p><p className="cr-empty" role="alert">점검 실행 데이터를 불러오지 못했습니다. 잠시 후 다시 시도합니다.</p></main>;
  if (!data) return <main className="cr-root" aria-label="점검 실행"><p className="cr-back"><a href="/ui/check-runs">점검 실행 목록</a></p><p className="cr-empty" role="status">점검 실행 불러오는 중…</p></main>;
  if (!data.found) return <main className="cr-root" aria-label="점검 실행"><p className="cr-back"><a href="/ui/check-runs">점검 실행 목록</a></p><p className="cr-empty" role="alert">점검 실행을 찾을 수 없습니다.</p></main>;
  const payload = data.payload;
  return <main className="cr-root" aria-label="점검 실행">
    {failed ? <p className="cr-notice" role="alert">갱신에 실패했습니다. 아래는 기준 시각 <time dateTime={payload.as_of} title={formatMinuteUTC(payload.as_of) ?? payload.as_of}>{clock(payload.as_of)}</time>의 자료입니다.</p> : null}
    <RunDetail run={payload.run} />
  </main>;
}
