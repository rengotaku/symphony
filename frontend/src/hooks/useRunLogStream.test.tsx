import { describe, it, expect, vi } from "vitest";
import { act, renderHook, waitFor } from "@testing-library/react";

import { useRunLogStream } from "./useRunLogStream";
import { MockEventSource } from "@/test/mocks/event-source";

function makeFactory() {
  const instances: MockEventSource[] = [];
  const factory = (url: string) => {
    const es = new MockEventSource(url);
    instances.push(es);
    return es as unknown as EventSource;
  };
  return { factory, instances };
}

describe("useRunLogStream", () => {
  it("opens an EventSource and parses incoming messages", async () => {
    const { factory, instances } = makeFactory();
    const { result } = renderHook(() =>
      useRunLogStream("PVTI_abc-1", { eventSourceFactory: factory })
    );
    expect(instances).toHaveLength(1);
    expect(instances[0].url).toContain("/api/runs/PVTI_abc-1/log");

    act(() => {
      instances[0].triggerOpen();
      instances[0].emit(
        JSON.stringify({
          ts: "2026-05-13T07:29:00Z",
          kind: "heartbeat",
          elapsed_min: 1,
          phase: "idle",
        })
      );
    });

    await waitFor(() => {
      expect(result.current.status).toBe("open");
      expect(result.current.events).toHaveLength(1);
    });
    expect(result.current.events[0].kind).toBe("heartbeat");
  });

  it("trims the event buffer to maxEvents", async () => {
    const { factory, instances } = makeFactory();
    const { result } = renderHook(() =>
      useRunLogStream("PVTI_buf-1", {
        eventSourceFactory: factory,
        maxEvents: 3,
      })
    );
    act(() => {
      instances[0].triggerOpen();
      for (let i = 0; i < 5; i += 1) {
        instances[0].emit(JSON.stringify({ type: "assistant", seq: i }));
      }
    });
    await waitFor(() => {
      expect(result.current.events.length).toBe(3);
    });
  });

  it("reconnects with exponential backoff up to maxRetries", async () => {
    vi.useFakeTimers();
    const { factory, instances } = makeFactory();
    const { result } = renderHook(() =>
      useRunLogStream("PVTI_retry-1", {
        eventSourceFactory: factory,
        baseBackoffMs: 10,
        maxBackoffMs: 80,
        maxRetries: 3,
        backfill: 0,
      })
    );

    // Initial: 1 instance. Trigger error → schedule retry #1 in 10ms.
    act(() => instances[0].triggerError());
    expect(result.current.status).toBe("reconnecting");
    expect(result.current.attempt).toBe(1);

    await act(async () => {
      await vi.advanceTimersByTimeAsync(10);
    });
    expect(instances).toHaveLength(2);

    // retry #2 → 20ms
    act(() => instances[1].triggerError());
    await act(async () => {
      await vi.advanceTimersByTimeAsync(20);
    });
    expect(instances).toHaveLength(3);

    // retry #3 → 40ms
    act(() => instances[2].triggerError());
    await act(async () => {
      await vi.advanceTimersByTimeAsync(40);
    });
    expect(instances).toHaveLength(4);

    // 4th error: maxRetries reached → no further reconnects, status=error
    act(() => instances[3].triggerError());
    expect(result.current.status).toBe("error");
    expect(result.current.errorMessage).toMatch(/3 回再試行/);

    await act(async () => {
      await vi.advanceTimersByTimeAsync(1000);
    });
    expect(instances).toHaveLength(4);
    vi.useRealTimers();
  });

  it("closes the EventSource on unmount", () => {
    const { factory, instances } = makeFactory();
    const closeSpy = vi.fn();
    const { unmount } = renderHook(() =>
      useRunLogStream("PVTI_close-1", { eventSourceFactory: factory })
    );
    instances[0].close = closeSpy;
    unmount();
    expect(closeSpy).toHaveBeenCalled();
  });
});
