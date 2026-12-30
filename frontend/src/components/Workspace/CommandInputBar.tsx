import { useEffect, useMemo, useRef, useState } from "react";
import {
  CornerDownLeft,
  File,
  Folder,
  Loader2,
  RotateCcw,
  Square,
} from "lucide-react";
import * as TerminalService from "../../../bindings/kitsune.com.br/terminal/services/terminalservice";
import {
  TabStatus,
  type PathSuggestion,
  type Tab,
} from "../../../bindings/kitsune.com.br/terminal/internal/session/models";
import { useTerminalStore } from "../../store/terminalStore";
import { shellDisplayName, shortenPath } from "../../utils/format";
import { Tooltip } from "../common/Tooltip";

interface CommandInputBarProps {
  tab: Tab;
}

export function CommandInputBar({ tab }: CommandInputBarProps) {
  const draft = useTerminalStore((s) => s.drafts[tab.id] ?? "");
  const setDraft = useTerminalStore((s) => s.setDraft);
  const runCommand = useTerminalStore((s) => s.runCommand);
  const sendInterrupt = useTerminalStore((s) => s.sendInterrupt);
  const restartTab = useTerminalStore((s) => s.restartTab);

  const textareaRef = useRef<HTMLTextAreaElement>(null);
  const [historyIndex, setHistoryIndex] = useState<number>(-1);
  const [savedDraft, setSavedDraft] = useState<string>("");
  const [suggestions, setSuggestions] = useState<PathSuggestion[]>([]);
  const [selectedSuggestion, setSelectedSuggestion] = useState<number>(0);

  const isRunning = tab.status === TabStatus.TabStatusRunning;
  const isExited = tab.status === TabStatus.TabStatusExited;
  const isStarting = tab.status === TabStatus.TabStatusStarting;

  // Build deduplicated recent-first command history from tab's blocks.
  const history = useMemo(() => {
    const blocks = tab.blocks ?? [];
    const seen = new Set<string>();
    const list: string[] = [];
    for (let i = blocks.length - 1; i >= 0; i--) {
      const cmd = blocks[i].command;
      if (cmd && !seen.has(cmd)) {
        seen.add(cmd);
        list.push(cmd);
      }
    }
    return list;
  }, [tab.blocks]);

  // Reset history/autocomplete when switching tabs. Include isStarting so the
  // starting -> idle transition refocuses the input (the initial focus attempt
  // during "starting" is a no-op while the textarea is disabled).
  useEffect(() => {
    setHistoryIndex(-1);
    setSuggestions([]);
    setSelectedSuggestion(0);
    if (!isRunning && !isExited) {
      textareaRef.current?.focus();
    }
  }, [tab.id, isRunning, isExited, isStarting]);

  // Auto-grow textarea height smoothly up to 160px. The scrollbar stays
  // hidden unless the content genuinely exceeds the cap — fractional
  // line-heights (13.5px * 1.625) can make scrollHeight round down and
  // overflow by a sub-pixel, which would otherwise flash a scrollbar inside
  // the input card.
  const resizeTextarea = () => {
    const el = textareaRef.current;
    if (!el) return;
    el.style.height = "auto";
    const contentHeight = el.scrollHeight;
    el.style.height = `${Math.min(contentHeight, 160)}px`;
    el.style.overflowY = contentHeight > 160 ? "auto" : "hidden";
  };

  useEffect(() => {
    resizeTextarea();
  }, [draft]);

  // Re-measure when the textarea's width changes (window resize, sidebar
  // collapse/expand): re-wrapped lines change the content height, and a stale
  // inline height would overflow and show a scrollbar. Guarding on width
  // keeps our own height writes from re-triggering the observer.
  useEffect(() => {
    const el = textareaRef.current;
    if (!el) return;
    let lastWidth = el.clientWidth;
    const ro = new ResizeObserver(() => {
      if (el.clientWidth === lastWidth) return;
      lastWidth = el.clientWidth;
      resizeTextarea();
    });
    ro.observe(el);
    return () => ro.disconnect();
  }, []);

  const applySuggestion = (s: PathSuggestion) => {
    const el = textareaRef.current;
    const cursor = el?.selectionStart ?? draft.length;
    const before = draft.slice(0, cursor);
    const after = draft.slice(cursor);
    const tokenStart = Math.max(
      before.lastIndexOf(" "),
      before.lastIndexOf("\n"),
      before.lastIndexOf("\t")
    ) + 1;
    const nextValue = before.slice(0, tokenStart) + s.value + after;
    setDraft(tab.id, nextValue);
    setSuggestions([]);
    setSelectedSuggestion(0);

    requestAnimationFrame(() => {
      if (el) {
        const pos = tokenStart + s.value.length;
        el.focus();
        el.setSelectionRange(pos, pos);
      }
    });
  };

  const triggerPathComplete = async () => {
    const el = textareaRef.current;
    const cursor = el?.selectionStart ?? draft.length;
    const before = draft.slice(0, cursor);
    const tokenStart = Math.max(
      before.lastIndexOf(" "),
      before.lastIndexOf("\n"),
      before.lastIndexOf("\t")
    ) + 1;
    const token = before.slice(tokenStart);

    try {
      const results = (await TerminalService.CompletePath(tab.id, token)) ?? [];
      if (results.length === 1) {
        applySuggestion(results[0]);
      } else if (results.length > 1) {
        setSuggestions(results);
        setSelectedSuggestion(0);
      } else {
        setSuggestions([]);
      }
    } catch {
      setSuggestions([]);
    }
  };

  const submit = () => {
    const trimmed = draft.trim();
    if (!trimmed || isRunning || isExited) return;
    setHistoryIndex(-1);
    setSuggestions([]);
    void runCommand(tab.id, draft);
  };

  const handleKeyDown = (e: React.KeyboardEvent<HTMLTextAreaElement>) => {
    // Handle suggestion popup navigation
    if (suggestions.length > 0) {
      if (e.key === "ArrowDown") {
        e.preventDefault();
        setSelectedSuggestion((i) => (i + 1) % suggestions.length);
        return;
      }
      if (e.key === "ArrowUp") {
        e.preventDefault();
        setSelectedSuggestion(
          (i) => (i - 1 + suggestions.length) % suggestions.length
        );
        return;
      }
      if (e.key === "Tab" || (e.key === "Enter" && !e.shiftKey)) {
        e.preventDefault();
        applySuggestion(suggestions[selectedSuggestion]);
        return;
      }
      if (e.key === "Escape") {
        e.preventDefault();
        setSuggestions([]);
        return;
      }
    }

    // Tab: trigger filesystem path completion
    if (e.key === "Tab") {
      e.preventDefault();
      void triggerPathComplete();
      return;
    }

    // Enter submits; Shift+Enter inserts newline
    if (e.key === "Enter" && !e.shiftKey) {
      e.preventDefault();
      submit();
      return;
    }

    // History navigation on single-line or cursor at top/bottom
    const el = e.currentTarget;
    if (e.key === "ArrowUp" && !draft.includes("\n")) {
      if (history.length === 0) return;
      e.preventDefault();
      if (historyIndex === -1) {
        setSavedDraft(draft);
        setHistoryIndex(0);
        setDraft(tab.id, history[0]);
      } else if (historyIndex + 1 < history.length) {
        const next = historyIndex + 1;
        setHistoryIndex(next);
        setDraft(tab.id, history[next]);
      }
      return;
    }

    if (e.key === "ArrowDown" && !draft.includes("\n") && historyIndex !== -1) {
      e.preventDefault();
      if (historyIndex === 0) {
        setHistoryIndex(-1);
        setDraft(tab.id, savedDraft);
      } else {
        const next = historyIndex - 1;
        setHistoryIndex(next);
        setDraft(tab.id, history[next]);
      }
      return;
    }

    // Ctrl+C clears current draft when idle
    if (e.ctrlKey && e.key.toLowerCase() === "c" && el.selectionStart === el.selectionEnd) {
      e.preventDefault();
      setDraft(tab.id, "");
      setSuggestions([]);
      setHistoryIndex(-1);
    }
  };

  if (isExited) {
    return (
      <div className="shrink-0 px-4 py-3 border-t border-white/[0.06] bg-[#0f141c]">
        <div className="flex items-center justify-between gap-3 px-3.5 py-2.5 rounded-xl bg-rose-500/10 border border-rose-500/25">
          <div className="text-xs text-rose-200">
            Shell process exited in <span className="font-mono">{shortenPath(tab.cwd)}</span>.
          </div>
          <button
            type="button"
            onClick={() => void restartTab(tab.id)}
            className="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-lg bg-rose-500/20 hover:bg-rose-500/30 text-rose-100 text-xs font-medium transition-colors"
          >
            <RotateCcw className="w-3.5 h-3.5" />
            Restart Shell
          </button>
        </div>
      </div>
    );
  }

  return (
    <div className="relative shrink-0 px-4 pb-3.5 pt-2 border-t border-white/[0.06] bg-[#0f141c]">
      {/* Path Completion Popover */}
      {suggestions.length > 0 && (
        <div className="absolute left-4 right-4 bottom-full mb-1.5 max-h-52 overflow-y-auto rounded-xl bg-[#161d28] border border-white/[0.1] shadow-2xl p-1 z-20">
          {suggestions.map((s, idx) => (
            <button
              key={s.value}
              type="button"
              onMouseDown={(e) => {
                e.preventDefault();
                applySuggestion(s);
              }}
              className={`w-full flex items-center gap-2 px-2.5 py-1.5 rounded-lg text-left text-xs font-mono transition-colors ${
                idx === selectedSuggestion
                  ? "bg-orange-500/20 text-orange-100"
                  : "text-slate-300 hover:bg-white/[0.05]"
              }`}
            >
              {s.isDir ? (
                <Folder className="w-3.5 h-3.5 text-orange-400 shrink-0" />
              ) : (
                <File className="w-3.5 h-3.5 text-slate-400 shrink-0" />
              )}
              <span className="truncate">{s.label}</span>
            </button>
          ))}
        </div>
      )}

      {/* Context Row: CWD + Shell badge */}
      <div className="flex items-center justify-between gap-2 mb-1.5 px-1 text-[11px]">
        <div className="flex items-center gap-2 min-w-0">
          <Tooltip
            content={<span className="font-mono">{tab.cwd}</span>}
            placement="top"
          >
            <span className="inline-flex items-center gap-1.5 font-mono text-slate-300 truncate">
              <Folder className="w-3 h-3 text-orange-400/90 shrink-0" />
              <span className="truncate">{shortenPath(tab.cwd)}</span>
            </span>
          </Tooltip>
          <span className="px-1.5 py-0.5 rounded bg-white/[0.05] text-slate-400 font-mono text-[10px]">
            {shellDisplayName(tab.shell)}
          </span>
        </div>

        <div className="text-[10px] text-slate-500 select-none shrink-0">
          {isRunning
            ? "Interactive input active in terminal above"
            : "Enter to run · Shift+Enter newline · Tab complete"}
        </div>
      </div>

      {/* Input Card */}
      {isRunning ? (
        <div className="flex items-center justify-between gap-3 px-3.5 py-2.5 rounded-xl bg-[#141b25] border border-orange-500/35">
          <div className="flex items-center gap-2 text-xs text-slate-300">
            <Loader2 className="w-3.5 h-3.5 text-orange-400 animate-spin" />
            <span>
              Command running — click the terminal block above to type into
              interactive prompts.
            </span>
          </div>
          <button
            type="button"
            onClick={() => void sendInterrupt(tab.id)}
            className="inline-flex items-center gap-1.5 px-2.5 py-1 rounded-lg bg-rose-500/15 hover:bg-rose-500/25 text-rose-200 text-xs font-medium transition-colors shrink-0"
          >
            <Square className="w-3 h-3 fill-current" />
            Stop (Ctrl+C)
          </button>
        </div>
      ) : (
        <div className="flex items-end gap-2 px-3 py-2 rounded-xl bg-[#141b25] border border-white/[0.09] focus-within:border-orange-500/50 focus-within:ring-1 focus-within:ring-orange-500/25 transition-all">
          <span className="font-mono text-sm font-bold text-orange-400 pb-0.5 select-none">
            ❯
          </span>
          <textarea
            ref={textareaRef}
            rows={1}
            value={draft}
            disabled={isStarting}
            onChange={(e) => {
              setDraft(tab.id, e.target.value);
              if (suggestions.length > 0) setSuggestions([]);
            }}
            onKeyDown={handleKeyDown}
            placeholder={
              isStarting ? "Starting shell..." : "Type a command and press Enter..."
            }
            spellCheck={false}
            autoComplete="off"
            autoCorrect="off"
            autoCapitalize="off"
            className="flex-1 min-w-0 bg-transparent text-[13.5px] font-mono text-slate-100 placeholder:text-slate-500 outline-none resize-none leading-relaxed max-h-40"
          />
          <Tooltip content="Run command (Enter)" placement="top">
            <button
              type="button"
              disabled={!draft.trim() || isStarting}
              onClick={submit}
              className="p-1 rounded-lg bg-orange-500/90 hover:bg-orange-400 disabled:bg-white/[0.06] disabled:text-slate-600 text-slate-950 transition-colors shrink-0"
            >
              <CornerDownLeft className="w-3.5 h-3.5" />
            </button>
          </Tooltip>
        </div>
      )}
    </div>
  );
}
