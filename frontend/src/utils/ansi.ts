import type { CSSProperties } from "react";

export interface AnsiSpan {
  text: string;
  style?: CSSProperties;
}

const ANSI_16: string[] = [
  "#1e2430", // 0 black
  "#f87171", // 1 red
  "#4ade80", // 2 green
  "#facc15", // 3 yellow
  "#60a5fa", // 4 blue
  "#c084fc", // 5 magenta
  "#22d3ee", // 6 cyan
  "#cbd5e1", // 7 white
  "#64748b", // 8 bright black
  "#fca5a5", // 9 bright red
  "#86efac", // 10 bright green
  "#fde047", // 11 bright yellow
  "#93c5fd", // 12 bright blue
  "#d8b4fe", // 13 bright magenta
  "#67e8f9", // 14 bright cyan
  "#f8fafc", // 15 bright white
];

function ansi256ToHex(n: number): string {
  if (n < 0 || n > 255) return "";
  if (n < 16) return ANSI_16[n];
  if (n >= 232) {
    const level = 8 + (n - 232) * 10;
    return `rgb(${level}, ${level}, ${level})`;
  }
  const idx = n - 16;
  const r = Math.floor(idx / 36);
  const g = Math.floor((idx % 36) / 6);
  const b = idx % 6;
  const steps = [0, 95, 135, 175, 215, 255];
  return `rgb(${steps[r]}, ${steps[g]}, ${steps[b]})`;
}

// Strip all CSI, OSC, and simple ESC sequences for plain-text copy.
export function stripAnsi(input: string): string {
  if (!input) return "";
  const cleaned = input
    // OSC sequences (BEL or ST terminated)
    .replace(/\x1b\][\s\S]*?(?:\x07|\x1b\\)/g, "")
    // CSI sequences
    .replace(/\x1b\[[0-?]*[ -/]*[@-~]/g, "")
    // 2-byte ESC sequences
    .replace(/\x1b[@-Z\\-_]/g, "");

  return normalizeCarriageReturns(cleaned);
}

// Collapse bare carriage returns (\r not followed by \n) as terminal line overwrites.
function normalizeCarriageReturns(text: string): string {
  const lines = text.replace(/\r\n/g, "\n").split("\n");
  for (let i = 0; i < lines.length; i++) {
    if (lines[i].includes("\r")) {
      const parts = lines[i].split("\r");
      let final = "";
      for (const p of parts) {
        if (p.length >= final.length) {
          final = p;
        } else {
          final = p + final.slice(p.length);
        }
      }
      lines[i] = final;
    }
  }
  return lines.join("\n");
}

interface SgrState {
  fg?: string;
  bg?: string;
  bold: boolean;
  dim: boolean;
  italic: boolean;
  underline: boolean;
  strikethrough: boolean;
  inverse: boolean;
}

function stateToStyle(st: SgrState): CSSProperties | undefined {
  const style: CSSProperties = {};
  const fg = st.inverse ? (st.bg ?? "#0d1117") : st.fg;
  const bg = st.inverse ? (st.fg ?? "#e6edf3") : st.bg;

  if (fg) style.color = fg;
  if (bg) style.backgroundColor = bg;
  if (st.bold) style.fontWeight = 600;
  if (st.dim) style.opacity = 0.65;
  if (st.italic) style.fontStyle = "italic";

  const decos: string[] = [];
  if (st.underline) decos.push("underline");
  if (st.strikethrough) decos.push("line-through");
  if (decos.length > 0) style.textDecoration = decos.join(" ");

  return Object.keys(style).length > 0 ? style : undefined;
}

function applySgr(params: number[], st: SgrState): void {
  if (params.length === 0) {
    params = [0];
  }
  for (let i = 0; i < params.length; i++) {
    const p = params[i];
    if (p === 0) {
      st.fg = undefined;
      st.bg = undefined;
      st.bold = false;
      st.dim = false;
      st.italic = false;
      st.underline = false;
      st.strikethrough = false;
      st.inverse = false;
    } else if (p === 1) {
      st.bold = true;
    } else if (p === 2) {
      st.dim = true;
    } else if (p === 3) {
      st.italic = true;
    } else if (p === 4) {
      st.underline = true;
    } else if (p === 7) {
      st.inverse = true;
    } else if (p === 9) {
      st.strikethrough = true;
    } else if (p === 22) {
      st.bold = false;
      st.dim = false;
    } else if (p === 23) {
      st.italic = false;
    } else if (p === 24) {
      st.underline = false;
    } else if (p === 27) {
      st.inverse = false;
    } else if (p === 29) {
      st.strikethrough = false;
    } else if (p >= 30 && p <= 37) {
      st.fg = ANSI_16[p - 30];
    } else if (p === 39) {
      st.fg = undefined;
    } else if (p >= 40 && p <= 47) {
      st.bg = ANSI_16[p - 40];
    } else if (p === 49) {
      st.bg = undefined;
    } else if (p >= 90 && p <= 97) {
      st.fg = ANSI_16[p - 90 + 8];
    } else if (p >= 100 && p <= 107) {
      st.bg = ANSI_16[p - 100 + 8];
    } else if ((p === 38 || p === 48) && i + 1 < params.length) {
      const isFg = p === 38;
      const mode = params[i + 1];
      if (mode === 5 && i + 2 < params.length) {
        const col = ansi256ToHex(params[i + 2]);
        if (isFg) st.fg = col;
        else st.bg = col;
        i += 2;
      } else if (mode === 2 && i + 4 < params.length) {
        const col = `rgb(${params[i + 2]}, ${params[i + 3]}, ${params[i + 4]})`;
        if (isFg) st.fg = col;
        else st.bg = col;
        i += 4;
      }
    }
  }
}

// Parse ANSI SGR text into flat styled spans (stripping non-SGR control codes).
export function parseAnsi(input: string): AnsiSpan[] {
  if (!input) return [];

  // Strip OSC sequences and normalize CRLF / bare CR before SGR parsing.
  const withoutOsc = input.replace(/\x1b\][\s\S]*?(?:\x07|\x1b\\)/g, "");
  const normalized = normalizeCarriageReturns(withoutOsc);

  const tokenRe = /\x1b\[([0-?]*[ -/]*)([@-~])|\x1b[@-Z\\-_]/g;
  const st: SgrState = {
    bold: false,
    dim: false,
    italic: false,
    underline: false,
    strikethrough: false,
    inverse: false,
  };

  const spans: AnsiSpan[] = [];
  let lastIndex = 0;
  let match: RegExpExecArray | null;

  while ((match = tokenRe.exec(normalized)) !== null) {
    if (match.index > lastIndex) {
      const chunk = normalized.slice(lastIndex, match.index);
      spans.push({ text: chunk, style: stateToStyle(st) });
    }
    const rawParams = match[1];
    const finalByte = match[2];
    if (finalByte === "m" && rawParams !== undefined) {
      const nums =
        rawParams === ""
          ? [0]
          : rawParams
              .split(";")
              .map((part) => (part === "" ? 0 : Number.parseInt(part, 10)))
              .filter((n) => !Number.isNaN(n));
      applySgr(nums, st);
    }
    lastIndex = tokenRe.lastIndex;
  }

  if (lastIndex < normalized.length) {
    spans.push({ text: normalized.slice(lastIndex), style: stateToStyle(st) });
  }

  return spans;
}
