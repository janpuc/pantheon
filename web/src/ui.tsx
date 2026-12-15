import type { SelectOption } from "@pantheon/ui";
import type { Tank } from "./api";

export {
  Button,
  ChevronPulse,
  CodeBlock,
  Dialog,
  Kbd,
  OculusBeam,
  OculusBeamText,
  SegmentedTabs,
  Select,
  SlideDrawer,
  Switch,
  Toast,
} from "@pantheon/ui";
export type {
  ButtonProps,
  ButtonSize,
  ButtonVariant,
  ChevronPulseProps,
  CodeBlockProps,
  DialogProps,
  KbdProps,
  OculusBeamProps,
  OculusBeamTextProps,
  OculusBeamTone,
  OculusBeamVariant,
  SegmentedTabOption,
  SegmentedTabsProps,
  SelectOption,
  SelectProps,
  SlideDrawerProps,
  SwitchProps,
  ToastProps,
} from "@pantheon/ui";

export function shortModelName(model?: string): string {
  if (!model) return "";
  const parts = model.split("/");
  return parts[parts.length - 1] || model;
}

export function formatTTFT(ms?: number): string {
  if (!ms || ms <= 0) return "-";
  if (ms >= 1000) return `${(ms / 1000).toFixed(1)}s`;
  return `${Math.round(ms)}ms`;
}

export function buildGroupedModelOptions(models: string[], tanks?: Tank[]): SelectOption[] {
  const tankByModel = new Map<string, Tank>();
  for (const t of tanks || []) {
    if (!tankByModel.has(t.logical_model)) {
      tankByModel.set(t.logical_model, t);
    }
  }

  const groupOrder: Record<string, number> = {
    "Included Subscriptions": 0,
    "Gateway API": 1,
    Local: 2,
  };

  const items: SelectOption[] = models.map((m) => {
    const tank = tankByModel.get(m);
    const tier =
      tank?.cost_tier || (m.startsWith("sub/") ? "included" : m.startsWith("local/") ? "local" : "gateway");
    let group = "Gateway API";
    if (m.startsWith("sub/") || tier === "included") {
      group = "Included Subscriptions";
    } else if (m.startsWith("local/") || tier === "local") {
      group = "Local";
    }
    const parts = m.split("/");
    const provider = parts.length > 1 ? parts.slice(0, -1).join("/") : "";
    return {
      value: m,
      label: shortModelName(m),
      sublabel: provider || undefined,
      group,
      tier: tier === "included" ? "included" : tier === "flat" ? "flat" : tier === "local" ? "local" : undefined,
      title: m,
    };
  });

  items.sort((a, b) => {
    const ga = groupOrder[a.group || "Gateway API"] ?? 9;
    const gb = groupOrder[b.group || "Gateway API"] ?? 9;
    if (ga !== gb) return ga - gb;
    return a.value.localeCompare(b.value);
  });
  return items;
}
