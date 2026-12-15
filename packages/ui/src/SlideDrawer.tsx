import React, { useEffect } from "react";
import { X } from "lucide-react";
import { OculusBeam, OculusBeamTone } from "./OculusBeam";

export interface SlideDrawerProps {
  open: boolean;
  onClose: () => void;
  title?: React.ReactNode;
  subtitle?: React.ReactNode;
  headerLeft?: React.ReactNode;
  headerActions?: React.ReactNode;
  footer?: React.ReactNode;
  children: React.ReactNode;
  zIndexClass?: string;
  closeOnEscape?: boolean;
  loading?: boolean;
  loadingTone?: OculusBeamTone;
}

export function SlideDrawer({
  open,
  onClose,
  title,
  subtitle,
  headerLeft,
  headerActions,
  footer,
  children,
  zIndexClass = "z-50",
  closeOnEscape = true,
  loading = false,
  loadingTone = "oculus",
}: SlideDrawerProps) {
  useEffect(() => {
    if (!open || !closeOnEscape) return;
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === "Escape" && !e.defaultPrevented) {
        e.preventDefault();
        onClose();
      }
    };
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, [open, closeOnEscape, onClose]);

  if (!open) return null;

  return (
    <div
      onClick={onClose}
      className={`basalt-backdrop fixed inset-0 ${zIndexClass} bg-black/60 flex items-end md:items-stretch md:justify-end`}
    >
      <div
        onClick={(e) => e.stopPropagation()}
        className="basalt-drawer basalt-rim cr-safe-bottom w-full max-h-[90dvh] md:max-h-none md:max-w-2xl md:h-full bg-[var(--stone-1)] border-t md:border-t-0 md:border-l border-[var(--hairline-strong)] rounded-none shadow-2xl flex flex-col overflow-hidden"
      >
        <div className="md:hidden flex justify-center pt-2.5 pb-1 shrink-0">
          <div className="w-10 h-[2px] bg-[var(--hairline-strong)]" />
        </div>
        <div className="relative h-14 shrink-0 px-6 border-b border-[var(--hairline)] flex items-center justify-between gap-3">
          <div className="min-w-0 flex items-center gap-2.5">
            {headerLeft ? (
              headerLeft
            ) : (
              <div className="min-w-0">
                <div className="font-display text-sm font-semibold tracking-tight flex items-center gap-2 truncate text-[var(--ink-primary)]">
                  {title}
                </div>
                {subtitle && (
                  <div className="text-[11px] font-mono text-[var(--ink-secondary)] truncate mt-0.5">
                    {subtitle}
                  </div>
                )}
              </div>
            )}
          </div>
          <div className="flex items-center gap-2 shrink-0">
            {headerActions}
            <button
              type="button"
              onClick={onClose}
              aria-label="Close panel"
              className="p-1.5 rounded-[2px] text-[var(--ink-secondary)] hover:text-[var(--ink-primary)] hover:bg-[var(--stone-2)] focus:outline-none focus-visible:ring-1 focus-visible:ring-[var(--oculus)] transition-colors duration-120 cursor-pointer"
            >
              <X className="w-4 h-4" />
            </button>
          </div>
          {loading && (
            <OculusBeam
              variant="hairline"
              tone={loadingTone}
              thickness={2}
              className="absolute inset-x-0 -bottom-[1px]"
            />
          )}
        </div>
        <div className="flex-1 overflow-y-auto px-6 py-5 space-y-5">{children}</div>
        {footer && (
          <div className="shrink-0 px-6 py-3.5 border-t border-[var(--hairline)] bg-[var(--stone-1)]">
            {footer}
          </div>
        )}
      </div>
    </div>
  );
}
