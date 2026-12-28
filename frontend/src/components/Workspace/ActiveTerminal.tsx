import { useEffect, useRef } from "react";
import { Terminal as XTerm } from "@xterm/xterm";
import { FitAddon } from "@xterm/addon-fit";
import { Unicode11Addon } from "@xterm/addon-unicode11";
import { WebLinksAddon } from "@xterm/addon-web-links";
import { WebglAddon } from "@xterm/addon-webgl";
import * as TerminalService from "../../../bindings/kitsune.com.br/terminal/services/terminalservice";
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

export function ActiveTerminal({
  tabId,
  blockId,
  fullscreen,
}: ActiveTerminalProps) {
  const containerRef = useRef<HTMLDivElement>(null);
  const termRef = useRef<XTerm | null>(null);
  const fitRef = useRef<FitAddon | null>(null);

  useEffect(() => {
    const el = containerRef.current;
    if (!el) return;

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

    const syncSize = () => {
      try {
        fitAddon.fit();
        if (term.rows > 0 && term.cols > 0) {
          void TerminalService.Resize(tabId, term.rows, term.cols);
        }
      } catch {
        // Element may not have layout dimensions yet.
      }
    };

    // Fit on next animation frame once DOM layout settles.
    const rafId = requestAnimationFrame(() => {
      syncSize();
      term.focus();
    });

    const inputDisposable = term.onData((data) => {
      void TerminalService.WriteInput(tabId, data);
    });

    const unsubBus = ptyBus.subscribe(tabId, blockId, (incomingBlockId, data) => {
      if (incomingBlockId === blockId) {
        term.write(data);
      }
    });

    const ro = new ResizeObserver(() => {
      syncSize();
    });
    ro.observe(el);

    return () => {
      cancelAnimationFrame(rafId);
      ro.disconnect();
      unsubBus();
      inputDisposable.dispose();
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
          void TerminalService.Resize(tabId, term.rows, term.cols);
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
}
