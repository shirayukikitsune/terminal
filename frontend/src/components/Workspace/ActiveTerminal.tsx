import { memo, useEffect, useRef } from "react";
import { Terminal as XTerm } from "@xterm/xterm";
import { FitAddon } from "@xterm/addon-fit";
import { Unicode11Addon } from "@xterm/addon-unicode11";
import { WebLinksAddon } from "@xterm/addon-web-links";
import { WebglAddon } from "@xterm/addon-webgl";
import { ptyBus } from "../../store/ptyBus";

interface ActiveTerminalProps {
  tabId: string;
  blockId: string;
  fullscreen: boolean;
}

const XTERM_THEME = {
  background: "#0d1117",
  foreground: "#e6edf3",
  cursor: "#fb923c",
  cursorAccent: "#0d1117",
  selectionBackground: "rgba(249, 115, 22, 0.3)",
  black: "#1e2430",
  red: "#f87171",
  green: "#4ade80",
  yellow: "#facc15",
  blue: "#60a5fa",
  magenta: "#c084fc",
  cyan: "#22d3ee",
  white: "#cbd5e1",
  brightBlack: "#64748b",
  brightRed: "#fca5a5",
  brightGreen: "#86efac",
  brightYellow: "#fde047",
  brightBlue: "#93c5fd",
  brightMagenta: "#d8b4fe",
  brightCyan: "#67e8f9",
  brightWhite: "#f8fafc",
};

const MAX_WHEEL_STEPS_PER_EVENT = 10;
const WHEEL_RESET_GAP_MS = 150;

interface XTermCoreInternal {
  coreMouseService?: { activeEncoding?: string };
  _writeBuffer?: { handleUserInput?: () => void };
}

export const ActiveTerminal = memo(function ActiveTerminal({
  tabId,
  blockId,
  fullscreen,
}: ActiveTerminalProps) {
  const containerRef = useRef<HTMLDivElement>(null);
  const termRef = useRef<XTerm | null>(null);
  const fitRef = useRef<FitAddon | null>(null);
  const lastSizeRef = useRef<{ rows: number; cols: number }>({
    rows: 0,
    cols: 0,
  });

  useEffect(() => {
    const el = containerRef.current;
    if (!el) return;

    ptyBus.ensureConnected();

    const term = new XTerm({
      fontFamily:
        'ui-monospace, "SFMono-Regular", Menlo, Monaco, Consolas, monospace',
      fontSize: 13,
      lineHeight: 1.0,
      letterSpacing: 0,
      customGlyphs: true,
      rescaleOverlappingGlyphs: true,
      cursorBlink: true,
      convertEol: false,
      scrollback: 5000,
      theme: XTERM_THEME,
      allowProposedApi: true,
    });

    const fitAddon = new FitAddon();
    const webLinks = new WebLinksAddon();
    const unicode11 = new Unicode11Addon();
    term.loadAddon(fitAddon);
    term.loadAddon(webLinks);
    term.loadAddon(unicode11);
    term.unicode.activeVersion = "11";
    term.open(el);

    // Use WebGL renderer for pixel-accurate seamless box-drawing/block glyphs
    // (e.g. TUI gutters in OpenCode, vim, lazygit), falling back cleanly to DOM.
    let webglAddon: WebglAddon | null = null;
    try {
      webglAddon = new WebglAddon();
      webglAddon.onContextLoss(() => {
        webglAddon?.dispose();
        webglAddon = null;
      });
      term.loadAddon(webglAddon);
    } catch {
      webglAddon = null;
    }

    termRef.current = term;
    fitRef.current = fitAddon;
    lastSizeRef.current = { rows: 0, cols: 0 };

    const syncSize = () => {
      try {
        fitAddon.fit();
        if (
          term.rows > 0 &&
          term.cols > 0 &&
          (term.rows !== lastSizeRef.current.rows ||
            term.cols !== lastSizeRef.current.cols)
        ) {
          lastSizeRef.current = { rows: term.rows, cols: term.cols };
          ptyBus.sendResize(tabId, term.rows, term.cols);
        }
      } catch {
        // Element may not have layout dimensions yet.
      }
    };

    // Custom wheel handler for responsive macOS trackpad & wheel scrolling in
    // interactive TUIs. xterm.js v6 dampens trackpad deltas by 0.3x and clamps
    // every wheel event to at most 1 scroll sequence; this accumulates smoothly
    // and sends multi-line fast swipes in a single batched binary frame.
    let wheelAccum = 0;
    let lastWheelTs = 0;
    const screenEl = term.element?.querySelector(
      ".xterm-screen"
    ) as HTMLElement | null;

    term.attachCustomWheelEventHandler((ev: WheelEvent) => {
      if (ev.deltaY === 0 || ev.shiftKey) {
        return true;
      }

      const mouseMode = term.modes.mouseTrackingMode;
      const wantsMouseWheel =
        mouseMode === "vt200" || mouseMode === "drag" || mouseMode === "any";
      const isAltBuffer = term.buffer.active.type === "alternate";

      if (!wantsMouseWheel && !isAltBuffer) {
        return true;
      }

      ev.preventDefault();
      ev.stopPropagation();

      if (
        (wheelAccum !== 0 && Math.sign(ev.deltaY) !== Math.sign(wheelAccum)) ||
        ev.timeStamp - lastWheelTs > WHEEL_RESET_GAP_MS
      ) {
        wheelAccum = 0;
      }
      lastWheelTs = ev.timeStamp;

      const rect = (screenEl ?? term.element)?.getBoundingClientRect();
      const cellHeight =
        rect && rect.height > 0 && term.rows > 0
          ? rect.height / term.rows
          : 16;

      let steps = 0;
      if (ev.deltaMode === WheelEvent.DOM_DELTA_PIXEL) {
        const pixelsPerStep = Math.max(cellHeight * 1.4, 18);
        wheelAccum += ev.deltaY / pixelsPerStep;
        steps = Math.trunc(wheelAccum);
        wheelAccum -= steps;
      } else if (ev.deltaMode === WheelEvent.DOM_DELTA_LINE) {
        wheelAccum += ev.deltaY;
        steps = Math.trunc(wheelAccum);
        wheelAccum -= steps;
      } else if (ev.deltaMode === WheelEvent.DOM_DELTA_PAGE) {
        steps =
          Math.sign(ev.deltaY) * Math.max(1, Math.floor(term.rows / 2));
        wheelAccum = 0;
      }

      if (steps === 0) {
        return false;
      }

      const count = Math.min(Math.abs(steps), MAX_WHEEL_STEPS_PER_EVENT);
      const scrollUp = steps < 0;
      const core = (term as unknown as { _core?: XTermCoreInternal })._core;

      if (wantsMouseWheel) {
        const cellWidth =
          rect && rect.width > 0 && term.cols > 0
            ? rect.width / term.cols
            : 8;
        const relX = rect ? ev.clientX - rect.left : 0;
        const relY = rect ? ev.clientY - rect.top : 0;
        const col = Math.max(
          1,
          Math.min(term.cols, Math.floor(relX / cellWidth) + 1)
        );
        const row = Math.max(
          1,
          Math.min(term.rows, Math.floor(relY / cellHeight) + 1)
        );
        const code =
          (ev.ctrlKey ? 16 : 0) |
          (ev.altKey ? 8 : 0) |
          (ev.shiftKey ? 4 : 0) |
          64 |
          (scrollUp ? 0 : 1);

        const encoding = core?.coreMouseService?.activeEncoding ?? "DEFAULT";
        if (encoding === "SGR") {
          ptyBus.sendInput(tabId, `\x1b[<${code};${col};${row}M`.repeat(count));
        } else if (encoding === "SGR_PIXELS") {
          const px = Math.max(1, Math.round(relX));
          const py = Math.max(1, Math.round(relY));
          ptyBus.sendInput(tabId, `\x1b[<${code};${px};${py}M`.repeat(count));
        } else if (code + 32 <= 255 && col + 32 <= 255 && row + 32 <= 255) {
          const seq = `\x1b[M${String.fromCharCode(
            code + 32,
            col + 32,
            row + 32
          )}`;
          ptyBus.sendBinaryInput(tabId, seq.repeat(count));
        }
      } else {
        const prefix = term.modes.applicationCursorKeysMode ? "\x1bO" : "\x1b[";
        const seq = `${prefix}${scrollUp ? "A" : "B"}`;
        ptyBus.sendInput(tabId, seq.repeat(count));
      }

      // Hint xterm's WriteBuffer to parse the immediate response synchronously.
      core?._writeBuffer?.handleUserInput?.();
      return false;
    });

    // Fit on next animation frame once DOM layout settles.
    let resizeRafId: number | null = requestAnimationFrame(() => {
      resizeRafId = null;
      syncSize();
      term.focus();
    });

    const inputDisposable = term.onData((data) => {
      ptyBus.sendInput(tabId, data);
    });

    const binaryDisposable = term.onBinary((data) => {
      ptyBus.sendBinaryInput(tabId, data);
    });

    const unsubBus = ptyBus.subscribe(
      tabId,
      blockId,
      (incomingBlockId, data) => {
        if (incomingBlockId === blockId) {
          term.write(data);
        }
      }
    );

    const ro = new ResizeObserver(() => {
      if (resizeRafId !== null) return;
      resizeRafId = requestAnimationFrame(() => {
        resizeRafId = null;
        syncSize();
      });
    });
    ro.observe(el);

    return () => {
      if (resizeRafId !== null) {
        cancelAnimationFrame(resizeRafId);
      }
      ro.disconnect();
      unsubBus();
      inputDisposable.dispose();
      binaryDisposable.dispose();
      webglAddon?.dispose();
      term.dispose();
      termRef.current = null;
      fitRef.current = null;
    };
  }, [tabId, blockId]);

  // Refit and focus whenever fullscreen alt-screen toggles.
  useEffect(() => {
    const rafId = requestAnimationFrame(() => {
      try {
        fitRef.current?.fit();
        const term = termRef.current;
        if (term && term.rows > 0 && term.cols > 0) {
          if (
            term.rows !== lastSizeRef.current.rows ||
            term.cols !== lastSizeRef.current.cols
          ) {
            lastSizeRef.current = { rows: term.rows, cols: term.cols };
            ptyBus.sendResize(tabId, term.rows, term.cols);
          }
          term.focus();
        }
      } catch {
        // ignore
      }
    });
    return () => cancelAnimationFrame(rafId);
  }, [fullscreen, tabId]);

  return (
    <div
      ref={containerRef}
      onClick={() => termRef.current?.focus()}
      className={
        fullscreen
          ? "w-full h-full bg-[#0d1117] overflow-hidden"
          : "w-full h-[260px] bg-[#0b0f14] overflow-hidden"
      }
    />
  );
});
