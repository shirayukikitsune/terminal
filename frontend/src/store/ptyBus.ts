type OutputListener = (blockId: string, data: string) => void;

const MAX_REPLAY_BYTES = 128 * 1024;

class PtyOutputBus {
  private listeners = new Map<string, Set<OutputListener>>();
  private replay = new Map<string, { blockId: string; chunks: string[]; size: number }>();

  emit(tabId: string, blockId: string, data: string): void {
    // Buffer chunks for the currently running block in case ActiveTerminal mounts right after.
    let entry = this.replay.get(tabId);
    if (!entry || entry.blockId !== blockId) {
      entry = { blockId, chunks: [], size: 0 };
      this.replay.set(tabId, entry);
    }
    if (entry.size < MAX_REPLAY_BYTES) {
      entry.chunks.push(data);
      entry.size += data.length;
    }

    const subs = this.listeners.get(tabId);
    if (subs) {
      for (const fn of subs) {
        fn(blockId, data);
      }
    }
  }

  subscribe(tabId: string, blockId: string, listener: OutputListener): () => void {
    let subs = this.listeners.get(tabId);
    if (!subs) {
      subs = new Set();
      this.listeners.set(tabId, subs);
    }
    subs.add(listener);

    // Replay buffered chunks for this active block immediately.
    const entry = this.replay.get(tabId);
    if (entry && entry.blockId === blockId && entry.chunks.length > 0) {
      listener(blockId, entry.chunks.join(""));
    }

    return () => {
      const current = this.listeners.get(tabId);
      if (current) {
        current.delete(listener);
        if (current.size === 0) {
          this.listeners.delete(tabId);
        }
      }
    };
  }

  clearBlock(tabId: string, blockId: string): void {
    const entry = this.replay.get(tabId);
    if (entry && entry.blockId === blockId) {
      this.replay.delete(tabId);
    }
  }
}

export const ptyBus = new PtyOutputBus();
