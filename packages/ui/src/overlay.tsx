import { useEffect } from "react";
import { X } from "lucide-react";

export function useEscapeKey(open: boolean, enabled: boolean, onClose: () => void) {
  useEffect(() => {
    if (!open || !enabled) return;
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === "Escape" && !e.defaultPrevented) {
        e.preventDefault();
        onClose();
      }
    };
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, [open, enabled, onClose]);
}

export function MobileDragHandle() {
  return (
    <div className="md:hidden flex justify-center pt-2.5 pb-1 shrink-0">
      <div className="w-9 h-1 rounded-full bg-[var(--hairline-strong)]" />
    </div>
  );
}

export function OverlayCloseButton({ onClose, label }: { onClose: () => void; label: string }) {
  return (
    <button
      type="button"
      onClick={onClose}
      aria-label={label}
      className="min-w-11 min-h-11 inline-flex items-center justify-center rounded-lg p-0 text-[var(--ink-secondary)] hover:text-[var(--ink-primary)] hover:bg-[var(--stone-2)] focus:outline-none focus-visible:ring-1 focus-visible:ring-[var(--oculus)] transition-colors duration-120 cursor-pointer touch-manipulation"
    >
      <X className="w-4 h-4" />
    </button>
  );
}
