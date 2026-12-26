import { expect, it } from "vitest";
import * as p from "./payload";

type Reader = (o: p.Fields, key: string, path: string) => unknown;
const THROWS = Symbol("throws");

// The table in payload.ts: what each reader does with an absent key, a null
// and a value of the wrong type.
it.each<[string, Reader, unknown, unknown, unknown]>([
  ["text", p.text, THROWS, THROWS, THROWS],
  ["num", p.num, THROWS, THROWS, THROWS],
  ["bool", p.bool, THROWS, THROWS, THROWS],
  ["optionalText", p.optionalText, undefined, undefined, THROWS],
  ["definedText", p.definedText, undefined, THROWS, THROWS],
  ["optionalBool", p.optionalBool, undefined, THROWS, THROWS],
  ["nullableText", p.nullableText, THROWS, null, THROWS],
  ["nullableNum", p.nullableNum, null, null, THROWS],
  ["looseText", p.looseText, undefined, undefined, undefined],
  ["looseNullableText", p.looseNullableText, null, null, null],
])("%s", (_name, read, absent, nil, wrong) => {
  const cases: [p.Fields, unknown][] = [[{}, absent], [{ k: null }, nil], [{ k: ["wrong"] }, wrong]];
  for (const [fields, want] of cases) {
    if (want === THROWS) expect(() => read(fields, "k", "root")).toThrow("root.k");
    else expect(read(fields, "k", "root")).toBe(want);
  }
});

it("parsePayload names the payload, and only for a malformed one", () => {
  expect(() => p.parsePayload("waits", () => p.text({}, "as_of", "root"))).toThrow("malformed waits payload: root.as_of is not a string");
  expect(() => p.parsePayload("waits", () => { throw new RangeError("bug"); })).toThrow(RangeError);
});
