import { renderHook, act } from "@testing-library/react";
import { describe, it, expect, vi, afterEach } from "vitest";
import { useHorizontalScrollState } from "./useHorizontalScrollState";

function makeEl(scrollLeft = 0, scrollWidth = 0, clientWidth = 0): HTMLDivElement {
  const el = document.createElement("div");
  document.body.appendChild(el);
  Object.defineProperty(el, "scrollLeft", {
    get: () => scrollLeft,
    set: () => {},
    configurable: true,
  });
  Object.defineProperty(el, "scrollWidth", {
    get: () => scrollWidth,
    configurable: true,
  });
  Object.defineProperty(el, "clientWidth", {
    get: () => clientWidth,
    configurable: true,
  });
  return el;
}

afterEach(() => {
  document.body.innerHTML = "";
  vi.unstubAllGlobals();
});

describe("useHorizontalScrollState", () => {
  it("returns false/false when content fits in container", () => {
    const el = makeEl(0, 200, 200);
    const ref = { current: el };
    const { result } = renderHook(() => useHorizontalScrollState(ref));
    expect(result.current.canScrollLeft).toBe(false);
    expect(result.current.canScrollRight).toBe(false);
  });

  it("returns canScrollRight=true when content overflows to the right", () => {
    const el = makeEl(0, 500, 200);
    const ref = { current: el };
    const { result } = renderHook(() => useHorizontalScrollState(ref));
    expect(result.current.canScrollLeft).toBe(false);
    expect(result.current.canScrollRight).toBe(true);
  });

  it("returns canScrollLeft=true and canScrollRight=true when scrolled to middle", () => {
    const el = makeEl(100, 500, 200);
    const ref = { current: el };
    const { result } = renderHook(() => useHorizontalScrollState(ref));
    expect(result.current.canScrollLeft).toBe(true);
    expect(result.current.canScrollRight).toBe(true);
  });

  it("returns canScrollLeft=true and canScrollRight=false when at right end", () => {
    const el = makeEl(300, 500, 200);
    const ref = { current: el };
    const { result } = renderHook(() => useHorizontalScrollState(ref));
    expect(result.current.canScrollLeft).toBe(true);
    expect(result.current.canScrollRight).toBe(false);
  });

  it("updates state on scroll event", async () => {
    let currentScrollLeft = 0;
    const el = document.createElement("div");
    document.body.appendChild(el);
    Object.defineProperty(el, "scrollLeft", {
      get: () => currentScrollLeft,
      set: () => {},
      configurable: true,
    });
    Object.defineProperty(el, "scrollWidth", { get: () => 500, configurable: true });
    Object.defineProperty(el, "clientWidth", { get: () => 200, configurable: true });

    const ref = { current: el };
    const { result } = renderHook(() => useHorizontalScrollState(ref));

    expect(result.current.canScrollLeft).toBe(false);
    expect(result.current.canScrollRight).toBe(true);

    currentScrollLeft = 150;
    await act(async () => {
      el.dispatchEvent(new Event("scroll"));
    });

    expect(result.current.canScrollLeft).toBe(true);
    expect(result.current.canScrollRight).toBe(true);

    currentScrollLeft = 300;
    await act(async () => {
      el.dispatchEvent(new Event("scroll"));
    });

    expect(result.current.canScrollLeft).toBe(true);
    expect(result.current.canScrollRight).toBe(false);
  });

  it("returns false/false when ref.current is null", () => {
    const ref = { current: null };
    const { result } = renderHook(() => useHorizontalScrollState(ref));
    expect(result.current.canScrollLeft).toBe(false);
    expect(result.current.canScrollRight).toBe(false);
  });

  it("updates state when ResizeObserver callback fires", () => {
    let capturedCallback: ResizeObserverCallback | undefined;
    vi.stubGlobal(
      "ResizeObserver",
      class MockResizeObserver {
        constructor(callback: ResizeObserverCallback) {
          capturedCallback = callback;
        }
        observe() {}
        unobserve() {}
        disconnect() {}
      }
    );

    let currentScrollWidth = 200;
    const el = document.createElement("div");
    document.body.appendChild(el);
    Object.defineProperty(el, "scrollLeft", {
      get: () => 0,
      set: () => {},
      configurable: true,
    });
    Object.defineProperty(el, "scrollWidth", {
      get: () => currentScrollWidth,
      configurable: true,
    });
    Object.defineProperty(el, "clientWidth", { get: () => 200, configurable: true });

    const ref = { current: el };
    const { result } = renderHook(() => useHorizontalScrollState(ref));

    expect(result.current.canScrollRight).toBe(false);

    currentScrollWidth = 500;
    act(() => {
      capturedCallback!([], {} as ResizeObserver);
    });

    expect(result.current.canScrollRight).toBe(true);
  });

  it("removes listeners on unmount", () => {
    const el = makeEl(0, 500, 200);
    const removeSpy = vi.spyOn(el, "removeEventListener");
    const disconnectSpy = vi.fn();
    vi.stubGlobal(
      "ResizeObserver",
      class MockResizeObserver {
        observe() {}
        unobserve() {}
        disconnect() {
          disconnectSpy();
        }
      }
    );

    const ref = { current: el };
    const { unmount } = renderHook(() => useHorizontalScrollState(ref));

    unmount();

    expect(removeSpy).toHaveBeenCalledWith("scroll", expect.any(Function));
    expect(disconnectSpy).toHaveBeenCalled();
  });
});
