import { useCallback, useMemo, useState } from "react";
import { usePoll } from "../shared/usePoll";
import { formatMinuteKST, formatMinuteUTC } from "../shared/time";
import { loadMilestones } from "./api";
import { isFinished, ProgressLine } from "./Progress";
import type { Milestone } from "./types";
import "./milestones.css";

// Read-only: the page lists milestones and their progress; it writes nothing.

const POLL_MS = 60_000;

function formatTime(iso: string): string {
  return formatMinuteKST(iso) ?? iso;
}

function MilestoneLink({ milestone }: { milestone: Milestone }) {
  return (
    <li className="ms-item">
      <a className="ms-link" href={`/ui/milestones/${milestone.id}`}>
        <span className="ms-name">{milestone.name}</span>
        <ProgressLine counts={milestone.tasks} />
      </a>
    </li>
  );
}

/** The milestones of one project, in the store's order. The unfinished ones
 * come first and the finished ones last, so the split keeps that order. */
interface ProjectSection {
  project: string;
  open: Milestone[];
  done: Milestone[];
}

function sectionsOf(milestones: Milestone[]): ProjectSection[] {
  const sections: ProjectSection[] = [];
  for (const milestone of milestones) {
    let section = sections[sections.length - 1];
    if (!section || section.project !== milestone.project) {
      section = { project: milestone.project, open: [], done: [] };
      sections.push(section);
    }
    (isFinished(milestone.tasks) ? section.done : section.open).push(milestone);
  }
  return sections;
}

function ProjectBlock({ section, index }: { section: ProjectSection; index: number }) {
  const id = `ms-project-${index}`;
  return (
    <section className="ms-section" aria-labelledby={id}>
      <h2 id={id} className="ms-section-title">
        {section.project}
      </h2>
      {section.open.length > 0 ? (
        <ul className="ms-list">
          {section.open.map((m) => (
            <MilestoneLink key={m.id} milestone={m} />
          ))}
        </ul>
      ) : (
        <p className="ms-empty">진행 중인 마일스톤이 없습니다.</p>
      )}
      {section.done.length > 0 ? (
        <details className="ms-disclosure">
          <summary className="ms-disclosure-summary">{`완료된 마일스톤 ${section.done.length}개`}</summary>
          <ul className="ms-list">
            {section.done.map((m) => (
              <MilestoneLink key={m.id} milestone={m} />
            ))}
          </ul>
        </details>
      ) : null}
    </section>
  );
}

export function MilestonesPage() {
  const load = useCallback(() => loadMilestones(), []);
  const { data, failed } = usePoll(load, POLL_MS);
  // The project filter is read once, on mount: it names the view, not a live query.
  const [project] = useState(() => new URLSearchParams(window.location.search).get("project") ?? "");

  const sections = useMemo(() => {
    if (!data) return [];
    const shown = project ? data.milestones.filter((m) => m.project === project) : data.milestones;
    return sectionsOf(shown);
  }, [data, project]);

  const header = (
    <header className="ms-header">
      <h1 className="ms-page-title">마일스톤</h1>
      {data ? (
        <div className="ms-time">
          기준 시각{" "}
          <time dateTime={data.as_of} title={formatMinuteUTC(data.as_of) ?? data.as_of}>
            {formatTime(data.as_of)}
          </time>
        </div>
      ) : null}
    </header>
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

  return (
    <div className="ms-root" role="region" aria-label="마일스톤">
      {header}

      {failed ? (
        <p className="ms-notice" role="alert">
          갱신에 실패했습니다. 아래는 기준 시각{" "}
          <time dateTime={data.as_of} title={formatMinuteUTC(data.as_of) ?? data.as_of}>
            {formatTime(data.as_of)}
          </time>
          의 자료입니다.
        </p>
      ) : null}

      {project ? (
        <p className="ms-notice">
          프로젝트: <strong>{project}</strong> · <a href="/ui/milestones">전체 보기</a>
        </p>
      ) : null}

      {sections.length === 0 ? (
        <p className="ms-empty">마일스톤이 없습니다.</p>
      ) : (
        sections.map((section, i) => <ProjectBlock key={section.project} section={section} index={i} />)
      )}
    </div>
  );
}
