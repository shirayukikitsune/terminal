import { useEffect, useRef, useState } from "react";
import { Loader2, Pencil, Terminal, X } from "lucide-react";
import {
  TabStatus,
  type Tab,
} from "../../../bindings/kitsune.com.br/terminal/internal/session/models";
import { shortenPath } from "../../utils/format";

interface TabItemProps {
  tab: Tab;
  index: number;
  isActive: boolean;
  collapsed: boolean;
  onSelect: () => void;
  onClose: () => void;
  onRename: (title: string) => void;
}

export function TabItem({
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
        onRename("");
      } else {
        setDraftTitle(tab.title);
      }
    } else if (trimmed !== tab.title || !tab.customTitle) {
      onRename(trimmed);
    } else {
      setDraftTitle(tab.title);
    }
    setEditing(false);
  };

  const renderStatusDot = () => {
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
    return (
      <button
        type="button"
        onClick={onSelect}
        title={`${tab.title} — ${tab.cwd}`}
        className={`relative group w-9 h-9 mx-auto flex items-center justify-center rounded-lg border transition-colors ${
          isActive
            ? "bg-orange-500/15 text-orange-300 border-orange-500/40"
            : "border-transparent text-slate-400 hover:bg-white/5 hover:text-slate-200"
        }`}
      >
        <Terminal className="w-4 h-4" />
        <span className="absolute -bottom-0.5 -right-0.5 flex items-center justify-center">
          {renderStatusDot()}
        </span>
      </button>
    );
  }

  return (
    <div
      onClick={onSelect}
      onDoubleClick={() => setEditing(true)}
      className={`group relative flex items-center gap-2.5 px-2.5 py-2 rounded-lg border cursor-pointer transition-colors select-none ${
        isActive
          ? "bg-[#161d27] text-slate-100 border-orange-500/35 shadow-sm"
          : "border-transparent text-slate-400 hover:bg-white/[0.04] hover:text-slate-200"
      }`}
    >
      {/* Active left indicator */}
      {isActive && (
        <span className="absolute left-0 top-2 bottom-2 w-[3px] rounded-r-full bg-orange-400" />
      )}

      <div className="w-4 flex items-center justify-center shrink-0">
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
          <div className="text-[13px] font-medium leading-tight truncate">
            {tab.title}
          </div>
        )}
        <div
          className="text-[11px] font-mono text-slate-500 truncate mt-0.5"
          title={tab.cwd}
        >
          {shortenPath(tab.cwd)}
        </div>
      </div>

      {/* Shortcut badge / hover actions */}
      <div className="flex items-center gap-0.5 shrink-0">
        {!editing && index < 9 && (
          <span className="text-[10px] font-mono text-slate-600 group-hover:hidden px-1">
            ⌘{index + 1}
          </span>
        )}
        {!editing && (
          <button
            type="button"
            title="Rename tab"
            onClick={(e) => {
              e.stopPropagation();
              setEditing(true);
            }}
            className="hidden group-hover:flex p-1 rounded hover:bg-white/10 text-slate-400 hover:text-slate-200 transition-colors"
          >
            <Pencil className="w-3 h-3" />
          </button>
        )}
        <button
          type="button"
          title="Close tab (⌘W)"
          onClick={(e) => {
            e.stopPropagation();
            onClose();
          }}
          className="hidden group-hover:flex p-1 rounded hover:bg-rose-500/20 text-slate-400 hover:text-rose-300 transition-colors"
        >
          <X className="w-3 h-3" />
        </button>
      </div>
    </div>
  );
}
