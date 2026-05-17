import { useCallback, useEffect, useRef, useState } from "react";

import { runLogStreamURL } from "@/api";
import { parseLogLine, type ParsedLogEvent } from "@/schemas";
import { logger } from "@/lib/logger";

export type StreamStatus = "connecting" | "open" | "reconnecting" | "error" | "closed";

export interface PhaseSegment {
  phase: string;
  startedAt: string;
  endedAt?: string;
  durationSec: number;
}

export interface RunLogStreamState {
  events: ParsedLogEvent[];
  phaseTransitions: PhaseSegment[];
  status: StreamStatus;
  attempt: number;
  errorMessage: string | null;
  reconnect: () => void;
}

export interface UseRunLogStreamOptions {
  /** Number of events kept in memory. Default: 1000. */
  maxEvents?: number;
  /** Number of historical lines requested via ?since=. Default: 50. */
  backfill?: number;
  /** Max reconnect attempts before giving up. Default: 5. */
  maxRetries?: number;
  /** Base backoff delay in ms (exponential). Default: 1000. */
  baseBackoffMs?: number;
  /** Upper cap for backoff delay. Default: 16000. */
  maxBackoffMs?: number;
  /** EventSource factory (for tests). Defaults to globalThis.EventSource. */
  eventSourceFactory?: (url: string) => EventSource;
}

const DEFAULT_OPTIONS: Required<Omit<UseRunLogStreamOptions, "eventSourceFactory">> = {
  maxEvents: 1000,
  backfill: 50,
  maxRetries: 5,
  baseBackoffMs: 1000,
  maxBackoffMs: 16000,
};

interface InternalState {
  runId: string | undefined;
  restartTick: number;
  events: ParsedLogEvent[];
  phaseTransitions: PhaseSegment[];
  status: StreamStatus;
  attempt: number;
  errorMessage: string | null;
}

const INITIAL_STATE: Omit<InternalState, "runId" | "restartTick"> = {
  events: [],
  phaseTransitions: [],
  status: "connecting",
  attempt: 0,
  errorMessage: null,
};

function secondsBetween(start: string, end: string): number {
  return Math.max(0, (new Date(end).getTime() - new Date(start).getTime()) / 1000);
}

function buildPhaseTransitions(
  prev: PhaseSegment[],
  parsed: ParsedLogEvent
): PhaseSegment[] {
  if (parsed.kind !== "heartbeat" || !parsed.ts) return prev;

  let phase: string;
  try {
    const record = JSON.parse(parsed.raw) as Record<string, unknown>;
    if (typeof record.phase !== "string" || !record.phase) return prev;
    phase = record.phase;
  } catch {
    return prev;
  }

  const last = prev[prev.length - 1];
  if (!last || last.phase !== phase) {
    const closed = last
      ? {
          ...last,
          endedAt: parsed.ts,
          durationSec: secondsBetween(last.startedAt, parsed.ts),
        }
      : null;
    const opened: PhaseSegment = { phase, startedAt: parsed.ts, durationSec: 0 };
    return closed ? [...prev.slice(0, -1), closed, opened] : [opened];
  }
  return [
    ...prev.slice(0, -1),
    { ...last, durationSec: secondsBetween(last.startedAt, parsed.ts) },
  ];
}

export function useRunLogStream(
  runId: string | undefined,
  options: UseRunLogStreamOptions = {}
): RunLogStreamState {
  const opts = { ...DEFAULT_OPTIONS, ...options };
  const factory = options.eventSourceFactory;

  // Single state object so we can reset everything atomically when runId
  // changes — done at render time (the "you might not need an effect"
  // pattern from React docs) so the effect body never has to setState.
  const [state, setState] = useState<InternalState>({
    runId,
    restartTick: 0,
    ...INITIAL_STATE,
  });
  if (state.runId !== runId) {
    setState({ runId, restartTick: 0, ...INITIAL_STATE });
  }

  const esRef = useRef<EventSource | null>(null);
  const retryTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);

  const closeEventSource = useCallback(() => {
    if (esRef.current) {
      esRef.current.close();
      esRef.current = null;
    }
    if (retryTimerRef.current) {
      clearTimeout(retryTimerRef.current);
      retryTimerRef.current = null;
    }
  }, []);

  const reconnect = useCallback(() => {
    closeEventSource();
    setState((prev) => ({
      ...prev,
      restartTick: prev.restartTick + 1,
      ...INITIAL_STATE,
    }));
  }, [closeEventSource]);

  useEffect(() => {
    if (!runId) {
      closeEventSource();
      return;
    }

    let cancelled = false;
    let currentAttempt = 0;

    const open = () => {
      if (cancelled) return;
      const since = currentAttempt === 0 ? opts.backfill : 0;
      const url = runLogStreamURL(runId, since);
      const make = factory ?? ((u: string) => new EventSource(u));
      let es: EventSource;
      try {
        es = make(url);
      } catch (err) {
        const msg = err instanceof Error ? err.message : "EventSource init failed";
        logger.error("EventSource init failed", msg);
        setState((prev) => ({
          ...prev,
          status: "error",
          errorMessage: msg,
        }));
        return;
      }
      esRef.current = es;

      es.onopen = () => {
        if (cancelled) return;
        setState((prev) => ({
          ...prev,
          status: "open",
          attempt: currentAttempt,
          errorMessage: null,
        }));
      };

      es.onmessage = (event: MessageEvent) => {
        if (cancelled) return;
        const data = typeof event.data === "string" ? event.data : "";
        if (!data) return;
        const parsed = parseLogLine(data);
        if (!parsed) return;
        setState((prev) => {
          const nextEvents = [...prev.events, parsed];
          if (nextEvents.length > opts.maxEvents) {
            nextEvents.splice(0, nextEvents.length - opts.maxEvents);
          }
          const nextPhaseTransitions = buildPhaseTransitions(
            prev.phaseTransitions,
            parsed
          );
          return { ...prev, events: nextEvents, phaseTransitions: nextPhaseTransitions };
        });
      };

      es.onerror = () => {
        if (cancelled) return;
        es.close();
        esRef.current = null;
        if (currentAttempt >= opts.maxRetries) {
          setState((prev) => ({
            ...prev,
            status: "error",
            errorMessage: `SSE 接続に失敗しました（${opts.maxRetries} 回再試行）。`,
          }));
          return;
        }
        currentAttempt += 1;
        setState((prev) => ({
          ...prev,
          status: "reconnecting",
          attempt: currentAttempt,
        }));
        const delay = Math.min(
          opts.baseBackoffMs * 2 ** (currentAttempt - 1),
          opts.maxBackoffMs
        );
        retryTimerRef.current = setTimeout(open, delay);
      };
    };

    open();

    return () => {
      cancelled = true;
      closeEventSource();
    };
  }, [
    runId,
    state.restartTick,
    factory,
    opts.backfill,
    opts.baseBackoffMs,
    opts.maxBackoffMs,
    opts.maxEvents,
    opts.maxRetries,
    closeEventSource,
  ]);

  return {
    events: state.events,
    phaseTransitions: state.phaseTransitions,
    status: state.status,
    attempt: state.attempt,
    errorMessage: state.errorMessage,
    reconnect,
  };
}
