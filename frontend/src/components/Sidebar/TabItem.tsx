import { memo, useEffect, useRef, useState } from "react";
import { Loader2, Pencil, Terminal, X } from "lucide-react";
import {
  TabStatus,
  type Tab,
} from "../../../bindings/kitsune.com.br/terminal/internal/session/models";
import { IndicatorState } from "../../../bindings/kitsune.com.br/terminal/internal/tabplugin/models";
import { shortenPath } from "../../utils/format";
import { Tooltip } from "../common/Tooltip";
import { TabIndicatorBadges } from "./TabIndicatorBadges";

interface TabItemProps {
  tab: Tab;
  index: number;
  isActive: boolean;
  collapsed: boolean;
  onSelect: (tabId: string) => void;
  onClose: (tabId: string) => void;
  onRename: (tabId: string, title: string) => void;
}

export const TabItem = memo(function TabItem({
  tab,
  index,
  isActive,
  collapsed,
  onSelect,
  onClose,
  onRename,
}: TabItemProps) {
  const [editing, setEditing] = useState(false);
  const [draftTitle, setDraftTitle] = useState(tab.title);
  const inputRef = useRef<HTMLInputElement>(null);

  useEffect(() => {
    setDraftTitle(tab.title);
  }, [tab.title]);

  useEffect(() => {
    if (editing) {
      inputRef.current?.focus();
      inputRef.current?.select();
    }
  }, [editing]);

  const commitRename = () => {
    const trimmed = draftTitle.trim();
    if (trimmed === "") {
      if (tab.customTitle) {
        onRename(tab.id, "");
      } else {
        setDraftTitle(tab.title);
      }
    } else if (trimmed !== tab.title || !tab.customTitle) {
      onRename(tab.id, trimmed);
    } else {
      setDraftTitle(tab.title);
    }
    setEditing(false);
  };

  const indicator = tab.indicator ?? null;
  const badges = indicator?.badges ?? [];

  const indicatorDetail = indicator?.tooltip || indicator?.summary || null;

  // Rich tooltip shown when hovering the tab title (expanded or collapsed):
  // full title, full working directory and any plugin indicator detail.
  const titleTooltip = (
    <div className="min-w-0">
      <div className="text-[12px] font-medium leading-snug text-slate-100">
        {tab.title}
      </div>
      <div className="mt-1 break-all font-mono text-slate-400">{tab.cwd}</div>
      {indicatorDetail && (
        <div className="mt-2 whitespace-pre-line border-t border-white/[0.08] pt-2">
          {indicatorDetail}
        </div>
      )}
    </div>
  );

  const renderStatusDot = () => {
    if (indicator?.state) {
      switch (indicator.state) {
        case IndicatorState.IndicatorStateWorking:
          return (
            <Loader2 className="w-3.5 h-3.5 text-orange-400 animate-spin shrink-0" />
          );
        case IndicatorState.IndicatorStateAttention:
          return (
            <span className="relative flex w-2.5 h-2.5 shrink-0">
              <span className="animate-ping absolute inline-flex h-full w-full rounded-full bg-amber-400 opacity-75" />
              <span className="relative inline-flex rounded-full w-2.5 h-2.5 bg-amber-400" />
            </span>
          );
        case IndicatorState.IndicatorStateWarning:
          return (
            <span className="w-2 h-2 rounded-full bg-amber-400 animate-pulse shrink-0" />
          );
        case IndicatorState.IndicatorStateError:
          return (
            <span className="w-2 h-2 rounded-full bg-rose-500 shrink-0" />
          );
        case IndicatorState.IndicatorStateIdle:
          return (
            <span className="w-2 h-2 rounded-full bg-emerald-400/85 shrink-0" />
          );
      }
    }

    if (tab.status === TabStatus.TabStatusRunning) {
      return (
        <Loader2 className="w-3.5 h-3.5 text-orange-400 animate-spin shrink-0" />
      );
    }
    if (tab.status === TabStatus.TabStatusStarting) {
      return (
        <span className="w-2 h-2 rounded-full bg-amber-400/80 animate-pulse shrink-0" />
      );
    }
    if (tab.status === TabStatus.TabStatusExited) {
      return <span className="w-2 h-2 rounded-full bg-rose-500 shrink-0" />;
    }
    if (tab.lastExitCode !== null && tab.lastExitCode !== undefined) {
      return (
        <span
          className={`w-2 h-2 rounded-full shrink-0 ${
            tab.lastExitCode === 0 ? "bg-emerald-400/85" : "bg-rose-400"
          }`}
        />
      );
    }
    return <span className="w-2 h-2 rounded-full bg-slate-500/70 shrink-0" />;
  };

  if (collapsed) {
    const isAttention =
      indicator?.state === IndicatorState.IndicatorStateAttention;

    return (
      <Tooltip content={titleTooltip} placement="right">
        <button
          type="button"
          onClick={() => onSelect(tab.id)}
          className={`relative group w-9 h-9 mx-auto flex items-center justify-center rounded-lg border transition-colors ${
            isActive
              ? "bg-orange-500/15 text-orange-300 border-orange-500/40"
              : isAttention
              ? "bg-amber-500/10 text-amber-200 border-amber-400/35 hover:bg-amber-500/15"
              : "border-transparent text-slate-400 hover:bg-white/5 hover:text-slate-200"
          }`}
        >
          <Terminal className="w-4 h-4" />
          {indicator?.collapsedBadge && (
            <span
              className={`absolute -top-1 -right-1 min-w-[15px] h-[15px] px-1 rounded-full text-[9px] font-bold leading-none flex items-center justify-center border border-[#090d12] ${
                isAttention
                  ? "bg-amber-400 text-[#090d12]"
                  : "bg-sky-500 text-white"
              }`}
            >
              {indicator.collapsedBadge}
            </span>
          )}
          <span className="absolute -bottom-0.5 -right-0.5 flex items-center justify-center">
            {renderStatusDot()}
          </span>
        </button>
      </Tooltip>
    );
  }

  return (
    <div
      onClick={() => onSelect(tab.id)}
      onDoubleClick={() => setEditing(true)}
      className={`group relative flex items-start gap-2.5 px-2.5 py-2 rounded-lg border cursor-pointer transition-colors select-none ${
        isActive
          ? "bg-[#161d27] text-slate-100 border-orange-500/35 shadow-sm"
          : indicator?.state === IndicatorState.IndicatorStateAttention
          ? "bg-amber-500/[0.06] text-slate-200 border-amber-400/25 hover:bg-amber-500/[0.1]"
          : "border-transparent text-slate-400 hover:bg-white/[0.04] hover:text-slate-200"
      }`}
    >
      {/* Active left indicator */}
      {isActive && (
        <span className="absolute left-0 top-2 bottom-2 w-[3px] rounded-r-full bg-orange-400" />
      )}

      <div className="w-4 h-4 mt-0.5 flex items-center justify-center shrink-0">
        {renderStatusDot()}
      </div>

      <div className="min-w-0 flex-1">
        {editing ? (
          <input
            ref={inputRef}
            value={draftTitle}
            onChange={(e) => setDraftTitle(e.target.value)}
            onBlur={commitRename}
            onKeyDown={(e) => {
              if (e.key === "Enter") {
                e.preventDefault();
                commitRename();
              } else if (e.key === "Escape") {
                setDraftTitle(tab.title);
                setEditing(false);
              }
            }}
            onClick={(e) => e.stopPropagation()}
            placeholder={tab.customTitle ? "Empty to reset auto" : "Custom tab name"}
            className="w-full bg-[#0d1117] text-slate-100 placeholder:text-slate-500 text-[13px] font-medium px-1.5 py-0.5 rounded border border-orange-500/50 outline-none"
          />
        ) : (
          <Tooltip content={titleTooltip} placement="right">
            <div>
              <div className="text-[13px] font-medium leading-tight truncate">
                {tab.title}
              </div>
              <div className="text-[11px] font-mono text-slate-500 truncate mt-0.5">
                {shortenPath(tab.cwd)}
              </div>
            </div>
          </Tooltip>
        )}
        {badges.length > 0 && (
          <TabIndicatorBadges
            badges={badges}
            fallbackTooltip={indicator?.tooltip}
          />
        )}
      </div>

      {/* Shortcut badge / hover actions */}
      <div className="flex items-center gap-0.5 shrink-0 mt-0.5">
        {!editing && index < 9 && (
          <span className="text-[10px] font-mono text-slate-600 group-hover:hidden px-1">
            ⌘{index + 1}
          </span>
        )}
        {!editing && (
          <Tooltip content="Rename tab" placement="right">
            <button
              type="button"
              onClick={(e) => {
                e.stopPropagation();
                setEditing(true);
              }}
              className="hidden group-hover:flex p-1 rounded hover:bg-white/10 text-slate-400 hover:text-slate-200 transition-colors"
            >
              <Pencil className="w-3 h-3" />
            </button>
          </Tooltip>
        )}
        <Tooltip content="Close tab (⌘W)" placement="right">
          <button
            type="button"
            onClick={(e) => {
              e.stopPropagation();
              onClose(tab.id);
            }}
            className="hidden group-hover:flex p-1 rounded hover:bg-rose-500/20 text-slate-400 hover:text-rose-300 transition-colors"
          >
            <X className="w-3 h-3" />
          </button>
        </Tooltip>
      </div>
    </div>
  );
});
