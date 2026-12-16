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

const TIER0_FRONTIER_RE = /(?:^|\/)(?:claude-fable(?:-5-2)?|gpt-6\.3-astra|gemini-4-carbon)(?:$|[-/])/i;

const TIER1_WORKHORSE_PRIORITY = [
  "sub/codex/gpt-6.2-sol",
  "sub/claude/claude-opus-5-5",
  "sub/agy/gemini-4-neon",
  "sub/claude/claude-sonnet-5-5",
  "sub/agy/gemini-4-hydrogen",
  "opencode-go/deepseek-v4.1-flash",
];

export function isTier0FrontierModel(model?: string): boolean {
  if (!model) return false;
  return TIER0_FRONTIER_RE.test(model.trim());
}

export function pickDefaultCompareModels(models: string[]): [string, string] {
  if (!models.length) return ["", ""];
  const nonFrontier = models.filter((m) => !isTier0FrontierModel(m));
  const pool = nonFrontier.length > 0 ? nonFrontier : models;

  const findInPool = (preferred: string, exclude?: string): string | undefined => {
    const exact = pool.find((m) => m === preferred && m !== exclude);
    if (exact) return exact;
    const prefShort = shortModelName(preferred).toLowerCase();
    return pool.find((m) => m !== exclude && shortModelName(m).toLowerCase() === prefShort);
  };

  let first = "";
  for (const cand of TIER1_WORKHORSE_PRIORITY) {
    const match = findInPool(cand);
    if (match) {
      first = match;
      break;
    }
  }
  if (!first) first = pool[0] || "";

  let second = "";
  for (const cand of TIER1_WORKHORSE_PRIORITY) {
    const match = findInPool(cand, first);
    if (match) {
      second = match;
      break;
    }
  }
  if (!second) {
    second = pool.find((m) => m !== first) || first;
  }
  return [first, second];
}

function modelTierSortRank(model: string): number {
  const exactIdx = TIER1_WORKHORSE_PRIORITY.indexOf(model);
  if (exactIdx >= 0) return exactIdx;
  if (isTier0FrontierModel(model)) return 100;
  return 50;
}

export function buildGroupedModelOptions(models: string[], tanks?: Tank[]): SelectOption[] {
  const tankByModel = new Map<string, Tank>();
  for (const t of tanks || []) if (!tankByModel.has(t.logical_model)) tankByModel.set(t.logical_model, t);

  return models
    .map((m): SelectOption => {
      const frontier = isTier0FrontierModel(m);
      const rawTier = tankByModel.get(m)?.cost_tier || (m.startsWith("sub/") ? "included" : m.startsWith("local/") ? "local" : "gateway");
      const group = m.startsWith("sub/") || rawTier === "included" ? "Included Subscriptions" : m.startsWith("local/") || rawTier === "local" ? "Local" : "Gateway API";
      const parts = m.split("/");
      const sublabel = parts.length > 1 ? parts.slice(0, -1).join("/") : undefined;
      const tier = frontier
        ? "frontier"
        : rawTier === "included" || rawTier === "flat" || rawTier === "local"
          ? rawTier
          : undefined;
      return {
        value: m,
        label: shortModelName(m),
        sublabel,
        group,
        tier,
        title: frontier ? `${m} (Tier 0 Frontier)` : m,
      };
    })
    .sort(
      (a, b) =>
        (MODEL_GROUP_ORDER[a.group || "Gateway API"] ?? 9) - (MODEL_GROUP_ORDER[b.group || "Gateway API"] ?? 9) ||
        modelTierSortRank(a.value) - modelTierSortRank(b.value) ||
        a.value.localeCompare(b.value)
    );
}
