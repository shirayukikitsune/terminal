import * as TerminalService from "../../bindings/kitsune.com.br/terminal/services/terminalservice";

export type PtyChunk = string | Uint8Array;
type OutputListener = (blockId: string, data: PtyChunk) => void;

const MAX_REPLAY_BYTES = 128 * 1024;

// Binary WebSocket frame tags (must match internal/session/pty_stream.go).
const FRAME_PTY_OUTPUT = 0x01;
const FRAME_PTY_INPUT = 0x02;
const FRAME_PTY_RESIZE = 0x03;

const textEncoder = new TextEncoder();
const textDecoder = new TextDecoder();

class PtyOutputBus {
  private listeners = new Map<string, Set<OutputListener>>();
  private replay = new Map<
    string,
    { blockId: string; chunks: PtyChunk[]; size: number }
  >();

  private ws: WebSocket | null = null;
  private wsUrl: string | null = null;
  private connecting = false;
  private reconnectTimer: number | null = null;
  private reconnectDelayMs = 250;

  // Serialized fallback queue used only when the WebSocket is not yet open.
  private fallbackQueues = new Map<string, string[]>();
  private fallbackFlushing = new Set<string>();

  ensureConnected(): void {
    if (
      this.connecting ||
      (this.ws &&
        (this.ws.readyState === WebSocket.OPEN ||
          this.ws.readyState === WebSocket.CONNECTING))
    ) {
      return;
    }

    if (this.reconnectTimer !== null) {
      window.clearTimeout(this.reconnectTimer);
      this.reconnectTimer = null;
    }

    this.connecting = true;
    void this.openWebSocket();
  }

  private async openWebSocket(): Promise<void> {
    try {
      if (!this.wsUrl) {
        const url = await TerminalService.GetPtyStreamURL();
        if (!url) {
          this.connecting = false;
          return;
        }
        this.wsUrl = url;
      }

      const ws = new WebSocket(this.wsUrl);
      ws.binaryType = "arraybuffer";
      this.ws = ws;

      ws.onopen = () => {
        this.connecting = false;
        this.reconnectDelayMs = 250;
      };

      ws.onmessage = (ev: MessageEvent) => {
        if (!(ev.data instanceof ArrayBuffer)) return;
        const view = new Uint8Array(ev.data);
        if (view.length < 3 || view[0] !== FRAME_PTY_OUTPUT) return;

        const tabLen = view[1];
        const blockLen = view[2];
        const headerEnd = 3 + tabLen + blockLen;
        if (view.length < headerEnd) return;

        const tabId = textDecoder.decode(view.subarray(3, 3 + tabLen));
        const blockId = textDecoder.decode(
          view.subarray(3 + tabLen, headerEnd)
        );
        const payload = view.subarray(headerEnd);
        if (tabId && payload.length > 0) {
          this.emit(tabId, blockId, payload);
        }
      };

      ws.onerror = () => {
        // onclose will trigger reconnect with backoff.
      };

      ws.onclose = () => {
        if (this.ws === ws) {
          this.ws = null;
        }
        this.connecting = false;
        this.scheduleReconnect();
      };
    } catch {
      this.connecting = false;
      this.wsUrl = null;
      this.scheduleReconnect();
    }
  }

  private scheduleReconnect(): void {
    if (this.reconnectTimer !== null) return;
    const delay = this.reconnectDelayMs;
    this.reconnectDelayMs = Math.min(this.reconnectDelayMs * 2, 2000);
    this.reconnectTimer = window.setTimeout(() => {
      this.reconnectTimer = null;
      this.ensureConnected();
    }, delay);
  }

  sendInput(tabId: string, data: string): void {
    if (!tabId || !data) return;
    const ws = this.ws;
    if (ws && ws.readyState === WebSocket.OPEN) {
      const tabBytes = textEncoder.encode(tabId);
      const dataBytes = textEncoder.encode(data);
      if (tabBytes.length <= 255) {
        const frame = new Uint8Array(2 + tabBytes.length + dataBytes.length);
        frame[0] = FRAME_PTY_INPUT;
        frame[1] = tabBytes.length;
        frame.set(tabBytes, 2);
        frame.set(dataBytes, 2 + tabBytes.length);
        ws.send(frame);
        return;
      }
    }
    this.enqueueFallbackInput(tabId, data);
  }

  sendBinaryInput(tabId: string, data: string): void {
    if (!tabId || !data) return;
    const ws = this.ws;
    if (ws && ws.readyState === WebSocket.OPEN) {
      const tabBytes = textEncoder.encode(tabId);
      if (tabBytes.length <= 255) {
        const frame = new Uint8Array(2 + tabBytes.length + data.length);
        frame[0] = FRAME_PTY_INPUT;
        frame[1] = tabBytes.length;
        frame.set(tabBytes, 2);
        const offset = 2 + tabBytes.length;
        for (let i = 0; i < data.length; i++) {
          frame[offset + i] = data.charCodeAt(i) & 0xff;
        }
        ws.send(frame);
        return;
      }
    }
    this.enqueueFallbackInput(tabId, data);
  }

  sendResize(tabId: string, rows: number, cols: number): void {
    if (!tabId || rows <= 0 || cols <= 0) return;
    const ws = this.ws;
    if (ws && ws.readyState === WebSocket.OPEN) {
      const tabBytes = textEncoder.encode(tabId);
      if (tabBytes.length <= 255) {
        const frame = new Uint8Array(2 + tabBytes.length + 4);
        frame[0] = FRAME_PTY_RESIZE;
        frame[1] = tabBytes.length;
        frame.set(tabBytes, 2);
        const off = 2 + tabBytes.length;
        frame[off] = (rows >> 8) & 0xff;
        frame[off + 1] = rows & 0xff;
        frame[off + 2] = (cols >> 8) & 0xff;
        frame[off + 3] = cols & 0xff;
        ws.send(frame);
        return;
      }
    }
    void TerminalService.Resize(tabId, rows, cols);
  }

  private enqueueFallbackInput(tabId: string, data: string): void {
    let q = this.fallbackQueues.get(tabId);
    if (!q) {
      q = [];
      this.fallbackQueues.set(tabId, q);
    }
    q.push(data);
    if (!this.fallbackFlushing.has(tabId)) {
      void this.drainFallbackQueue(tabId);
    }
  }

  private async drainFallbackQueue(tabId: string): Promise<void> {
    this.fallbackFlushing.add(tabId);
    try {
      while (true) {
        const q = this.fallbackQueues.get(tabId);
        if (!q || q.length === 0) break;
        const batch = q.join("");
        q.length = 0;

        // If WebSocket came online while draining, flush straight over it.
        const ws = this.ws;
        if (ws && ws.readyState === WebSocket.OPEN) {
          this.sendInput(tabId, batch);
        } else {
          await TerminalService.WriteInput(tabId, batch);
        }
      }
    } catch {
      // Ignore write failures for closed/exited shells.
    } finally {
      this.fallbackFlushing.delete(tabId);
      const q = this.fallbackQueues.get(tabId);
      if (q && q.length === 0) {
        this.fallbackQueues.delete(tabId);
      }
    }
  }

  emit(tabId: string, blockId: string, data: PtyChunk): void {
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

  subscribe(
    tabId: string,
    blockId: string,
    listener: OutputListener
  ): () => void {
    let subs = this.listeners.get(tabId);
    if (!subs) {
      subs = new Set();
      this.listeners.set(tabId, subs);
    }
    subs.add(listener);

    // Replay buffered chunks for this active block immediately.
    const entry = this.replay.get(tabId);
    if (entry && entry.blockId === blockId && entry.chunks.length > 0) {
      const merged = mergeChunks(entry.chunks);
      for (const chunk of merged) {
        listener(blockId, chunk);
      }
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

function mergeChunks(chunks: PtyChunk[]): PtyChunk[] {
  if (chunks.length <= 1) return chunks;

  let allBytes = true;
  let allStrings = true;
  let totalBytes = 0;

  for (const c of chunks) {
    if (typeof c === "string") {
      allBytes = false;
    } else {
      allStrings = false;
      totalBytes += c.length;
    }
  }

  if (allStrings) {
    return [(chunks as string[]).join("")];
  }
  if (allBytes) {
    const out = new Uint8Array(totalBytes);
    let offset = 0;
    for (const c of chunks as Uint8Array[]) {
      out.set(c, offset);
      offset += c.length;
    }
    return [out];
  }
  return chunks;
}

export const ptyBus = new PtyOutputBus();
