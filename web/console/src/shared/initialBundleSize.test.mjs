import { readdirSync, readFileSync, statSync } from "node:fs";
import { resolve } from "node:path";
import { describe, expect, it } from "vitest";

const bundleDir = process.env.HK_CONSOLE_BUNDLE_DIR
  ? resolve(process.env.HK_CONSOLE_BUNDLE_DIR)
  : resolve(process.cwd(), "../../internal/ui/static/console");
const maxInitialChunkBytes = 500 * 1024;
const staticImportRE = /(?:from|import)\s*["']\.\/([^"']+\.js)["']/g;

function initialLoadFiles() {
  const files = new Set();
  const pending = ["shell.js"];

  while (pending.length > 0) {
    const file = pending.pop();
    if (files.has(file)) continue;

    const path = resolve(bundleDir, file);
    if (!path.startsWith(`${bundleDir}/`)) {
      throw new Error(`static import escapes bundle directory: ${file}`);
    }
    const source = readFileSync(path, "utf8");
    files.add(file);
    for (const match of source.matchAll(staticImportRE)) {
      pending.push(match[1]);
    }
  }

  return [...files].sort();
}

describe("shell initial bundle size", () => {
  it("checks no single file in the initial static-import set exceeds 500 KiB", () => {
    expect(readdirSync(bundleDir)).toContain("shell.js");

    const files = initialLoadFiles();
    const oversized = files
      .map((file) => ({ file, bytes: statSync(resolve(bundleDir, file)).size }))
      .filter(({ bytes }) => bytes > maxInitialChunkBytes);

    expect(
      oversized,
      `initial shell load files over 500 kB: ${oversized.map(({ file, bytes }) => `${file} (${bytes} bytes)`).join(", ") || "none"}`,
    ).toEqual([]);
  });
});
