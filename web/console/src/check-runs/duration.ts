/** Short elapsed time for a check run: seconds below a minute, bounded minutes above it. */
export function checkRunDuration(startedAt: string, endedAt?: string): string | null {
  if (!endedAt) return null;
  const start = Date.parse(startedAt);
  const end = Date.parse(endedAt);
  if (!Number.isFinite(start) || !Number.isFinite(end)) return null;
  const seconds = Math.max(0, (end - start) / 1000);
  const amount = seconds < 60 ? seconds : seconds / 60;
  const rounded = Number(amount.toFixed(3));
  if (seconds < 60 && rounded < 60) return `${rounded}초`;
  return `${Number((seconds / 60).toFixed(3))}분`;
}
