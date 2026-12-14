import React from "react";
import { X } from "lucide-react";

export interface ToastProps {
  message: string;
  onDismiss?: () => void;
}

export function Toast({ message, onDismiss }: ToastProps) {
  if (!message) return null;
  return (
    <div
      role="status"
      aria-live="polite"
      className="basalt-toast basalt-rim fixed bottom-20 md:bottom-5 right-4 md:right-5 z-50 max-w-sm rounded-none border border-[var(--hairline-strong)] border-l-2 border-l-[var(--oculus)] bg-[var(--stone-1)] px-3.5 py-2.5 text-xs font-mono text-[var(--ink-primary)] shadow-2xl flex items-center gap-3"
    >
      <span className="truncate">{message}</span>
      {onDismiss && (
        <button
          type="button"
          onClick={onDismiss}
          aria-label="Dismiss notification"
          className="p-0.5 rounded-[2px] text-[var(--ink-muted)] hover:text-[var(--ink-primary)] cursor-pointer shrink-0"
        >
          <X className="w-3.5 h-3.5" />
        </button>
      )}
    </div>
  );
}
