import { useEffect } from "react";
import { Window } from "@wailsio/runtime";
import { AlertCircle, X } from "lucide-react";
import { KitsuneLogo } from "./components/common/KitsuneLogo";
import { VerticalTabBar } from "./components/Sidebar/VerticalTabBar";
import { TabWorkspace } from "./components/Workspace/TabWorkspace";
import { useKeyboardShortcuts } from "./hooks/useKeyboardShortcuts";
import { useWailsEvents } from "./hooks/useWailsEvents";
import { useTerminalStore } from "./store/terminalStore";

export default function App() {
  const tabs = useTerminalStore((s) => s.tabs);
  const activeTabId = useTerminalStore((s) => s.activeTabId);
  const loading = useTerminalStore((s) => s.loading);
  const error = useTerminalStore((s) => s.error);
  const hydrate = useTerminalStore((s) => s.hydrate);
  const clearError = useTerminalStore((s) => s.clearError);

  useWailsEvents();
  useKeyboardShortcuts();

  useEffect(() => {
    void hydrate();
  }, [hydrate]);

  const activeTab = tabs.find((t) => t.id === activeTabId) ?? tabs[0];

  useEffect(() => {
    const title = activeTab
      ? `Kitsune Terminal - ${activeTab.title}`
      : "Kitsune Terminal";
    document.title = title;
    void Window.SetTitle(title);
  }, [activeTab?.title]);

  if (loading) {
    return (
      <div className="h-screen w-screen flex flex-col items-center justify-center bg-[#0d1117] text-slate-400 gap-3 text-sm">
        <KitsuneLogo className="w-8 h-11 text-[#ff5722] animate-pulse" />
        <span>Starting Kitsune Terminal…</span>
      </div>
    );
  }

  return (
    <div className="h-screen w-screen flex overflow-hidden bg-[#0d1117] text-slate-200">
      <VerticalTabBar />

      {activeTab ? (
        <TabWorkspace tab={activeTab} />
      ) : (
        <div className="flex-1 flex items-center justify-center text-slate-500 text-sm">
          No open tabs
        </div>
      )}

      {/* Non-intrusive Error Toast */}
      {error && (
        <div className="fixed bottom-4 right-4 z-50 max-w-md flex items-center gap-2.5 px-3.5 py-2.5 rounded-xl bg-rose-950/95 border border-rose-500/40 text-rose-100 text-xs shadow-2xl">
          <AlertCircle className="w-4 h-4 text-rose-400 shrink-0" />
          <span className="flex-1 break-words">{error}</span>
          <button
            type="button"
            onClick={clearError}
            className="p-0.5 rounded hover:bg-white/10 text-rose-300"
          >
            <X className="w-3.5 h-3.5" />
          </button>
        </div>
      )}
    </div>
  );
}
