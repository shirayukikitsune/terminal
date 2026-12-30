import { memo, useEffect, useRef } from "react";
import { Terminal as XTerm } from "@xterm/xterm";
import { FitAddon } from "@xterm/addon-fit";
import { Unicode11Addon } from "@xterm/addon-unicode11";
import { WebLinksAddon } from "@xterm/addon-web-links";
import { WebglAddon } from "@xterm/addon-webgl";
import { ptyBus } from "../../store/ptyBus";
import {
  terminalRegistry,
  type TerminalEntry,
} from "../../store/terminalRegistry";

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
  const entryRef = useRef<TerminalEntry | null>(null);

  useEffect(() => {
    const el = containerRef.current;
    if (!el) return;

    ptyBus.ensureConnected();

    // Built exactly once per (tabId, blockId); the registry keeps the
    // instance alive across tab switches so interactive TUI screens and
    // terminal modes (mouse tracking, application cursor keys) survive
    // being hidden.
    const createTerminal = (): { term: XTerm; fitAddon: FitAddon } => {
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

      // Custom wheel handler for responsive macOS trackpad & wheel scrolling in
      // interactive TUIs. xterm.js v6 dampens trackpad deltas by 0.3x and clamps
      // every wheel event to at most 1 scroll sequence; this accumulates smoothly
      // and sends multi-line fast swipes in a single batched binary frame.
      let wheelAccum = 0;
      let lastWheelTs = 0;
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

        // Query lazily: the terminal element is re-parented between the
        // registry's hidden host and the workspace on every tab switch.
        const screenEl = term.element?.querySelector(
          ".xterm-screen"
        ) as HTMLElement | null;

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

      term.onData((data) => {
        ptyBus.sendInput(tabId, data);
      });

      term.onBinary((data) => {
        ptyBus.sendBinaryInput(tabId, data);
      });

      return { term, fitAddon };
    };

    // Acquires the shared entry — creating and opening a fresh terminal on
    // first mount, or re-attaching the parked one (screen state intact)
    // after a tab switch.
    const entry = terminalRegistry.acquire(tabId, blockId, el, createTerminal);
    entryRef.current = entry;
    const term = entry.term;

    // A terminal created while the block is already fullscreen must live in
    // the alternate buffer from the very start: after a window reload the
    // running app never re-sends its ESC[?1049h, so without this its
    // forced repaint would be painted into the normal buffer. (The backend
    // also re-delivers the tracked modes; this guarantees the buffer is
    // right regardless of delivery ordering.)
    if (fullscreen && entry.lastSize.rows === 0) {
      term.write("\x1b[?1049h");
    }

    const syncSize = () => {
      try {
        entry.fitAddon.fit();
        if (
          term.rows > 0 &&
          term.cols > 0 &&
          (term.rows !== entry.lastSize.rows ||
            term.cols !== entry.lastSize.cols)
        ) {
          entry.lastSize.rows = term.rows;
          entry.lastSize.cols = term.cols;
          ptyBus.sendResize(tabId, term.rows, term.cols);
        }
      } catch {
        // Element may not have layout dimensions yet.
      }
    };

    // Fit on next animation frame once DOM layout settles.
    let resizeRafId: number | null = requestAnimationFrame(() => {
      resizeRafId = null;
      syncSize();
      term.focus();
    });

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
      if (entryRef.current === entry) {
        entryRef.current = null;
      }
      // Park the terminal in the off-screen host instead of disposing it:
      // switching back re-attaches it with its screen state intact.
      terminalRegistry.release(entry);
    };
  }, [tabId, blockId]);

  // Refit and focus whenever fullscreen alt-screen toggles.
  useEffect(() => {
    const rafId = requestAnimationFrame(() => {
      try {
        const entry = entryRef.current;
        if (!entry) return;
        entry.fitAddon.fit();
        const term = entry.term;
        if (term && term.rows > 0 && term.cols > 0) {
          if (
            term.rows !== entry.lastSize.rows ||
            term.cols !== entry.lastSize.cols
          ) {
            entry.lastSize.rows = term.rows;
            entry.lastSize.cols = term.cols;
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
      onClick={() => entryRef.current?.term.focus()}
      className={
        fullscreen
          ? "w-full h-full bg-[#0d1117] overflow-hidden"
          : "w-full h-[260px] bg-[#0b0f14] overflow-hidden"
      }
    />
  );
});
