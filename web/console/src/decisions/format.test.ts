import { describe, expect, it } from "vitest";
import { formatAgeShort } from "../shared/time";
import { formatRemaining, groupDecisions, parseQuestion, summarizeQuestion, urgency } from "./format";
import type { DecisionRecord } from "./types";

describe("summarizeQuestion", () => {
  it.each([
    ["Ship it? Yes or no.", "Ship it?"],
    ["배포를 진행할까요? 롤백 계획은 아래에.", "배포를 진행할까요?"],
    ["이번 릴리스는 v1.2 입니다. 다음 줄", "이번 릴리스는 v1.2 입니다."],
    ["Deploy now: the plan follows", "Deploy now"],
    ["첫 줄\n둘째 줄", "첫 줄"],
    ["\n\n  ## 제목 **굵게** `코드`\n본문", "제목 굵게 코드"],
    ["- [링크](https://example.test/x) 확인", "링크 확인"],
    [": 콜론으로 시작", ": 콜론으로 시작"],
    ["", ""],
    ["[decision-needed] 결제 재시도 간격을 늘려도 될까요?", "결제 재시도 간격을 늘려도 될까요?"],
    ["[a][b] 두 표식 뒤의 질문입니다.", "두 표식 뒤의 질문입니다."],
    ["[decision-needed]", "[decision-needed]"],
  ])("%j -> %j", (text, want) => {
    expect(summarizeQuestion(text)).toBe(want);
  });

  it("cuts at 90 characters with an ellipsis, counting Hangul as one each", () => {
    const text = "가".repeat(95);
    expect(summarizeQuestion(text)).toBe(`${"가".repeat(90)}…`);
    expect(summarizeQuestion("가".repeat(90))).toBe("가".repeat(90));
  });
});

describe("formatAgeShort and formatRemaining", () => {
  const now = "2026-11-06T12:00:00Z";
  it.each([
    ["2026-11-06T11:59:40Z", "방금"],
    ["2026-11-06T11:48:00Z", "12분"],
    ["2026-11-06T09:00:00Z", "3시간"],
    ["2026-11-04T12:00:00Z", "2일"],
  ])("age of %s is %s", (iso, want) => {
    expect(formatAgeShort(now, iso)).toBe(want);
  });
  it("is null when a time cannot be read", () => {
    expect(formatAgeShort("now", "2026-11-06T09:00:00Z")).toBeNull();
    expect(formatAgeShort(now, "later")).toBeNull();
  });
  it.each([
    ["2026-11-06T12:30:00Z", "30분"],
    ["2026-11-06T17:00:00Z", "5시간"],
    ["2026-11-08T12:00:00Z", "2일"],
    ["2026-11-06T11:00:00Z", null],
  ])("remaining until %s is %s", (iso, want) => {
    expect(formatRemaining(now, iso)).toBe(want);
  });
});

describe("parseQuestion", () => {
  it("splits a question with a JSON object into its heading and fields", () => {
    expect(parseQuestion('배치 기준을 정합니다 {"범위":{"대상":"전체"},"수":3}')).toEqual({
      heading: "배치 기준을 정합니다",
      fields: [["범위.대상", "전체"], ["수", 3]],
    });
    expect(parseQuestion('{"수":3}').heading).toBe("질문");
  });
  it.each(["배포할까요?", "중괄호 { 하나", "틀린 {json}"])("keeps %j whole", (text) => {
    expect(parseQuestion(text)).toEqual({ heading: text, fields: [] });
  });
});

const NOW = "2026-11-06T12:00:00Z";
const row = (id: number, over: Partial<DecisionRecord> = {}): DecisionRecord => ({
  id,
  source: "task_request",
  source_ref: `dr-${id}`,
  task_id: 7,
  lane: "example",
  question: "Ship?",
  due_at: null,
  overdue: false,
  status: "open",
  request_state: "open",
  request_id: `dr-${id}`,
  revision: 1,
  created_at: "2026-11-01T00:00:00Z",
  answered_at: null,
  superseded_by: "",
  answer: "",
  ...over,
});
const shape = (items: DecisionRecord[], seen: Record<string, number> = {}, now = NOW) =>
  groupDecisions(items, now, seen).map((g) => [g.key, g.items.map((x) => x.id)]);

describe("groupDecisions", () => {
  it.each([
    ["overdue by the server's flag", { overdue: true }, "urgent"],
    ["overdue by the request state", { request_state: "overdue" }, "urgent"],
    ["a due time already past", { due_at: "2026-11-01T00:00:00Z" }, "urgent"],
    ["exactly 24h left", { due_at: "2026-11-07T12:00:00Z" }, "urgent"],
    ["24h and one minute left", { due_at: "2026-11-07T12:01:00Z" }, "rest"],
    ["no due time", { due_at: null }, "rest"],
    ["an unreadable due time", { due_at: "soon" }, "rest"],
    ["a closed record with a past due time", { status: "answered", due_at: "2026-11-01T00:00:00Z" }, "rest"],
  ])("puts a seen row with %s in %s", (_name, over, group) => {
    expect(shape([row(1, over)], { "1": 1 })).toEqual([[group, [1]]]);
  });

  it("puts an unseen row in unseen and a seen one in rest, whatever its revision", () => {
    expect(shape([row(1), row(2), row(3)], { "2": 1, "3": 9 })).toEqual([
      ["unseen", [1]],
      ["rest", [3, 2]],
    ]);
  });

  it("lets urgent win over unseen, and keeps the group order", () => {
    const items = [row(1), row(2), row(3, { overdue: true })];
    expect(shape(items, { "1": 1 })).toEqual([
      ["urgent", [3]],
      ["unseen", [2]],
      ["rest", [1]],
    ]);
  });

  it("orders by due time, then undated rows newest first, then id descending", () => {
    const items = [
      row(1, { due_at: "2026-11-20T00:00:00Z" }),
      row(2, { due_at: "2026-11-10T00:00:00Z" }),
      row(3, { due_at: null, created_at: "2026-11-02T00:00:00Z" }),
      row(4, { due_at: "not a time", created_at: "2026-11-03T00:00:00Z" }),
      row(5, { due_at: null, created_at: "2026-11-02T00:00:00Z" }),
      // Same due time as 2: the id decides, not the creation time.
      row(6, { due_at: "2026-11-10T00:00:00Z", created_at: "2026-10-01T00:00:00Z" }),
      row(7, { due_at: null, created_at: "never" }),
      row(8, { due_at: null, created_at: "never" }),
    ];
    const want = [["unseen", [6, 2, 1, 4, 5, 3, 8, 7]]];
    expect(shape(items)).toEqual(want);
    expect(shape([...items].reverse())).toEqual(want);
    expect(shape([items[4], items[0], items[6], items[2], items[7], items[5], items[1], items[3]])).toEqual(want);
    expect(items.map((x) => x.id)).toEqual([1, 2, 3, 4, 5, 6, 7, 8]);
  });

  it("puts the longest overdue on top", () => {
    const items = [
      row(1, { overdue: true, due_at: "2026-11-05T00:00:00Z" }),
      row(2, { due_at: "2026-11-06T13:00:00Z" }),
      row(3, { overdue: true, due_at: "2026-11-01T00:00:00Z" }),
    ];
    expect(shape(items)).toEqual([["urgent", [3, 1, 2]]]);
  });

  it("falls back to the overdue flag when generated_at cannot be read", () => {
    const items = [row(1, { due_at: "2026-11-06T13:00:00Z" }), row(2, { overdue: true })];
    expect(shape(items, {}, "now")).toEqual([
      ["urgent", [2]],
      ["unseen", [1]],
    ]);
  });

  it("gives no group for no rows", () => {
    expect(shape([])).toEqual([]);
  });
});

describe("urgency", () => {
  it("tells overdue from due soon", () => {
    expect(urgency(row(1, { due_at: "2026-11-06T12:00:00Z" }), NOW)).toBe("overdue");
    expect(urgency(row(1, { due_at: "2026-11-06T12:00:01Z" }), NOW)).toBe("soon");
    expect(urgency(row(1, { due_at: "2026-11-09T12:00:00Z" }), NOW)).toBeNull();
  });
});
