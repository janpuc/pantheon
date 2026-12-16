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
const MODEL_TIER_RANK: Record<string, number> = { workhorse: 0, fast: 1, "": 2, micro: 3, frontier: 100 };

export function isTier0FrontierModel(model?: string, tanks?: Tank[]): boolean {
  if (!model || !tanks?.length) return false;
  const target = model.trim().toLowerCase();
  return tanks.some((t) => t.logical_model.toLowerCase() === target && t.tier === "frontier");
}

export function pickDefaultCompareModels(models: string[], options?: SelectOption[]): [string, string] {
  if (!models.length) return ["", ""];
  const tierByModel = new Map<string, string>();
  for (const o of options || []) {
    if (o.tier) tierByModel.set(o.value, o.tier);
  }
  const nonFrontier = models.filter((m) => tierByModel.get(m) !== "frontier");
  const pool = nonFrontier.length > 0 ? nonFrontier : models;
  const ranked = [...pool].sort((a, b) => {
    const ra = MODEL_TIER_RANK[tierByModel.get(a) || ""] ?? 2;
    const rb = MODEL_TIER_RANK[tierByModel.get(b) || ""] ?? 2;
    return ra - rb;
  });
  const first = ranked[0] || "";
  const second = ranked.find((m) => m !== first) || first;
  return [first, second];
}

export function buildGroupedModelOptions(models: string[], tanks?: Tank[]): SelectOption[] {
  const tankByModel = new Map<string, Tank>();
  for (const t of tanks || []) if (!tankByModel.has(t.logical_model)) tankByModel.set(t.logical_model, t);

  return models
    .map((m): SelectOption => {
      const tank = tankByModel.get(m);
      const declaredTier = (tank?.tier || "").toLowerCase();
      const frontier = declaredTier === "frontier";
      const rawCost = tank?.cost_tier || (m.startsWith("sub/") ? "included" : m.startsWith("local/") ? "local" : "gateway");
      const group = m.startsWith("sub/") || rawCost === "included" ? "Included Subscriptions" : m.startsWith("local/") || rawCost === "local" ? "Local" : "Gateway API";
      const parts = m.split("/");
      const sublabel = parts.length > 1 ? parts.slice(0, -1).join("/") : undefined;
      const tier = frontier
        ? "frontier"
        : declaredTier === "workhorse" || declaredTier === "fast" || declaredTier === "micro"
          ? declaredTier
          : rawCost === "included" || rawCost === "flat" || rawCost === "local"
            ? rawCost
            : undefined;
      return {
        value: m,
        label: shortModelName(m),
        sublabel,
        group,
        tier,
        title: frontier ? `${m} (Frontier)` : m,
      };
    })
    .sort((a, b) => {
      const ga = MODEL_GROUP_ORDER[a.group || "Gateway API"] ?? 9;
      const gb = MODEL_GROUP_ORDER[b.group || "Gateway API"] ?? 9;
      if (ga !== gb) return ga - gb;
      const ta = MODEL_TIER_RANK[tankByModel.get(a.value)?.tier || ""] ?? 2;
      const tb = MODEL_TIER_RANK[tankByModel.get(b.value)?.tier || ""] ?? 2;
      if (ta !== tb) return ta - tb;
      return a.value.localeCompare(b.value);
    });
}
