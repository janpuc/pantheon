import { useEffect, type MouseEvent } from "react";

export const clamp01 = (v: number) => Math.max(0, Math.min(1, v));

export function handleSheenMove(e: MouseEvent<HTMLElement>) {
  const rect = e.currentTarget.getBoundingClientRect();
  e.currentTarget.style.setProperty("--mx", `${e.clientX - rect.left}px`);
  e.currentTarget.style.setProperty("--my", `${e.clientY - rect.top}px`);
}

export function useRafScroll(onFrame: () => void, enabled = true, deps: ReadonlyArray<unknown> = []) {
  useEffect(() => {
    if (!enabled) return;
    let raf: number | null = null;
    const run = () => { raf = null; onFrame(); };
    const schedule = () => { if (raf === null) raf = window.requestAnimationFrame(run); };
    run();
    window.addEventListener("scroll", schedule, { passive: true });
    window.addEventListener("resize", schedule, { passive: true });
    return () => {
      window.removeEventListener("scroll", schedule);
      window.removeEventListener("resize", schedule);
      if (raf !== null) window.cancelAnimationFrame(raf);
    };
  }, [enabled, ...deps]);
}
