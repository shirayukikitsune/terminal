import { memo, useEffect, useRef } from "react";
import {
  ChevronsDownUp,
  ChevronsUpDown,
  Eraser,
} from "lucide-react";
import {
  BlockStatus,
  type Tab,
} from "../../../bindings/kitsune.com.br/terminal/internal/session/models";
import { useTerminalStore } from "../../store/terminalStore";
import { shortenPath } from "../../utils/format";
import { KitsuneLogo } from "../common/KitsuneLogo";
import { Tooltip } from "../common/Tooltip";
import { CommandBlock } from "./CommandBlock";
import { CommandInputBar } from "./CommandInputBar";

interface TabWorkspaceProps {
  tab: Tab;
}

function areWorkspacePropsEqual(
  prev: TabWorkspaceProps,
  next: TabWorkspaceProps
): boolean {
  const a = prev.tab;
  const b = next.tab;
  // Ignore indicator-only updates so tab plugin polling never re-renders the active terminal.
  return (
    a.id === b.id &&
    a.title === b.title &&
    a.cwd === b.cwd &&
    a.shell === b.shell &&
    a.status === b.status &&
    a.altScreen === b.altScreen &&
    a.blocks === b.blocks
  );
}

export const TabWorkspace = memo(function TabWorkspace({
  tab,
}: TabWorkspaceProps) {
  const toggleBlockCollapsed = useTerminalStore((s) => s.toggleBlockCollapsed);
  const setAllBlocksCollapsed = useTerminalStore(
    (s) => s.setAllBlocksCollapsed
  );
  const deleteBlock = useTerminalStore((s) => s.deleteBlock);
  const clearTabBlocks = useTerminalStore((s) => s.clearTabBlocks);
  const runCommand = useTerminalStore((s) => s.runCommand);
  const sendInterrupt = useTerminalStore((s) => s.sendInterrupt);

  const scrollRef = useRef<HTMLDivElement>(null);
  const blocks = tab.blocks ?? [];
  const finishedBlocks = blocks.filter(
    (b) => b.status === BlockStatus.BlockStatusFinished
  );
  const hasRunningBlock = blocks.some(
    (b) => b.status !== BlockStatus.BlockStatusFinished
  );
  const allCollapsed =
    finishedBlocks.length > 0 && finishedBlocks.every((b) => b.isCollapsed);

  // Auto-scroll to bottom when new blocks arrive or a block finishes.
  const lastBlock = blocks[blocks.length - 1];
  const scrollTrigger = `${tab.id}:${blocks.length}:${lastBlock?.status ?? ""}`;
  useEffect(() => {
    const el = scrollRef.current;
    if (!el || tab.altScreen) return;
    requestAnimationFrame(() => {
      el.scrollTop = el.scrollHeight;
    });
  }, [scrollTrigger, tab.altScreen]);

  return (
    <main className="relative flex-1 min-w-0 h-full flex flex-col bg-[#0d1117]">
      {/* Workspace Toolbar (unmounted while fullscreen alt-screen TUI owns the viewport) */}
      {!tab.altScreen && (
        <header className="h-10 shrink-0 px-4 flex items-center justify-between gap-3 border-b border-white/[0.06] bg-[#0d1117]/95">
          <div className="flex items-center gap-2 min-w-0">
            <Tooltip content={tab.title} placement="bottom">
              <span className="text-[13px] font-semibold text-slate-200 truncate">
                {tab.title}
              </span>
            </Tooltip>
            <span className="text-slate-600">/</span>
            <Tooltip
              content={<span className="font-mono">{tab.cwd}</span>}
              placement="bottom"
            >
              <span className="text-xs font-mono text-slate-400 truncate">
                {shortenPath(tab.cwd)}
              </span>
            </Tooltip>
          </div>

          {/* Workspace Block Controls */}
          <div className="flex items-center gap-1 shrink-0">
            {finishedBlocks.length > 0 && (
              <>
                <Tooltip
                  content={
                    allCollapsed ? "Expand all blocks" : "Collapse all blocks"
                  }
                  placement="bottom"
                >
                  <button
                    type="button"
                    onClick={() =>
                      void setAllBlocksCollapsed(tab.id, !allCollapsed)
                    }
                    className="inline-flex items-center gap-1 px-2 py-1 rounded-md text-[11px] font-medium text-slate-400 hover:text-slate-100 hover:bg-white/[0.06] transition-colors"
                  >
                    {allCollapsed ? (
                      <>
                        <ChevronsUpDown className="w-3.5 h-3.5" />
                        <span>Expand All</span>
                      </>
                    ) : (
                      <>
                        <ChevronsDownUp className="w-3.5 h-3.5" />
                        <span>Collapse All</span>
                      </>
                    )}
                  </button>
                </Tooltip>
                <Tooltip
                  content="Clear finished blocks (⌘K)"
                  placement="bottom"
                >
                  <button
                    type="button"
                    onClick={() => void clearTabBlocks(tab.id)}
                    className="inline-flex items-center gap-1 px-2 py-1 rounded-md text-[11px] font-medium text-slate-400 hover:text-rose-300 hover:bg-rose-500/10 transition-colors"
                  >
                    <Eraser className="w-3.5 h-3.5" />
                    <span>Clear</span>
                  </button>
                </Tooltip>
              </>
            )}
          </div>
        </header>
      )}

      {/* Scrollable Block Feed */}
      <div
        ref={scrollRef}
        className={
          tab.altScreen
            ? "flex-1 min-h-0 overflow-visible"
            : "flex-1 min-h-0 overflow-y-auto px-4 py-4 space-y-3"
        }
      >
        {blocks.length === 0 ? (
          <div className="h-full flex flex-col items-center justify-center text-center px-6 select-none">
            <div className="w-14 h-14 rounded-2xl bg-gradient-to-br from-[#ff7847] via-[#ff5722] to-[#d84315] shadow-lg shadow-orange-600/25 flex items-center justify-center mb-3.5">
              <KitsuneLogo className="w-7 h-9 text-white" />
            </div>
            <h2 className="text-sm font-semibold text-slate-200">
              Ready in{" "}
              <span className="font-mono text-orange-300">
                {shortenPath(tab.cwd)}
              </span>
            </h2>
            <p className="mt-1 text-xs text-slate-500 max-w-sm leading-relaxed">
              Every command you run creates its own collapsible block with exit
              code, duration, and actions. Interactive tools like{" "}
              <code className="text-slate-300">vim</code> and{" "}
              <code className="text-slate-300">htop</code> automatically switch
              to fullscreen mode.
            </p>
          </div>
        ) : (
          blocks.map((block) => {
            // Skip mounting hidden finished blocks behind fullscreen TUI while
            // keeping the running CommandBlock at the same key/parent so ActiveTerminal stays mounted.
            if (
              tab.altScreen &&
              block.status === BlockStatus.BlockStatusFinished
            ) {
              return null;
            }
            return (
              <CommandBlock
                key={block.id}
                tabId={tab.id}
                block={block}
                isAltScreen={tab.altScreen}
                canRerun={!hasRunningBlock}
                onToggleCollapse={toggleBlockCollapsed}
                onRerun={runCommand}
                onDelete={deleteBlock}
                onInterrupt={sendInterrupt}
              />
            );
          })
        )}
      </div>

      {/* Dedicated Command Input Bar (unmounted while fullscreen TUI is active) */}
      {!tab.altScreen && <CommandInputBar tab={tab} />}
    </main>
  );
}, areWorkspacePropsEqual);
