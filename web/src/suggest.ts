// Client-side Tier-0 ghost-text helpers for the Stream composer (0ms Fish-shell feel).

export function nextWordFromSuffix(suffix: string): { accepted: string; rest: string } {
  if (!suffix) return { accepted: "", rest: "" };
  const chars = Array.from(suffix);
  let i = 0;
  while (i < chars.length && /\s/.test(chars[i])) i++;
  while (i < chars.length && !/\s/.test(chars[i])) i++;
  if (i === 0) return { accepted: "", rest: suffix };
  return {
    accepted: chars.slice(0, i).join(""),
    rest: chars.slice(i).join(""),
  };
}

export function localGhostMatch(
  prefix: string,
  history: string[],
  projectIds: string[]
): string {
  if (!prefix || prefix.includes("\n")) return "";
  const lower = prefix.toLowerCase();

  // Instant /in <project> project slug match.
  if (lower.startsWith("/in ")) {
    const partial = prefix.slice(4);
    if (partial && !/\s/.test(partial)) {
      const lp = partial.toLowerCase();
      for (const id of projectIds) {
        if (id.length > partial.length && id.toLowerCase().startsWith(lp)) {
          return id.slice(partial.length);
        }
      }
    }
    return "";
  }

  const trimmed = prefix.trim();
  if (trimmed.length < 2 || trimmed.startsWith("/")) return "";

  for (let i = history.length - 1; i >= 0; i--) {
    const h = history[i];
    if (!h || h.includes("\n") || h.length <= prefix.length) continue;
    if (h.toLowerCase().startsWith(lower)) {
      return h.slice(prefix.length, prefix.length + 120);
    }
  }
  return "";
}
