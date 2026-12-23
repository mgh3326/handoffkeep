# Console design

`/ui` is one shell around seven navigation destinations — 홈 · 결정 · 작업 ·
작업 현황 · 대기 · 배포 · 플릿 현황 — plus the task record and document deep
links. This page describes the system that ships, not a proposal. Palette
derivation, the component specification and the pre-delivery checklist live in
the hk doc `design/2026-11-06/console-design-system`; the checklist is answered
for the whole console in the change that updates this page.

## Superseded

Earlier revisions of this page described the #117 adoption and a set of static
mocks. Those are superseded: #164 (hk 3140) replaced the old pages with the
shared shell, and #198–#202 (D1–D5) shipped the shell and page redesign covered
here.

The mock pages, **My work**, the command palette and the Fleet hosts, Grades and
docs-browse screens no longer have a view. `/ui/fleet`, `/ui/grades` and
`/ui/docs` are not routed, and the `/ui/queue` bookmark redirects to Work. The
server-rendered `/ui/timeline`, `/ui/compose` and `/ui/decisions/legacy` pages
were removed (hk 4429); see [ui.md](ui.md).

## Tokens

The system is **Dense Dark Minimal**. Dark is the default; light is a derived
palette on the same roles. Every value a page uses is a `var(--hk-*)` token from
[`design/tokens.css`](../web/console/src/design/tokens.css) — no per-page hex,
no second stylesheet.

| Role | Tokens |
| --- | --- |
| Surfaces | `--hk-surface-0`, `--hk-surface-1`, `--hk-surface-2`, `--hk-surface-selected` |
| Lines and ink | `--hk-border-subtle`, `--hk-border-control`, `--hk-text-primary`, `--hk-text-secondary`, `--hk-text-muted`, `--hk-text-heading` |
| Action | `--hk-action-bg`, `--hk-action-fg` (lime; one action color) |
| State ink | `--hk-success`, `--hk-warning`, `--hk-danger`, `--hk-info`, `--hk-state-developing` (one per state) |
| Chips | `--hk-chip-decision-bg`, `--hk-chip-decision-fg` (one pair per group), `--hk-chip-mix`, `--hk-chip-base` |
| Focus and motion | `--hk-focus`, `--hk-motion-fast`, `--hk-motion-expand` |

Chip fills are the group ink mixed into the surface (`color-mix`), so the text
keeps its contrast in both themes. Type is `--hk-type-page`, `--hk-type-section`,
`--hk-type-row`, `--hk-type-meta` and `--hk-type-mono` with the matching
`--hk-line-page`, `--hk-line-section`, `--hk-line-row`, `--hk-line-meta` and
`--hk-line-mono`; 12px is the smallest size. Dense rows use `--hk-row-dense` (40px);
touch targets are at least `--hk-touch-height` (44px). Radii are
`--hk-radius-chip`, `--hk-radius-control`, `--hk-radius-card` and
`--hk-radius-pill`. Motion is background/color at `--hk-motion-fast` and
expanders at `--hk-motion-expand`; `prefers-reduced-motion: reduce` sets both to
0ms.

Fonts are self-hosted under `/ui/static/console/fonts` and loaded from
`design/fonts.css`: Pretendard Variable for UI text (dynamic subsets with
`unicode-range`, `font-display: swap`) and JetBrains Mono for ids, SHAs and
digests. There is no remote font dependency.

The base layout breakpoint is 768px: below it the navigation is a fixed bottom
tab bar and rows step up to 16/22; from 768px the navigation is a 216px sticky
sidebar. Detail panes appear from 1024px. Focus is a 2px `--hk-focus` outline
with a 2px offset, inset inside lists so it is not clipped.

## Shared components

| Component | File | Behaviour |
| --- | --- | --- |
| `Icon`, `IconFrame`, `IconButton` | `shared/Icon.tsx` | One 24-unit, 1.75-stroke icon set. Decorative icons are `aria-hidden`; a standalone icon takes `label`, and `IconButton` requires one. |
| `StateIcon` | `shared/StateIcon.tsx` | The state shapes, coloured by the `--hk-state-developing`-style role through `currentColor`. Every state has a distinct outline, and `srLabel` exposes the Korean name. |
| `Chip` | `shared/ui/Chip.tsx` | Static `<span>` with `status`, `priority`, `lane` and `count` variants. The status variant's group is `decision`, `input`, `working`, `failed`, `done` or `neutral`, decided by `statusGroup` in `shared/states.ts`. A lane over 16 characters is cut with the full name in the accessible name. |
| `Mono`, `MonoRef` | `shared/ui/Mono.tsx`, `shared/ui/MonoRef.tsx` | Mono ids and refs; `MonoRef` shows a shortened SHA or digest with a copy button, announcing through the shell's one live region. |
| `CollapsedWarning` | `shared/ui/CollapsedWarning.tsx` | A native `<details>`, collapsed by default: warning icon, count, 펼치기/접기, then the body. |

`statusGroup` decides the chip group of a task; the decision screens map their
own record states in `decisions/DecisionChip.tsx`. `STATE_LABEL`,
`STATE_GROUP_ORDER` and `CHIP_GROUP_ORDER` hold the Korean labels and order.
Reads go through `getJSON`/`HttpError` (`shared/http.ts`) and `usePoll`
(`shared/usePoll.ts`); a failed poll keeps the last good data and marks it, and
loading/failure/staleness are always visible with `role="status"`/`role="alert"`.

## Shell and navigation

`Shell` (`app/Shell.tsx`) draws the brand, the theme button, one `<nav>` and the
page. Its `destinations` table is the navigation, in order: 홈 (`/ui`), 결정
(`/ui/decisions`), 작업 (`/ui/work`), 작업 현황 (`/ui/work-status`), 대기
(`/ui/waits`), 배포 (`/ui/deploys`) and 플릿 현황 (`/ui/fleet-status`). The first
four stay on the phone tab bar; below 768px the other three open from the
더보기 disclosure above the bar, and from 768px up every entry is in the
sidebar. The decision is second because a pending decision outranks everything
else on the board. A new page is one row in that table.

The decision entry shows a count chip and an overdue dot, with the spoken form
"열린 결정 N건, 기한 경과 M건" in a polite live region; the shell polls
`/ui/api/attention` every 60 seconds. The theme button reads 밝은 테마 / 어두운
테마 with a sun or moon icon, and `bootTheme` applies the stored choice before
the first render.

## Home — `/ui`, `/ui/home`

The inbox answers "what is waiting for me". A summary line counts decisions
(with overdue), tasks and pending deploys. **지금 할 일** merges decisions and
stalled or decision-blocked tasks, overdue first and then newest; **참고** lists
merged-but-not-deployed work. Rows are grouped 기한 지남 / 오늘 / 어제 / 이번 주 /
지난주 / 이전.

Row anatomy: state icon (or the warning icon for a stalled task), `#id` in
`Mono`, the title, the age, a one-line status word (결정 대기, 멈춘 작업,
머지 후 미배포) and its chips — source (요청/알림), overdue or remaining time,
lane. Unseen rows carry a dot and seen rows are dimmed; a truncated list says
`+N개 더 있음`. The empty state is "대기 중인 일 없음", a failed first load is a
`role="alert"`, and a stale list keeps the last data with a note.

## Work — `/ui/work`

The work list follows execution. The header holds the project `select` beside
the title at 768px and wider; the owner note sits at the right edge. The tabs
are 내 차례 (default), 진행 중, 대기, 완료 and 전체. One poll cycle loads open
tasks first and displays them immediately, then loads closed tasks; the first
three counts appear after the open set, and 완료 and 전체 counts appear after
the closed set. Those two views show `닫힌 작업을 불러오는 중` while their first
closed read is pending.
내 차례에는 결정 대기(`awaiting_decision`), 진행 중인 작업의 열린 결정 요청,
종결되지 않은 `decide` 작업, 그리고 서버가 멈춤으로 표시한 작업만 나온다.
`backlog`와 `unstarted` 상태만으로는 내 차례에 들어가지 않는다.
Filters (검색, 레인, 종류, 상태, 우선순위 ≥) sit in a `<details>` sheet below
1024px and are inline above it; active filters can be removed one by one. The
URL carries `project`, `view` and the filters, and `/ui/queue` redirects here.

Rows are grouped by chip group in the fixed order 결정 필요 · 분류 대기 · 진행 중 ·
실패 · 완료 · 대기, then sorted by priority, `updated_at` and id. Row anatomy:
`StateIcon`, `#id`, title, then meta chips — status, the active job
(`role · model · profile · host`), lane, priority (warning at P1) and age. From
1024px a selected row opens the task record in a side pane; ArrowUp/ArrowDown
move focus between rows.
When a task awaits a decision, its status chip keeps the task state's own color,
icon and label, followed by a separate `결정 필요` chip in the decision group.

## Work status — `/ui/work-status`

The page polls `/ui/api/work-status?view=status` every 30 seconds; the backlog
list loads separately in pages from `/ui/api/work-status/backlog`. It shows the
summary cards — 전체 열린 작업, 대기, 진행 중, 검토 중, 배포 대기, 머지됨 (프로젝트 배포
기록 없음), 머지됨 (마지막 배포 이전) and 번들 (작업 제외) — then 작업 증감 (이동 현황)
over today and the last 7 days, a 프로젝트별 작업 건수 table with a 합계 row,
진행 중인 작업, 실행 요청 대기열 and 대기 목록. The backlog's 프로젝트 필터 chooses
전체, (미지정) (`unassigned=true`) or one project (`project`), and loads offset 0
with the default `limit`; 더 보기 requests the returned `next_offset` and
appends rows by task id until `next_offset` is null.

## Decisions — `/ui/decisions`, `/ui/decisions/{id}`

The list has four tabs — 열림, 기한 경과, 답변 기록, 정리 필요 — with counts on
the first two, and a 모두 확인 button that records what was seen. Tabs stay on one
line; on a phone the strip scrolls sideways with a fading edge. **새 항목**
divides unseen rows from the rest. Each row carries a state icon, `#id`, the
summarised question, and chips for source, record state, remaining deadline,
lane, new revision and age. Each tab has its own empty state with a
link to the next useful tab; from 1024px a selected row opens the decision in a
side panel.

The decision page shows the record state chip, `결정 #id`, the project/lane and
task link, the request id, revision and answer policy, then the full question.
Options are large `role="radio"` cards with a numbered label, a 권장 chip on the
recommended option and a 미응답 시 기본값 chip on the default; a free-text memo
appears when the request allows it. A deadline/default-action box, 맥락 and 이력
disclosures, and the 답변 확인 call to action follow. Confirming opens
`ConfirmSheet`; the result is a `ResultBadge`, and a failed or unconfirmed send
keeps the selection and its error.

## Deploys — `/ui/deploys`

One card per service, sorted by service name. The header is the service, the
target chip and the repo in `Mono`. The status line names 현재 판 with a shortened
ref in `MonoRef`, then 마지막 시도 with the result chip and its age (성공, 실패,
롤백). 최근 시도 shows three attempts with 더 보기; each attempt is result,
version, record key, time and failed step, plus a warning when the deploy
command finished but the serving version may have changed. A missing time reads
시각 미기록, never a guess.

A malformed-record warning is a `CollapsedWarning`: `N개 기록 형식 불일치 ·
펼치기`, with counts by reason and the failing keys inside. 마지막 배포 이후
머지됨 lists each merged task with its PR and age; when the deploy time is
missing, the list explains why it cannot be computed. A service with no records
reads 기록 없음, and a capped scan says so instead of claiming the fleet truth.

## Waits — `/ui/waits`

The read-only waits page (운영자와 대기 상태) polls `/ui/api/waits` every 60
seconds and lists five sections in order: 운영자의 답변을 기다리는 것
(`needs_operator`), 시작에 실패해 멈춘 것 (`failed_start`), 다른 작업·레인·PR·배포를
기다리는 것 (`waiting_on`), 진행 중이지만 활동이 없는 것 (`idle_started`) and
종료된 작업의 대기 (`settled_task`), plus 일반 백로그 for tasks with no wait
state. Each section shows its count and rows — next-action chip, title, `#id`,
lane, wait target, reason, start time, elapsed time, state, project and any
decision request or answer — and the count nav links to each section and shows
the general backlog count. `settled_task` is a disclosure collapsed by default
and opens from its jump link, `#waits-settled_task`, or `?section=settled_task`;
`?section=<key>` filters to one section, and `?item=<key>` focuses a row.

## Fleet status — `/ui/fleet-status`

The page polls `/ui/api/fleet-status` every 60 seconds and shows the hub snapshot
with its assembly time and age, then four sections: 사람이 필요한 대기 스폰 (parked
spawn requests with host, reason, fix, job and owner lane; not reported, none
and a non-empty list are distinct, and a capped list says at most 50 are
shown), 호스트 (connection, live power, spawn acceptance, lane usage and each
host's live jobs — job id in `Mono`, task title linked to `/ui/tasks/<id>`,
role and profile — with a count; jobs whose host has no card sit in one 기타
호스트 card, a failed jobs read shows a short notice, and a truncated list
shows 200+; the 배터리에서도 스폰 수락 switch on laptops writes
`POST /ui/api/nodes/{machine}/battery-spawn`), 호스트별 쿼터 (account, window
utilization, freshness and selected grade) and 지금 배정된다면 (the current
dry-run placement per grade, changing nothing). A failed refresh keeps the last
snapshot with a warning and hides the live power values and live jobs; until the hub records a
snapshot the page says so.

## Task record and document viewer

`/ui/tasks/{id}` renders `TaskRecord` from `/ui/api/board/tasks/{id}`, its
comments and its attachments. The record is a stack of `<details>` section
disclosures — 본문 (when present), 진행 지시 (when present), 종료 근거, 출처, 문서,
첨부, 변경, 실행 요청 (when present), 작업 실행, 소요 시간 and 타임라인 — with a
section-count nav whose `#task-sec-N` links open the target, and a matching
hash opening the section on load. 출처, 문서 and 작업 실행 start closed when they
hold more than five items; the user's open/closed choice is stored per section
title and applies across tasks. Documents are grouped by the first key segment,
sorted by group name with counts and followed by cited references (참조). The
timeline merges events and comments oldest first, shows the newest 20 with 이전
N개 보기 to expand, and ends with the comment form. Work rows, Home rows and
decision pages link here.

`/ui/doc/{key}` renders `DocView`: the key, kind and update time, then the
markdown through a lazy renderer; a payload that cannot be rendered is shown as
raw text rather than an empty document. The document is the only view that loads
the markdown chunk, so Home and Work never pay for it.
