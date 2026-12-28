import { useEffect } from "react";
import { Events } from "@wailsio/runtime";
import {
  TerminalBlockCreated,
  TerminalBlockUpdated,
  TerminalPtyOutput,
  TerminalTabIndicator,
  TerminalTabUpdated,
} from "../../bindings/events";
import type {
  BlockCreatedEvent,
  BlockUpdatedEvent,
  PtyOutputEvent,
  TabIndicatorEvent,
  TabUpdatedEvent,
} from "../../bindings/kitsune.com.br/terminal/internal/session/models";
import { ptyBus } from "../store/ptyBus";
import { useTerminalStore } from "../store/terminalStore";

export function useWailsEvents(): void {
  const onBlockCreated = useTerminalStore((s) => s.onBlockCreated);
  const onBlockUpdated = useTerminalStore((s) => s.onBlockUpdated);
  const onTabUpdated = useTerminalStore((s) => s.onTabUpdated);
  const onTabIndicator = useTerminalStore((s) => s.onTabIndicator);

  useEffect(() => {
    ptyBus.ensureConnected();

    const offPty = Events.On(TerminalPtyOutput, (ev) => {
      const payload = ev.data as PtyOutputEvent;
      if (payload && payload.tabId && payload.data) {
        ptyBus.emit(payload.tabId, payload.blockId, payload.data);
      }
    });

    const offCreated = Events.On(TerminalBlockCreated, (ev) => {
      const payload = ev.data as BlockCreatedEvent;
      if (payload && payload.tabId && payload.block) {
        onBlockCreated(payload);
      }
    });

    const offUpdated = Events.On(TerminalBlockUpdated, (ev) => {
      const payload = ev.data as BlockUpdatedEvent;
      if (payload && payload.tabId && payload.block) {
        onBlockUpdated(payload);
      }
    });

    const offTab = Events.On(TerminalTabUpdated, (ev) => {
      const payload = ev.data as TabUpdatedEvent;
      if (payload && payload.tabId) {
        onTabUpdated(payload);
      }
    });

    const offIndicator = Events.On(TerminalTabIndicator, (ev) => {
      const payload = ev.data as TabIndicatorEvent;
      if (payload && payload.tabId) {
        onTabIndicator(payload);
      }
    });

    return () => {
      offPty();
      offCreated();
      offUpdated();
      offTab();
      offIndicator();
    };
  }, [onBlockCreated, onBlockUpdated, onTabUpdated, onTabIndicator]);
}
