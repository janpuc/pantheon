import type { SelectOption } from "@pantheon/ui";
import type { Tank } from "./api";

export * from "@pantheon/ui";

export function shortModelName(model?: string): string {
  if (!model) return "";
  const parts = model.split("/");
  return parts[parts.length - 1] || model;
}

export function formatTTFT(ms?: number): string {
  if (!ms || ms <= 0) return "-";
  return ms >= 1000 ? `${(ms / 1000).toFixed(1)}s` : `${Math.round(ms)}ms`;
}

const MODEL_GROUP_ORDER: Record<string, number> = { "Included Subscriptions": 0, "Gateway API": 1, Local: 2 };

export function buildGroupedModelOptions(models: string[], tanks?: Tank[]): SelectOption[] {
  const tankByModel = new Map<string, Tank>();
  for (const t of tanks || []) if (!tankByModel.has(t.logical_model)) tankByModel.set(t.logical_model, t);

  return models
    .map((m): SelectOption => {
      const tier = tankByModel.get(m)?.cost_tier || (m.startsWith("sub/") ? "included" : m.startsWith("local/") ? "local" : "gateway");
      const group = m.startsWith("sub/") || tier === "included" ? "Included Subscriptions" : m.startsWith("local/") || tier === "local" ? "Local" : "Gateway API";
      const parts = m.split("/");
      return {
        value: m,
        label: shortModelName(m),
        sublabel: parts.length > 1 ? parts.slice(0, -1).join("/") : undefined,
        group,
        tier: tier === "included" || tier === "flat" || tier === "local" ? tier : undefined,
        title: m,
      };
    })
    .sort((a, b) => (MODEL_GROUP_ORDER[a.group || "Gateway API"] ?? 9) - (MODEL_GROUP_ORDER[b.group || "Gateway API"] ?? 9) || a.value.localeCompare(b.value));
}
