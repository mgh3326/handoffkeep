import { useCallback } from "react";
import { usePoll } from "../shared/usePoll";
import { formatMinuteKST, formatMinuteUTC } from "../shared/time";
import { Chip } from "../shared/ui/Chip";
import { Mono } from "../shared/ui/Mono";
import { translationAction } from "../shared/translation";
import { loadMilestone } from "./api";
import { ProgressLine } from "./Progress";
import type { MilestoneDetailResponse, MilestoneTask } from "./types";
import "./milestones.css";

// Read-only: the page shows one milestone and its tasks; it writes nothing.

const POLL_MS = 60_000;

// The state groups of the task list. Merged and its settled relatives form
// the merged group; dropped and duplicate form the dropped group.
const MERGED_STATES = new Set(["merged", "deployed", "completed"]);
const DROPPED_STATES = new Set(["dropped", "duplicate"]);

function formatTime(iso: string): string {
  return formatMinuteKST(iso) ?? iso;
}

function TaskRow({ task }: { task: MilestoneTask }) {
  const korean = translationAction.applicable(task.title_ko, task.title_ko_stale);
  return (
    <li className="ms-task">
      <a className="ms-task-link" href={`/ui/tasks/${task.id}`}>
        <span className="ms-task-head">
          <Mono>{`#${task.id}`}</Mono>
          <span className="ms-task-title" title={task.title}>
            {korean ? task.title_ko : task.title}
            {task.title_ko_stale ? <small className="hk-translation-stale"> 갱신 필요</small> : null}
          </span>
        </span>
        <span className="ms-task-meta">
          <Chip kind="status" state={task.state} awaiting_decision={task.awaiting_decision} stalled={task.stalled} />
        </span>
      </a>
      {task.blocked_by.length > 0 ? (
        <p className="ms-blocked-by">
          <span>막힘: </span>
          {task.blocked_by.map((blocker, i) => (
            <span key={blocker}>
              {i > 0 ? ", " : null}
              <a href={`/ui/tasks/${blocker}`}>
                <Mono>{`#${blocker}`}</Mono>
              </a>
            </span>
          ))}
        </p>
      ) : null}
    </li>
  );
}

function TaskGroup({ tasks, empty }: { tasks: MilestoneTask[]; empty: string }) {
  if (tasks.length === 0) return <p className="ms-empty">{empty}</p>;
  return (
    <ul className="ms-task-list">
      {tasks.map((task) => (
        <TaskRow key={task.id} task={task} />
      ))}
    </ul>
  );
}

function Disclosure({ label, tasks }: { label: string; tasks: MilestoneTask[] }) {
  if (tasks.length === 0) return null;
  return (
    <details className="ms-disclosure">
      <summary className="ms-disclosure-summary">{`${label} ${tasks.length}건`}</summary>
      <ul className="ms-task-list">
        {tasks.map((task) => (
          <TaskRow key={task.id} task={task} />
        ))}
      </ul>
    </details>
  );
}

function Loaded({ payload }: { payload: MilestoneDetailResponse }) {
  const { milestone, tasks, truncated } = payload;
  // The server lists unfinished tasks first, so each group keeps its order.
  const open = tasks.filter((t) => !MERGED_STATES.has(t.state) && !DROPPED_STATES.has(t.state));
  const merged = tasks.filter((t) => MERGED_STATES.has(t.state));
  const dropped = tasks.filter((t) => DROPPED_STATES.has(t.state));
  return (
    <>
      <p className="ms-back">
        <a href={`/ui/milestones?project=${encodeURIComponent(milestone.project)}`}>{`← ${milestone.project} 마일스톤`}</a>
      </p>
      <header className="ms-header">
        <h1 className="ms-page-title">{milestone.name}</h1>
      </header>
      {milestone.description ? <p className="ms-description">{milestone.description}</p> : null}
      <ProgressLine counts={milestone.tasks} />

      {truncated ? (
        <p className="ms-notice ms-notice--warn" role="note">
          목록이 잘렸습니다. 작업이 많아 처음 {tasks.length}건만 표시합니다.
        </p>
      ) : null}

      <section className="ms-section" aria-labelledby="ms-tasks-open">
        <h2 id="ms-tasks-open" className="ms-section-title">
          남은 작업
        </h2>
        <TaskGroup tasks={open} empty="남은 작업이 없습니다." />
      </section>
      <Disclosure label="완료된 작업" tasks={merged} />
      <Disclosure label="제외된 작업" tasks={dropped} />
    </>
  );
}

export function MilestonePage({ id }: { id: string }) {
  const milestoneId = Number(id);
  const load = useCallback(() => loadMilestone(milestoneId), [milestoneId]);
  const { data, failed } = usePoll(load, POLL_MS);

  const header = (
    <p className="ms-back">
      <a href="/ui/milestones">마일스톤 목록</a>
    </p>
  );

  if (failed && !data) {
    return (
      <div className="ms-root" role="region" aria-label="마일스톤">
        {header}
        <p className="ms-empty" role="alert">
          마일스톤 데이터를 불러오지 못했습니다. 잠시 후 다시 시도합니다.
        </p>
      </div>
    );
  }

  if (!data) {
    return (
      <div className="ms-root" role="region" aria-label="마일스톤">
        {header}
        <p className="ms-empty" role="status">
          마일스톤 불러오는 중…
        </p>
      </div>
    );
  }

  if (!data.found) {
    return (
      <div className="ms-root" role="region" aria-label="마일스톤">
        {header}
        <p className="ms-empty" role="alert">
          마일스톤을 찾을 수 없습니다.
        </p>
      </div>
    );
  }

  const { payload } = data;
  // The loaded view links back to the project's list itself (in Loaded).
  return (
    <div className="ms-root" role="region" aria-label="마일스톤">
      {failed ? (
        <p className="ms-notice" role="alert">
          갱신에 실패했습니다. 아래는 기준 시각{" "}
          <time dateTime={payload.as_of} title={formatMinuteUTC(payload.as_of) ?? payload.as_of}>
            {formatTime(payload.as_of)}
          </time>
          의 자료입니다.
        </p>
      ) : null}
      <Loaded payload={payload} />
    </div>
  );
}
