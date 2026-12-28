import {
  cloneElement,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
  type MouseEvent as ReactMouseEvent,
  type ReactElement,
  type ReactNode,
} from "react";
import { createPortal } from "react-dom";

type TooltipPlacement = "top" | "bottom" | "right";

const GAP = 8;
const VIEWPORT_MARGIN = 8;
const DEFAULT_DELAY = 400;
const DEFAULT_MAX_WIDTH = 280;

interface TooltipProps {
  /** Tooltip body. Plain strings keep their line breaks; JSX renders as-is. */
  content: ReactNode;
  /** Where the tooltip appears relative to the anchor. Defaults to "top". */
  placement?: TooltipPlacement;
  /** Hover time in ms before the tooltip appears. Defaults to 400. */
  delay?: number;
  /** Maximum tooltip width in px. Defaults to 280. */
  maxWidth?: number;
  /** Renders the anchor untouched, with no tooltip. */
  disabled?: boolean;
  /**
   * Anchor element. Mouse handlers are injected into it directly, so no
   * wrapper DOM is added and existing layout is preserved.
   */
  children: ReactElement;
}

interface AnchorElementProps {
  onMouseEnter?: (event: ReactMouseEvent<HTMLElement>) => void;
  onMouseLeave?: (event: ReactMouseEvent<HTMLElement>) => void;
}

/**
 * Lightweight styled replacement for native `title` tooltips.
 *
 * Renders in a portal above everything else, appears after a short hover
 * delay, follows its anchor while visible (layout shifts, transitions),
 * dismisses when the anchor leaves the viewport/DOM or the window resizes,
 * and never intercepts the pointer. Supports multiline strings
 * (whitespace-pre-line) and arbitrary JSX.
 */
export function Tooltip({
  content,
  placement = "top",
  delay = DEFAULT_DELAY,
  maxWidth = DEFAULT_MAX_WIDTH,
  disabled = false,
  children,
}: TooltipProps) {
  const timerRef = useRef<number | null>(null);
  const tooltipRef = useRef<HTMLDivElement | null>(null);
  const anchorElRef = useRef<HTMLElement | null>(null);
  const lastRectRef = useRef<DOMRect | null>(null);
  const [anchorRect, setAnchorRect] = useState<DOMRect | null>(null);
  const [pos, setPos] = useState<{ left: number; top: number } | null>(null);

  const clearTimer = () => {
    if (timerRef.current !== null) {
      window.clearTimeout(timerRef.current);
      timerRef.current = null;
    }
  };

  const dismiss = () => {
    clearTimer();
    setAnchorRect(null);
    setPos(null);
  };

  // Position the tooltip after mount: it renders hidden first, gets measured
  // here, then placed (flipping above/below when there is no room) and
  // clamped into the viewport — all before the first paint, so it never
  // flashes in the wrong spot. Re-runs when the content changes so dynamic
  // tooltips (e.g. live plugin status) stay correctly sized.
  useLayoutEffect(() => {
    if (anchorRect === null || tooltipRef.current === null) return;
    const { width, height } = tooltipRef.current.getBoundingClientRect();
    let left: number;
    let top: number;
    if (placement === "right") {
      left = anchorRect.right + GAP;
      top = anchorRect.top + (anchorRect.height - height) / 2;
    } else {
      const fitsAbove = anchorRect.top - height - GAP >= VIEWPORT_MARGIN;
      const fitsBelow =
        anchorRect.bottom + GAP + height <=
        window.innerHeight - VIEWPORT_MARGIN;
      const placeAbove =
        placement === "top" ? fitsAbove || !fitsBelow : fitsBelow && !fitsAbove;
      left = anchorRect.left + (anchorRect.width - width) / 2;
      top = placeAbove
        ? anchorRect.top - height - GAP
        : anchorRect.bottom + GAP;
    }
    left = Math.min(
      Math.max(left, VIEWPORT_MARGIN),
      window.innerWidth - width - VIEWPORT_MARGIN
    );
    top = Math.min(
      Math.max(top, VIEWPORT_MARGIN),
      window.innerHeight - height - VIEWPORT_MARGIN
    );
    setPos({ left, top });
  }, [anchorRect, placement, content]);

  // Follow the anchor while the tooltip is visible: reposition when it moves
  // (layout shifts, sidebar width transitions) and dismiss when it is removed
  // from the DOM or scrolled fully out of the viewport.
  useEffect(() => {
    if (anchorRect === null) return;
    let raf = 0;
    const track = () => {
      const el = anchorElRef.current;
      if (!el || !el.isConnected) {
        dismiss();
        return;
      }
      const rect = el.getBoundingClientRect();
      if (
        rect.bottom < 0 ||
        rect.top > window.innerHeight ||
        rect.right < 0 ||
        rect.left > window.innerWidth
      ) {
        dismiss();
        return;
      }
      const prev = lastRectRef.current;
      if (
        prev === null ||
        Math.abs(rect.left - prev.left) > 0.5 ||
        Math.abs(rect.top - prev.top) > 0.5 ||
        Math.abs(rect.width - prev.width) > 0.5 ||
        Math.abs(rect.height - prev.height) > 0.5
      ) {
        lastRectRef.current = rect;
        setAnchorRect(rect);
      }
      raf = requestAnimationFrame(track);
    };
    raf = requestAnimationFrame(track);
    return () => cancelAnimationFrame(raf);
  }, [anchorRect]);

  // A window resize can invalidate the viewport clamping without moving the
  // anchor, so simply dismiss.
  useEffect(() => {
    if (anchorRect === null) return;
    window.addEventListener("resize", dismiss);
    return () => window.removeEventListener("resize", dismiss);
  }, [anchorRect]);

  // Clear any pending show timer when the anchor unmounts.
  useEffect(() => {
    return () => clearTimer();
  }, []);

  const hasContent =
    content !== null && content !== undefined && content !== "";
  if (disabled || !hasContent) {
    return children;
  }

  const child = children as ReactElement<AnchorElementProps>;
  const { onMouseEnter, onMouseLeave } = child.props;

  return (
    <>
      {cloneElement(child, {
        onMouseEnter: (event: ReactMouseEvent<HTMLElement>) => {
          onMouseEnter?.(event);
          const anchor = event.currentTarget;
          clearTimer();
          timerRef.current = window.setTimeout(() => {
            // Re-measure at show time: the anchor may have moved since the
            // hover started, or may have been removed from the DOM entirely.
            if (anchor.isConnected) {
              anchorElRef.current = anchor;
              lastRectRef.current = anchor.getBoundingClientRect();
              setPos(null);
              setAnchorRect(lastRectRef.current);
            }
          }, delay);
        },
        onMouseLeave: (event: ReactMouseEvent<HTMLElement>) => {
          onMouseLeave?.(event);
          dismiss();
        },
      })}
      {anchorRect !== null &&
        createPortal(
          <div
            ref={tooltipRef}
            role="tooltip"
            style={{
              position: "fixed",
              left: pos?.left ?? -9999,
              top: pos?.top ?? -9999,
              maxWidth: Math.min(
                maxWidth,
                window.innerWidth - 2 * VIEWPORT_MARGIN
              ),
              maxHeight: window.innerHeight - 2 * VIEWPORT_MARGIN,
              visibility: pos === null ? "hidden" : "visible",
            }}
            className="tooltip-fade pointer-events-none z-50 rounded-lg border border-white/[0.1] bg-[#161d28]/95 px-3 py-2 text-[11px] leading-relaxed text-slate-200 shadow-2xl select-none break-words whitespace-pre-line overflow-hidden"
          >
            {content}
          </div>,
          document.body
        )}
    </>
  );
}
