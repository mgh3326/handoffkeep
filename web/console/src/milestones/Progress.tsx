// Progress of a milestone, shared by the list and the detail page. Progress is
// merged / (open + merged): dropped tasks are in neither number and are shown
// apart. A milestone with nothing open and nothing merged has no percentage.

import type { MilestoneCounts } from "./types";

export interface Progress {
  /** merged + open: the tasks the percentage counts. */
  total: number;
  merged: number;
  /** 0–100, rounded; null when total is 0. */
  percent: number | null;
}

export function progressOf(counts: MilestoneCounts): Progress {
  const total = counts.merged + counts.open;
  return {
    total,
    merged: counts.merged,
    percent: total === 0 ? null : Math.round((counts.merged / total) * 100),
  };
}

/** A milestone is finished when nothing is open and at least one task merged. */
export function isFinished(counts: MilestoneCounts): boolean {
  return counts.open === 0 && counts.merged > 0;
}

/** The progress bar and its words. The words carry the whole meaning: the bar
 * is decoration with a text alternative, and no color is needed to read it. */
export function ProgressLine({ counts }: { counts: MilestoneCounts }) {
  const { total, merged, percent } = progressOf(counts);
  const dropped = counts.dropped > 0 ? <span className="ms-dropped">{`제외 ${counts.dropped}`}</span> : null;
  if (percent === null) {
    return (
      <p className="ms-progress ms-progress--none">
        <span className="ms-none">작업 없음</span>
        {dropped}
      </p>
    );
  }
  const label = `완료 ${merged} / ${total}`;
  return (
    <div className="ms-progress">
      <div
        className="ms-bar"
        role="progressbar"
        aria-label={label}
        aria-valuemin={0}
        aria-valuemax={total}
        aria-valuenow={merged}
      >
        <span className="ms-bar-fill" style={{ width: `${percent}%` }} />
      </div>
      <p className="ms-progress-text">
        <span className="ms-done">{label}</span>
        <span className="ms-open">{`남은 작업 ${counts.open}`}</span>
        {counts.blocked > 0 ? <span className="ms-blocked">{`막힘 ${counts.blocked}`}</span> : null}
        {dropped}
      </p>
    </div>
  );
}
