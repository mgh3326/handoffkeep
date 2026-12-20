import { readFileSync } from "node:fs";
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { parseFleetStatus } from "./api";
import { FleetStatusPage } from "./FleetStatusPage";
import { goldenSnapshot } from "./fixture";
import type {
  FleetStatusActiveJob,
  FleetStatusParked,
  FleetStatusPower,
  FleetStatusPowerHost,
  FleetStatusResponse,
  FleetStatusSnapshot,
} from "./types";

function serve(body: unknown, status = 200) {
  vi.stubGlobal("fetch", vi.fn(async () => new Response(JSON.stringify(body), { status })));
}

const LIVE_OK: FleetStatusPower = { ok: true, hosts: [] };

function withSnapshot(snapshot: FleetStatusSnapshot | null, power: FleetStatusPower = LIVE_OK): FleetStatusResponse {
  return {
    snapshot,
    updated_at: snapshot ? "2026-11-15T12:00:30Z" : undefined,
    power,
    active_jobs: [],
    active_jobs_truncated: false,
  };
}

function powerOf(hosts: FleetStatusPowerHost[]): FleetStatusPower {
  return { ok: true, hosts };
}

function batteryRow(overrides: Partial<FleetStatusPowerHost> = {}): FleetStatusPowerHost {
  return {
    machine_id: "node-a",
    laptop: true,
    power_source: "battery",
    power_reported_at: "2026-11-15T11:59:00Z",
    allow_on_battery: false,
    power_refusal: "on_battery",
    ...overrides,
  };
}

function parkedEntry(overrides: Partial<FleetStatusParked> = {}): FleetStatusParked {
  return {
    request_id: "6a3f",
    job: "athk7274-aside-runner",
    task_id: 7274,
    owner_lane: "auto_trader-design",
    host: "mac-work",
    reason: "host_not_accepting(on_battery)",
    since: "2026-11-29T05:10:02Z",
    next_check_at: "2026-11-29T05:12:02Z",
    urgent: false,
    ...overrides,
  };
}

function activeJob(overrides: Partial<FleetStatusActiveJob> = {}): FleetStatusActiveJob {
  return {
    job_id: "job-live-1",
    task_id: 7274,
    task_title: "Live fleet task",
    host: "node-a",
    role: "worker",
    profile: "high",
    model: "model-x",
    state: "spawned",
    created_at: "2026-11-15T11:59:00Z",
    ...overrides,
  };
}

/** The golden snapshot with a third host, so a parked entry has a card. */
const withMacWork: FleetStatusSnapshot = {
  ...goldenSnapshot,
  hosts: [
    ...goldenSnapshot.hosts,
    { host: "mac-work", connected: true, accepting: true, lanes_used: 0, lanes_cap: 4 },
  ],
};

/** The host card whose name is `machine`, inside the hosts region. */
function hostCard(region: HTMLElement, machine: string): HTMLElement {
  const card = [...region.querySelectorAll<HTMLElement>(".fs-host")].find(
    (el) => el.querySelector(".fs-host-name")?.textContent === machine,
  );
  if (!card) throw new Error(`no host card for ${machine}`);
  return card;
}

/** Routes each request by URL and method; the handler returns the body and status. */
function route(handler: (url: string, init?: RequestInit) => { status?: number; body: unknown }) {
  const fetchMock = vi.fn(async (url: string, init?: RequestInit) => {
    const out = handler(url, init);
    return new Response(JSON.stringify(out.body), { status: out.status ?? 200 });
  });
  vi.stubGlobal("fetch", fetchMock);
  return fetchMock;
}

const CSRF = "csrf-token-7279";

const css = () => readFileSync("src/fleet-status/fleetStatus.css", "utf8");

// Freshness is age against the snapshot clock, so pin "now" one minute after
// the golden fixture's `at`: the golden quota row (age_s 120, ttl 900) stays
// fresh, and tests that want staleness move `at` or the TTL instead.
const NOW_MS = Date.parse("2026-11-15T12:01:00Z");

beforeEach(() => {
  vi.spyOn(Date, "now").mockReturnValue(NOW_MS);
});

afterEach(() => {
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

describe("FleetStatusPage", () => {
  it("renders the three parts from the golden snapshot", async () => {
    serve(
      withSnapshot(
        goldenSnapshot,
        powerOf([{ machine_id: "node-a", laptop: false, power_source: "ac", allow_on_battery: false, power_refusal: "" }]),
      ),
    );
    render(<FleetStatusPage />);

    const hosts = await screen.findByRole("region", { name: "호스트" });
    expect(within(hosts).getByText("node-a")).toBeTruthy();
    expect(within(hosts).getByText("node-b")).toBeTruthy();
    expect(within(hosts).getByText("연결됨")).toBeTruthy();
    expect(within(hosts).getByText("연결 끊김")).toBeTruthy();
    expect(within(hosts).getByText("스폰 수락")).toBeTruthy();
    expect(within(hosts).getByText("스폰 안 받음")).toBeTruthy();
    expect(hosts.textContent).toContain("레인");

    const quota = screen.getByRole("region", { name: "호스트별 쿼터" });
    expect(within(quota).getByText("claude")).toBeTruthy();
    expect(within(quota).getByText("claude:0123456789abcdef")).toBeTruthy();
    expect(within(quota).getByText("5h")).toBeTruthy();
    expect(within(quota).getByText("41%")).toBeTruthy();
    expect(within(quota).getByText("7d")).toBeTruthy();
    expect(within(quota).getByText("12%")).toBeTruthy();
    expect(within(quota).getByText("최신")).toBeTruthy();
    expect(within(quota).getByText(/측정/)).toBeTruthy();
    expect(within(quota).getByText(/경과/)).toBeTruthy();

    const plan = screen.getByRole("region", { name: "지금 배정된다면" });
    expect(within(plan).getByText("C")).toBeTruthy();
    expect(within(plan).getByText("배정됨")).toBeTruthy();
    expect(within(plan).getByText(/omp-dsflash41/)).toBeTruthy();
    expect(within(plan).getByText(/commandcode/)).toBeTruthy();
    expect(within(plan).getByText(/node-a/)).toBeTruthy();
    expect(within(plan).getByText(/ranked/)).toBeTruthy();
    expect(within(plan).getByText("A")).toBeTruthy();
    expect(within(plan).getByText("가능한 호스트 없음")).toBeTruthy();
  });

  it("shows KST times with the UTC instant in each title", async () => {
    serve(withSnapshot(goldenSnapshot));
    render(<FleetStatusPage />);

    const quota = await screen.findByRole("region", { name: "호스트별 쿼터" });
    const measured = within(quota).getByText("2026-11-15 20:58 KST");
    expect(measured.tagName).toBe("TIME");
    expect(measured.getAttribute("title")).toBe("2026-11-15 11:58 UTC");
    const reset = within(quota).getByText("2026-11-16 00:00 KST");
    expect(reset.tagName).toBe("TIME");
    expect(reset.getAttribute("title")).toBe("2026-11-15 15:00 UTC");
    const headerTimes = screen.getAllByText("2026-11-15 21:00 KST");
    expect(headerTimes.length).toBeGreaterThanOrEqual(2);
    expect(headerTimes[0].tagName).toBe("TIME");
    expect(headerTimes[0].getAttribute("title")).toBe("2026-11-15 12:00 UTC");
    expect(headerTimes[1].getAttribute("title")).toBe("2026-11-15 12:00 UTC");
  });

  it("marks a stale quota reading and carries the plan's tier onto its row", async () => {
    const stale = {
      ...goldenSnapshot,
      quota: [
        { ...goldenSnapshot.quota[0], fresh: false },
        {
          host: "node-a",
          pool: "commandcode",
          account: "commandcode:747042b3498054b9",
          windows: [{ window: "7d", used_pct: 5, resets_at: "2026-11-20T00:00:00Z" }],
          measured_at: "2026-11-15T11:59:00Z",
          age_s: 60,
          fresh_ttl_s: 300,
          fresh: true,
        },
      ],
    };
    serve(withSnapshot(stale));
    render(<FleetStatusPage />);

    const quota = await screen.findByRole("region", { name: "호스트별 쿼터" });
    expect(within(quota).getByText("오래됨")).toBeTruthy();
    expect(document.querySelector(".fs-quota[data-stale]")).toBeTruthy();
    // The admitted plan row's tier lands on the matching (host, account) row.
    expect(within(quota).getByText("ranked")).toBeTruthy();
  });

  it("marks a quota row stale once its age passes the freshness TTL", async () => {
    const aged: FleetStatusSnapshot = {
      ...goldenSnapshot,
      at: "2026-11-15T10:00:00Z",
      quota: [
        {
          host: "node-a",
          pool: "claude",
          account: "claude:0123456789abcdef",
          windows: [{ window: "5h", used_pct: 41, resets_at: "2026-11-15T15:00:00Z" }],
          measured_at: "2026-11-15T09:59:00Z",
          age_s: 60,
          fresh_ttl_s: 300,
          fresh: true,
        },
      ],
    };
    serve(withSnapshot(aged));
    render(<FleetStatusPage />);

    const quota = await screen.findByRole("region", { name: "호스트별 쿼터" });
    expect(within(quota).getByText("오래됨")).toBeTruthy();
    expect(within(quota).queryByText("최신")).toBeNull();
    expect(document.querySelector(".fs-quota[data-stale]")).toBeTruthy();
  });

  it("does not carry a selection tier from a non-admitted plan row", async () => {
    const snap: FleetStatusSnapshot = {
      ...goldenSnapshot,
      quota: [
        ...goldenSnapshot.quota,
        {
          host: "node-a",
          pool: "commandcode",
          account: "commandcode:747042b3498054b9",
          windows: [{ window: "7d", used_pct: 5 }],
          measured_at: "2026-11-15T11:59:00Z",
          age_s: 60,
          fresh_ttl_s: 300,
          fresh: true,
        },
      ],
      plan: [
        ...goldenSnapshot.plan,
        {
          grade: "B",
          t: "T1",
          seat: "seat-b",
          host: "node-a",
          pool: "claude",
          account: "claude:0123456789abcdef",
          tier: "waste",
          outcome: "QUOTA_EXHAUSTED",
        },
      ],
    };
    serve(withSnapshot(snap));
    render(<FleetStatusPage />);

    const quota = await screen.findByRole("region", { name: "호스트별 쿼터" });
    await within(quota).findByText("claude:0123456789abcdef");
    // The refused candidate names the same (host, account) but must not add a
    // "selected" chip; the admitted C row's tier still lands.
    expect(within(quota).queryByText("waste")).toBeNull();
    expect(within(quota).getByText("ranked")).toBeTruthy();
  });

  it("keeps the last snapshot and alerts when a refresh fails", async () => {
    serve(withSnapshot(goldenSnapshot));
    render(<FleetStatusPage />);
    await screen.findByRole("region", { name: "호스트" });

    serve({ error: "internal_error" }, 500);
    await act(async () => {
      document.dispatchEvent(new Event("visibilitychange"));
      await Promise.resolve();
      await Promise.resolve();
    });

    const alert = await screen.findByRole("alert");
    expect(alert.textContent).toContain("갱신 실패");
    expect(alert.textContent).toContain("마지막 확인");
    expect(screen.getByRole("region", { name: "호스트별 쿼터" })).toBeTruthy();
  });

  it("renders the no-snapshot state before the hub's first write", async () => {
    serve(withSnapshot(null));
    render(<FleetStatusPage />);
    expect(await screen.findByText(/아직 플릿 스냅샷이 없습니다/)).toBeTruthy();
  });

  it("renders an alert when the API fails", async () => {
    serve({ error: "fleet_status_invalid" }, 502);
    render(<FleetStatusPage />);
    expect(await screen.findByRole("alert")).toBeTruthy();
    expect(screen.getByText(/불러오지 못했습니다/)).toBeTruthy();
  });

  it("stacks plan rows and collapses grids on a phone", () => {
    const text = css();
    const narrow = text.slice(text.indexOf("@media (max-width: 767.98px)"));
    expect(narrow.length).toBeGreaterThan(0);
    // Plan rows become two stacked areas instead of three squeezed columns.
    expect(narrow).toContain("grid-template-areas");
    expect(narrow).toContain('"grade outcome"');
    expect(narrow).toContain('"detail detail"');
    // Host cards already collapse through auto-fit; the narrow block keeps
    // the root padding and chip rows phone-sized.
    expect(narrow).toContain(".fs-root");
    expect(narrow).toContain(".fs-quota-chips");
  });
});

describe("FleetStatusPage live power", () => {
  beforeEach(() => {
    const meta = document.createElement("meta");
    meta.name = "hk-csrf";
    meta.content = CSRF;
    document.head.appendChild(meta);
  });

  afterEach(() => {
    document.querySelector('meta[name="hk-csrf"]')?.remove();
  });

  it("shows battery and the refusal for a laptop on battery with the switch off", async () => {
    serve(withSnapshot(goldenSnapshot, powerOf([batteryRow()])));
    render(<FleetStatusPage />);

    const hosts = await screen.findByRole("region", { name: "호스트" });
    const card = hostCard(hosts, "node-a");
    expect(within(card).getByText("배터리")).toBeTruthy();
    expect(within(card).getByText("배터리라 스폰 안 받음")).toBeTruthy();
    // The node still advertises accepting; placement's refusal wins on the chip.
    expect(within(card).getByText("스폰 안 받음")).toBeTruthy();
    const toggle = within(card).getByRole("switch", { name: "배터리에서도 스폰 수락" });
    expect(toggle.getAttribute("aria-checked")).toBe("false");
  });

  it("turning the switch on posts allow true for that machine and re-reads the live state", async () => {
    let allow = false;
    const fetchMock = route((_url, init) => {
      if (init?.method === "POST") {
        allow = true;
        return { body: { machine_id: "node-a", allow_on_battery: true, changed: true } };
      }
      return {
        body: withSnapshot(goldenSnapshot, powerOf([batteryRow({ allow_on_battery: allow, power_refusal: allow ? "" : "on_battery" })])),
      };
    });
    render(<FleetStatusPage />);

    const hosts = await screen.findByRole("region", { name: "호스트" });
    const toggle = within(hostCard(hosts, "node-a")).getByRole("switch", { name: "배터리에서도 스폰 수락" });
    await act(async () => {
      fireEvent.click(toggle);
    });

    await waitFor(() =>
      expect(within(hostCard(hosts, "node-a")).getByRole("switch").getAttribute("aria-checked")).toBe("true"),
    );
    const calls = fetchMock.mock.calls as unknown as [string, RequestInit | undefined][];
    const post = calls.find(([, init]) => init?.method === "POST");
    expect(post?.[0]).toBe("/ui/api/nodes/node-a/battery-spawn");
    expect(post?.[1]?.body).toBe('{"allow":true}');
    expect((post?.[1]?.headers as Record<string, string>)["X-CSRF-Token"]).toBe(CSRF);
    const reads = calls.filter(([url, init]) => url === "/ui/api/fleet-status" && init === undefined);
    expect(reads.length).toBeGreaterThanOrEqual(2);
    expect(within(hostCard(hosts, "node-a")).getByText("스폰 수락")).toBeTruthy();
  });

  it("names a failed switch write and leaves the switch where it was", async () => {
    route((_url, init) =>
      init?.method === "POST"
        ? { status: 502, body: { error: "hub_unavailable" } }
        : { body: withSnapshot(goldenSnapshot, powerOf([batteryRow()])) },
    );
    render(<FleetStatusPage />);

    const hosts = await screen.findByRole("region", { name: "호스트" });
    await act(async () => {
      fireEvent.click(within(hostCard(hosts, "node-a")).getByRole("switch"));
    });

    const alert = await within(hostCard(hosts, "node-a")).findByRole("alert");
    expect(alert.textContent).toContain("허브에 연결하지 못했습니다.");
    expect(within(hostCard(hosts, "node-a")).getByRole("switch").getAttribute("aria-checked")).toBe("false");
  });

  it("shows no switch and no battery on a host that is not a laptop", async () => {
    serve(
      withSnapshot(
        goldenSnapshot,
        powerOf([
          { machine_id: "node-a", laptop: false, power_source: "ac", allow_on_battery: false, power_refusal: "" },
          { machine_id: "node-b", laptop: false, power_source: "unknown", allow_on_battery: false, power_refusal: "" },
        ]),
      ),
    );
    render(<FleetStatusPage />);

    const hosts = await screen.findByRole("region", { name: "호스트" });
    expect(within(hostCard(hosts, "node-a")).getByText("전원 연결")).toBeTruthy();
    expect(within(hostCard(hosts, "node-b")).getByText("전원 알 수 없음")).toBeTruthy();
    expect(hosts.querySelector('[role="switch"]')).toBeNull();
  });

  it("shows an error for the power fields when the live read fails, never 전원 연결", async () => {
    serve(withSnapshot(goldenSnapshot, { ok: false, error: "status_500", hosts: [] }));
    render(<FleetStatusPage />);

    const hosts = await screen.findByRole("region", { name: "호스트" });
    expect(within(hosts).getAllByText("전원 확인 실패")).toHaveLength(2);
    expect(within(hosts).queryByText("전원 연결")).toBeNull();
    expect(within(hosts).queryByRole("switch")).toBeNull();
    expect(within(hosts).getByText(/실시간 전원 정보를 읽지 못했습니다 \(status_500\)/)).toBeTruthy();
    expect(within(hosts).queryByText("스폰 수락")).toBeNull();
    // node-b is not accepting, so the failed read cannot change that verdict.
    expect(within(hostCard(hosts, "node-b")).getByText("스폰 안 받음")).toBeTruthy();
    expect(within(hostCard(hosts, "node-a")).getByText("스폰 여부 확인 불가")).toBeTruthy();
    expect(within(hosts).getAllByText("스폰 여부 확인 불가")).toHaveLength(1);
  });

  it("shows the unknown accept verdict for an accepting host with no live row", async () => {
    serve(withSnapshot(goldenSnapshot, powerOf([])));
    render(<FleetStatusPage />);

    const hosts = await screen.findByRole("region", { name: "호스트" });
    expect(within(hostCard(hosts, "node-a")).getByText("스폰 여부 확인 불가")).toBeTruthy();
    expect(within(hostCard(hosts, "node-b")).getByText("스폰 안 받음")).toBeTruthy();
    expect(within(hosts).queryByText("스폰 수락")).toBeNull();
  });

  it("rejects a power_reported_at or power error that is not a string, null included", () => {
    const row = { machine_id: "node-a", laptop: true, power_source: "battery", allow_on_battery: false, power_refusal: "on_battery" };
    const wire = (host: object) => ({
      snapshot: goldenSnapshot,
      power: { ok: true, hosts: [{ ...row, ...host }] },
      active_jobs: [],
      active_jobs_truncated: false,
    });
    expect(() => parseFleetStatus(wire({ power_reported_at: 5 }))).toThrow(/power_reported_at/);
    expect(() => parseFleetStatus(wire({ power_reported_at: null }))).toThrow(/power_reported_at/);
    expect(() => parseFleetStatus({ ...withSnapshot(goldenSnapshot), power: { ok: false, error: null, hosts: [] } })).toThrow(
      /power\.error/,
    );
  });

  it("gives machine-a and machine-a-alt their own rows and their own switches", async () => {
    const snap: FleetStatusSnapshot = {
      ...goldenSnapshot,
      hosts: [
        { host: "machine-a", connected: true, accepting: true, lanes_used: 0, lanes_cap: 4 },
        { host: "machine-a-alt", connected: true, accepting: true, lanes_used: 1, lanes_cap: 4 },
      ],
      quota: [],
      plan: [],
    };
    serve(
      withSnapshot(
        snap,
        powerOf([
          batteryRow({ machine_id: "machine-a" }),
          batteryRow({ machine_id: "machine-a-alt", allow_on_battery: true, power_refusal: "" }),
        ]),
      ),
    );
    render(<FleetStatusPage />);

    const hosts = await screen.findByRole("region", { name: "호스트" });
    const switches = within(hosts).getAllByRole("switch");
    expect(switches.map((sw) => sw.getAttribute("aria-checked"))).toEqual(["false", "true"]);
    expect(within(hostCard(hosts, "machine-a")).getByText("배터리라 스폰 안 받음")).toBeTruthy();
    expect(within(hostCard(hosts, "machine-a-alt")).queryByText("배터리라 스폰 안 받음")).toBeNull();
  });

  it("hides the earlier power reading when a refresh fails", async () => {
    serve(withSnapshot(goldenSnapshot, powerOf([batteryRow()])));
    render(<FleetStatusPage />);
    const hosts = await screen.findByRole("region", { name: "호스트" });
    expect(within(hostCard(hosts, "node-a")).getByRole("switch")).toBeTruthy();

    serve({ error: "internal_error" }, 500);
    await act(async () => {
      document.dispatchEvent(new Event("visibilitychange"));
      await Promise.resolve();
      await Promise.resolve();
    });

    await waitFor(() => expect(within(hostCard(hosts, "node-a")).queryByRole("switch")).toBeNull());
    expect(within(hostCard(hosts, "node-a")).queryByText("배터리")).toBeNull();
    expect(within(hostCard(hosts, "node-a")).getByText("전원 확인 실패")).toBeTruthy();
    expect(within(hosts).queryByText("배터리라 스폰 안 받음")).toBeNull();
    // node-a accepts only if its battery read allows it, so it is unknown now;
    // node-b is not accepting and keeps its verdict.
    expect(within(hostCard(hosts, "node-a")).queryByText("스폰 수락")).toBeNull();
    expect(within(hostCard(hosts, "node-a")).getByText("스폰 여부 확인 불가")).toBeTruthy();
    expect(within(hostCard(hosts, "node-b")).getByText("스폰 안 받음")).toBeTruthy();
  });

  it("treats a payload without the power block as malformed", async () => {
    serve({ snapshot: null });
    render(<FleetStatusPage />);
    expect(await screen.findByRole("alert")).toBeTruthy();
    expect(screen.getByText(/불러오지 못했습니다/)).toBeTruthy();
    expect(() => parseFleetStatus({ snapshot: null })).toThrow(/root\.power/);
  });
});

describe("FleetStatusPage parked spawn requests", () => {
  it("shows an on_battery request with its 해소 방법 and counts it on the host card", async () => {
    serve(withSnapshot({ ...withMacWork, parked: [parkedEntry()] }, powerOf([batteryRow({ machine_id: "mac-work" })])));
    render(<FleetStatusPage />);

    const section = await screen.findByRole("region", { name: "사람이 필요한 대기 스폰" });
    expect(within(section).getByText("mac-work")).toBeTruthy();
    expect(within(section).getByText("배터리 사용 중")).toBeTruthy();
    expect(within(section).getByText("해소 방법: 전원을 연결하거나 이 호스트의 배터리 스폰 스위치를 켭니다.")).toBeTruthy();
    expect(within(section).getByText("athk7274-aside-runner")).toBeTruthy();
    expect(within(section).getByRole("link", { name: "작업 #7274" }).getAttribute("href")).toBe("/ui/tasks/7274");
    expect(within(section).getByText("auto_trader-design")).toBeTruthy();
    const since = within(section).getByText("2026-11-29 14:10 KST");
    expect(since.tagName).toBe("TIME");
    expect(since.getAttribute("title")).toBe("2026-11-29 05:10 UTC");
    expect(within(section).queryByText("긴급")).toBeNull();

    const hosts = screen.getByRole("region", { name: "호스트" });
    const count = within(hostCard(hosts, "mac-work")).getByRole("link", { name: "대기 1" });
    expect(count.getAttribute("href")).toBe("#fs-parked");
    // Only mac-work carries the request; the other cards show no count.
    expect(within(hostCard(hosts, "node-a")).queryByText(/대기 \d/)).toBeNull();
  });

  it("shows the urgent chip and 호스트 없음 for a request with no host", async () => {
    serve(withSnapshot({ ...goldenSnapshot, parked: [parkedEntry({ request_id: "r2", host: "", urgent: true })] }));
    render(<FleetStatusPage />);

    const section = await screen.findByRole("region", { name: "사람이 필요한 대기 스폰" });
    expect(within(section).getByText("호스트 없음")).toBeTruthy();
    expect(within(section).getByText("긴급")).toBeTruthy();
  });

  it("parses the pool out of login_missing and names it in the label", async () => {
    serve(withSnapshot({ ...goldenSnapshot, parked: [parkedEntry({ request_id: "r3", reason: "login_missing(claude)", host: "" })] }));
    render(<FleetStatusPage />);

    const section = await screen.findByRole("region", { name: "사람이 필요한 대기 스폰" });
    expect(within(section).getByText("claude 로그인 없음")).toBeTruthy();
    expect(within(section).getByText("해소 방법: 그 호스트에서 claude에 로그인합니다.")).toBeTruthy();
  });

  it("shows an unknown reason code raw with 알 수 없는 사유", async () => {
    serve(withSnapshot({ ...goldenSnapshot, parked: [parkedEntry({ request_id: "r4", reason: "future_code(x)" })] }));
    render(<FleetStatusPage />);

    const section = await screen.findByRole("region", { name: "사람이 필요한 대기 스폰" });
    expect(within(section).getByText("알 수 없는 사유")).toBeTruthy();
    expect(within(section).getByText("future_code(x)")).toBeTruthy();
  });

  it("shows the not-reported state when the hub has no parked key", async () => {
    serve(withSnapshot(goldenSnapshot));
    render(<FleetStatusPage />);

    const section = await screen.findByRole("region", { name: "사람이 필요한 대기 스폰" });
    expect(within(section).getByText("허브가 아직 대기 스폰을 보고하지 않습니다")).toBeTruthy();
    expect(within(section).queryByText("사람이 필요한 대기 스폰 없음")).toBeNull();
  });

  it("shows the none state for a present empty array", async () => {
    serve(withSnapshot({ ...goldenSnapshot, parked: [] }));
    render(<FleetStatusPage />);

    const section = await screen.findByRole("region", { name: "사람이 필요한 대기 스폰" });
    expect(within(section).getByText("사람이 필요한 대기 스폰 없음")).toBeTruthy();
    expect(within(section).queryByText("허브가 아직 대기 스폰을 보고하지 않습니다")).toBeNull();
  });

  it("says there are more when parked_truncated is set", async () => {
    serve(withSnapshot({ ...goldenSnapshot, parked: [parkedEntry()], parked_truncated: true }));
    render(<FleetStatusPage />);

    const section = await screen.findByRole("region", { name: "사람이 필요한 대기 스폰" });
    expect(within(section).getByText(/더 많은 대기 스폰이 있습니다/)).toBeTruthy();
  });

  it("refuses a malformed parked entry instead of rendering it as empty", () => {
    const wire = (parked: unknown) => ({
      snapshot: { ...goldenSnapshot, parked },
      power: LIVE_OK,
      active_jobs: [],
      active_jobs_truncated: false,
    });
    expect(() => parseFleetStatus(wire([{ ...parkedEntry(), request_id: undefined }]))).toThrow(/parked\[0\]\.request_id/);
    expect(() => parseFleetStatus(wire([{ ...parkedEntry(), urgent: "yes" }]))).toThrow(/parked\[0\]\.urgent/);
    expect(() => parseFleetStatus(wire({}))).toThrow(/parked is not an array/);
    expect(() => parseFleetStatus({ ...withSnapshot(goldenSnapshot), snapshot: { ...goldenSnapshot, parked_truncated: "yes" } })).toThrow(
      /parked_truncated/,
    );
  });
});


describe("FleetStatusPage parked list contract", () => {
  it("shows no truncation notice when parked is null, even with parked_truncated set", async () => {
    serve(withSnapshot({ ...goldenSnapshot, parked: null, parked_truncated: true }));
    render(<FleetStatusPage />);

    const section = await screen.findByRole("region", { name: "사람이 필요한 대기 스폰" });
    expect(within(section).getByText("허브가 아직 대기 스폰을 보고하지 않습니다")).toBeTruthy();
    expect(within(section).queryByText(/더 많은 대기 스폰이 있습니다/)).toBeNull();
  });

  it("shows an entry whose host is missing from the hosts list, with no 대기 chip", async () => {
    serve(withSnapshot({ ...goldenSnapshot, parked: [parkedEntry({ host: "ghost-host" })] }));
    render(<FleetStatusPage />);

    const section = await screen.findByRole("region", { name: "사람이 필요한 대기 스폰" });
    expect(within(section).getByText("ghost-host")).toBeTruthy();
    expect(within(section).getByText("athk7274-aside-runner")).toBeTruthy();
    expect(screen.queryByRole("link", { name: /^대기 \d/ })).toBeNull();
  });

  it("refuses a parked entry with no host or no urgent", () => {
    const wire = (entry: Record<string, unknown>) => ({
      snapshot: { ...goldenSnapshot, parked: [entry] },
      power: LIVE_OK,
      active_jobs: [],
      active_jobs_truncated: false,
    });
    const { host: _host, ...noHost } = parkedEntry();
    const { urgent: _urgent, ...noUrgent } = parkedEntry();
    expect(() => parseFleetStatus(wire(noHost))).toThrow(/parked\[0\]\.host/);
    expect(() => parseFleetStatus(wire(noUrgent))).toThrow(/parked\[0\]\.urgent/);
    expect(() => parseFleetStatus(wire({ ...parkedEntry(), host: null }))).toThrow(/parked\[0\]\.host/);
    expect(parseFleetStatus(wire({ ...parkedEntry(), host: "" })).snapshot?.parked?.[0].host).toBe("");
  });

  it("refuses more than 50 parked entries instead of cutting them", () => {
    const many = Array.from({ length: 51 }, (_, i) => parkedEntry({ request_id: `r${i}` }));
    expect(() => parseFleetStatus({ snapshot: { ...goldenSnapshot, parked: many }, power: LIVE_OK, active_jobs: [], active_jobs_truncated: false })).toThrow(/parked has more than 50 entries/);
    const fifty = many.slice(0, 50);
    expect(parseFleetStatus({ snapshot: { ...goldenSnapshot, parked: fifty }, power: LIVE_OK, active_jobs: [], active_jobs_truncated: false }).snapshot?.parked).toHaveLength(50);
  });

  it("refuses a parked string over 256 code points and accepts exactly 256", () => {
    const wire = (value: string) => ({
      snapshot: { ...goldenSnapshot, parked: [parkedEntry({ reason: value })] },
      power: LIVE_OK,
      active_jobs: [],
      active_jobs_truncated: false,
    });
    expect(parseFleetStatus(wire("가".repeat(256))).snapshot?.parked?.[0].reason).toHaveLength(256);
    expect(() => parseFleetStatus(wire("가".repeat(257)))).toThrow(/parked\[0\]\.reason is longer than 256 code points/);
    expect(() => parseFleetStatus(wire("x".repeat(257)))).toThrow(/parked\[0\]\.reason/);
  });
});

describe("FleetStatusPage active jobs", () => {
  it("lists each host's live jobs with a count, Mono job id, task link, role and profile", async () => {
    serve({
      ...withSnapshot(goldenSnapshot),
      active_jobs: [
        activeJob(),
        activeJob({
          job_id: "job-node-b",
          task_id: 8,
          task_title: "Node B task",
          host: "node-b",
          role: "reviewer",
          profile: "medium",
          state: "claimed",
        }),
      ],
    });
    render(<FleetStatusPage />);

    const hosts = await screen.findByRole("region", { name: "호스트" });
    const cardA = hostCard(hosts, "node-a");
    const cardB = hostCard(hosts, "node-b");
    expect(cardA.textContent).toContain("활성 작업 1");
    expect(cardB.textContent).toContain("활성 작업 1");
    const jobID = within(cardA).getByText("job-live-1");
    expect(jobID.className).toContain("hk-mono");
    expect(within(cardA).getByRole("link", { name: "Live fleet task" }).getAttribute("href")).toBe("/ui/tasks/7274");
    expect(within(cardA).getByText("worker")).toBeTruthy();
    expect(within(cardA).getByText("high")).toBeTruthy();
    expect(within(cardA).queryByText("job-node-b")).toBeNull();
    expect(within(cardB).getByText("job-node-b")).toBeTruthy();
    expect(within(cardB).getByRole("link", { name: "Node B task" }).getAttribute("href")).toBe("/ui/tasks/8");
    expect(within(cardB).getByText("reviewer")).toBeTruthy();
    expect(within(cardB).getByText("medium")).toBeTruthy();
  });

  it("lists jobs from hosts without a card in one 기타 호스트 card", async () => {
    serve({
      ...withSnapshot(goldenSnapshot),
      active_jobs: [
        activeJob(),
        activeJob({ job_id: "job-ghost-1", host: "ghost-host", task_id: 9, task_title: "Ghost task one" }),
        activeJob({ job_id: "job-ghost-2", host: "ghost-two", task_id: 10, task_title: "Ghost task two" }),
      ],
    });
    render(<FleetStatusPage />);

    const hosts = await screen.findByRole("region", { name: "호스트" });
    expect([...hosts.querySelectorAll(".fs-host-name")].map((el) => el.textContent)).toEqual(["node-a", "node-b", "기타 호스트"]);
    const other = hostCard(hosts, "기타 호스트");
    expect(other.textContent).toContain("활성 작업 2");
    expect(within(other).getByText("ghost-host")).toBeTruthy();
    expect(within(other).getByText("ghost-two")).toBeTruthy();
    expect(within(other).getByText("job-ghost-1")).toBeTruthy();
    expect(within(other).getByText("job-ghost-2")).toBeTruthy();
    expect(within(other).getByRole("link", { name: "Ghost task one" }).getAttribute("href")).toBe("/ui/tasks/9");
    expect(within(other).getByRole("link", { name: "Ghost task two" }).getAttribute("href")).toBe("/ui/tasks/10");
    expect(within(hostCard(hosts, "node-a")).queryByText("job-ghost-1")).toBeNull();
  });

  it("shows a short notice when active_jobs_unavailable is true", async () => {
    serve({
      ...withSnapshot(goldenSnapshot),
      active_jobs: [],
      active_jobs_unavailable: true,
    });
    render(<FleetStatusPage />);

    const hosts = await screen.findByRole("region", { name: "호스트" });
    expect(within(hosts).getByText("활성 작업을 불러오지 못했습니다.")).toBeTruthy();
    expect(within(hosts).getByText("node-a")).toBeTruthy();
    const cardA = hostCard(hosts, "node-a");
    expect(cardA.textContent).toContain("활성 작업 —");
    expect(cardA.textContent).not.toContain("활성 작업 0");
  });

  it("hides earlier active jobs and marks their count unknown when a refresh fails", async () => {
    serve({
      ...withSnapshot(goldenSnapshot),
      active_jobs: [activeJob()],
    });
    render(<FleetStatusPage />);
    const hosts = await screen.findByRole("region", { name: "호스트" });
    expect(within(hostCard(hosts, "node-a")).getByText("job-live-1")).toBeTruthy();

    serve({ error: "internal_error" }, 500);
    await act(async () => {
      document.dispatchEvent(new Event("visibilitychange"));
      await Promise.resolve();
      await Promise.resolve();
    });

    await waitFor(() => expect(within(hostCard(hosts, "node-a")).queryByText("job-live-1")).toBeNull());
    expect(within(hosts).getByText("활성 작업을 불러오지 못했습니다.")).toBeTruthy();
    const cardA = hostCard(hosts, "node-a");
    expect(cardA.textContent).toContain("활성 작업 —");
    expect(cardA.textContent).not.toContain("활성 작업 0");
  });

  it("shows 200+ when active_jobs_truncated is set", async () => {
    serve({
      ...withSnapshot(goldenSnapshot),
      active_jobs: [],
      active_jobs_truncated: true,
    });
    render(<FleetStatusPage />);

    const hosts = await screen.findByRole("region", { name: "호스트" });
    expect(within(hosts).getByText(/200\+/)).toBeTruthy();
  });

  it("shows lower-bound job counts on every card when active jobs are truncated", async () => {
    serve({
      ...withSnapshot(goldenSnapshot),
      active_jobs: [
        activeJob(),
        activeJob({ job_id: "job-ghost-1", host: "ghost-host" }),
        activeJob({ job_id: "job-ghost-2", host: "ghost-host" }),
      ],
      active_jobs_truncated: true,
    });
    render(<FleetStatusPage />);

    const hosts = await screen.findByRole("region", { name: "호스트" });
    expect(hostCard(hosts, "node-a").textContent).toContain("활성 작업 1+");
    expect(hostCard(hosts, "node-b").textContent).toContain("활성 작업 0+");
    expect(hostCard(hosts, "기타 호스트").textContent).toContain("활성 작업 2+");
  });

  it("shows exact job counts when active jobs are not truncated", async () => {
    serve({
      ...withSnapshot(goldenSnapshot),
      active_jobs: [activeJob()],
      active_jobs_truncated: false,
    });
    render(<FleetStatusPage />);

    const hosts = await screen.findByRole("region", { name: "호스트" });
    expect(hostCard(hosts, "node-a").textContent).toContain("활성 작업 1");
    expect(hostCard(hosts, "node-a").textContent).not.toContain("활성 작업 1+");
    expect(hostCard(hosts, "node-b").textContent).toContain("활성 작업 0");
    expect(hosts.querySelector(".fs-other-hosts")).toBeNull();
  });

  it("rejects malformed active_jobs payloads instead of rendering them as empty", () => {
    const base = withSnapshot(goldenSnapshot);
    expect(() => parseFleetStatus({ ...base, active_jobs: undefined })).toThrow(/active_jobs is not an array/);
    expect(() => parseFleetStatus({ ...base, active_jobs: {} })).toThrow(/active_jobs is not an array/);
    expect(() => parseFleetStatus({ ...base, active_jobs: [{ ...activeJob(), job_id: undefined }] })).toThrow(/active_jobs\[0\]\.job_id/);
    expect(() => parseFleetStatus({ ...base, active_jobs: [{ ...activeJob(), task_title: 7 }] })).toThrow(/active_jobs\[0\]\.task_title/);
    expect(() => parseFleetStatus({ ...base, active_jobs: [{ ...activeJob(), task_id: "7274" }] })).toThrow(/active_jobs\[0\]\.task_id/);
    expect(() => parseFleetStatus({ ...base, active_jobs: [{ ...activeJob(), task_id: -1 }] })).toThrow(/active_jobs\[0\]\.task_id/);
    expect(() => parseFleetStatus({ ...base, active_jobs: [{ ...activeJob(), state: "completed" }] })).toThrow(/active_jobs\[0\]\.state/);
    expect(() => parseFleetStatus({ ...base, active_jobs: [{ ...activeJob(), created_at: null }] })).toThrow(/active_jobs\[0\]\.created_at/);
    expect(() => parseFleetStatus({ ...base, active_jobs_truncated: "yes" })).toThrow(/active_jobs_truncated/);
    expect(() => parseFleetStatus({ ...base, active_jobs_unavailable: null })).toThrow(/active_jobs_unavailable/);
    const many = Array.from({ length: 201 }, (_, i) => activeJob({ job_id: `job-${i}` }));
    expect(() => parseFleetStatus({ ...base, active_jobs: many })).toThrow(/active_jobs has more than 200 entries/);
    expect(parseFleetStatus({ ...base, active_jobs: many.slice(0, 200) }).active_jobs).toHaveLength(200);
    const noSnapshot = parseFleetStatus({ ...withSnapshot(null), active_jobs: [activeJob()], active_jobs_truncated: false });
    expect(noSnapshot.snapshot).toBeNull();
    expect(noSnapshot.active_jobs).toHaveLength(1);
  });
});
