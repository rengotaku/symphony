import { useState, useEffect, useCallback, type RefObject } from "react";

type HorizontalScrollState = {
  canScrollLeft: boolean;
  canScrollRight: boolean;
};

export function useHorizontalScrollState(
  ref: RefObject<HTMLElement | null>
): HorizontalScrollState {
  const [state, setState] = useState<HorizontalScrollState>({
    canScrollLeft: false,
    canScrollRight: false,
  });

  const update = useCallback(() => {
    const el = ref.current;
    if (!el) return;
    const { scrollLeft, scrollWidth, clientWidth } = el;
    setState({
      canScrollLeft: scrollLeft > 0,
      canScrollRight: scrollLeft + clientWidth < scrollWidth,
    });
  }, [ref]);

  useEffect(() => {
    const el = ref.current;
    if (!el) return;

    update();

    el.addEventListener("scroll", update, { passive: true });
    const observer = new ResizeObserver(update);
    observer.observe(el);

    return () => {
      el.removeEventListener("scroll", update);
      observer.disconnect();
    };
  }, [ref, update]);

  return state;
}
