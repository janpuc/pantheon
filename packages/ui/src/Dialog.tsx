import React, { useEffect } from "react";
import { X } from "lucide-react";
import { OculusBeam, OculusBeamTone } from "./OculusBeam";

export interface DialogProps {
  open: boolean;
  onClose: () => void;
  title?: React.ReactNode;
  headerRight?: React.ReactNode;
  maxWidthClass?: string;
  alignTop?: boolean;
  zIndexClass?: string;
  closeOnEscape?: boolean;
  loading?: boolean;
  loadingTone?: OculusBeamTone;
  children: React.ReactNode;
}

export function Dialog({
  open,
  onClose,
  title,
  headerRight,
  maxWidthClass = "md:max-w-lg",
  alignTop = false,
  zIndexClass = "z-50",
  closeOnEscape = true,
  loading = false,
  loadingTone = "oculus",
  children,
}: DialogProps) {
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
      className={`basalt-backdrop fixed inset-0 ${zIndexClass} bg-black/60 flex items-end ${
        alignTop ? "md:items-start md:pt-[14vh]" : "md:items-center"
      } justify-center md:p-4`}
    >
      <div
        onClick={(e) => e.stopPropagation()}
        className={`relative basalt-dialog basalt-rim cr-safe-bottom w-full max-h-[85dvh] ${maxWidthClass} rounded-none border-t md:border border-[var(--hairline-strong)] bg-[var(--stone-1)] shadow-2xl overflow-hidden flex flex-col`}
      >
        {loading && (
          <OculusBeam
            variant="hairline"
            tone={loadingTone}
            thickness={2}
            className="absolute inset-x-0 top-0 z-20"
          />
        )}
        <div className="md:hidden flex justify-center pt-2.5 pb-1 shrink-0">
          <div className="w-10 h-[2px] bg-[var(--hairline-strong)]" />
        </div>
        {title !== undefined && (
          <div className="h-14 shrink-0 px-6 border-b border-[var(--hairline)] flex items-center justify-between gap-3">
            <h3 className="font-display text-sm font-semibold tracking-tight flex items-center gap-2 text-[var(--ink-primary)] truncate">
              {title}
            </h3>
            <div className="flex items-center gap-2 shrink-0">
              {headerRight}
              <button
                type="button"
                onClick={onClose}
                aria-label="Close dialog"
                className="p-1.5 rounded-[2px] text-[var(--ink-secondary)] hover:text-[var(--ink-primary)] hover:bg-[var(--stone-2)] focus:outline-none focus-visible:ring-1 focus-visible:ring-[var(--oculus)] transition-colors duration-120 cursor-pointer"
              >
                <X className="w-4 h-4" />
              </button>
            </div>
          </div>
        )}
        {children}
      </div>
    </div>
  );
}
