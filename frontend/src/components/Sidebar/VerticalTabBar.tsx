import { PanelLeftClose, PanelLeftOpen, Plus } from "lucide-react";
import { useTerminalStore } from "../../store/terminalStore";
import { KitsuneLogo } from "../common/KitsuneLogo";
import { Tooltip } from "../common/Tooltip";
import { TabItem } from "./TabItem";

export function VerticalTabBar() {
  const tabs = useTerminalStore((s) => s.tabs);
  const activeTabId = useTerminalStore((s) => s.activeTabId);
  const collapsed = useTerminalStore((s) => s.sidebarCollapsed);
  const createTab = useTerminalStore((s) => s.createTab);
  const closeTab = useTerminalStore((s) => s.closeTab);
  const setActiveTab = useTerminalStore((s) => s.setActiveTab);
  const renameTab = useTerminalStore((s) => s.renameTab);
  const toggleSidebar = useTerminalStore((s) => s.toggleSidebar);

  return (
    <aside
      className={`h-full flex flex-col bg-[#090d12] border-r border-white/[0.06] shrink-0 transition-[width] duration-150 ${
        collapsed ? "w-[56px]" : "w-[232px]"
      }`}
    >
      {/* Sidebar Header: Sessions label + Collapse toggle */}
      <div
        className={`h-10 shrink-0 px-2.5 border-b border-white/[0.06] flex items-center ${
          collapsed ? "justify-center" : "justify-between"
        }`}
      >
        {!collapsed && (
          <div className="px-1 text-[10px] font-semibold uppercase tracking-wider text-slate-500 truncate select-none">
            Sessions ({tabs.length})
          </div>
        )}
        <Tooltip
          content={collapsed ? "Expand sidebar (⌘B)" : "Collapse sidebar (⌘B)"}
          placement="right"
        >
          <button
            type="button"
            onClick={toggleSidebar}
            className="p-1.5 rounded-md text-slate-400 hover:text-slate-100 hover:bg-white/[0.06] transition-colors shrink-0"
          >
            {collapsed ? (
              <PanelLeftOpen className="w-4 h-4" />
            ) : (
              <PanelLeftClose className="w-4 h-4" />
            )}
          </button>
        </Tooltip>
      </div>

      {/* New Tab Button */}
      <div className="px-2.5 py-2.5 flex items-center justify-center shrink-0">
        <Tooltip
          content="New vertical tab (⌘T)"
          placement="right"
          disabled={!collapsed}
        >
          <button
            type="button"
            onClick={() => void createTab()}
            className={`flex items-center rounded-md text-xs font-medium transition-colors ${
              collapsed
                ? "w-9 h-9 justify-center bg-white/[0.05] hover:bg-orange-500/20 text-slate-300 hover:text-orange-200"
                : "w-full h-9 px-2.5 justify-between bg-white/[0.05] hover:bg-orange-500/20 text-slate-300 hover:text-orange-200 border border-white/[0.06]"
            }`}
          >
            <span className="flex items-center gap-1.5">
              <Plus className="w-3.5 h-3.5" />
              {!collapsed && <span>New Tab</span>}
            </span>
            {!collapsed && (
              <span className="text-[10px] font-mono text-slate-500">⌘T</span>
            )}
          </button>
        </Tooltip>
      </div>

      {/* Vertical Tab List */}
      <div className="flex-1 overflow-y-auto px-2 pt-1 pb-3 space-y-1">
        {tabs.map((tab, idx) => (
          <TabItem
            key={tab.id}
            tab={tab}
            index={idx}
            isActive={tab.id === activeTabId}
            collapsed={collapsed}
            onSelect={setActiveTab}
            onClose={closeTab}
            onRename={renameTab}
          />
        ))}
      </div>

      {/* Shortcut hints (expanded only) */}
      {!collapsed && (
        <div className="px-3.5 pb-2 text-[10px] text-slate-500 flex items-center justify-between select-none shrink-0">
          <span>⌘T New tab</span>
          <span>⌘K Clear</span>
        </div>
      )}

      {/* Footer: Brand logo */}
      <Tooltip
        content="Kitsune Terminal"
        placement="right"
        disabled={!collapsed}
      >
        <div
          className={`h-10 shrink-0 border-t border-white/[0.06] flex items-center select-none ${
            collapsed ? "justify-center" : "px-3.5 gap-2"
          }`}
        >
          <div className="w-6 h-6 rounded-lg bg-gradient-to-br from-[#ff7847] via-[#ff5722] to-[#d84315] flex items-center justify-center shadow-sm shadow-orange-500/25 shrink-0">
            <KitsuneLogo className="w-3.5 h-4 text-white" />
          </div>
          {!collapsed && (
            <span className="text-[13px] font-semibold tracking-tight text-slate-100 truncate">
              Kitsune Terminal
            </span>
          )}
        </div>
      </Tooltip>
    </aside>
  );
}
