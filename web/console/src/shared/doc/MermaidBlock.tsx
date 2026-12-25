// One `mermaid` fenced block. It is drawn only when it comes within a
// viewport of the visible area; until then it shows a fixed-height
// placeholder, never the source. A drawn diagram is a button that opens the
// full-window viewer. A failed draw shows the reason, the source and a retry.

import { createContext, useContext, useEffect, useMemo, useRef, useState } from "react";
import DiagramViewer from "./DiagramViewer";
import { naturalSize } from "./diagramView";
import { DiagramSkipped, DiagramTooLarge, renderMermaid, type MermaidCache } from "./mermaidRender";
import { currentTheme, type Theme } from "../theme";

/** Sanitized SVG by theme and source, shared by every block of one document. */
export const MermaidCacheContext = createContext<MermaidCache | null>(null);

/** Bubbles from a block when its drawing settles (svg or failure), so the
 * document can re-apply a section jump once nearby diagrams have their size. */
export const MERMAID_SETTLED_EVENT = "hk-doc-mermaid-settled";

const DRAW_ROOT_MARGIN = "100% 0px";

type State =
  | { status: "pending" }
  | { status: "svg"; theme: Theme; source: string; svg: string }
  | { status: "failed"; theme: Theme; source: string; reason: string; retryable: boolean };

function reasonOf(err: unknown): string {
  const first = err instanceof Error ? err.message.split("\n")[0] : "";
  return first === "" ? "다이어그램을 그리지 못했습니다." : `다이어그램을 그리지 못했습니다: ${first}`;
}

function usePageTheme(): Theme {
  const [theme, setTheme] = useState<Theme>(() => currentTheme());
  useEffect(() => {
    const update = () => setTheme(currentTheme());
    update();
    const observer = new MutationObserver(update);
    observer.observe(document.documentElement, { attributes: true, attributeFilter: ["data-theme"] });
    return () => observer.disconnect();
  }, []);
  return theme;
}

export default function MermaidBlock({ source }: { source: string }) {
  const [state, setState] = useState<State>({ status: "pending" });
  const [viewing, setViewing] = useState(false);
  const [attempt, setAttempt] = useState(0);
  const [near, setNear] = useState(() => typeof IntersectionObserver === "undefined");
  const theme = usePageTheme();
  const cache = useContext(MermaidCacheContext);
  const rootRef = useRef<HTMLDivElement>(null);
  const trigger = useRef<HTMLButtonElement>(null);
  const nearRef = useRef(near);
  const activeRef = useRef<{ id: number; theme: Theme; source: string } | null>(null);
  const requestSeq = useRef(0);

  const notifySettled = () => {
    rootRef.current?.dispatchEvent(new CustomEvent(MERMAID_SETTLED_EVENT, { bubbles: true }));
  };

  useEffect(() => {
    nearRef.current = near;
  }, [near]);

  useEffect(() => {
    const element = rootRef.current;
    if (element === null) {
      return;
    }
    if (typeof IntersectionObserver === "undefined") {
      nearRef.current = true;
      setNear(true);
      return;
    }
    const observer = new IntersectionObserver(
      (entries) => {
        for (const entry of entries) {
          if (entry.target === element) {
            nearRef.current = entry.isIntersecting;
            setNear(entry.isIntersecting);
          }
        }
      },
      { rootMargin: DRAW_ROOT_MARGIN },
    );
    observer.observe(element);
    return () => observer.disconnect();
  }, []);

  useEffect(() => {
    if (!near) {
      return;
    }
    if (
      (state.status === "svg" || state.status === "failed") &&
      state.theme === theme &&
      state.source === source
    ) {
      return;
    }
    if (activeRef.current?.theme === theme && activeRef.current.source === source) {
      return;
    }
    const id = ++requestSeq.current;
    activeRef.current = { id, theme, source };
    let cancelled = false;
    const shouldDraw = () => nearRef.current && activeRef.current?.id === id;
    renderMermaid(source, theme, shouldDraw, cache ?? undefined).then(
      (svg) => {
        if (!cancelled) {
          setState({ status: "svg", theme, source, svg });
        }
      },
      (err: unknown) => {
        if (cancelled || err instanceof DiagramSkipped) {
          return;
        }
        setState({
          status: "failed",
          theme,
          source,
          reason: reasonOf(err),
          retryable: !(err instanceof DiagramTooLarge),
        });
      },
    ).finally(() => {
      if (activeRef.current?.id === id) {
        activeRef.current = null;
      }
    });
    return () => {
      cancelled = true;
      if (activeRef.current?.id === id) {
        activeRef.current = null;
      }
    };
    // state is read for the already-drawn check only; a new result never needs
    // to retrigger this effect.
  }, [source, theme, near, attempt, cache]);

  useEffect(() => {
    if (state.status === "svg" || state.status === "failed") {
      notifySettled();
    }
  }, [state]);

  const result =
    state.status !== "pending" && state.theme === theme && state.source === source ? state : null;
  const size = useMemo(() => (result?.status === "svg" ? naturalSize(result.svg) : null), [result]);

  const retry = () => {
    setState({ status: "pending" });
    setAttempt((value) => value + 1);
  };

  return (
    <div ref={rootRef} className="hk-doc-mermaid-block">
      {result?.status === "svg" && size !== null ? (
        (() => {
          // The SVG goes in as an image, not as markup: the page's CSP
          // (style-src 'self') would block the <style> Mermaid puts inside it,
          // and an image is its own document, where scripts never run and
          // nothing is fetched.
          const src = `data:image/svg+xml;charset=utf-8,${encodeURIComponent(result.svg)}`;
          const close = () => {
            // Focus goes back to the diagram before the viewer unmounts.
            trigger.current?.focus();
            setViewing(false);
          };
          return (
            <>
              <button
                ref={trigger}
                type="button"
                className="hk-doc-diagram"
                aria-label="다이어그램 크게 보기"
                onClick={() => setViewing(true)}
              >
                <img
                  className="hk-doc-mermaid"
                  data-doc-diagram="svg"
                  src={src}
                  alt="다이어그램"
                  width={size.width}
                  height={size.height}
                  onLoad={notifySettled}
                />
              </button>
              {viewing && <DiagramViewer src={src} size={size} onClose={close} />}
            </>
          );
        })()
      ) : result?.status === "failed" ? (
        <>
          <p className="muted" role="note">
            {result.reason}
          </p>
          <pre className="hk-doc-raw" data-doc-diagram="failed">
            {source}
          </pre>
          {result.retryable && (
            <p>
              <button type="button" className="hk-button" onClick={retry}>
                다시 시도
              </button>
            </p>
          )}
        </>
      ) : (
        <div className="hk-doc-mermaid-pending" data-doc-diagram="pending" role="status">
          다이어그램을 준비하는 중…
        </div>
      )}
    </div>
  );
}
