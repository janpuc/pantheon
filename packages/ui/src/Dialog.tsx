import type { ReactNode } from "react";
import { OculusBeam, type OculusBeamTone } from "./OculusBeam";
import { MobileDragHandle, OverlayCloseButton, useEscapeKey } from "./overlay";

export interface DialogProps {
  open: boolean;
  onClose: () => void;
  title?: ReactNode;
  headerRight?: ReactNode;
  maxWidthClass?: string;
  alignTop?: boolean;
  zIndexClass?: string;
  closeOnEscape?: boolean;
  loading?: boolean;
  loadingTone?: OculusBeamTone;
  children: ReactNode;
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
  useEscapeKey(open, closeOnEscape, onClose);
  if (!open) return null;

  return (
    <div
      onClick={onClose}
      className={`basalt-backdrop fixed inset-0 ${zIndexClass} bg-black/55 backdrop-blur-[2px] flex items-end ${
        alignTop ? "md:items-start md:pt-[14vh]" : "md:items-center"
      } justify-center md:p-4 overscroll-contain touch-none`}
    >
      <div
        onClick={(e) => e.stopPropagation()}
        className={`relative basalt-dialog basalt-rim cr-safe-bottom-kb touch-auto w-full max-h-[calc(var(--app-height,100dvh)-1.5rem)] md:max-h-[85dvh] ${maxWidthClass} rounded-t-3xl md:rounded-2xl border-t md:border border-[var(--hairline-strong)] bg-[var(--stone-1)] shadow-2xl overflow-hidden flex flex-col`}
      >
        {loading && (
          <div className="pointer-events-none absolute inset-x-0 top-0 z-20">
            <OculusBeam variant="hairline" tone={loadingTone} thickness={2} />
          </div>
        )}
        <MobileDragHandle />
        {title !== undefined && (
          <div className="min-h-13 shrink-0 px-4 sm:px-5 border-b border-[var(--hairline)] flex items-center justify-between gap-3">
            <h3 className="font-display text-[15px] font-semibold tracking-tight flex items-center gap-2 min-w-0 text-[var(--ink-primary)] truncate">
              {title}
            </h3>
            <div className="flex items-center gap-1 shrink-0">
              {headerRight}
              <OverlayCloseButton onClose={onClose} label="Close dialog" />
            </div>
          </div>
        )}
        {children}
      </div>
    </div>
  );
}
