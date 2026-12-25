// Draws one Mermaid block of a document as sanitized SVG. Mermaid and
// DOMPurify are loaded with dynamic import() here, and only MermaidBlock
// reaches this module, so a document without a `mermaid` block never loads
// either library.
//
// Trust boundary — the block's text is data, never markup:
//  - Mermaid runs with securityLevel "strict" and htmlLabels false: no click
//    handlers, links or callbacks, and no HTML labels;
//  - the SVG Mermaid returns is passed through DOMPurify's SVG profile again,
//    with <a>, <foreignObject> and <script> forbidden, before it is inserted.

import { currentTheme, type Theme } from "../theme";

/** Mermaid's default maxTextSize. A larger block is refused with its reason,
 * never drawn by raising this limit. */
export const MERMAID_MAX_TEXT = 50_000;

export class DiagramTooLarge extends Error {
  constructor(readonly length: number) {
    super(`diagram source is ${length} characters; the limit is ${MERMAID_MAX_TEXT}`);
    this.name = "DiagramTooLarge";
  }
}

/** The block left the draw range (or was superseded) while it waited in the
 * queue. It is not a failure: the caller keeps showing the placeholder. */
export class DiagramSkipped extends Error {
  constructor() {
    super("diagram draw skipped");
    this.name = "DiagramSkipped";
  }
}

/** Sanitized SVG by theme and source, for the life of the page that owns it. */
export type MermaidCache = Map<Theme, Map<string, string>>;

type Loaded = {
  mermaid: typeof import("mermaid").default;
  purify: typeof import("dompurify").default;
};

let loaded: Promise<Loaded> | null = null;

function load(): Promise<Loaded> {
  if (loaded === null) {
    loaded = Promise.all([import("mermaid"), import("dompurify")]).then(([m, d]) => ({
      mermaid: m.default,
      purify: d.default,
    }));
  }
  return loaded;
}

function config(theme: Theme) {
  return {
    startOnLoad: false,
    securityLevel: "strict" as const,
    htmlLabels: false,
    maxTextSize: MERMAID_MAX_TEXT,
    // Dark page: Mermaid's built-in dark theme. Light page: no theme key, so
    // each diagram keeps Mermaid's own default appearance.
    ...(theme === "dark" ? { theme: "dark" as const } : {}),
  };
}

function cached(cache: MermaidCache | undefined, theme: Theme, source: string): string | undefined {
  return cache?.get(theme)?.get(source);
}

function store(cache: MermaidCache | undefined, theme: Theme, source: string, svg: string): void {
  if (cache === undefined) {
    return;
  }
  let bySource = cache.get(theme);
  if (bySource === undefined) {
    bySource = new Map();
    cache.set(theme, bySource);
  }
  bySource.set(source, svg);
}

// Mermaid keeps global render state, so blocks are drawn one at a time. A
// queued block whose shouldDraw turns false before its turn is skipped, so a
// block that moved out of range does not hold up the ones still in it.
let queue: Promise<unknown> = Promise.resolve();
let sequence = 0;

/** Resolves to sanitized SVG markup, or rejects with the reason. */
export function renderMermaid(
  source: string,
  theme: Theme = currentTheme(),
  shouldDraw: () => boolean = () => true,
  cache?: MermaidCache,
): Promise<string> {
  const hit = cached(cache, theme, source);
  if (hit !== undefined) {
    return Promise.resolve(hit);
  }
  const run = queue.then(() => draw(source, theme, shouldDraw, cache));
  queue = run.catch(() => undefined);
  return run;
}

async function draw(source: string, theme: Theme, shouldDraw: () => boolean, cache: MermaidCache | undefined): Promise<string> {
  const hit = cached(cache, theme, source);
  if (hit !== undefined) {
    return hit;
  }
  if (!shouldDraw()) {
    throw new DiagramSkipped();
  }
  if (source.length > MERMAID_MAX_TEXT) {
    throw new DiagramTooLarge(source.length);
  }
  const { mermaid, purify } = await load();
  mermaid.initialize(config(theme));
  await mermaid.parse(source);
  sequence += 1;
  const { svg } = await mermaid.render(`hk-mermaid-${sequence}`, source);
  const clean = purify.sanitize(svg, {
    USE_PROFILES: { svg: true, svgFilters: true },
    FORBID_TAGS: ["a", "foreignObject", "script"],
  });
  if (clean === "") {
    throw new Error("the diagram produced no SVG");
  }
  store(cache, theme, source, clean);
  return clean;
}
