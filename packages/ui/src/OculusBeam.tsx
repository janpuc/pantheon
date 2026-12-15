import React from "react";

export type OculusBeamTone = "oculus" | "amber" | "crimson";
export type OculusBeamVariant = "hairline" | "shaft" | "vertical" | "micro";

export interface OculusBeamProps {
  variant?: OculusBeamVariant;
  tone?: OculusBeamTone;
  thickness?: 1 | 2;
  label?: string;
  className?: string;
}

export function OculusBeam({
  variant = "hairline",
  tone = "oculus",
  thickness = 2,
  label,
  className = "",
}: OculusBeamProps) {
  if (variant === "shaft") {
    return (
      <div
        role="status"
        aria-live="polite"
        className={`flex flex-col items-center justify-center py-10 select-none ${className}`}
      >
        <div className={`oculus-shaft-aperture oculus-tone-${tone}`} aria-hidden="true" />
        <div className={`oculus-shaft-column oculus-tone-${tone}`} aria-hidden="true">
          <div className="oculus-shaft-pulse" />
        </div>
        {label && (
          <OculusBeamText tone={tone} className="mt-4 text-xs font-mono tracking-wide">
            {label}
          </OculusBeamText>
        )}
      </div>
    );
  }

  if (variant === "vertical") {
    return (
      <span
        aria-hidden="true"
        className={`oculus-beam-vertical oculus-tone-${tone} ${thickness === 1 ? "w-[1px]" : "w-[2px]"} ${className}`}
      >
        <span className="oculus-beam-vertical-bar" />
      </span>
    );
  }

  if (variant === "micro") {
    return (
      <span
        aria-hidden="true"
        className={`oculus-beam-micro oculus-tone-${tone} ${className}`}
      >
        <span className="oculus-beam-micro-bar" />
      </span>
    );
  }

  return (
    <div
      aria-hidden="true"
      className={`oculus-beam-hairline oculus-tone-${tone} ${thickness === 1 ? "h-[1px]" : "h-[2px]"} ${className}`}
    >
      <div className="oculus-beam-hairline-bar" />
    </div>
  );
}

export interface OculusBeamTextProps {
  tone?: OculusBeamTone;
  children: React.ReactNode;
  className?: string;
}

export function OculusBeamText({
  tone = "oculus",
  children,
  className = "",
}: OculusBeamTextProps) {
  return (
    <span className={`oculus-beam-text oculus-tone-${tone} ${className}`}>
      {children}
    </span>
  );
}

export interface ChevronPulseProps {
  tone?: OculusBeamTone;
  className?: string;
}

/**
 * 1-cell calm chevron pulse ("›" <-> "»") for tight inline slots
 * (inline uploading composer tokens, compact step chips, narrow badges).
 */
export function ChevronPulse({ tone = "oculus", className = "" }: ChevronPulseProps) {
  return (
    <span aria-hidden="true" className={`oculus-chevron-pulse oculus-tone-${tone} ${className}`}>
      <span className="oculus-chevron-single">›</span>
      <span className="oculus-chevron-double">»</span>
    </span>
  );
}
