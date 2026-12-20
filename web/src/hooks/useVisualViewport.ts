import { useEffect } from "react";

const STONE_1_DARK = "#0d0f15";
const STONE_1_LIGHT = "#ffffff";

function applyViewportMetrics() {
  const vv = window.visualViewport;
  const height = Math.round(vv?.height || window.innerHeight || 0);
  if (height > 0) {
    document.documentElement.style.setProperty("--app-height", `${height}px`);
  }
  const kbOpen = Boolean(vv && window.innerHeight - vv.height > 120);
  document.documentElement.dataset.kbOpen = kbOpen ? "1" : "0";
  if (window.scrollY !== 0 || window.scrollX !== 0) {
    window.scrollTo(0, 0);
  }
}

/**
 * Keeps --app-height and data-kb-open in sync with the visual viewport so a
 * standalone iOS PWA always lays out by the usable height and never lets
 * WebKit drift the root document off screen when an input takes focus.
 */
export function useVisualViewport(): void {
  useEffect(() => {
    if (typeof window === "undefined") return;
    applyViewportMetrics();

    const onChange = () => applyViewportMetrics();
    const vv = window.visualViewport;
    vv?.addEventListener("resize", onChange);
    vv?.addEventListener("scroll", onChange);
    window.addEventListener("resize", onChange);
    window.addEventListener("orientationchange", onChange);

    return () => {
      vv?.removeEventListener("resize", onChange);
      vv?.removeEventListener("scroll", onChange);
      window.removeEventListener("resize", onChange);
      window.removeEventListener("orientationchange", onChange);
    };
  }, []);
}

/**
 * Matches the iOS status bar to --stone-1 for the active theme.
 */
export function useThemeColorSync(dark: boolean): void {
  useEffect(() => {
    if (typeof document === "undefined") return;
    const color = dark ? STONE_1_DARK : STONE_1_LIGHT;
    const metas = document.head.querySelectorAll('meta[name="theme-color"]');
    if (metas.length === 0) {
      const meta = document.createElement("meta");
      meta.setAttribute("name", "theme-color");
      meta.setAttribute("content", color);
      document.head.appendChild(meta);
      return;
    }
    metas.forEach((el) => {
      el.removeAttribute("media");
      el.setAttribute("content", color);
    });
  }, [dark]);
}

/**
 * True when touch is the primary pointer, for example a phone or tablet.
 */
export function isTouchPrimary(): boolean {
  return (
    typeof window !== "undefined" &&
    typeof window.matchMedia === "function" &&
    window.matchMedia("(pointer: coarse)").matches
  );
}
