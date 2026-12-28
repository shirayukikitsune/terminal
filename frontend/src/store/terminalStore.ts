import { create } from "zustand";
import * as TerminalService from "../../bindings/kitsune.com.br/terminal/services/terminalservice";
import {
  BlockStatus,
  type Block,
  type BlockCreatedEvent,
  type BlockUpdatedEvent,
  type Tab,
  type TabIndicatorEvent,
  type TabUpdatedEvent,
} from "../../bindings/kitsune.com.br/terminal/internal/session/models";
import { ptyBus } from "./ptyBus";
import { terminalRegistry } from "./terminalRegistry";

interface TerminalStore {
  tabs: Tab[];
  activeTabId: string;
  sidebarCollapsed: boolean;
  loading: boolean;
  error: string | null;
  drafts: Record<string, string>;

  // Actions
  hydrate: () => Promise<void>;
  createTab: (title?: string, cwd?: string) => Promise<void>;
  closeTab: (tabId: string) => Promise<void>;
  setActiveTab: (tabId: string) => Promise<void>;
  renameTab: (tabId: string, title: string) => Promise<void>;
  restartTab: (tabId: string) => Promise<void>;
  runCommand: (tabId: string, command: string) => Promise<void>;
  sendInterrupt: (tabId: string) => Promise<void>;
  toggleBlockCollapsed: (tabId: string, blockId: string) => Promise<void>;
  setAllBlocksCollapsed: (tabId: string, collapsed: boolean) => Promise<void>;
  deleteBlock: (tabId: string, blockId: string) => Promise<void>;
  clearTabBlocks: (tabId: string) => Promise<void>;
  setDraft: (tabId: string, value: string) => void;
  toggleSidebar: () => void;
  clearError: () => void;

  // Event reducers
  onBlockCreated: (ev: BlockCreatedEvent) => void;
  onBlockUpdated: (ev: BlockUpdatedEvent) => void;
  onTabUpdated: (ev: TabUpdatedEvent) => void;
  onTabIndicator: (ev: TabIndicatorEvent) => void;
}

function normalizeTab(t: Tab): Tab {
  return {
    ...t,
    blocks: t.blocks ?? [],
  };
}

export const useTerminalStore = create<TerminalStore>((set, get) => ({
  tabs: [],
  activeTabId: "",
  sidebarCollapsed: false,
  loading: true,
  error: null,
  drafts: {},

  hydrate: async () => {
    try {
      const ws = await TerminalService.GetWorkspace();
      const tabs = (ws.tabs ?? []).map(normalizeTab);
      const activeTabId = ws.activeTabId || tabs[0]?.id || "";
      set({ tabs, activeTabId, loading: false, error: null });
    } catch (err) {
      set({
        loading: false,
        error: err instanceof Error ? err.message : String(err),
      });
    }
  },

  createTab: async (title = "", cwd = "") => {
    try {
      const tab = normalizeTab(await TerminalService.CreateTab(title, cwd));
      set((state) => ({
        tabs: [
          ...state.tabs.map((t) => ({ ...t, isActive: false })),
          { ...tab, isActive: true },
        ],
        activeTabId: tab.id,
        error: null,
      }));
    } catch (err) {
      set({ error: err instanceof Error ? err.message : String(err) });
    }
  },

  closeTab: async (tabId: string) => {
    try {
      const ws = await TerminalService.CloseTab(tabId);
      terminalRegistry.disposeTab(tabId);
      const tabs = (ws.tabs ?? []).map(normalizeTab);
      const activeTabId = ws.activeTabId || tabs[0]?.id || "";
      set((state) => {
        const nextDrafts = { ...state.drafts };
        delete nextDrafts[tabId];
        return { tabs, activeTabId, drafts: nextDrafts, error: null };
      });
    } catch (err) {
      set({ error: err instanceof Error ? err.message : String(err) });
    }
  },

  setActiveTab: async (tabId: string) => {
    set((state) => ({
      activeTabId: tabId,
      tabs: state.tabs.map((t) => ({ ...t, isActive: t.id === tabId })),
    }));
    try {
      await TerminalService.SetActiveTab(tabId);
    } catch (err) {
      set({ error: err instanceof Error ? err.message : String(err) });
    }
  },

  renameTab: async (tabId: string, title: string) => {
    const trimmed = title.trim();
    if (trimmed) {
      set((state) => ({
        tabs: state.tabs.map((t) =>
          t.id === tabId ? { ...t, title: trimmed, customTitle: true } : t
        ),
      }));
    }
    try {
      await TerminalService.RenameTab(tabId, trimmed);
    } catch (err) {
      set({ error: err instanceof Error ? err.message : String(err) });
    }
  },

  restartTab: async (tabId: string) => {
    try {
      await TerminalService.RestartTab(tabId);
      // The old shell (and any running block's terminal) is gone; tear the
      // live xterm down so it does not linger parked with dead content.
      terminalRegistry.disposeTab(tabId);
    } catch (err) {
      set({ error: err instanceof Error ? err.message : String(err) });
    }
  },

  runCommand: async (tabId: string, command: string) => {
    if (!command.trim()) return;
    try {
      await TerminalService.RunCommand(tabId, command);
      set((state) => ({
        drafts: { ...state.drafts, [tabId]: "" },
        error: null,
      }));
    } catch (err) {
      set({ error: err instanceof Error ? err.message : String(err) });
    }
  },

  sendInterrupt: async (tabId: string) => {
    try {
      await TerminalService.SendInterrupt(tabId);
    } catch (err) {
      set({ error: err instanceof Error ? err.message : String(err) });
    }
  },

  toggleBlockCollapsed: async (tabId: string, blockId: string) => {
    const tab = get().tabs.find((t) => t.id === tabId);
    const block = tab?.blocks?.find((b) => b.id === blockId);
    if (!block || block.status !== BlockStatus.BlockStatusFinished) return;

    const nextCollapsed = !block.isCollapsed;
    set((state) => ({
      tabs: state.tabs.map((t) =>
        t.id !== tabId
          ? t
          : {
              ...t,
              blocks: (t.blocks ?? []).map((b) =>
                b.id === blockId ? { ...b, isCollapsed: nextCollapsed } : b
              ),
            }
      ),
    }));

    try {
      await TerminalService.ToggleBlockCollapsed(tabId, blockId, nextCollapsed);
    } catch (err) {
      set({ error: err instanceof Error ? err.message : String(err) });
    }
  },

  setAllBlocksCollapsed: async (tabId: string, collapsed: boolean) => {
    set((state) => ({
      tabs: state.tabs.map((t) =>
        t.id !== tabId
          ? t
          : {
              ...t,
              blocks: (t.blocks ?? []).map((b) =>
                b.status === BlockStatus.BlockStatusFinished
                  ? { ...b, isCollapsed: collapsed }
                  : b
              ),
            }
      ),
    }));

    try {
      await TerminalService.SetAllBlocksCollapsed(tabId, collapsed);
    } catch (err) {
      set({ error: err instanceof Error ? err.message : String(err) });
    }
  },

  deleteBlock: async (tabId: string, blockId: string) => {
    set((state) => ({
      tabs: state.tabs.map((t) =>
        t.id !== tabId
          ? t
          : {
              ...t,
              blocks: (t.blocks ?? []).filter((b) => b.id !== blockId),
            }
      ),
    }));

    try {
      await TerminalService.DeleteBlock(tabId, blockId);
    } catch (err) {
      set({ error: err instanceof Error ? err.message : String(err) });
    }
  },

  clearTabBlocks: async (tabId: string) => {
    set((state) => ({
      tabs: state.tabs.map((t) =>
        t.id !== tabId
          ? t
          : {
              ...t,
              blocks: (t.blocks ?? []).filter(
                (b) => b.status !== BlockStatus.BlockStatusFinished
              ),
            }
      ),
    }));

    try {
      await TerminalService.ClearTabBlocks(tabId);
    } catch (err) {
      set({ error: err instanceof Error ? err.message : String(err) });
    }
  },

  setDraft: (tabId: string, value: string) => {
    set((state) => ({
      drafts: { ...state.drafts, [tabId]: value },
    }));
  },

  toggleSidebar: () => {
    set((state) => ({ sidebarCollapsed: !state.sidebarCollapsed }));
  },

  clearError: () => set({ error: null }),

  onBlockCreated: (ev: BlockCreatedEvent) => {
    set((state) => ({
      tabs: state.tabs.map((t) => {
        if (t.id !== ev.tabId) return t;
        const blocks = t.blocks ?? [];
        if (blocks.some((b) => b.id === ev.block.id)) {
          return t;
        }
        return { ...t, blocks: [...blocks, ev.block] };
      }),
    }));
  },

  onBlockUpdated: (ev: BlockUpdatedEvent) => {
    if (ev.block.status === BlockStatus.BlockStatusFinished) {
      ptyBus.clearBlock(ev.tabId, ev.block.id);
      // The block renders static AnsiOutput now; its live terminal is dead.
      terminalRegistry.dispose(ev.tabId, ev.block.id);
    }
    set((state) => ({
      tabs: state.tabs.map((t) => {
        if (t.id !== ev.tabId) return t;
        const blocks = t.blocks ?? [];
        const exists = blocks.some((b) => b.id === ev.block.id);
        const nextBlocks: Block[] = exists
          ? blocks.map((b) => (b.id === ev.block.id ? { ...b, ...ev.block } : b))
          : [...blocks, ev.block];
        return { ...t, blocks: nextBlocks };
      }),
    }));
  },

  onTabUpdated: (ev: TabUpdatedEvent) => {
    set((state) => ({
      tabs: state.tabs.map((t) =>
        t.id !== ev.tabId
          ? t
          : {
              ...t,
              title: ev.title,
              customTitle: ev.customTitle,
              cwd: ev.cwd,
              status: ev.status,
              altScreen: ev.altScreen,
              lastExitCode: ev.lastExitCode,
              program: ev.program,
            }
      ),
    }));
  },

  onTabIndicator: (ev: TabIndicatorEvent) => {
    set((state) => ({
      tabs: state.tabs.map((t) =>
        t.id !== ev.tabId
          ? t
          : {
              ...t,
              indicator: ev.indicator ?? null,
            }
      ),
    }));
  },
}));
