import { PanelLeftClose, PanelLeftOpen, Plus } from "lucide-react";
import { useTerminalStore } from "../../store/terminalStore";
import { KitsuneLogo } from "../common/KitsuneLogo";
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
      {/* Sidebar Header: Brand + Collapse toggle */}
      <div
        className={`h-10 shrink-0 px-2.5 border-b border-white/[0.06] flex items-center ${
          collapsed ? "justify-center" : "justify-between"
        }`}
      >
        {!collapsed && (
          <div className="flex items-center gap-2 px-1 min-w-0">
            <div className="w-6 h-6 rounded-lg bg-gradient-to-br from-[#ff7847] via-[#ff5722] to-[#d84315] flex items-center justify-center shadow-sm shadow-orange-500/25 shrink-0">
              <KitsuneLogo className="w-3.5 h-4 text-white" />
            </div>
            <span className="text-[13px] font-semibold tracking-tight text-slate-100 truncate">
              Kitsune
            </span>
          </div>
        )}
        <button
          type="button"
          onClick={toggleSidebar}
          title={collapsed ? "Expand sidebar (⌘B)" : "Collapse sidebar (⌘B)"}
          className="p-1.5 rounded-md text-slate-400 hover:text-slate-100 hover:bg-white/[0.06] transition-colors shrink-0"
        >
          {collapsed ? (
            <PanelLeftOpen className="w-4 h-4" />
          ) : (
            <PanelLeftClose className="w-4 h-4" />
          )}
        </button>
      </div>

      {/* New Tab Button */}
      <div
        className={`px-2.5 py-2.5 flex items-center ${
          collapsed ? "justify-center" : "justify-between"
        }`}
      >
        {!collapsed && (
          <div className="px-1 text-[10px] font-semibold uppercase tracking-wider text-slate-500">
            Sessions ({tabs.length})
          </div>
        )}
        <button
          type="button"
          onClick={() => void createTab()}
          title="New vertical tab (⌘T)"
          className={`flex items-center justify-center gap-1 rounded-md text-xs font-medium transition-colors ${
            collapsed
              ? "w-9 h-9 bg-white/[0.05] hover:bg-orange-500/20 text-slate-300 hover:text-orange-200"
              : "px-2 py-1 bg-white/[0.05] hover:bg-orange-500/20 text-slate-300 hover:text-orange-200 border border-white/[0.06]"
          }`}
        >
          <Plus className="w-3.5 h-3.5" />
          {!collapsed && <span>New</span>}
        </button>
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
            onSelect={() => void setActiveTab(tab.id)}
            onClose={() => void closeTab(tab.id)}
            onRename={(title) => void renameTab(tab.id, title)}
          />
        ))}
      </div>

      {/* Footer shortcut hint */}
      {!collapsed && (
        <div className="px-3 py-2 border-t border-white/[0.05] text-[10px] text-slate-500 flex items-center justify-between select-none">
          <span>⌘T New tab</span>
          <span>⌘K Clear</span>
        </div>
      )}
    </aside>
  );
}
