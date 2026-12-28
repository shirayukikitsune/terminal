import type { Terminal as XTerm } from "@xterm/xterm";
import type { FitAddon } from "@xterm/addon-fit";
import { ptyBus } from "./ptyBus";

// Size of the off-screen parking host. Parked terminals keep real
// dimensions so their renderers never observe a 0x0 element.
const HOST_WIDTH_PX = 800;
const HOST_HEIGHT_PX = 600;

export interface TerminalEntry {
  term: XTerm;
  fitAddon: FitAddon;
  // Last rows/cols sent to the PTY. Lives on the entry (not the component)
  // so it survives tab switches and re-attaches never emit spurious
  // same-size resizes (which the kernel ignores anyway — no SIGWINCH).
  lastSize: { rows: number; cols: number };
  disposed: boolean;
}

// TerminalFactory builds a fully configured terminal (options, addons,
// input/wheel handlers) exactly once per (tabId, blockId). The registry
// owns opening, subscriptions, and disposal.
export type TerminalFactory = () => { term: XTerm; fitAddon: FitAddon };

let hiddenHost: HTMLDivElement | null = null;

function getHiddenHost(): HTMLDivElement {
  if (hiddenHost === null) {
    const host = document.createElement("div");
    host.setAttribute("aria-hidden", "true");
    host.style.position = "fixed";
    host.style.left = "-9999px";
    host.style.top = "0";
    host.style.width = `${HOST_WIDTH_PX}px`;
    host.style.height = `${HOST_HEIGHT_PX}px`;
    host.style.overflow = "hidden";
    host.style.pointerEvents = "none";
    document.body.appendChild(host);
    hiddenHost = host;
  }
  return hiddenHost;
}

// TerminalRegistry keeps one xterm instance alive per (tabId, blockId) of a
// RUNNING block. ActiveTerminal re-attaches the same instance when its tab
// becomes active again, so interactive TUI screens (alternate buffer, mouse
// tracking, application cursor keys, scrollback) survive tab switches
// instead of being destroyed and lossily rebuilt from the ptyBus replay
// tail — which cannot reconstruct a TUI screen because full-screen apps
// paint with absolute cursor positioning and incremental cell diffs that
// assume a prior screen state.
//
// Entries are disposed when the block finishes, the tab closes, or the tab
// restarts — never on plain React unmount. While a tab is inactive its
// terminal is parked in the off-screen host and keeps parsing output, so
// the buffer is always current when the user switches back.
class TerminalRegistry {
  private entries = new Map<string, TerminalEntry>();
  private unsubscribers = new Map<string, () => void>();

  private key(tabId: string, blockId: string): string {
    // UUIDs contain no ':', so this is unambiguous.
    return `${tabId}:${blockId}`;
  }

  acquire(
    tabId: string,
    blockId: string,
    container: HTMLElement,
    factory: TerminalFactory
  ): TerminalEntry {
    const key = this.key(tabId, blockId);
    let entry = this.entries.get(key);
    if (!entry || entry.disposed) {
      const { term, fitAddon } = factory();
      term.open(container);
      const fresh: TerminalEntry = {
        term,
        fitAddon,
        lastSize: { rows: 0, cols: 0 },
        disposed: false,
      };
      this.entries.set(key, fresh);

      // Registry-owned subscription: output keeps flowing into the terminal
      // for its whole lifetime, including while parked. On first mount this
      // also replays ptyBus's buffered tail into the fresh terminal.
      const unsub = ptyBus.subscribe(tabId, blockId, (incomingBlockId, data) => {
        if (!fresh.disposed && incomingBlockId === blockId) {
          fresh.term.write(data);
        }
      });
      this.unsubscribers.set(key, unsub);

      entry = fresh;
    } else {
      // Re-attach the parked terminal into this mount's container.
      if (entry.term.element && entry.term.element.parentElement !== container) {
        container.appendChild(entry.term.element);
      }
      // The canvas should already be current (the renderer runs while
      // parked), but force a full repaint in case anything was skipped.
      try {
        entry.term.refresh(0, entry.term.rows - 1);
      } catch {
        // Terminal raced with disposal; its element is gone anyway.
      }
    }
    return entry;
  }

  // release parks a terminal in the off-screen host without disposing it.
  // Callers must not use the entry afterwards; re-acquire instead.
  release(entry: TerminalEntry): void {
    if (entry.disposed) return;
    const element = entry.term.element;
    if (element) {
      getHiddenHost().appendChild(element);
    }
  }

  // dispose tears down the terminal of a finished block.
  dispose(tabId: string, blockId: string): void {
    const key = this.key(tabId, blockId);
    const entry = this.entries.get(key);
    if (entry) {
      this.teardown(key, entry);
    }
  }

  // disposeTab tears down every live terminal of a closed or restarted tab.
  disposeTab(tabId: string): void {
    const prefix = `${tabId}:`;
    for (const key of Array.from(this.entries.keys())) {
      if (key.startsWith(prefix)) {
        const entry = this.entries.get(key);
        if (entry) {
          this.teardown(key, entry);
        }
      }
    }
  }

  private teardown(key: string, entry: TerminalEntry): void {
    entry.disposed = true;
    this.entries.delete(key);
    const unsub = this.unsubscribers.get(key);
    if (unsub) {
      unsub();
      this.unsubscribers.delete(key);
    }
    // term.dispose() unloads loaded addons (fit, webgl, ...) and removes
    // its element from the DOM.
    entry.term.dispose();
  }
}

export const terminalRegistry = new TerminalRegistry();
