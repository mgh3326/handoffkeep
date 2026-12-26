import { expect, it } from "vitest";
import { formatClockKST, formatStampKST } from "./time";

it("shows a stamp and a clock in KST whatever the browser's timezone", () => {
  expect(formatStampKST("2026-09-22T16:40:05Z")).toBe("09-23 01:40");
  expect(formatStampKST("junk")).toBeNull();
  expect(formatClockKST(Date.parse("2026-09-22T16:40:05Z"))).toBe("01:40:05");
});
