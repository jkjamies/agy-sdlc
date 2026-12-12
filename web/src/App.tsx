import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { ApiClient, ApiError } from "./api/client";
import type { ActionKind, ApiBoardResponse, ApiRow, SSEEventPayload } from "./api/types";
import { useEvents } from "./api/useEvents";
import { AdoptModal } from "./components/AdoptModal";
import { AppShell } from "./components/AppShell";
import { ToastStack, type ToastItem } from "./components/ToastStack";
import { buildHref, parseBaseFromPath, parseRoute, type AppRoute } from "./router";
import { applyTheme, initTheme, type ThemeMode } from "./theme";
import { ArchiveView } from "./views/ArchiveView";
import { RecordWorkspace } from "./views/RecordWorkspace";
import { SetupWorkspace } from "./views/SetupWorkspace";
import { UsageView } from "./views/UsageView";
import { WorkBoard } from "./views/WorkBoard";

export function App() {
  const base = useMemo(() => parseBaseFromPath(window.location.pathname), []);
  const client = useMemo(() => new ApiClient(base.apiPrefix), [base.apiPrefix]);

  const [route, setRoute] = useState<AppRoute>(() =>
    parseRoute(window.location.pathname, window.location.hash, base),
  );
  const [theme, setTheme] = useState<ThemeMode>(() => initTheme());
  const [board, setBoard] = useState<ApiBoardResponse | null>(null);
  const [boardLoading, setBoardLoading] = useState(true);
  const [boardError, setBoardError] = useState<string | null>(null);
  const [rev, setRev] = useState(0);
  const [setupRev, setSetupRev] = useState(0);
  const [busyKey, setBusyKey] = useState<string | null>(null);
  const [pauseBusy, setPauseBusy] = useState(false);
  const [adoptOpen, setAdoptOpen] = useState(false);
  const adoptTriggerRef = useRef<HTMLButtonElement | null>(null);
  const [toasts, setToasts] = useState<ToastItem[]>([]);
  const nextToastId = useRef(1);

  const pushToast = useCallback((tone: "ok" | "error", message: string) => {
    const id = nextToastId.current++;
    setToasts((prev) => [...prev.slice(-3), { id, tone, message }]);
    window.setTimeout(() => {
      setToasts((prev) => prev.filter((t) => t.id !== id));
    }, 6000);
  }, []);

  const dismissToast = useCallback((id: number) => {
    setToasts((prev) => prev.filter((t) => t.id !== id));
  }, []);

  const boardInFlight = useRef(false);
  const boardPending = useRef(false);
  const mountedRef = useRef(true);

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
    };
  }, []);

  const loadBoard = useCallback(() => {
    if (boardInFlight.current) {
      boardPending.current = true;
      return;
    }
    boardInFlight.current = true;
    boardPending.current = false;
    const ac = new AbortController();
    const timer = window.setTimeout(() => ac.abort(), 15000);
    client
      .getBoard(ac.signal)
      .then((res) => {
        if (!mountedRef.current) return;
        setBoard(res);
        setBoardError(null);
        setBoardLoading(false);
      })
      .catch((err: unknown) => {
        if (!mountedRef.current) return;
        setBoardError(err instanceof Error ? err.message : String(err));
        setBoardLoading(false);
      })
      .finally(() => {
        window.clearTimeout(timer);
        boardInFlight.current = false;
        if (mountedRef.current && boardPending.current) {
          boardPending.current = false;
          loadBoard();
        }
      });
  }, [client]);

  useEffect(() => {
    loadBoard();
  }, [loadBoard, rev]);

  const handleTick = useCallback((eventName: string, _payload: SSEEventPayload) => {
    if (eventName === "setup") {
      setSetupRev((r) => r + 1);
      setRev((r) => r + 1);
    } else if (eventName === "board" || eventName === "heartbeat" || eventName.startsWith("record:")) {
      setRev((r) => r + 1);
    }
  }, []);

  const sseStatus = useEvents({
    apiPrefix: base.apiPrefix,
    recordId: route.view === "record" ? route.id : undefined,
    onTick: handleTick,
  });

  useEffect(() => {
    const onPopState = () => {
      setRoute(parseRoute(window.location.pathname, window.location.hash, base));
    };
    window.addEventListener("popstate", onPopState);
    return () => window.removeEventListener("popstate", onPopState);
  }, [base]);

  const navigate = useCallback(
    (target: AppRoute) => {
      const href = buildHref(base, target);
      if (window.location.pathname + window.location.hash !== href) {
        window.history.pushState(null, "", href);
      }
      setRoute(target);
    },
    [base],
  );

  const handleThemeChange = useCallback((mode: ThemeMode) => {
    applyTheme(mode);
    setTheme(mode);
  }, []);

  const handleTogglePause = useCallback(async () => {
    if (!board || pauseBusy) return;
    setPauseBusy(true);
    const kind: ActionKind = board.queue.paused ? "resume" : "pause";
    try {
      const res = await client.postAction(kind, {});
      pushToast("ok", res.message || (kind === "pause" ? "Paused." : "Resumed."));
      setRev((r) => r + 1);
    } catch (err) {
      const msg = err instanceof ApiError ? err.message : String(err);
      pushToast("error", msg);
    } finally {
      setPauseBusy(false);
    }
  }, [board, client, pauseBusy, pushToast]);

  const handleRowAction = useCallback(
    async (kind: ActionKind, row: ApiRow) => {
      const key = `${row.id}:${kind}`;
      if (busyKey) return;
      setBusyKey(key);
      try {
        const body: { id?: string; asked?: string } = { id: row.id };
        if (kind === "approve") {
          body.asked = row.approvalStamp;
        }
        const res = await client.postAction(kind, body);
        pushToast("ok", res.message || `${row.id}: ${kind} applied.`);
        setRev((r) => r + 1);
      } catch (err) {
        const msg = err instanceof ApiError ? err.message : String(err);
        pushToast("error", msg);
      } finally {
        setBusyKey(null);
      }
    },
    [busyKey, client, pushToast],
  );

  const handleBumpRev = useCallback(() => {
    setRev((r) => r + 1);
  }, []);

  const handleBumpSetupRev = useCallback(() => {
    setSetupRev((r) => r + 1);
    setRev((r) => r + 1);
  }, []);

  const handleAdopt = useCallback(
    async (ref: string): Promise<boolean> => {
      try {
        const res = await client.postAction("adopt", { id: ref });
        pushToast("ok", res.message || `Adopted ${ref}.`);
        setRev((r) => r + 1);
        return true;
      } catch (err) {
        const msg = err instanceof ApiError ? err.message : String(err);
        pushToast("error", msg);
        return false;
      }
    },
    [client, pushToast],
  );

  return (
    <>
      <AppShell
        base={base}
        route={route}
        board={board}
        sseStatus={sseStatus}
        theme={theme}
        pauseBusy={pauseBusy}
        onNavigate={navigate}
        onThemeChange={handleThemeChange}
        onTogglePause={handleTogglePause}
        onOpenAdopt={() => setAdoptOpen(true)}
        adoptTriggerRef={adoptTriggerRef}
      >
        {route.view === "work" ? (
          <WorkBoard
            base={base}
            board={board}
            loading={boardLoading}
            error={boardError}
            busyKey={busyKey}
            pauseBusy={pauseBusy}
            onNavigate={navigate}
            onAction={handleRowAction}
            onResume={handleTogglePause}
          />
        ) : route.view === "archive" ? (
          <ArchiveView
            base={base}
            client={client}
            rev={rev}
            busyKey={busyKey}
            onNavigate={navigate}
            onAction={handleRowAction}
          />
        ) : route.view === "usage" ? (
          <UsageView client={client} rev={rev} />
        ) : route.view === "record" ? (
          <RecordWorkspace
            key={route.id}
            base={base}
            client={client}
            id={route.id}
            initialTab={route.tab}
            rev={rev}
            busyKey={busyKey}
            onNavigate={navigate}
            onAction={handleRowAction}
            onToast={pushToast}
            onBumpRev={handleBumpRev}
          />
        ) : (
          <SetupWorkspace
            base={base}
            client={client}
            section={route.section}
            rev={setupRev}
            onNavigate={navigate}
            onToast={pushToast}
            onBumpRev={handleBumpSetupRev}
          />
        )}
      </AppShell>

      <AdoptModal
        open={adoptOpen}
        onOpenChange={setAdoptOpen}
        onAdopt={handleAdopt}
        triggerRef={adoptTriggerRef}
      />
      <ToastStack toasts={toasts} onDismiss={dismissToast} />
    </>
  );
}
