import { useEffect, useRef, useState } from "react";
import type { SSEEventPayload } from "./types";

export type SSEStatus = "connecting" | "live" | "reconnecting";

export interface UseEventsOptions {
  apiPrefix: string;
  recordId?: string;
  onTick: (eventName: string, payload: SSEEventPayload) => void;
}

export function useEvents({ apiPrefix, recordId, onTick }: UseEventsOptions): SSEStatus {
  const [status, setStatus] = useState<SSEStatus>("connecting");
  const onTickRef = useRef(onTick);
  onTickRef.current = onTick;

  useEffect(() => {
    if (typeof EventSource === "undefined") {
      setStatus("reconnecting");
      return;
    }
    const qs = recordId ? `?record=${encodeURIComponent(recordId)}` : "";
    const url = `${apiPrefix.replace(/\/+$/, "")}/events${qs}`;
    let closed = false;
    const es = new EventSource(url);

    const handle = (name: string) => (ev: MessageEvent) => {
      if (closed) return;
      setStatus("live");
      try {
        const parsed = JSON.parse(String(ev.data)) as SSEEventPayload;
        onTickRef.current(name, parsed);
      } catch {
        // Ignore malformed payloads.
      }
    };

    const onHeartbeat = handle("heartbeat");
    const onBoard = handle("board");
    const onSetup = handle("setup");
    const recordEventName = recordId ? `record:${recordId}` : "";
    const onRecord = recordEventName ? handle(recordEventName) : null;

    es.onopen = () => {
      if (!closed) setStatus("live");
    };
    es.onerror = () => {
      if (!closed) setStatus("reconnecting");
    };
    es.addEventListener("heartbeat", onHeartbeat);
    es.addEventListener("board", onBoard);
    es.addEventListener("setup", onSetup);
    if (onRecord && recordEventName) {
      es.addEventListener(recordEventName, onRecord);
    }

    return () => {
      closed = true;
      es.close();
    };
  }, [apiPrefix, recordId]);

  return status;
}
