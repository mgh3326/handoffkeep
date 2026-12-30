import { readFileSync } from "node:fs";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import {
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import { DecisionPage } from "./DecisionPage";
import { ResultBadge } from "./ResultBadge";
import { draftKey, saveDraft } from "./drafts";
const record = {
  id: 42,
  source: "task_request",
  source_ref: "dr-7-2",
  task_id: 7,
  lane: "example",
  question: "Ship it?",
  due_at: "2026-11-06T09:00:00Z",
  overdue: false,
  status: "open",
  created_at: "2026-11-05T01:00:00Z",
  answered_at: null,
  superseded_by: "",
  answer: "",
};
const request = {
  id: "dr-7-2",
  revision: 2,
  state: "open",
  question: "Ship it?",
  options: [
    { key: "A", label: "Wait" },
    { key: "B", label: "Ship", recommended: true },
    { key: "C", label: "Review" },
  ],
  allow_free: true,
  default_action: "Review",
  default_option: "C",
  default_trigger: "deadline",
  due_at: "2026-11-06T09:00:00Z",
  human_only: true,
  answer_policy: "operator_direct",
};
const detail = {
  generated_at: "2026-11-06T08:00:00Z",
  record,
  task: { id: 7, title: "Ship console", state: "developing", lane: "example" },
  request,
  history: [],
  attempts: [],
  answerable: true,
  disabled_reason: "",
};
const response = (v: unknown, status = 200) =>
  new Response(JSON.stringify(v), { status });
let fetcher: ReturnType<typeof vi.fn>;
beforeEach(() => {
  localStorage.clear();
  history.replaceState(null, "", "/ui/decisions/42");
  const meta = document.createElement("meta");
  meta.name = "hk-csrf";
  meta.content = "fixture";
  document.head.append(meta);
  fetcher = vi.fn(async () => response(detail));
  vi.stubGlobal("fetch", fetcher);
});
afterEach(() => {
  document.querySelector('meta[name="hk-csrf"]')?.remove();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  vi.useRealTimers();
});
async function start() {
  render(<DecisionPage id="42" />);
  await screen.findByRole("heading", { name: "Ship it?" });
}
async function sheet() {
  await start();
  fireEvent.click(screen.getByRole("radio", { name: /Ship/ }));
  fireEvent.click(screen.getByRole("button", { name: "답변 확인" }));
}
it("A1 renders the record, request and task link", async () => {
  await start();
  expect(screen.getByText(/결정 #42/)).toBeTruthy();
  expect(document.querySelector(".decision-ref")?.textContent).toMatch(/^dr-7-2 · revision 2/);
  expect(
    screen.getByRole("link", { name: "Ship console" }).getAttribute("href"),
  ).toBe("/ui/tasks/7");
});
it("D2 puts deadline and no-answer details before options for open and resolved requests", async () => {
  for (const resolved of [false, true]) {
    fetcher.mockResolvedValue(response(resolved ? {
      ...detail,
      answerable: false,
      disabled_reason: "closed",
      request: {
        ...request,
        state: "answered",
        resolution: { kind: "answered", option: "B", text: "yes" },
      },
    } : detail));
    const view = render(<DecisionPage id="42" />);
    await screen.findByRole("heading", { name: "Ship it?" });
    const meta = document.querySelector(".decision-meta")!;
    const options = document.querySelector(".decision-options")!;
    expect(meta.compareDocumentPosition(options) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(meta.textContent).toContain("기한:");
    expect(meta.textContent).toContain("답이 없으면 Review (deadline)");
    view.unmount();
  }
});
it("ends the decision article with the sticky CTA", async () => {
  await start();
  const article = document.querySelector(".decision-page")!;
  expect(article.lastElementChild?.classList.contains("decision-cta")).toBe(true);
});
it("keeps the submit result badge in the decision page without a clearance spacer", async () => {
  fetcher.mockImplementation((_path, init) =>
    init?.method === "POST"
      ? Promise.resolve(response({ result: "stale_revision" }, 409))
      : Promise.resolve(response(detail)),
  );
  await sheet();
  fireEvent.click(screen.getByRole("button", { name: "답변 보내기" }));
  const badge = await waitFor(() => {
    const el = document.querySelector(".decision-result-stale_revision");
    expect(el).not.toBeNull();
    return el as Element;
  });
  expect(document.querySelector(".decision-cta")).not.toBeNull();
  expect(document.querySelector(".decision-scroll-end")).toBeNull();
  expect(badge.isConnected).toBe(true);
});
it("A2 starts unselected and separates recommendation and default", async () => {
  await start();
  expect(
    screen
      .getAllByRole("radio")
      .every((x) => x.getAttribute("aria-checked") === "false"),
  ).toBe(true);
  expect(
    within(screen.getByRole("radio", { name: /Ship/ })).getByText("권장"),
  ).toBeTruthy();
  expect(
    within(screen.getByRole("radio", { name: /Review/ })).getByText(
      "미응답 시 기본값",
    ),
  ).toBeTruthy();
});
it("shows a complete 300-byte option label in its card and the confirm sheet", async () => {
  const longLabel = "가".repeat(100);
  fetcher.mockResolvedValue(
    response({
      ...detail,
      request: {
        ...request,
        options: [
          { key: "A", label: longLabel },
          { key: "B", label: "다음 선택" },
          { key: "C", label: "마지막 선택" },
        ],
      },
    }),
  );
  await start();
  expect((document.querySelector(".decision-option-label") as HTMLElement).textContent).toBe(`1. ${longLabel}`);
  fireEvent.click(screen.getByRole("radio", { name: /가/ }));
  fireEvent.click(screen.getByRole("button", { name: "답변 확인" }));
  expect(document.querySelector(".decision-sheet-answer")?.textContent).toBe(`1. ${longLabel}`);
});
it("A3 shows the deadline and imminent mark", async () => {
  vi.setSystemTime(new Date("2026-11-06T08:00:00Z"));
  await start();
  expect(screen.getByText(/2026-11-06 18:00 KST.*임박/)).toBeTruthy();
});
it("A4 distinguishes overdue without claiming default application", async () => {
  fetcher.mockResolvedValue(
    response({ ...detail, request: { ...request, state: "overdue" } }),
  );
  await start();
  expect(screen.getByText(/기한 경과 · 기본값 미적용/)).toBeTruthy();
  expect(screen.queryByText(/기본값 적용됨/)).toBeNull();
});
it("A5 refuses to post when preflight revision changes", async () => {
  fetcher.mockResolvedValueOnce(response(detail)).mockResolvedValueOnce(
    response({
      ...detail,
      request: { ...request, id: "dr-7-3", revision: 3 },
    }),
  );
  await sheet();
  fireEvent.click(screen.getByRole("button", { name: "답변 보내기" }));
  expect(await screen.findByText(/revision이 바뀌었습니다/)).toBeTruthy();
  expect(screen.queryByRole("dialog")).toBeNull();
  expect(screen.getByRole("radio", { name: /Ship/ }).getAttribute("aria-checked")).toBe("false");
  expect(
    fetcher.mock.calls.filter((c) => c[1]?.method === "POST"),
  ).toHaveLength(0);
  fireEvent.click(screen.getByRole("radio", { name: /Ship/ }));
  expect(screen.queryByText(/revision이 바뀌었습니다/)).toBeNull();
});
it("A6 confirmation displays provenance and allows editing", async () => {
  await sheet();
  expect(screen.getByText(/직접 답\(operator_direct\)/)).toBeTruthy();
  expect(screen.getByText("revision 2")).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: "수정" }));
  expect(screen.queryByRole("dialog")).toBeNull();
});
it("A7 repeated confirmation sends one request", async () => {
  let finish: (r: Response) => void = () => {};
  fetcher.mockImplementation((_path, init) =>
    init?.method === "POST"
      ? new Promise<Response>((resolve) => {
          finish = resolve;
        })
      : Promise.resolve(response(detail)),
  );
  await sheet();
  const b = screen.getByRole("button", { name: "답변 보내기" });
  fireEvent.click(b);
  fireEvent.click(b);
  await waitFor(() =>
    expect(
      fetcher.mock.calls.filter((c) => c[1]?.method === "POST"),
    ).toHaveLength(1),
  );
  expect(screen.getByText("전송 중")).toBeTruthy();
  expect(
    (screen.getByRole("button", { name: "전송 중" }) as HTMLButtonElement)
      .disabled,
  ).toBe(true);
  finish(response({ result: "answered" }));
});
it("A7b dispatches hk-task-changed after a successful answer", async () => {
  fetcher.mockImplementation((_path, init) =>
    init?.method === "POST"
      ? Promise.resolve(response({ result: "answered" }))
      : Promise.resolve(response(detail)),
  );
  const changed = vi.fn();
  window.addEventListener("hk-task-changed", changed);
  try {
    await sheet();
    fireEvent.click(screen.getByRole("button", { name: "답변 보내기" }));
    await waitFor(() => expect(changed).toHaveBeenCalledTimes(1));
  } finally {
    window.removeEventListener("hk-task-changed", changed);
  }
});
it("A8 network failure requires checking before retry with the same body", async () => {
  fetcher.mockImplementation((_path, init) =>
    init?.method === "POST"
      ? Promise.reject(new Error("offline"))
      : Promise.resolve(response(detail)),
  );
  await sheet();
  fireEvent.click(screen.getByRole("button", { name: "답변 보내기" }));
  expect(await screen.findByText("결과 미확인")).toBeTruthy();
  expect(screen.queryByText("다시 보내기")).toBeNull();
  fireEvent.click(screen.getByText("결과 확인"));
  fireEvent.click(await screen.findByText("다시 보내기"));
  await waitFor(() =>
    expect(
      fetcher.mock.calls.filter((c) => c[1]?.method === "POST"),
    ).toHaveLength(2),
  );
  const posts = fetcher.mock.calls.filter((c) => c[1]?.method === "POST");
  expect(posts[0][1].body).toBe(posts[1][1].body);
});
it("A9 pending relay remains open with its deadline", async () => {
  fetcher.mockResolvedValue(
    response({
      ...detail,
      attempts: [
        {
          id: 1,
          channel: "session",
          provenance: "relay",
          actor: "operator",
          result: "pending_confirmation",
          revision_request_id: "dr-7-2",
          question_revision: 2,
          received_at: "now",
        },
      ],
    }),
  );
  await start();
  expect(screen.getByText("접수 · 확인 대기")).toBeTruthy();
  const pending = screen.getByText(/중계 답 접수/);
  expect(pending.textContent).not.toContain("/");
  expect(screen.getByText(/기한:/)).toBeTruthy();
  expect(screen.queryByText("답변됨")).toBeNull();
});
it("A10 source elsewhere explains why it cannot be answered here", async () => {
  fetcher.mockResolvedValue(
    response({
      ...detail,
      request: null,
      answerable: false,
      disabled_reason: "source_elsewhere",
    }),
  );
  await start();
  expect(screen.getByText(/이 페이지에서는 답할 수 없습니다/)).toBeTruthy();
  expect(screen.queryByRole("link", { name: "기존 페이지" })).toBeNull();
});
it("A11 restores a request-specific draft", async () => {
  saveDraft("42", "dr-7-2", { option: "B", text: "memo", saved_at: "now" });
  await start();
  expect(
    screen.getByRole("radio", { name: /Ship/ }).getAttribute("aria-checked"),
  ).toBe("true");
  expect((screen.getByLabelText(/메모/) as HTMLTextAreaElement).value).toBe(
    "memo",
  );
  expect(draftKey("42", "dr-7-2")).toContain("42:dr-7-2");
});
it("A13 results have distinct labels", () => {
  const values = [
    "answered",
    "pending_confirmation",
    "stale_revision",
    "expired",
    "unconfirmed",
  ] as const;
  const { container } = render(
    <>
      {values.map((x) => (
        <ResultBadge key={x} result={x} />
      ))}
    </>,
  );
  expect(
    new Set(
      Array.from(container.querySelectorAll("span"), (x) => x.textContent),
    ).size,
  ).toBe(5);
});
it("A14 unknown record states are explicit", async () => {
  fetcher.mockResolvedValue(
    response({ ...detail, request: { ...request, state: "future" } }),
  );
  await start();
  expect(
    screen.getAllByText(/지원되지 않는 상태 future/).length,
  ).toBeGreaterThan(0);
});
it("A16 typing targets do not select via numeric keys", async () => {
  await start();
  fireEvent.keyDown(screen.getByLabelText(/메모/), { key: "1" });
  expect(
    screen.getByRole("radio", { name: /Wait/ }).getAttribute("aria-checked"),
  ).toBe("false");
});
it("A17 field errors are associated with choices", async () => {
  fetcher.mockImplementation((_path, init) =>
    Promise.resolve(
      init?.method === "POST"
        ? response({ error: "invalid_request" }, 400)
        : response(detail),
    ),
  );
  await sheet();
  fireEvent.click(screen.getByRole("button", { name: "답변 보내기" }));
  await screen.findByRole("alert");
  expect(screen.getByRole("radiogroup").getAttribute("aria-describedby")).toBe(
    "decision-error",
  );
});
it("A18 task state and answer are separate", async () => {
  fetcher.mockResolvedValue(
    response({
      ...detail,
      answerable: false,
      disabled_reason: "closed",
      request: {
        ...request,
        state: "answered",
        resolution: { kind: "answered", option: "B", text: "yes" },
      },
    }),
  );
  await start();
  expect(document.querySelector(".decision-task-state")?.textContent).toBe("작업 상태: 개발 중");
  expect(document.body.textContent).not.toContain("developing");
  expect(screen.getByText("메모: yes")).toBeTruthy();
});

it("A5 refetches after a stale revision result", async () => {
  fetcher.mockImplementation((_path, init) =>
    Promise.resolve(
      init?.method === "POST"
        ? response({ result: "stale_revision" }, 409)
        : response(detail),
    ),
  );
  await sheet();
  fireEvent.click(screen.getByRole("button", { name: "답변 보내기" }));
  expect(
    await screen.findByText(/이전 revision · 다시 확인 필요/),
  ).toBeTruthy();
  expect(fetcher.mock.calls.filter((c) => !c[1]?.method)).toHaveLength(3);
  expect(screen.queryByText("답변됨")).toBeNull();
});
it("A9 a 202 response remains pending", async () => {
  let reads = 0;
  fetcher.mockImplementation((_path, init) => {
    if (init?.method === "POST")
      return Promise.resolve(response({ result: "pending_confirmation" }, 202));
    reads++;
    return Promise.resolve(
      response(
        reads < 3
          ? detail
          : {
              ...detail,
              attempts: [
                {
                  id: 1,
                  channel: "session",
                  provenance: "relay",
                  actor: "reviewer",
                  result: "pending_confirmation",
                  revision_request_id: "dr-7-2",
                  question_revision: 2,
                  received_at: "2026-11-06T08:00:00Z",
                },
              ],
            },
      ),
    );
  });
  await sheet();
  fireEvent.click(screen.getByRole("button", { name: "답변 보내기" }));
  expect(await screen.findByText("접수 · 확인 대기")).toBeTruthy();
  expect(
    await screen.findByText(/중계 답 접수.*reviewer.*session/),
  ).toBeTruthy();
  expect(screen.getByText(/기한:/)).toBeTruthy();
  expect(
    (screen.getByRole("button", { name: "답변 확인" }) as HTMLButtonElement)
      .disabled,
  ).toBe(true);
  expect(
    (screen.getByRole("radio", { name: /Wait/ }) as HTMLButtonElement).disabled,
  ).toBe(false);
  expect(screen.queryByText("답변됨")).toBeNull();
});
it("A16 Escape closes the sheet, keeps the choice and memo, and returns focus", async () => {
  const confirm = vi.spyOn(window, "confirm");
  await start();
  fireEvent.click(screen.getByRole("radio", { name: /Ship/ }));
  fireEvent.change(screen.getByLabelText(/메모/), {
    target: { value: "memo" },
  });
  const opener = screen.getByRole("button", { name: "답변 확인" });
  fireEvent.click(opener);
  expect(screen.getByRole("dialog")).toBeTruthy();
  fireEvent.keyDown(window, { key: "Escape" });
  expect(confirm).not.toHaveBeenCalled();
  expect(screen.queryByRole("dialog")).toBeNull();
  expect(screen.getByRole("radio", { name: /Ship/ }).getAttribute("aria-checked")).toBe("true");
  expect((screen.getByLabelText(/메모/) as HTMLTextAreaElement).value).toBe("memo");
  expect(document.activeElement).toBe(opener);
});
it("A11 older revision draft remains read-only", async () => {
  saveDraft("42", "dr-7-1", { option: "A", text: "old", saved_at: "now" });
  fetcher.mockResolvedValue(
    response({
      ...detail,
      history: [{ ...request, id: "dr-7-1", revision: 1 }],
    }),
  );
  await start();
  expect(screen.getByText(/이전 revision 초안/)).toBeTruthy();
  expect(
    screen
      .getAllByRole("radio")
      .every((x) => x.getAttribute("aria-checked") === "false"),
  ).toBe(true);
});

it("A4 closed record states have distinct labels and disabled actions", async () => {
  for (const [state, reason, word] of [
    ["default_applied", "closed", "기본값 적용됨"],
    ["withdrawn", "closed", "철회됨"],
    ["superseded", "superseded", "대체됨"],
  ] as const) {
    fetcher.mockResolvedValue(
      response({
        ...detail,
        answerable: false,
        disabled_reason: reason,
        request: { ...request, state },
      }),
    );
    const view = render(<DecisionPage id="42" />);
    expect((await screen.findAllByText(new RegExp(word))).length).toBeGreaterThan(0);
    expect(screen.queryByRole("button", { name: "답변 확인" })).toBeNull();
    view.unmount();
  }
});
it("A10 missing CSRF disables the action with a reload link", async () => {
  document.querySelector('meta[name="hk-csrf"]')?.remove();
  await start();
  expect(
    (screen.getByRole("button", { name: "답변 확인" }) as HTMLButtonElement)
      .disabled,
  ).toBe(true);
  expect(screen.getByRole("link", { name: "새로고침" })).toBeTruthy();
});
it("A16 composing keystrokes do not select options", async () => {
  await start();
  fireEvent.keyDown(window, { key: "1", isComposing: true });
  expect(
    screen.getByRole("radio", { name: /Wait/ }).getAttribute("aria-checked"),
  ).toBe("false");
});
it("A5 a conflict result waits for the detail refetch", async () => {
  let getCount = 0;
  let finish: (value: Response) => void = () => {};
  fetcher.mockImplementation((_path, init) => {
    if (init?.method === "POST")
      return Promise.resolve(response({ result: "stale_revision" }, 409));
    getCount++;
    return getCount === 3
      ? new Promise<Response>((resolve) => {
          finish = resolve;
        })
      : Promise.resolve(response(detail));
  });
  await sheet();
  fireEvent.click(screen.getByRole("button", { name: "답변 보내기" }));
  await waitFor(() => expect(getCount).toBe(3));
  expect(screen.queryByText(/이전 revision · 다시 확인 필요/)).toBeNull();
  finish(response(detail));
  expect(
    await screen.findByText(/이전 revision · 다시 확인 필요/),
  ).toBeTruthy();
});
it("A3 applied default needs a receipt and does not render an empty answer", async () => {
  fetcher.mockResolvedValue(
    response({
      ...detail,
      answerable: false,
      disabled_reason: "closed",
      request: {
        ...request,
        state: "default_applied",
        resolution: { kind: "default_applied", receipt: "receipt-42" },
      },
    }),
  );
  await start();
  expect(screen.getByText("기본값 적용됨 receipt-42")).toBeTruthy();
  expect(screen.queryByText(/^답변:/)).toBeNull();
});
it("A10 uncleaned requests explain the cleanup context", async () => {
  fetcher.mockResolvedValue(
    response({ ...detail, request: { ...request, state: "uncleaned" } }),
  );
  await start();
  expect(screen.getByText(/종료된 태스크에 남은 미정리 요청/)).toBeTruthy();
  expect(
    screen.getByRole("link", { name: "이력 보기" }).getAttribute("href"),
  ).toBe("#decision-history");
});
it("A8 a refused answer restores its inputs without an unconfirmed retry", async () => {
  fetcher.mockImplementation((_path, init) =>
    Promise.resolve(
      init?.method === "POST"
        ? response({ error: "invalid_request" }, 400)
        : response(detail),
    ),
  );
  const view = render(<DecisionPage id="42" />);
  await screen.findByRole("heading", { name: "Ship it?" });
  fireEvent.click(screen.getByRole("radio", { name: /Ship/ }));
  fireEvent.change(screen.getByLabelText(/메모/), {
    target: { value: "keep this" },
  });
  fireEvent.click(screen.getByRole("button", { name: "답변 확인" }));
  fireEvent.click(screen.getByRole("button", { name: "답변 보내기" }));
  expect((await screen.findByRole("alert")).textContent).toContain(
    "invalid_request",
  );
  const memo = screen.getByLabelText(/메모/) as HTMLTextAreaElement;
  const wait = screen.getByRole("radio", { name: /Wait/ }) as HTMLButtonElement;
  expect(memo.disabled).toBe(false);
  expect(wait.disabled).toBe(false);
  expect(memo.value).toBe("keep this");
  expect(screen.getByRole("radio", { name: /Ship/ }).getAttribute("aria-checked")).toBe("true");
  fireEvent.keyDown(window, { key: "1" });
  expect(wait.getAttribute("aria-checked")).toBe("true");
  fireEvent.change(memo, { target: { value: "corrected" } });
  expect(screen.getByRole("alert").textContent).toContain("invalid_request");
  view.unmount();
  render(<DecisionPage id="42" />);
  await screen.findByRole("heading", { name: "Ship it?" });
  expect(screen.queryByText("결과 미확인")).toBeNull();
  expect(
    screen.getByRole("radio", { name: /Wait/ }).getAttribute("aria-checked"),
  ).toBe("true");
  expect((screen.getByLabelText(/메모/) as HTMLTextAreaElement).value).toBe(
    "corrected",
  );
});

// ---- hk 3286 (D4): the redesigned detail page ------------------------------

it("D4 options are large radio choices; the recommended one wears a chip", async () => {
  await start();
  const options = screen.getAllByRole("radio");
  expect(options).toHaveLength(3);
  const ship = screen.getByRole("radio", { name: /Ship/ });
  const chip = within(ship).getByText("권장");
  // A chip with an icon and words, not a color: the label is printed and the
  // other options carry no such chip.
  expect(chip.className).toContain("hk-chip");
  expect(chip.querySelector("svg")).toBeTruthy();
  expect(within(screen.getByRole("radio", { name: /Wait/ })).queryByText("권장")).toBeNull();
  const css = readFileSync("src/decisions/decisions.css", "utf8");
  const at = css.indexOf(".decision-options button {");
  const block = css.slice(at, css.indexOf("}", at));
  expect(block).toContain("width: 100%");
  expect(block).toContain("min-height: var(--hk-touch-height)");
  // The option card owns the padding since hk 4788 (the media sits inside it),
  // so the radio control itself carries no padding of its own.
  const cardAt = css.indexOf(".decision-option-card {");
  const card = css.slice(cardAt, css.indexOf("}", cardAt));
  expect(card).toContain("padding: var(--hk-space-2) var(--hk-space-3)");
  expect(block).toContain("padding: 0");
});

it("D4 the picked option shows a check, not only a border color", async () => {
  await start();
  const wait = screen.getByRole("radio", { name: /Wait/ });
  expect(wait.querySelector("svg[data-icon='check']")).toBeNull();
  fireEvent.click(wait);
  expect(wait.getAttribute("aria-checked")).toBe("true");
  expect(wait.querySelector("svg[data-icon='check']")).toBeTruthy();
});

it("D4 answer and sheet buttons use the D1 button classes", async () => {
  await start();
  const answer = screen.getByRole("button", { name: "답변 확인" });
  expect(answer.className).toContain("hk-button--primary");
  fireEvent.click(screen.getByRole("radio", { name: /Ship/ }));
  fireEvent.click(answer);
  expect(screen.getByRole("button", { name: "답변 보내기" }).className).toContain("hk-button--primary");
  const edit = screen.getByRole("button", { name: "수정" });
  expect(edit.className).toContain("hk-button");
  expect(edit.className).not.toContain("hk-button--primary");
  expect(screen.queryByRole("button", { name: "취소" })).toBeNull();
});

it("D4 the state is a chip with words, not a bullet glyph", async () => {
  fetcher.mockResolvedValue(response({ ...detail, request: { ...request, state: "overdue" } }));
  await start();
  const chip = document.querySelector(".decision-state .hk-chip");
  expect(chip?.textContent).toBe("기한 경과 · 기본값 미적용");
  expect(chip?.getAttribute("data-group")).toBe("failed");
  expect(document.body.textContent).not.toContain("●");
  expect(document.body.textContent).not.toContain("←");
});

it("D4 the page deadline uses the list's relative time, and the policy is Korean", async () => {
  vi.setSystemTime(new Date("2026-11-06T04:00:00Z"));
  await start();
  // 09:00Z due, 04:00Z now: the list would say 5시간, not 300분.
  expect(screen.getByText(/2026-11-06 18:00 KST · 5시간 남음/)).toBeTruthy();
  expect(document.body.textContent).not.toContain("분 남음");
  expect(document.querySelector(".decision-ref")?.textContent).toBe("dr-7-2 · revision 2 · 직접 답만");
});

it("D4 a passed deadline reads as elapsed in the same units", async () => {
  vi.setSystemTime(new Date("2026-11-06T12:00:00Z"));
  await start();
  expect(screen.getByText(/2026-11-06 18:00 KST · 3시간 경과/)).toBeTruthy();
});
it("shows fresh Korean question and options and lets the operator reveal originals", async () => {
  fetcher.mockImplementation(async () => response({ ...detail, request: { ...request, default_action: "Wait", question_ko: "배포할까요?", options_ko: [{key:"A",label:"대기"},{key:"B",label:"배포",recommended:true},{key:"C",label:"검토"}] } }));
  render(<DecisionPage id="42" />);
  expect(await screen.findByText("배포할까요?")).toBeTruthy();
  expect(screen.getByText(/답이 없으면 대기/)).toBeTruthy();
  expect(screen.getByRole("radio", { name: /배포/ })).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: "원문 보기" }));
  expect(screen.getByText("Ship it?")).toBeTruthy();
  expect(screen.getByRole("radio", { name: /Ship/ })).toBeTruthy();
});


it("shows a recommendation and its reason, or explains its absence", async () => {
  fetcher.mockResolvedValue(response({ ...detail, request: { ...request, reason: "안전합니다" } }));
  const view = render(<DecisionPage id="42" />);
  expect(await screen.findByText("권고: Ship — 안전합니다")).toBeTruthy();
  view.unmount();
  fetcher.mockResolvedValue(response({ ...detail, request: { ...request, options: request.options.map(({ key, label }) => ({ key, label })) } }));
  render(<DecisionPage id="42" />);
  expect(await screen.findByText("권고 없음 — 요청자가 권고를 주지 않았습니다")).toBeTruthy();
});
it("renders structured questions and history headings, with malformed JSON falling back", async () => {
  const question = 'Approve deployment {"sha":"abcdef0123456789","nested":{"name":"prod"},"checks":["one","two"]}';
  fetcher.mockResolvedValue(response({ ...detail, request: { ...request, question }, history: [{ ...request, question }] }));
  const view = render(<DecisionPage id="42" />);
  expect(await screen.findByRole("heading", { name: "Approve deployment" })).toBeTruthy();
  expect(screen.getByText("nested.name")).toBeTruthy();
  expect(screen.getByText("prod")).toBeTruthy();
  expect(screen.getByText("one")).toBeTruthy();
  expect(screen.getByTitle("abcdef0123456789").textContent).toBe("abcdef012345…");
  expect(document.querySelector("#decision-history")?.textContent).not.toContain("abcdef");
  view.unmount();
  fetcher.mockResolvedValue(response({ ...detail, request: { ...request, question: "Broken {json" } }));
  render(<DecisionPage id="42" />);
  expect(await screen.findByRole("heading", { name: "Broken {json" })).toBeTruthy();
});
it("shows the recorded choice and answer provenance without controls", async () => {
  fetcher.mockResolvedValue(response({ ...detail, answerable: false, disabled_reason: "closed", request: { ...request, state: "answered", resolution: { kind: "answered", option: "B", text: "yes" } }, attempts: [{ id: 1, revision_request_id: request.id, question_revision: 2, result: "answered", actor: "Robin", channel: "console", provenance: "operator_direct", received_at: "2026-11-06T08:00:00Z" }] }));
  await start();
  const selected = screen.getByText(/선택됨/).closest("li");
  expect(selected?.getAttribute("aria-current")).toBe("true");
  expect(selected?.querySelector("svg[data-icon='check']")).toBeTruthy();
  expect(selected?.textContent).toContain("Robin · console · 2026-11-06 17:00 KST");
  expect(screen.getByText("메모: yes")).toBeTruthy();
  expect(screen.queryByRole("radio")).toBeNull();
  expect(screen.queryByRole("button", { name: "답변 확인" })).toBeNull();
  expect(screen.queryByRole("textbox")).toBeNull();
});

it("structures Korean questions and preserves the original toggle", async () => {
  fetcher.mockResolvedValue(response({ ...detail, request: { ...request, question_ko: '배포 승인 {"환경":"운영"}' } }));
  render(<DecisionPage id="42" />);
  expect(await screen.findByRole("heading", { name: "배포 승인" })).toBeTruthy();
  expect(screen.getByText("운영")).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: "원문 보기" }));
  expect(screen.getByRole("heading", { name: "Ship it?" })).toBeTruthy();
});

// ---- hk 10404: the decision detail and confirm sheet follow draft 2 -------

it("hk10404 the question is the only h1 and due box precedes options while task info follows", async () => {
  await start();
  const h1s = document.querySelectorAll("h1");
  expect(h1s).toHaveLength(1);
  expect(h1s[0].textContent).toBe("Ship it?");
  const meta = document.querySelector(".decision-meta")!;
  const options = document.querySelector(".decision-options")!;
  const taskLink = document.querySelector(".decision-task-link")!;
  const taskState = document.querySelector(".decision-task-state")!;
  expect(
    meta.compareDocumentPosition(options) & Node.DOCUMENT_POSITION_FOLLOWING,
  ).toBeTruthy();
  expect(meta.textContent).toContain("답이 없으면 Review (deadline)");
  expect(
    options.compareDocumentPosition(taskLink) & Node.DOCUMENT_POSITION_FOLLOWING,
  ).toBeTruthy();
  expect(
    taskLink.compareDocumentPosition(taskState) & Node.DOCUMENT_POSITION_FOLLOWING,
  ).toBeTruthy();
  expect(taskLink.textContent).toContain("example");
  expect(
    screen.getByRole("link", { name: "Ship console" }).getAttribute("href"),
  ).toBe("/ui/tasks/7");
});

it("hk10404 an overdue due box reads elapsed time with default not applied", async () => {
  vi.setSystemTime(new Date("2026-11-06T12:00:00Z"));
  fetcher.mockResolvedValue(
    response({ ...detail, request: { ...request, state: "overdue" } }),
  );
  await start();
  expect(document.querySelector(".decision-meta")?.textContent).toMatch(
    /3시간 경과 · 기본값 미적용/,
  );
});

it("hk10404 원문 보기 is absent without a translation", async () => {
  await start();
  expect(screen.queryByRole("button", { name: "원문 보기" })).toBeNull();
});

it("hk10404 원문 보기 shows with a translation", async () => {
  fetcher.mockResolvedValue(
    response({ ...detail, request: { ...request, question_ko: "배포할까요?" } }),
  );
  render(<DecisionPage id="42" />);
  expect(await screen.findByRole("button", { name: "원문 보기" })).toBeTruthy();
  expect(screen.getByRole("heading", { name: "배포할까요?" })).toBeTruthy();
});

it("hk10404 the answer bar shows the choice, its first line and memo state", async () => {
  await start();
  const bar = () => document.querySelector(".decision-cta")!;
  const answer = () =>
    screen.getByRole("button", { name: "답변 확인" }) as HTMLButtonElement;
  expect(bar().textContent).toContain("선택지 3개 중 아직 고르지 않음");
  expect(answer().disabled).toBe(true);
  fireEvent.click(screen.getByRole("radio", { name: /Ship/ }));
  expect(bar().textContent).toContain("B 선택됨");
  expect(bar().textContent).toContain("2. Ship");
  expect(answer().disabled).toBe(false);
  fireEvent.change(screen.getByLabelText(/메모/), {
    target: { value: "첫 줄\n둘째 줄" },
  });
  expect(bar().textContent).toContain("메모 있음");
});

it("hk10404 a memo alone enables the answer when free answers are allowed", async () => {
  await start();
  expect(
    (screen.getByRole("button", { name: "답변 확인" }) as HTMLButtonElement)
      .disabled,
  ).toBe(true);
  fireEvent.change(screen.getByLabelText(/메모/), {
    target: { value: "메모만" },
  });
  expect(
    (screen.getByRole("button", { name: "답변 확인" }) as HTMLButtonElement)
      .disabled,
  ).toBe(false);
  expect(document.querySelector(".decision-cta")?.textContent).toContain(
    "메모 있음",
  );
});

it("hk10404 a memo alone does not enable the answer without free answers", async () => {
  fetcher.mockResolvedValue(
    response({ ...detail, request: { ...request, allow_free: false } }),
  );
  await start();
  expect(screen.queryByLabelText(/메모/)).toBeNull();
  expect(
    (screen.getByRole("button", { name: "답변 확인" }) as HTMLButtonElement)
      .disabled,
  ).toBe(true);
});

it("hk10404 memo focus hides the answer bar and bottom menu on a narrow screen and blur restores them", async () => {
  vi.stubGlobal("matchMedia", (query: string) => ({
    matches: query === "(max-width: 767.98px)",
    addEventListener() {},
    removeEventListener() {},
  }));
  await start();
  const memo = screen.getByLabelText(/메모/);
  const bar = document.querySelector(".decision-cta")!;
  expect(bar.hasAttribute("hidden")).toBe(false);
  expect(document.documentElement.classList.contains("decision-memo-focus")).toBe(false);
  fireEvent.focus(memo);
  expect(document.documentElement.classList.contains("decision-memo-focus")).toBe(true);
  expect(bar.hasAttribute("hidden")).toBe(true);
  const css = readFileSync("src/decisions/decisions.css", "utf8");
  expect(css).toContain("html.decision-memo-focus .hk-shell-nav");
  expect(css).toContain("html.decision-memo-focus .decision-cta");
  fireEvent.blur(memo);
  expect(document.documentElement.classList.contains("decision-memo-focus")).toBe(false);
  expect(bar.hasAttribute("hidden")).toBe(false);
});

it("hk10404 the confirm sheet shows each option's label and chips, the full question and memo, and sends the same values", async () => {
  const question = "Ship it? This is the full question that must not be shortened.";
  const memo = "first line\nsecond line";
  const cases: [string, string, string[]][] = [
    ["A", "Wait", []],
    ["B", "Ship", ["권장"]],
    ["C", "Review", ["미응답 시 기본값"]],
  ];
  for (const [key, label, chips] of cases) {
    fetcher.mockClear();
    fetcher.mockImplementation((_path, init) =>
      Promise.resolve(
        init?.method === "POST"
          ? response({ result: "answered" })
          : response({ ...detail, request: { ...request, question } }),
      ),
    );
    const view = render(<DecisionPage id="42" />);
    await screen.findByRole("heading", { name: question });
    fireEvent.click(screen.getByRole("radio", { name: new RegExp(label) }));
    fireEvent.change(screen.getByLabelText(/메모/), {
      target: { value: memo },
    });
    fireEvent.click(screen.getByRole("button", { name: "답변 확인" }));
    const dialog = screen.getByRole("dialog");
    const index = { A: 1, B: 2, C: 3 }[key as "A" | "B" | "C"];
    expect(within(dialog).getByText(`${index}. ${label}`)).toBeTruthy();
    expect(dialog.querySelector(".decision-sheet-question")?.textContent).toBe(
      question,
    );
    expect(dialog.querySelector(".decision-sheet-memo")?.textContent).toBe(memo);
    const chipNodes = dialog.querySelectorAll(".decision-sheet-pick .hk-chip");
    expect(chipNodes).toHaveLength(chips.length);
    for (const chip of chips)
      expect(within(dialog).getByText(chip)).toBeTruthy();
    fireEvent.click(within(dialog).getByRole("button", { name: "답변 보내기" }));
    await waitFor(() =>
      expect(
        fetcher.mock.calls.filter((call) => call[1]?.method === "POST"),
      ).toHaveLength(1),
    );
    const post = fetcher.mock.calls.find((call) => call[1]?.method === "POST")!;
    expect(JSON.parse(String(post[1].body))).toMatchObject({
      request_id: "dr-7-2",
      option: key,
      text: memo,
    });
    view.unmount();
  }
});

it("hk10404 the sheet shows the translated question and label the page shows", async () => {
  fetcher.mockResolvedValue(
    response({
      ...detail,
      request: {
        ...request,
        question_ko: "배포할까요?",
        options_ko: [
          { key: "A", label: "대기" },
          { key: "B", label: "배포", recommended: true },
          { key: "C", label: "검토" },
        ],
      },
    }),
  );
  render(<DecisionPage id="42" />);
  await screen.findByRole("heading", { name: "배포할까요?" });
  fireEvent.click(screen.getByRole("radio", { name: /배포/ }));
  fireEvent.click(screen.getByRole("button", { name: "답변 확인" }));
  const dialog = screen.getByRole("dialog");
  expect(within(dialog).getByText("2. 배포")).toBeTruthy();
  expect(dialog.querySelector(".decision-sheet-question")?.textContent).toBe(
    "배포할까요?",
  );
});

it("hk10404 the sheet has exactly two buttons, traps focus and returns it to the answer button", async () => {
  const confirm = vi.spyOn(window, "confirm");
  await start();
  fireEvent.click(screen.getByRole("radio", { name: /Ship/ }));
  fireEvent.change(screen.getByLabelText(/메모/), {
    target: { value: "memo" },
  });
  const opener = screen.getByRole("button", { name: "답변 확인" });
  fireEvent.click(opener);
  const dialog = screen.getByRole("dialog");
  const buttons = within(dialog).getAllByRole("button");
  expect(buttons.map((button) => button.textContent)).toEqual([
    "수정",
    "답변 보내기",
  ]);
  const edit = within(dialog).getByRole("button", { name: "수정" });
  const send = within(dialog).getByRole("button", { name: "답변 보내기" });
  expect(document.activeElement).toBe(edit);
  edit.focus();
  fireEvent.keyDown(edit, { key: "Tab", shiftKey: true });
  expect(document.activeElement).toBe(send);
  send.focus();
  fireEvent.keyDown(send, { key: "Tab" });
  expect(document.activeElement).toBe(edit);
  fireEvent.click(edit);
  expect(confirm).not.toHaveBeenCalled();
  expect(screen.queryByRole("dialog")).toBeNull();
  expect(screen.getByRole("radio", { name: /Ship/ }).getAttribute("aria-checked")).toBe("true");
  expect((screen.getByLabelText(/메모/) as HTMLTextAreaElement).value).toBe("memo");
  expect(document.activeElement).toBe(opener);
  fireEvent.click(opener);
  expect(document.activeElement).toBe(
    within(screen.getByRole("dialog")).getByRole("button", { name: "수정" }),
  );
  fireEvent.keyDown(window, { key: "Escape" });
  expect(confirm).not.toHaveBeenCalled();
  expect(screen.queryByRole("dialog")).toBeNull();
  expect(screen.getByRole("radio", { name: /Ship/ }).getAttribute("aria-checked")).toBe("true");
  expect((screen.getByLabelText(/메모/) as HTMLTextAreaElement).value).toBe("memo");
  expect(document.activeElement).toBe(opener);
});

it("hk10404 closed states each explain why they cannot be answered", async () => {
  const cases: [Record<string, unknown>, RegExp, { href: string; name: RegExp } | null][] = [
    [
      {
        answerable: false,
        disabled_reason: "closed",
        request: { ...request, state: "answered" },
      },
      /이미 답변을 마친 결정입니다/,
      { href: "#decision-history", name: /이력 보기/ },
    ],
    [
      {
        answerable: false,
        disabled_reason: "superseded",
        record: { ...record, superseded_record_id: 77 },
        request: { ...request, state: "superseded" },
      },
      /새 결정 #77로 대체되었습니다/,
      { href: "/ui/decisions/77", name: /새 결정 #77 보기/ },
    ],
    [
      { answerable: false, disabled_reason: "source_elsewhere", request: null },
      /이 페이지에서는 답할 수 없습니다/,
      null,
    ],
    [
      {
        answerable: false,
        disabled_reason: "closed",
        request: { ...request, state: "withdrawn" },
      },
      /닫힌 요청입니다/,
      { href: "#decision-history", name: /이력 보기/ },
    ],
    [
      {
        answerable: false,
        disabled_reason: "weird_reason",
        request: { ...request, state: "open" },
      },
      /지원되지 않는 사유 weird_reason/,
      null,
    ],
  ];
  for (const [patch, text, link] of cases) {
    fetcher.mockResolvedValue(response({ ...detail, ...patch }));
    const view = render(<DecisionPage id="42" />);
    expect(await screen.findByText(text)).toBeTruthy();
    if (link) {
      const anchor = screen.getByRole("link", { name: link.name });
      expect(anchor.getAttribute("href")).toBe(link.href);
    }
    expect(screen.queryByRole("button", { name: "답변 확인" })).toBeNull();
    view.unmount();
  }
});

it("hk10404 source_elsewhere says answered elsewhere only when the record state is answered", async () => {
  fetcher.mockResolvedValue(
    response({
      ...detail,
      answerable: false,
      disabled_reason: "source_elsewhere",
      request: null,
    }),
  );
  const view = render(<DecisionPage id="42" />);
  expect(await screen.findByText("이 페이지에서 답할 수 없음")).toBeTruthy();
  expect(
    screen.getByText("이 결정은 다른 경로에서 다룹니다. 이 페이지에서는 답할 수 없습니다."),
  ).toBeTruthy();
  expect(screen.queryByText("다른 곳에서 답함")).toBeNull();
  view.unmount();
  fetcher.mockResolvedValue(
    response({
      ...detail,
      answerable: false,
      disabled_reason: "source_elsewhere",
      request: null,
      record: { ...record, status: "answered" },
    }),
  );
  render(<DecisionPage id="42" />);
  expect(await screen.findByText("다른 곳에서 답함")).toBeTruthy();
  expect(
    screen.getByText("다른 경로에서 이미 답한 결정입니다. 이 페이지에서 답할 수 없습니다."),
  ).toBeTruthy();
});

it("hk10404 the confirm sheet shows the fields of a JSON question", async () => {
  const question =
    'Approve deployment {"sha":"abcdef0123456789","nested":{"name":"prod"},"checks":["one","two"]}';
  fetcher.mockResolvedValue(
    response({ ...detail, request: { ...request, question } }),
  );
  render(<DecisionPage id="42" />);
  await screen.findByRole("heading", { name: "Approve deployment" });
  fireEvent.click(screen.getByRole("radio", { name: /Ship/ }));
  fireEvent.click(screen.getByRole("button", { name: "답변 확인" }));
  const dialog = screen.getByRole("dialog");
  expect(within(dialog).getByText("Approve deployment")).toBeTruthy();
  expect(within(dialog).getByText("nested.name")).toBeTruthy();
  expect(within(dialog).getByText("prod")).toBeTruthy();
  expect(within(dialog).getByText("one")).toBeTruthy();
  expect(within(dialog).getByText("two")).toBeTruthy();
  expect(within(dialog).getByTitle("abcdef0123456789")).toBeTruthy();
});

it("hk10404 the answer bar state has a zero-based flex basis so the button stays on one line", () => {
  const css = readFileSync("src/decisions/decisions.css", "utf8");
  const at = css.indexOf(".decision-cta-state {");
  expect(at).toBeGreaterThanOrEqual(0);
  const block = css.slice(at, css.indexOf("}", at));
  expect(block).toContain("flex: 1 1 0");
  expect(block).toContain("min-width: 0");
});

it("hk10404 the sheet focus trap includes a JSON question's summary", async () => {
  const question =
    'Approve deployment {"sha":"abcdef0123456789","nested":{"name":"prod"}}';
  fetcher.mockResolvedValue(
    response({ ...detail, request: { ...request, question } }),
  );
  render(<DecisionPage id="42" />);
  await screen.findByRole("heading", { name: "Approve deployment" });
  fireEvent.click(screen.getByRole("radio", { name: /Ship/ }));
  fireEvent.click(screen.getByRole("button", { name: "답변 확인" }));
  const dialog = screen.getByRole("dialog");
  const summary = within(dialog).getByTitle("abcdef0123456789");
  const send = within(dialog).getByRole("button", { name: "답변 보내기" });
  summary.focus();
  fireEvent.keyDown(summary, { key: "Tab", shiftKey: true });
  expect(document.activeElement).toBe(send);
  send.focus();
  fireEvent.keyDown(send, { key: "Tab" });
  expect(document.activeElement).toBe(summary);
});
