import { useEffect } from "react";
import { useTerminalStore } from "../store/terminalStore";

export function useKeyboardShortcuts(): void {
  useEffect(() => {
    const onKeyDown = (e: KeyboardEvent) => {
      const isMod = e.metaKey || (e.ctrlKey && e.shiftKey);
      if (!e.metaKey) return;

      const state = useTerminalStore.getState();
      const { tabs, activeTabId } = state;

      // Cmd+T: New vertical tab
      if (!e.shiftKey && e.key.toLowerCase() === "t") {
        e.preventDefault();
        void state.createTab();
        return;
      }

      // Cmd+W: Close active tab
      if (!e.shiftKey && e.key.toLowerCase() === "w") {
        e.preventDefault();
        if (activeTabId) {
          void state.closeTab(activeTabId);
        }
        return;
      }

      // Cmd+B: Toggle vertical tab sidebar
      if (!e.shiftKey && e.key.toLowerCase() === "b") {
        e.preventDefault();
        state.toggleSidebar();
        return;
      }

      // Cmd+K: Clear finished blocks in active tab
      if (!e.shiftKey && e.key.toLowerCase() === "k") {
        e.preventDefault();
        if (activeTabId) {
          void state.clearTabBlocks(activeTabId);
        }
        return;
      }

      // Cmd+1..9: Switch to vertical tab N
      if (!e.shiftKey && e.key >= "1" && e.key <= "9") {
        const idx = Number.parseInt(e.key, 10) - 1;
        if (idx >= 0 && idx < tabs.length) {
          e.preventDefault();
          void state.setActiveTab(tabs[idx].id);
        }
        return;
      }

      // Cmd+Shift+[ or ]: Previous / next tab
      if (isMod && (e.key === "[" || e.key === "{" || e.key === "]" || e.key === "}")) {
        if (tabs.length < 2) return;
        e.preventDefault();
        const curIdx = tabs.findIndex((t) => t.id === activeTabId);
        if (curIdx < 0) return;
        const delta = e.key === "[" || e.key === "{" ? -1 : 1;
        const nextIdx = (curIdx + delta + tabs.length) % tabs.length;
        void state.setActiveTab(tabs[nextIdx].id);
      }
    };

    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, []);
}
