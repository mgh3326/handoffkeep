import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import DocMarkdown from "./DocMarkdown";

const mermaid = vi.hoisted(() => ({ initialize: vi.fn(), parse: vi.fn(), render: vi.fn() }));
vi.mock("mermaid", () => ({ default: mermaid }));

const erd = "erDiagram\n  A ||--o{ B : has";
const mermaidBlock = (source = erd) => "```mermaid\n" + source + "\n```";
const drawn = '<svg viewBox="0 0 100 50"><text>A</text></svg>';

class MockIntersectionObserver {
  static instances: MockIntersectionObserver[] = [];
  readonly targets: Element[] = [];
  constructor(
    private readonly callback: IntersectionObserverCallback,
    readonly options?: IntersectionObserverInit,
  ) {
    MockIntersectionObserver.instances.push(this);
  }
  observe(target: Element) {
    this.targets.push(target);
  }
  unobserve() {}
  disconnect() {}
  trigger(isIntersecting: boolean) {
    const entries = this.targets.map((target) => ({ target, isIntersecting }) as IntersectionObserverEntry);
    this.callback(entries, this as unknown as IntersectionObserver);
  }
}

function deferred<T>() {
  let resolve!: (value: T) => void;
  let reject!: (reason?: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function setNear(index: number, isIntersecting: boolean) {
  act(() => {
    MockIntersectionObserver.instances[index].trigger(isIntersecting);
  });
}

function setAllNear(isIntersecting: boolean) {
  act(() => {
    for (const observer of MockIntersectionObserver.instances) {
      observer.trigger(isIntersecting);
    }
  });
}

async function waitForObservers(count: number) {
  await waitFor(() => expect(MockIntersectionObserver.instances).toHaveLength(count));
}

beforeEach(() => {
  mermaid.initialize.mockReset();
  mermaid.parse.mockReset().mockResolvedValue(true);
  mermaid.render.mockReset().mockResolvedValue({ svg: drawn });
  MockIntersectionObserver.instances = [];
  vi.stubGlobal("IntersectionObserver", MockIntersectionObserver);
});

afterEach(() => {
  vi.unstubAllGlobals();
  delete document.documentElement.dataset.theme;
});

describe("MermaidBlock drawing on demand", () => {
  it("does not draw a far block and shows the placeholder, not the source, until it comes near", async () => {
    const { container } = render(<DocMarkdown body={mermaidBlock()} section={null} />);
    await waitForObservers(1);
    expect(container.querySelector('[data-doc-diagram="pending"]')?.textContent).toContain("다이어그램을 준비하는 중");
    expect(container.querySelector("pre[data-doc-diagram]")).toBeNull();
    expect(container.textContent).not.toContain("A ||--o{ B");
    expect(mermaid.parse).not.toHaveBeenCalled();
    expect(mermaid.render).not.toHaveBeenCalled();

    setNear(0, true);
    await waitFor(() => expect(container.querySelector('img[data-doc-diagram="svg"]')).not.toBeNull());
    expect(mermaid.render).toHaveBeenCalledTimes(1);
  });

  it("reserves the drawn size on the img, so the layout is right before the image decodes", async () => {
    const { container } = render(<DocMarkdown body={mermaidBlock()} section={null} />);
    await waitForObservers(1);
    setNear(0, true);
    await waitFor(() => expect(container.querySelector('img[data-doc-diagram="svg"]')).not.toBeNull());
    const img = container.querySelector<HTMLImageElement>('img[data-doc-diagram="svg"]');
    expect(img?.getAttribute("width")).toBe("100");
    expect(img?.getAttribute("height")).toBe("50");
  });

  it("skips a queued block that left the range before its turn, and draws it when near again", async () => {
    const first = "erDiagram\n  A ||--o{ B : has";
    const second = "erDiagram\n  C ||--o{ D : has";
    const renders: Array<ReturnType<typeof deferred<{ svg: string }>>> = [];
    mermaid.render.mockImplementation(() => {
      const next = deferred<{ svg: string }>();
      renders.push(next);
      return next.promise;
    });
    const { container } = render(<DocMarkdown body={mermaidBlock(first) + "\n\n" + mermaidBlock(second)} section={null} />);
    await waitForObservers(2);
    setAllNear(true);
    await waitFor(() => expect(mermaid.render).toHaveBeenCalledTimes(1));

    // The second block is still queued; move it out of range before its turn.
    setNear(1, false);
    await act(async () => {
      renders[0].resolve({ svg: drawn });
    });
    await waitFor(() => expect(container.querySelectorAll('img[data-doc-diagram="svg"]')).toHaveLength(1));
    expect(mermaid.render).toHaveBeenCalledTimes(1);
    expect(container.querySelectorAll('[data-doc-diagram="pending"]')).toHaveLength(1);
    expect(container.textContent).not.toContain("C ||--o{ D");

    setNear(1, true);
    await waitFor(() => expect(mermaid.render).toHaveBeenCalledTimes(2));
    await act(async () => {
      renders[1].resolve({ svg: drawn });
    });
    await waitFor(() => expect(container.querySelectorAll('img[data-doc-diagram="svg"]')).toHaveLength(2));
  });

  it("draws every block when IntersectionObserver is missing", async () => {
    vi.unstubAllGlobals();
    const body = mermaidBlock("erDiagram\n  A ||--o{ B : has") + "\n\n" + mermaidBlock("erDiagram\n  C ||--o{ D : has");
    const { container } = render(<DocMarkdown body={body} section={null} />);
    await waitFor(() => expect(container.querySelectorAll('img[data-doc-diagram="svg"]')).toHaveLength(2));
    expect(mermaid.render).toHaveBeenCalledTimes(2);
    expect(MockIntersectionObserver.instances).toHaveLength(0);
  });
});

describe("MermaidBlock cache and theme", () => {
  it("renders the same source and theme once, and again for another theme", async () => {
    const { container } = render(<DocMarkdown body={mermaidBlock() + "\n\n" + mermaidBlock()} section={null} />);
    await waitForObservers(2);
    setAllNear(true);
    await waitFor(() => expect(container.querySelectorAll('img[data-doc-diagram="svg"]')).toHaveLength(2));
    expect(mermaid.render).toHaveBeenCalledTimes(1);
    expect(mermaid.initialize).toHaveBeenLastCalledWith(expect.objectContaining({ theme: "dark" }));
  });

  it("redraws a visible block when the page theme changes, and reuses the cached drawing", async () => {
    const { container } = render(<DocMarkdown body={mermaidBlock()} section={null} />);
    await waitForObservers(1);
    setNear(0, true);
    await waitFor(() => expect(container.querySelector('img[data-doc-diagram="svg"]')).not.toBeNull());
    expect(mermaid.render).toHaveBeenCalledTimes(1);

    await act(async () => {
      document.documentElement.dataset.theme = "light";
    });
    await waitFor(() => expect(mermaid.render).toHaveBeenCalledTimes(2));
    await waitFor(() => expect(container.querySelector('img[data-doc-diagram="svg"]')).not.toBeNull());
    const lightConfig = mermaid.initialize.mock.lastCall?.[0] as { theme?: string } | undefined;
    expect(lightConfig?.theme).toBeUndefined();

    await act(async () => {
      document.documentElement.dataset.theme = "dark";
    });
    await waitFor(() => expect(container.querySelector('img[data-doc-diagram="svg"]')).not.toBeNull());
    // The dark drawing is already cached for this source: no second render.
    expect(mermaid.render).toHaveBeenCalledTimes(2);
  });
});

describe("MermaidBlock failure and retry", () => {
  it("shows the reason and source, and 다시 시도 draws again", async () => {
    mermaid.parse.mockRejectedValueOnce(new Error("Parse error on line 2:")).mockResolvedValue(true);
    const { container } = render(<DocMarkdown body={mermaidBlock()} section={null} />);
    await waitForObservers(1);
    setNear(0, true);
    expect((await screen.findByRole("note")).textContent).toContain("다이어그램을 그리지 못했습니다");
    expect(container.querySelector('pre[data-doc-diagram="failed"]')?.textContent).toBe(erd);
    expect(screen.getByRole("button", { name: "다시 시도" })).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: "다시 시도" }));
    await waitFor(() => expect(container.querySelector('img[data-doc-diagram="svg"]')).not.toBeNull());
    expect(mermaid.parse).toHaveBeenCalledTimes(2);
    expect(mermaid.render).toHaveBeenCalledTimes(1);
    expect(screen.queryByRole("note")).toBeNull();
  });

  it("refuses a block over the limit with the reason and no retry", async () => {
    const source = "erDiagram\n" + "A ||--o{ B : has\n".repeat(5000);
    const { container } = render(<DocMarkdown body={mermaidBlock(source)} section={null} />);
    await waitForObservers(1);
    setNear(0, true);
    expect((await screen.findByRole("note")).textContent).toMatch(/limit is 50000/);
    expect(container.querySelector('pre[data-doc-diagram="failed"]')).not.toBeNull();
    expect(screen.queryByRole("button", { name: "다시 시도" })).toBeNull();
    expect(mermaid.parse).not.toHaveBeenCalled();
    expect(mermaid.render).not.toHaveBeenCalled();
  });
});
