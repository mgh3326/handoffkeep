import { useCallback, useMemo, useState } from "react";
import { usePoll } from "../shared/usePoll";
import { formatAge, formatMinuteKST, formatMinuteUTC } from "../shared/time";
import { Mono } from "../shared/ui/Mono";
import { WriteError } from "../shared/http";
import { FLEET_ACTIVE_JOBS_MAX, loadFleetStatus, setBatterySpawn } from "./api";
import type {
  FleetStatusActiveJob,
  FleetStatusHost,
  FleetStatusParked,
  FleetStatusPlan,
  FleetStatusPower,
  FleetStatusPowerHost,
  FleetStatusQuota,
  FleetStatusSnapshot,
} from "./types";
import "./fleetStatus.css";

// Korean labels for the contract's vocabulary; the raw code stays in title so
// the page and `panewire plan` output name the same thing.
const OUTCOME_LABEL: Record<string, string> = {
  ADMITTED: "배정됨",
  NO_ELIGIBLE_HOST: "가능한 호스트 없음",
  QUOTA_EXHAUSTED: "쿼터 소진",
  QUOTA_UNKNOWN: "쿼터 불명",
  AUTH_UNAVAILABLE: "인증 사용 불가",
  POLICY_UNAVAILABLE: "정책 사용 불가",
  NO_ROLE_CANDIDATE: "역할 후보 없음",
};

const FREE_STATE_LABEL: Record<string, string> = {
  available: "무료 여유",
  exhausted: "무료 소진",
  unknown: "무료 불명",
};

const POWER_SOURCE_LABEL: Record<string, string> = {
  ac: "전원 연결",
  battery: "배터리",
};

// Why placement refuses a laptop, from the hub's power_refusal. The switch
// lifts only on_battery; power_unknown stays a refusal.
const POWER_REFUSAL_LABEL: Record<string, string> = {
  on_battery: "배터리라 스폰 안 받음",
  power_unknown: "전원 정보 없음 — 스폰 안 받음",
};

// One closed table from the hub's needs_person reason code to a Korean label
// and what clears it (hk 7317). A code outside the table is shown raw with
// "알 수 없는 사유" rather than treated as an error: the code set is closed on
// the hub side, so a new code arrives only with a page change beside it.
type ParkedReason = { label: string; fix: string; detail?: string };

function parkedReason(code: string): ParkedReason {
  switch (code) {
    case "host_not_accepting(on_battery)":
      return { label: "배터리 사용 중", fix: "전원을 연결하거나 이 호스트의 배터리 스폰 스위치를 켭니다." };
    case "host_not_accepting(power_unknown)":
      return { label: "전원 정보 없음 (3분)", fix: "노드를 확인합니다." };
    case "host_not_accepting(override_off)":
      return { label: "수락 꺼짐", fix: "수락 설정을 켭니다." };
    case "node_disconnected":
      return { label: "노드 연결 끊김", fix: "노드를 다시 켭니다." };
    case "branch_in_use":
      return { label: "브랜치 사용 중", fix: "브랜치를 잡고 있는 작업을 정리합니다." };
  }
  const login = /^login_missing\(([^)]+)\)$/.exec(code);
  if (login) {
    const pool = login[1];
    return { label: `${pool} 로그인 없음`, fix: `그 호스트에서 ${pool}에 로그인합니다.` };
  }
  const fault = /^launch_fault\(([^)]*)\)$/.exec(code);
  if (fault) {
    return { label: "실행 실패", fix: "호스트를 고칩니다 (panewire-design에 전달됨).", detail: fault[1] };
  }
  return { label: "알 수 없는 사유", fix: "", detail: code };
}

const BATTERY_WRITE_MESSAGE: Record<string, string> = {
  csrf_rejected: "보안 토큰이 만료되었습니다. 새로고침한 뒤 다시 시도하세요.",
  missing_csrf: "보안 토큰이 없습니다. 새로고침한 뒤 다시 시도하세요.",
  origin_rejected: "요청 출처가 맞지 않습니다. 새로고침한 뒤 다시 시도하세요.",
  operator_only: "운영자 계정으로만 바꿀 수 있습니다.",
  invalid_machine: "호스트 이름이 올바르지 않습니다.",
  invalid_request: "요청이 올바르지 않습니다.",
  hub_rejected: "허브가 이 설정을 거절했습니다.",
  hub_unauthorized: "허브 인증에 실패했습니다.",
  hub_unavailable: "허브에 연결하지 못했습니다.",
  hub_invalid: "허브 응답을 읽지 못했습니다.",
  hub_error: "허브가 오류를 돌려주었습니다.",
  network: "네트워크 연결을 확인하세요.",
};

function outcomeLabel(outcome: string): string {
  return OUTCOME_LABEL[outcome] ?? outcome;
}

function freeStateLabel(state: string): string {
  return FREE_STATE_LABEL[state] ?? state;
}

/** Seconds between the snapshot's assembly time and now; null when unparsable. */
function snapshotAgeSec(at: string): number | null {
  const t = Date.parse(at);
  return Number.isFinite(t) ? Math.max(0, (Date.now() - t) / 1000) : null;
}

function formatPct(pct: number | null): string {
  if (pct === null) return "—";
  return `${Number.isInteger(pct) ? pct : pct.toFixed(1)}%`;
}

function formatInstant(iso: string | undefined): string {
  if (!iso) return "";
  return formatMinuteKST(iso) ?? iso;
}

/** Count of parked entries per host; a request with host "" belongs to none. */
function parkedCountByHost(parked: FleetStatusParked[] | null | undefined): Map<string, number> {
  const counts = new Map<string, number>();
  for (const entry of parked ?? []) {
    if (entry.host === "") continue;
    counts.set(entry.host, (counts.get(entry.host) ?? 0) + 1);
  }
  return counts;
}

/** The selection band each (host, account) carries in an admitted plan row —
 * the contract's answer to "which pool is in the waste band": a quota row has
 * no band of its own, the plan row for the grade is the trusted source. The
 * writer fills seat/host/pool/account/tier whenever a candidate was chosen,
 * even when admission then refuses it, so only ADMITTED rows count. */
function planTiers(snapshot: FleetStatusSnapshot): Map<string, Set<string>> {
  const tiers = new Map<string, Set<string>>();
  for (const plan of snapshot.plan) {
    if (plan.outcome !== "ADMITTED") continue;
    if (!plan.host || !plan.account || !plan.tier) continue;
    const key = `${plan.host}\n${plan.account}`;
    const set = tiers.get(key) ?? new Set<string>();
    set.add(plan.tier);
    tiers.set(key, set);
  }
  return tiers;
}

function powerLabel(source: string): string {
  return POWER_SOURCE_LABEL[source] ?? "전원 알 수 없음";
}

function powerChipClass(source: string): string {
  if (source === "ac") return "hk-chip--done";
  if (source === "battery") return "hk-chip--input";
  return "hk-chip--neutral";
}

function powerTitle(iso: string | undefined): string {
  return iso ? formatMinuteUTC(iso) ?? iso : "전원 보고 시각 없음";
}

/** One host's live power, merged by machine id. A failed read is its own
 * state: the page names the error and never shows an earlier value as current. */
type LivePower =
  | { state: "live"; row: FleetStatusPowerHost }
  | { state: "missing" }
  | { state: "failed"; error: string };

function livePowerFor(power: FleetStatusPower, machine: string): LivePower {
  if (!power.ok) return { state: "failed", error: power.error ?? "unknown" };
  const row = power.hosts.find((h) => h.machine_id === machine);
  return row ? { state: "live", row } : { state: "missing" };
}

function BatterySwitch({ machine, allow, onChanged }: { machine: string; allow: boolean; onChanged: () => void }) {
  const [pending, setPending] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const toggle = async () => {
    setPending(true);
    setError(null);
    try {
      await setBatterySpawn(machine, !allow);
      onChanged();
    } catch (err) {
      const code = err instanceof WriteError ? err.code : "unknown";
      setError(`스폰 설정을 바꾸지 못했습니다. ${BATTERY_WRITE_MESSAGE[code] ?? "잠시 후 다시 시도하세요."}`);
    } finally {
      setPending(false);
    }
  };
  return (
    <div className="fs-battery">
      <button
        type="button"
        role="switch"
        aria-checked={allow}
        className="fs-switch"
        disabled={pending}
        onClick={() => void toggle()}
      >
        <span className="fs-switch-track" aria-hidden="true">
          <span className="fs-switch-thumb" />
        </span>
        <span className="fs-switch-label">배터리에서도 스폰 수락</span>
      </button>
      {error ? (
        <p className="fs-switch-error" role="alert">
          {error}
        </p>
      ) : null}
    </div>
  );
}

/** The one accept verdict a host card shows. host_refuses holds in every power
 * state; with an accepting host, a failed or missing live read is unknown. */
type AcceptVerdict =
  | { kind: "host_refuses" }
  | { kind: "unknown" }
  | { kind: "power_refuses"; refusal: string }
  | { kind: "accepting" };

function acceptVerdict(host: FleetStatusHost, live: LivePower): AcceptVerdict {
  if (!host.accepting) return { kind: "host_refuses" };
  if (live.state !== "live") return { kind: "unknown" };
  if (live.row.power_refusal !== "") return { kind: "power_refuses", refusal: live.row.power_refusal };
  return { kind: "accepting" };
}

function AcceptChip({ verdict }: { verdict: AcceptVerdict }) {
  switch (verdict.kind) {
    case "accepting":
      return <span className="hk-chip hk-chip--done">스폰 수락</span>;
    case "host_refuses":
      return (
        <span className="hk-chip hk-chip--input" title="이 호스트는 새 스폰을 받지 않습니다">
          스폰 안 받음
        </span>
      );
    case "power_refuses":
      return (
        <span className="hk-chip hk-chip--input" title={POWER_REFUSAL_LABEL[verdict.refusal] ?? "스폰 안 받음"}>
          스폰 안 받음
        </span>
      );
    case "unknown":
      return (
        <span className="hk-chip hk-chip--neutral" title="실시간 전원 정보가 없어 스폰 여부를 알 수 없습니다">
          스폰 여부 확인 불가
        </span>
      );
  }
}

function LiveJobList({ jobs, showHost = false }: { jobs: FleetStatusActiveJob[]; showHost?: boolean }) {
  if (jobs.length === 0) return null;
  return (
    <ul className="fs-live-jobs">
      {jobs.map((job) => (
        <li key={job.job_id} className="fs-live-job">
          {showHost ? <Mono className="fs-live-job-host">{job.host || "호스트 없음"}</Mono> : null}
          <Mono className="fs-live-job-id">{job.job_id}</Mono>
          {job.task_id > 0 ? (
            <a className="fs-live-job-task" href={`/ui/tasks/${job.task_id}`}>
              {job.task_title || `작업 #${job.task_id}`}
            </a>
          ) : (
            <span className="fs-live-job-task">작업 없음</span>
          )}
          <span className="fs-live-job-meta">
            {job.role ? <span className="fs-live-job-role">{job.role}</span> : null}
            {job.role && job.profile ? " · " : null}
            {job.profile ? <span className="fs-live-job-profile">{job.profile}</span> : null}
            {!job.role && !job.profile ? "—" : null}
          </span>
        </li>
      ))}
    </ul>
  );
}

function HostCard({
  host,
  live,
  parkedCount,
  jobs,
  truncated,
  unavailable,
  onChanged,
}: {
  host: FleetStatusHost;
  live: LivePower;
  parkedCount: number;
  jobs: FleetStatusActiveJob[];
  truncated: boolean;
  unavailable: boolean;
  onChanged: () => void;
}) {
  const row = live.state === "live" ? live.row : null;
  const refusal = row && row.power_refusal !== "" ? row.power_refusal : "";
  return (
    <div className="fs-card fs-host">
      <div className="fs-host-head">
        <Mono className="fs-host-name">{host.host}</Mono>
        <span className={`hk-chip ${host.connected ? "hk-chip--done" : "hk-chip--neutral"}`}>
          {host.connected ? "연결됨" : "연결 끊김"}
        </span>
        {live.state === "live" ? (
          <span className={`hk-chip ${powerChipClass(live.row.power_source)}`} title={powerTitle(live.row.power_reported_at)}>
            {powerLabel(live.row.power_source)}
          </span>
        ) : live.state === "failed" ? (
          <span className="hk-chip hk-chip--failed" title={live.error}>
            전원 확인 실패
          </span>
        ) : (
          <span className="hk-chip hk-chip--neutral">전원 정보 없음</span>
        )}
        <AcceptChip verdict={acceptVerdict(host, live)} />
        {parkedCount > 0 ? (
          <a className="hk-chip hk-chip--working fs-parked-link" href="#fs-parked" title="사람이 필요한 대기 스폰">
            대기 {parkedCount}
          </a>
        ) : null}
      </div>
      <div className="fs-host-meta">
        <span>
          레인 <Mono>{host.lanes_used}</Mono>/<Mono>{host.lanes_cap}</Mono>
        </span>
        <span title={unavailable ? "활성 작업 수를 알 수 없습니다" : undefined}>
          활성 작업 <Mono>{unavailable ? "—" : `${jobs.length}${truncated ? "+" : ""}`}</Mono>
        </span>
        {host.version ? <span className="fs-host-version">{host.version}</span> : null}
      </div>
      {refusal ? <p className="fs-refusal">{POWER_REFUSAL_LABEL[refusal] ?? "스폰 안 받음"}</p> : null}
      {row?.laptop ? <BatterySwitch machine={host.host} allow={row.allow_on_battery} onChanged={onChanged} /> : null}
      <LiveJobList jobs={jobs} />
    </div>
  );
}

function OtherHostsCard({ jobs, truncated, unavailable }: { jobs: FleetStatusActiveJob[]; truncated: boolean; unavailable: boolean }) {
  return (
    <div className="fs-card fs-host fs-other-hosts">
      <div className="fs-host-head">
        <span className="fs-host-name">기타 호스트</span>
      </div>
      <div className="fs-host-meta">
        <span title={unavailable ? "활성 작업 수를 알 수 없습니다" : undefined}>
          활성 작업 <Mono>{unavailable ? "—" : `${jobs.length}${truncated ? "+" : ""}`}</Mono>
        </span>
      </div>
      <LiveJobList jobs={jobs} showHost />
    </div>
  );
}

function HostsSection({
  snapshot,
  power,
  parkedCounts,
  jobs,
  truncated,
  unavailable,
  onChanged,
}: {
  snapshot: FleetStatusSnapshot;
  power: FleetStatusPower;
  parkedCounts: Map<string, number>;
  jobs: FleetStatusActiveJob[];
  truncated: boolean;
  unavailable: boolean;
  onChanged: () => void;
}) {
  const jobsByHost = useMemo(() => {
    const groups = new Map<string, FleetStatusActiveJob[]>();
    for (const job of jobs) {
      const list = groups.get(job.host) ?? [];
      list.push(job);
      groups.set(job.host, list);
    }
    return groups;
  }, [jobs]);
  const knownHosts = useMemo(() => new Set(snapshot.hosts.map((host) => host.host)), [snapshot.hosts]);
  const otherJobs = useMemo(() => jobs.filter((job) => !knownHosts.has(job.host)), [jobs, knownHosts]);
  return (
    <section className="fs-section" aria-label="호스트">
      <div className="fs-section-header">
        <h2 className="fs-section-title">호스트</h2>
        <span className="fs-section-note">연결 · 전원 · 스폰 수락 · 레인 사용량 · 활성 작업</span>
      </div>
      {unavailable ? (
        <p className="fs-stale" role="status">
          활성 작업을 불러오지 못했습니다.
        </p>
      ) : null}
      {truncated ? (
        <p className="fs-jobs-more" role="status">
          활성 작업 {FLEET_ACTIVE_JOBS_MAX}+개 — 최대 {FLEET_ACTIVE_JOBS_MAX}개만 표시합니다.
        </p>
      ) : null}
      {!power.ok ? (
        <p className="fs-stale" role="status">
          실시간 전원 정보를 읽지 못했습니다 ({power.error ?? "unknown"}). 전원 값은 읽기가 성공할 때까지 표시하지 않습니다.
        </p>
      ) : null}
      {snapshot.hosts.length === 0 && otherJobs.length === 0 ? (
        <p className="fs-empty">기록된 호스트가 없습니다.</p>
      ) : (
        <div className="fs-host-grid">
          {snapshot.hosts.map((host) => (
            <HostCard
              key={host.host}
              host={host}
              live={livePowerFor(power, host.host)}
              parkedCount={parkedCounts.get(host.host) ?? 0}
              jobs={jobsByHost.get(host.host) ?? []}
              truncated={truncated}
              unavailable={unavailable}
              onChanged={onChanged}
            />
          ))}
          {otherJobs.length > 0 ? <OtherHostsCard jobs={otherJobs} truncated={truncated} unavailable={unavailable} /> : null}
        </div>
      )}
    </section>
  );
}

function ParkedRow({ entry }: { entry: FleetStatusParked }) {
  const reason = parkedReason(entry.reason);
  return (
    <li className="fs-parked">
      <div className="fs-parked-head">
        <Mono className="fs-parked-host">{entry.host || "호스트 없음"}</Mono>
        <span className="hk-chip hk-chip--input">{reason.label}</span>
        {reason.detail ? <Mono className="fs-parked-detail">{reason.detail}</Mono> : null}
        {entry.urgent ? <span className="hk-chip hk-chip--failed">긴급</span> : null}
        <time className="fs-parked-since" dateTime={entry.since} title={formatMinuteUTC(entry.since) ?? entry.since}>
          {formatInstant(entry.since)}
        </time>
      </div>
      <div className="fs-parked-meta">
        <Mono className="fs-parked-job">{entry.job}</Mono>
        {entry.task_id > 0 ? (
          <a className="fs-parked-task" href={`/ui/tasks/${entry.task_id}`}>
            작업 #{entry.task_id}
          </a>
        ) : null}
        <span className="fs-parked-lane">{entry.owner_lane}</span>
      </div>
      {reason.fix ? <p className="fs-parked-fix">해소 방법: {reason.fix}</p> : null}
    </li>
  );
}

/** Spawn requests the hub parked for a reason only a person can clear. The
 * three states are distinct: the hub has not reported parks yet (null), it
 * reported none (empty array), or it reported entries. */
function ParkedSection({ snapshot }: { snapshot: FleetStatusSnapshot }) {
  const parked = snapshot.parked;
  const truncated = snapshot.parked_truncated === true;
  return (
    <section className="fs-section" id="fs-parked" aria-label="사람이 필요한 대기 스폰">
      <div className="fs-section-header">
        <h2 className="fs-section-title">사람이 필요한 대기 스폰</h2>
        <span className="fs-section-note">사람이 풀어야 하는 이유로 멈춘 스폰 요청</span>
      </div>
      {parked === null || parked === undefined ? (
        <p className="fs-empty">허브가 아직 대기 스폰을 보고하지 않습니다</p>
      ) : parked.length === 0 ? (
        <p className="fs-empty">사람이 필요한 대기 스폰 없음</p>
      ) : (
        <ul className="fs-parked-list">
          {parked.map((entry) => (
            <ParkedRow key={entry.request_id} entry={entry} />
          ))}
        </ul>
      )}
      {truncated && parked !== null && parked !== undefined ? (
        <p className="fs-parked-more" role="status">
          더 많은 대기 스폰이 있습니다 (최대 50개 표시).
        </p>
      ) : null}
    </section>
  );
}

function QuotaRow({ row, snapAge, tiers }: { row: FleetStatusQuota; snapAge: number; tiers?: Set<string> }) {
  const age = row.age_s + snapAge;
  const fresh = row.fresh && age <= row.fresh_ttl_s;
  return (
    <article className="fs-quota" data-stale={!fresh || undefined}>
      <header className="fs-quota-head">
        <span className="fs-pool">{row.pool}</span>
        <Mono className="fs-account">{row.account}</Mono>
        <span className="fs-quota-chips">
          {row.free_state ? (
            <span
              className={`hk-chip ${row.free_state === "available" ? "hk-chip--done" : row.free_state === "exhausted" ? "hk-chip--input" : "hk-chip--neutral"}`}
            >
              {freeStateLabel(row.free_state)}
            </span>
          ) : null}
          {tiers
            ? [...tiers].map((tier) => (
                <span key={tier} className="hk-chip hk-chip--working" title="지금 배정된다면 선택되는 등급">
                  {tier}
                </span>
              ))
            : null}
          <span
            className={`hk-chip ${fresh ? "hk-chip--done" : "hk-chip--input"}`}
            title={`측정 후 ${formatAge(age)} 경과 · 신선도 한도 ${formatAge(row.fresh_ttl_s)}`}
          >
            {fresh ? "최신" : "오래됨"}
          </span>
        </span>
      </header>
      {row.windows.length > 0 ? (
        <ul className="fs-windows">
          {row.windows.map((w) => (
            <li key={w.window} className="fs-window">
              <span className="fs-window-name">
                <Mono>{w.window}</Mono>
              </span>
              <span className="fs-window-pct">
                <Mono>{formatPct(w.used_pct)}</Mono>
              </span>
              {w.resets_at ? <span className="fs-window-reset">초기화 <time dateTime={w.resets_at} title={formatMinuteUTC(w.resets_at) ?? w.resets_at}>{formatInstant(w.resets_at)}</time></span> : null}
            </li>
          ))}
        </ul>
      ) : null}
      <footer className="fs-quota-meta">
        측정 <time dateTime={row.measured_at} title={formatMinuteUTC(row.measured_at) ?? row.measured_at}>{formatInstant(row.measured_at)}</time> · 경과 {formatAge(age)}
      </footer>
    </article>
  );
}

function QuotaSection({ snapshot, snapAge }: { snapshot: FleetStatusSnapshot; snapAge: number }) {
  const byHost = useMemo(() => {
    const groups = new Map<string, FleetStatusQuota[]>();
    for (const row of snapshot.quota) {
      const list = groups.get(row.host) ?? [];
      list.push(row);
      groups.set(row.host, list);
    }
    return [...groups.entries()];
  }, [snapshot.quota]);
  const tiers = useMemo(() => planTiers(snapshot), [snapshot]);

  return (
    <section className="fs-section" aria-label="호스트별 쿼터">
      <div className="fs-section-header">
        <h2 className="fs-section-title">호스트별 쿼터</h2>
        <span className="fs-section-note">계정 · 윈도우 사용률 · 신선도 · 선택 등급</span>
      </div>
      {byHost.length === 0 ? (
        <p className="fs-empty">쿼터 읽기값이 없습니다.</p>
      ) : (
        byHost.map(([host, rows]) => (
          <div className="fs-quota-group" key={host}>
            <h3 className="fs-group-title">
              <Mono>{host}</Mono>
            </h3>
            {rows.map((row) => (
              <QuotaRow
                key={`${row.host}/${row.pool}/${row.account}`}
                row={row}
                snapAge={snapAge}
                tiers={tiers.get(`${row.host}\n${row.account}`)}
              />
            ))}
          </div>
        ))
      )}
    </section>
  );
}

function planDetail(plan: FleetStatusPlan): string {
  return [plan.seat, plan.pool, plan.host, plan.account, plan.tier]
    .filter((part): part is string => typeof part === "string" && part !== "")
    .join(" · ");
}

function PlanSection({ snapshot }: { snapshot: FleetStatusSnapshot }) {
  return (
    <section className="fs-section" aria-label="지금 배정된다면">
      <div className="fs-section-header">
        <h2 className="fs-section-title">지금 배정된다면</h2>
        <span className="fs-section-note">각 등급의 {snapshot.plan[0]?.t ?? "T1"} 구현 작업을 지금 보냈을 때의 드라이런 — 아무것도 바꾸지 않습니다</span>
      </div>
      {snapshot.plan.length === 0 ? (
        <p className="fs-empty">배정 계획이 없습니다.</p>
      ) : (
        <div className="fs-plan-list">
          {snapshot.plan.map((plan) => {
            const admitted = plan.outcome === "ADMITTED";
            const detail = planDetail(plan);
            return (
              <div className="fs-plan" key={plan.grade}>
                <span className="fs-grade">
                  <Mono>{plan.grade}</Mono>
                </span>
                <span
                  className={`hk-chip ${admitted ? "hk-chip--done" : "hk-chip--input"}`}
                  title={plan.outcome}
                >
                  {outcomeLabel(plan.outcome)}
                </span>
                <span className="fs-plan-detail">
                  {detail ? <Mono>{detail}</Mono> : <span className="fs-plan-none">—</span>}
                </span>
              </div>
            );
          })}
        </div>
      )}
    </section>
  );
}

function SnapshotView({
  snapshot,
  updatedAt,
  refreshFailed,
  lastOkAt,
  power,
  activeJobs,
  activeJobsTruncated,
  activeJobsUnavailable,
  onChanged,
}: {
  snapshot: FleetStatusSnapshot;
  updatedAt?: string;
  refreshFailed: boolean;
  lastOkAt: number | null;
  power: FleetStatusPower;
  activeJobs: FleetStatusActiveJob[];
  activeJobsTruncated: boolean;
  activeJobsUnavailable: boolean;
  onChanged: () => void;
}) {
  const snapAge = snapshotAgeSec(snapshot.at) ?? 0;
  const lastOkIso = lastOkAt === null ? null : new Date(lastOkAt).toISOString();
  const parkedCounts = useMemo(() => parkedCountByHost(snapshot.parked), [snapshot.parked]);
  return (
    <div className="fs-root" role="region" aria-label="플릿 현황">
      <header className="fs-header">
        <h1 className="fs-title">플릿 현황</h1>
        <div className="fs-time">
          스냅샷 <time dateTime={snapshot.at} title={formatMinuteUTC(snapshot.at) ?? snapshot.at}>{formatInstant(snapshot.at)}</time> · 경과 {formatAge(snapAge)}
          {updatedAt ? (
            <>
              {" "}
              · 기록 <time dateTime={updatedAt} title={formatMinuteUTC(updatedAt) ?? updatedAt}>{formatInstant(updatedAt)}</time>
            </>
          ) : null}
        </div>
      </header>
      {refreshFailed ? (
        <p className="fs-stale" role="alert">
          갱신 실패 · 마지막 확인{" "}
          {lastOkIso ? <time dateTime={lastOkIso} title={formatMinuteUTC(lastOkIso) ?? lastOkIso}>{formatInstant(lastOkIso)}</time> : "—"}
          {" "}· 아래 값은 마지막 스냅샷 기준입니다.
        </p>
      ) : null}
      {/* A failed refresh keeps the last snapshot, but its power readings are
          not current: hide them until a read succeeds. */}
      <ParkedSection snapshot={snapshot} />
      <HostsSection
        snapshot={snapshot}
        power={refreshFailed ? { ok: false, error: "refresh_failed", hosts: [] } : power}
        parkedCounts={parkedCounts}
        jobs={refreshFailed ? [] : activeJobs}
        truncated={refreshFailed ? false : activeJobsTruncated}
        unavailable={refreshFailed || activeJobsUnavailable}
        onChanged={onChanged}
      />
      <QuotaSection snapshot={snapshot} snapAge={snapAge} />
      <PlanSection snapshot={snapshot} />
    </div>
  );
}

export function FleetStatusPage() {
  // usePoll restarts its loop when `load` changes identity, so bumping epoch
  // re-reads the live state at once; a switch write does that after it lands.
  const [epoch, setEpoch] = useState(0);
  const load = useCallback(() => loadFleetStatus(), [epoch]);
  const reload = useCallback(() => setEpoch((n) => n + 1), []);
  const { data, failed, at } = usePoll(load, 60_000);

  if (failed && !data) {
    return (
      <div className="fs-root" role="region" aria-label="플릿 현황">
        <h1 className="fs-title">플릿 현황</h1>
        <p className="fs-empty" role="alert">
          플릿 현황 데이터를 불러오지 못했습니다. 잠시 후 다시 시도합니다.
        </p>
      </div>
    );
  }

  if (!data) {
    return (
      <div className="fs-root" role="region" aria-label="플릿 현황">
        <h1 className="fs-title">플릿 현황</h1>
        <p className="fs-empty" role="status">
          플릿 현황 불러오는 중…
        </p>
      </div>
    );
  }

  if (!data.snapshot) {
    return (
      <div className="fs-root" role="region" aria-label="플릿 현황">
        <header className="fs-header">
          <h1 className="fs-title">플릿 현황</h1>
        </header>
        <p className="fs-empty" role="status">
          아직 플릿 스냅샷이 없습니다. panewire hub가 주기적으로 기록하기 시작하면 호스트, 쿼터와 배정 계획이 여기에 표시됩니다.
        </p>
      </div>
    );
  }

  return (
    <SnapshotView
      snapshot={data.snapshot}
      updatedAt={data.updated_at}
      refreshFailed={failed}
      lastOkAt={at}
      power={data.power}
      activeJobs={data.active_jobs}
      activeJobsTruncated={data.active_jobs_truncated}
      activeJobsUnavailable={data.active_jobs_unavailable === true}
      onChanged={reload}
    />
  );
}
