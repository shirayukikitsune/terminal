import { memo, useState } from "react";
import {
  Check,
  CheckCircle2,
  ChevronDown,
  ChevronRight,
  Clock,
  Copy,
  FileText,
  Folder,
  Loader2,
  RotateCw,
  Square,
  Trash2,
  XCircle,
} from "lucide-react";
import {
  BlockStatus,
  type Block,
} from "../../../bindings/kitsune.com.br/terminal/internal/session/models";
import { stripAnsi } from "../../utils/ansi";
import { formatDuration, formatTime, shortenPath } from "../../utils/format";
import { AnsiOutput } from "../common/AnsiOutput";
import { Tooltip } from "../common/Tooltip";
import { ActiveTerminal } from "./ActiveTerminal";

interface CommandBlockProps {
  tabId: string;
  block: Block;
  isAltScreen: boolean;
  canRerun: boolean;
  onToggleCollapse: (tabId: string, blockId: string) => void;
  onRerun: (tabId: string, command: string) => void;
  onDelete: (tabId: string, blockId: string) => void;
  onInterrupt: (tabId: string) => void;
}

export const CommandBlock = memo(function CommandBlock({
  tabId,
  block,
  isAltScreen,
  canRerun,
  onToggleCollapse,
  onRerun,
  onDelete,
  onInterrupt,
}: CommandBlockProps) {
  const [copiedKind, setCopiedKind] = useState<"cmd" | "out" | null>(null);

  const isRunning = block.status !== BlockStatus.BlockStatusFinished;
  const isFullscreen = isRunning && isAltScreen;
  const hasCopyableOutput = !isRunning && block.output.length > 0;
  const isFailed =
    block.status === BlockStatus.BlockStatusFinished &&
    block.exitCode !== null &&
    block.exitCode !== 0;

  const copyText = async (text: string, kind: "cmd" | "out") => {
    try {
      await navigator.clipboard.writeText(text);
      setCopiedKind(kind);
      setTimeout(() => {
        setCopiedKind((cur) => (cur === kind ? null : cur));
      }, 1400);
    } catch {
      // Clipboard API may fail if unfocused
    }
  };

  return (
    <section
      className={
        isFullscreen
          ? "absolute inset-0 z-30 flex flex-col bg-[#0d1117]"
          : `group/block rounded-xl border transition-colors overflow-hidden ${
              isRunning
                ? "bg-[#111720] border-orange-500/40 shadow-lg shadow-orange-950/20"
                : isFailed
                ? "bg-[#12171f] border-rose-500/25 hover:border-rose-500/40"
                : "bg-[#12171f] border-white/[0.07] hover:border-white/[0.13]"
            }`
      }
    >
      {/* Block Header */}
      <div
        onClick={() => {
          if (!isRunning) onToggleCollapse(tabId, block.id);
        }}
        className={`flex items-center gap-2 px-3 py-2 bg-[#161c26]/90 border-b ${
          block.isCollapsed && !isRunning
            ? "border-transparent"
            : "border-white/[0.06]"
        } ${isRunning ? "select-none" : "cursor-pointer select-none"}`}
      >
        {/* Collapse / Expand Chevron */}
        <Tooltip
          content={
            isRunning
              ? undefined
              : block.isCollapsed
              ? "Expand block output"
              : "Collapse block output"
          }
          placement="top"
        >
          <button
            type="button"
            disabled={isRunning}
            onClick={(e) => {
              e.stopPropagation();
              if (!isRunning) onToggleCollapse(tabId, block.id);
            }}
            className={`p-0.5 rounded text-slate-400 transition-colors shrink-0 ${
              isRunning
                ? "opacity-40 cursor-default"
                : "hover:text-slate-100 hover:bg-white/[0.06]"
            }`}
          >
            {isRunning ? (
              <Loader2 className="w-3.5 h-3.5 text-orange-400 animate-spin" />
            ) : block.isCollapsed ? (
              <ChevronRight className="w-3.5 h-3.5" />
            ) : (
              <ChevronDown className="w-3.5 h-3.5" />
            )}
          </button>
        </Tooltip>

        {/* Prompt chevron + Command string */}
        <span className="font-mono text-xs text-orange-400 font-semibold shrink-0">
          ❯
        </span>
        <Tooltip
          content={<span className="font-mono">{block.command}</span>}
          placement="top"
          maxWidth={480}
        >
          <code
            className="font-mono text-[13px] text-slate-100 font-medium truncate flex-1 select-text"
            onClick={(e) => {
              // Allow selecting command text without collapsing if user dragged a selection
              if (window.getSelection()?.toString()) {
                e.stopPropagation();
              }
            }}
          >
            {block.command.includes("\n")
              ? `${block.command.split("\n")[0]} ↵ (+${block.command.split("\n").length - 1} lines)`
              : block.command}
          </code>
        </Tooltip>

        {/* Metadata Pills */}
        <div className="flex items-center gap-2 shrink-0 text-[11px]">
          {/* CWD pill */}
          <Tooltip
            content={<span className="font-mono">{block.cwd}</span>}
            placement="top"
          >
            <span className="hidden sm:inline-flex items-center gap-1 px-1.5 py-0.5 rounded bg-white/[0.04] text-slate-400 font-mono max-w-[170px] truncate">
              <Folder className="w-3 h-3 text-slate-500 shrink-0" />
              <span className="truncate">{shortenPath(block.cwd)}</span>
            </span>
          </Tooltip>

          {/* Exit code / running status badge */}
          {isRunning ? (
            <span className="inline-flex items-center gap-1 px-1.5 py-0.5 rounded bg-orange-500/15 text-orange-300 font-mono">
              {isFullscreen ? "Interactive TUI" : "Running"}
            </span>
          ) : block.exitCode !== null ? (
            <Tooltip content={`Exit code ${block.exitCode}`} placement="top">
              <span
                className={`inline-flex items-center gap-1 px-1.5 py-0.5 rounded font-mono ${
                  block.exitCode === 0
                    ? "bg-emerald-500/10 text-emerald-300"
                    : "bg-rose-500/15 text-rose-300"
                }`}
              >
                {block.exitCode === 0 ? (
                  <CheckCircle2 className="w-3 h-3" />
                ) : (
                  <XCircle className="w-3 h-3" />
                )}
                <span>{block.exitCode}</span>
              </span>
            </Tooltip>
          ) : null}

          {/* Duration */}
          {!isRunning && (
            <Tooltip
              content={`Started at ${formatTime(block.startedAt)}`}
              placement="top"
            >
              <span className="hidden md:inline-flex items-center gap-1 text-slate-500 font-mono">
                <Clock className="w-3 h-3" />
                {formatDuration(block.durationMs)}
              </span>
            </Tooltip>
          )}
        </div>

        {/* Block Action Buttons */}
        <div
          className="flex items-center gap-0.5 pl-1 border-l border-white/[0.07] shrink-0"
          onClick={(e) => e.stopPropagation()}
        >
          {isRunning ? (
            <Tooltip content="Send Ctrl+C (interrupt)" placement="top">
              <button
                type="button"
                onClick={() => onInterrupt(tabId)}
                className="inline-flex items-center gap-1 px-2 py-0.5 rounded bg-rose-500/15 hover:bg-rose-500/25 text-rose-300 text-[11px] font-medium transition-colors"
              >
                <Square className="w-2.5 h-2.5 fill-current" />
                <span>Stop</span>
              </button>
            </Tooltip>
          ) : (
            <>
              <Tooltip content="Copy command" placement="top">
                <button
                  type="button"
                  onClick={() => void copyText(block.command, "cmd")}
                  className="p-1 rounded text-slate-400 hover:text-slate-100 hover:bg-white/[0.08] transition-colors"
                >
                  {copiedKind === "cmd" ? (
                    <Check className="w-3.5 h-3.5 text-emerald-400" />
                  ) : (
                    <Copy className="w-3.5 h-3.5" />
                  )}
                </button>
              </Tooltip>
              <Tooltip content="Copy plain-text output" placement="top">
                <button
                  type="button"
                  disabled={!hasCopyableOutput}
                  onClick={() => {
                    const plain = stripAnsi(block.output);
                    if (plain.trim().length > 0) {
                      void copyText(plain, "out");
                    }
                  }}
                  className="p-1 rounded text-slate-400 hover:text-slate-100 hover:bg-white/[0.08] disabled:opacity-30 disabled:pointer-events-none transition-colors"
                >
                  {copiedKind === "out" ? (
                    <Check className="w-3.5 h-3.5 text-emerald-400" />
                  ) : (
                    <FileText className="w-3.5 h-3.5" />
                  )}
                </button>
              </Tooltip>
              <Tooltip content="Re-run command" placement="top">
                <button
                  type="button"
                  disabled={!canRerun}
                  onClick={() => onRerun(tabId, block.command)}
                  className="p-1 rounded text-slate-400 hover:text-orange-300 hover:bg-orange-500/15 disabled:opacity-30 disabled:pointer-events-none transition-colors"
                >
                  <RotateCw className="w-3.5 h-3.5" />
                </button>
              </Tooltip>
              <Tooltip content="Delete block" placement="top">
                <button
                  type="button"
                  onClick={() => onDelete(tabId, block.id)}
                  className="p-1 rounded text-slate-400 hover:text-rose-300 hover:bg-rose-500/15 transition-colors"
                >
                  <Trash2 className="w-3.5 h-3.5" />
                </button>
              </Tooltip>
            </>
          )}
        </div>
      </div>

      {/* Block Body */}
      {isRunning ? (
        <div className={isFullscreen ? "flex-1 min-h-0" : "w-full"}>
          <ActiveTerminal
            tabId={tabId}
            blockId={block.id}
            fullscreen={isFullscreen}
          />
        </div>
      ) : (
        !block.isCollapsed && (
          <div className="bg-[#0d1117]/75">
            {block.command.includes("\n") && (
              <div className="px-3.5 py-2 border-b border-white/[0.05] bg-white/[0.02]">
                <pre className="m-0 font-mono text-xs text-slate-300 whitespace-pre-wrap">
                  {block.command}
                </pre>
              </div>
            )}
            <AnsiOutput
              output={block.output}
              truncated={block.truncated}
              wasAltScreen={block.wasAltScreen}
            />
          </div>
        )
      )}
    </section>
  );
});
