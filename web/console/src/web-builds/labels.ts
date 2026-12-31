import { formatDayKST } from "../shared/time";
import type { WebBuild, WebBuildKind, WebBuildState } from "./types";

export const STATE_LABEL: Record<WebBuildState, string> = {
  first: "첫 판",
  agent_review: "에이전트 검토 중",
  fixing: "고치는 중",
  your_turn: "볼 차례",
  done: "끝남",
  down: "내림",
};

export const KIND_LABEL: Record<WebBuildKind, string> = {
  trial: "시험판",
  review: "리뷰 페이지",
  release_candidate: "출시 후보",
};

/** Whether the row can be opened from the page: it has an address and is not
 * past its expiry. Without it the card has no 해 보기 button. */
export function canOpen(build: WebBuild): boolean {
  return build.has_address && !build.expired;
}

/** The expiry line: "기한 1월 7일까지" in KST, "기한 지남" once past, or null
 * when the row has no expiry. */
export function expiryText(build: WebBuild): string | null {
  if (build.expired) return "기한 지남";
  if (build.expires_at === undefined) return null;
  const day = /^\d{4}-(\d{2})-(\d{2})$/.exec(formatDayKST(build.expires_at));
  return day ? `기한 ${Number(day[1])}월 ${Number(day[2])}일까지` : null;
}

/** The line for a row that is not down and has no address: 주소 없음. A down
 * row says 내림 in its state badge only, so it gets no line here. */
export function noAddressText(build: WebBuild): string | null {
  return build.has_address || build.state === "down" ? null : "주소 없음";
}

/** The short form of a commit, as the page shows it. */
export function shortCommit(sha: string): string {
  return sha.slice(0, 7);
}
