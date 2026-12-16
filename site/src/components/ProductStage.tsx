import { useState, type KeyboardEvent } from "react";
import { Activity, Check, CheckCircle2, ChevronDown, ChevronRight, Code2, Cpu, FileText, GitBranch, GitFork, MessageSquare, RotateCcw, Snowflake, Terminal } from "lucide-react";
import { Button, Kbd, SegmentedTabs } from "@pantheon/ui";

type StageSurface = "stream" | "forge" | "tui";
type ForgeInspectorTab = "diff" | "xray" | "timetravel";

const DEMO_PREFIX = "Check why the flux";
const DEMO_GHOST = " deployment paused in staging.";
const FORGE_STEPS = [
  ["WarmPool", "68ms claim"],
  ["Landlock + AST", "14.2s"],
  ["Sensors", "4.8s race"],
  ["Ready", "verified"],
];
const XRAY_EVENTS = [
  { kind: "EXEC", target: "go test -race ./middleware", status: "allowed", blocked: false },
  { kind: "WRITE", target: "/workspace/middleware/ratelimit.go", status: "allowed", blocked: false },
  { kind: "READ", target: "/opt/tc/go/bin/go (ImageVolume)", status: "ro-mount", blocked: false },
  { kind: "BLOCKED", target: "/var/run/secrets/token", status: "EACCES Landlock", blocked: true },
];
const DEMO_CODE = `const ks = await mcp.flux.get_kustomization({ namespace: "staging", name: "payments-api" })
const errs = await mcp.prometheus.query({ expr: 'rate(http_5xx_total{app="payments-api"}[5m])' })
const logs = await mcp.logs.tail({ app: "payments-api", level: "error", limit: 5 })
return { status: ks.condition, errorRate: errs.value, sample: logs[0].msg }`;

export function ProductStage({ embedded = false }: { embedded?: boolean }) {
  const [surface, setSurface] = useState<StageSurface>("stream");
  const [streamToolsOpen, setStreamToolsOpen] = useState(false);
  const [tuiToolsOpen, setTuiToolsOpen] = useState(false);
  const [forgeLanded, setForgeLanded] = useState(false);
  const [forgeFrozen, setForgeFrozen] = useState(false);
  const [forgeForked, setForgeForked] = useState(false);
  const [forgeTab, setForgeTab] = useState<ForgeInspectorTab>("diff");
  const [forgeDiffOpen, setForgeDiffOpen] = useState(true);
  const [demoTyped, setDemoTyped] = useState(DEMO_PREFIX);
  const [demoGhost, setDemoGhost] = useState(DEMO_GHOST);

  const acceptWord = () => {
    const match = demoGhost.match(/^(\s*\S+)/);
    if (!match) return;
    setDemoTyped((t) => t + match[1]);
    setDemoGhost((g) => g.slice(match[1].length));
  };
  const acceptAll = () => { if (!demoGhost) return; setDemoTyped((t) => t + demoGhost); setDemoGhost(""); };
  const resetGhost = () => { setDemoTyped(DEMO_PREFIX); setDemoGhost(DEMO_GHOST); };

  const onDemoKeyDown = (e: KeyboardEvent<HTMLDivElement>) => {
    if (!demoGhost) return;
    if (e.key === "Tab") { e.preventDefault(); acceptWord(); }
    else if (e.key === "ArrowRight") { e.preventDefault(); acceptAll(); }
    else if (e.key === "Escape") { e.preventDefault(); setDemoGhost(""); }
  };

  const stageBody = (
    <>
      <div className={embedded ? "flex justify-start mb-3" : "flex justify-center mb-6"}>
        <SegmentedTabs
          value={surface}
          onChange={setSurface}
          ariaLabel="Product surface preview"
          options={[
            { value: "stream", label: "Stream", icon: <MessageSquare className="w-3.5 h-3.5" /> },
            { value: "forge", label: "The Forge", icon: <GitBranch className="w-3.5 h-3.5" /> },
            { value: "tui", label: "Terminal TUI", icon: <Terminal className="w-3.5 h-3.5" /> },
          ]}
        />
      </div>

      <div className={`${embedded ? "w-full" : "mx-auto max-w-5xl"} border border-[var(--hairline-strong)] bg-[var(--stone-1)]/92 backdrop-blur-sm basalt-rim overflow-hidden`}>
        {surface === "stream" && (
          <div className="flex flex-col">
            <div className={`${embedded ? "h-10 px-3 sm:px-4" : "h-12 px-3 sm:px-6"} border-b border-[var(--hairline)] bg-[var(--stone-2)]/75 flex items-center justify-between gap-2 sm:gap-3`}>
              <div className="flex items-center gap-2 sm:gap-2.5 min-w-0">
                <img src="/icon.svg" alt="" className="w-4 h-4 shrink-0" />
                <span className="hidden sm:inline font-display text-xs font-semibold text-[var(--ink-primary)] shrink-0">Stream</span>
                <span className="border border-[var(--hairline-strong)] bg-[var(--stone-0)] px-2 sm:px-2.5 py-0.5 sm:py-1 font-mono text-[10px] sm:text-[11px] text-[var(--ink-primary)] min-w-0 truncate">/in payments-api</span>
                <span className="hidden md:inline border border-[var(--hairline)] bg-[var(--stone-0)] px-2 py-0.5 font-mono text-[10px] text-[var(--oculus)] shrink-0">LISTEN / NOTIFY</span>
              </div>
              <span className="inline-flex items-center gap-1.5 border border-[var(--hairline-strong)] bg-[var(--stone-0)] px-2 sm:px-2.5 py-0.5 sm:py-1 font-mono text-[10px] sm:text-[11px] text-[var(--ink-secondary)] shrink-0">
                <Cpu className="w-3 h-3 text-[var(--oculus)] shrink-0" /><span>claude-sonnet</span>
              </span>
            </div>

            <div className={`${embedded ? "p-4 sm:p-5 space-y-4 max-h-[42svh] overflow-y-auto" : "p-5 sm:p-7 space-y-6"} bg-[var(--stone-0)]/55`}>
              <div className="flex justify-end">
                <div className="max-w-xl border border-[var(--hairline-strong)] bg-[var(--stone-2)] px-4 py-2.5 text-sm text-[var(--ink-primary)]">
                  Why did the payments-api canary rollout pause in staging?
                </div>
              </div>

              <div className="space-y-3 max-w-3xl">
                <div className="flex flex-wrap items-center gap-2 text-xs">
                  <span className="font-mono font-semibold text-[var(--ink-primary)]">pantheon</span>
                  <span className="font-mono text-[11px] text-[var(--ink-muted)]">640 tok/s  2.1s</span>
                  <span className="border border-[var(--hairline)] bg-[var(--stone-1)] px-1.5 py-0.5 font-mono text-[10px] text-[var(--ink-secondary)]">RRF BM25 + pgvector</span>
                  <span className="border border-[var(--hairline)] bg-[var(--stone-1)] px-1.5 py-0.5 font-mono text-[10px] text-[var(--ink-muted)]">SCIP 18ms</span>
                </div>
                <div>
                  <button type="button" onClick={() => setStreamToolsOpen((o) => !o)} className="inline-flex items-center gap-1.5 border border-[var(--hairline-strong)] bg-[var(--stone-1)] px-3 py-1.5 font-mono text-xs text-[var(--ink-secondary)] hover:border-[var(--oculus)]/60 hover:text-[var(--ink-primary)] transition-colors duration-120 cursor-pointer">
                    {streamToolsOpen ? <ChevronDown className="w-3.5 h-3.5 text-[var(--oculus)]" /> : <ChevronRight className="w-3.5 h-3.5 text-[var(--oculus)]" />}
                    <span>3 actions (Ctrl+O)</span>
                  </button>
                  {streamToolsOpen && (
                    <div className="mt-2.5 border border-[var(--hairline-strong)] bg-[var(--stone-0)] p-4 space-y-3 font-mono text-xs">
                      <div className="flex items-center justify-between text-[11px] text-[var(--ink-muted)]"><span className="text-[var(--oculus)]">execute_code</span><span>3/3 ok  410ms</span></div>
                      <pre className="overflow-x-auto text-[var(--ink-primary)] leading-relaxed">{DEMO_CODE}</pre>
                      <div className="border border-[var(--hairline)] bg-[var(--stone-1)] px-3 py-2 text-[11px] text-[var(--ink-secondary)]">
                        {`{"status":"HealthCheckFailed","errorRate":0.042,"sample":"rate limiter store missing REDIS_URL"}`}
                      </div>
                    </div>
                  )}
                </div>
                <div className="text-sm leading-relaxed text-[var(--ink-primary)]/90 space-y-2">
                  <p>The staging rollout paused on <code className="font-mono text-xs text-[var(--oculus)] bg-[var(--stone-2)] border border-[var(--hairline)] px-1.5 py-0.5">HealthCheckFailed</code> after the new rate-limit middleware raised a 4.2% 5xx rate on startup.</p>
                  <p className="text-[var(--ink-secondary)]">Logs show <code className="font-mono text-xs text-[var(--ink-primary)] bg-[var(--stone-2)] border border-[var(--hairline)] px-1.5 py-0.5">REDIS_URL</code> is unset on the staging Deployment, so the middleware falls back to an error instead of an in-memory bucket.</p>
                </div>
              </div>
            </div>

            <div className={`${embedded ? "px-4 sm:px-5 pb-3.5 pt-3" : "px-5 sm:px-7 pb-5 pt-3.5"} border-t border-[var(--hairline)] bg-[var(--stone-1)]`}>
              <div tabIndex={0} role="textbox" aria-label="Interactive ghost-text preview" onKeyDown={onDemoKeyDown} className="border border-[var(--hairline-strong)] bg-[var(--stone-0)] px-4 py-3 flex items-center justify-between gap-3 focus:outline-none focus:border-[var(--oculus)] transition-colors">
                <div className="font-sans text-sm whitespace-normal break-words leading-snug min-w-0">
                  <span className="text-[var(--ink-primary)]">{demoTyped}</span>
                  <span aria-hidden="true" className="inline-block w-[1.5px] h-[1.05em] bg-[#22d3ee] align-[-0.14em] mx-[1px]" />
                  {demoGhost && (
                    <button type="button" onClick={acceptAll} className="text-[var(--ink-muted)] hover:text-[var(--ink-secondary)] transition-colors cursor-pointer text-left" title="Click or press Right Arrow to accept">
                      {demoGhost}
                    </button>
                  )}
                </div>
                {demoGhost ? (
                  <button type="button" onClick={acceptAll} aria-label="Accept inline suggestion" className="shrink-0 cursor-pointer"><Kbd>→</Kbd></button>
                ) : (
                  <button type="button" onClick={resetGhost} className="shrink-0 border border-[var(--hairline-strong)] bg-[var(--stone-2)] px-2 py-0.5 font-mono text-[10px] text-[var(--ink-secondary)] hover:text-[var(--ink-primary)] transition-colors cursor-pointer">Reset</button>
                )}
              </div>
              <div className="mt-2.5 flex items-center justify-between gap-3 text-[11px] font-mono text-[var(--ink-muted)]">
                <span className="hidden sm:inline">0ms IndexedDB PWA cache + WebAuthn PRF</span>
                <div className="flex items-center justify-end gap-3 ml-auto">
                  {([["Tab", "word", () => (demoGhost ? acceptWord() : resetGhost())], ["→", "accept", () => (demoGhost ? acceptAll() : resetGhost())], ["Esc", "dismiss", () => (demoGhost ? setDemoGhost("") : resetGhost())]] as const).map(([key, label, fn]) => (
                    <button key={label} type="button" onClick={fn} className="inline-flex items-center gap-1 hover:text-[var(--ink-primary)] transition-colors cursor-pointer">
                      <Kbd>{key}</Kbd><span>{label}</span>
                    </button>
                  ))}
                </div>
              </div>
            </div>
          </div>
        )}

        {surface === "forge" && (
          <div className={`${embedded ? "p-4 sm:p-5 space-y-4 max-h-[62svh] overflow-y-auto" : "p-5 sm:p-7 space-y-5"} bg-[var(--stone-0)]/55`}>
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div className="flex items-center gap-2.5">
                <span className="font-display text-sm font-semibold text-[var(--ink-primary)]">The Forge</span>
                <span className={`border px-2 py-0.5 font-mono text-[11px] ${forgeLanded ? "border-emerald-400/40 bg-emerald-400/10 text-emerald-400" : forgeFrozen ? "border-[var(--oculus)]/40 bg-[var(--oculus-dim)] text-[var(--oculus)]" : "border-[var(--amber)]/40 bg-[var(--amber)]/12 text-[var(--amber)]"}`}>
                  {forgeLanded ? "landed on main" : forgeFrozen ? "frozen 0 B RAM" : "1 ready"}
                </span>
              </div>
              <span className="font-mono text-[11px] text-[var(--ink-muted)]">jj Change Graph  /git/payments-api.git</span>
            </div>

            <div className="border border-[var(--hairline)] bg-[var(--stone-0)] px-3.5 py-2.5 font-mono text-xs space-y-1.5">
              <div className="flex items-center justify-between gap-2 text-[var(--ink-muted)]">
                <span>│  @ main  4c91e0  payments-api origin</span>
                <span className="text-[10px]">HEAD</span>
              </div>
              <div className="flex items-center justify-between gap-2 text-[var(--ink-primary)]">
                <span className="truncate">
                  <span className={forgeLanded ? "text-emerald-400" : forgeFrozen ? "text-[var(--oculus)]" : "text-[var(--amber)]"}>
                    {forgeLanded ? "├─ ✓ " : forgeFrozen ? "├─ ❄ " : "├─ ◆ "}
                  </span>
                  <span>k8m2r9  Add rate-limit middleware and tests</span>
                </span>
                <span className="shrink-0 text-[10px] text-[var(--oculus)]">AST +114 -6</span>
              </div>
              {forgeForked && (
                <div className="flex items-center justify-between gap-2 text-[var(--oculus)]">
                  <span className="truncate">╰─ ◇ k8m2r9-b  Forked race branch (CRIU + jj op)</span>
                  <span className="shrink-0 text-[10px]">forging</span>
                </div>
              )}
            </div>

            <div className="border border-[var(--hairline-strong)] border-l-2 border-l-[var(--oculus)] bg-[var(--stone-1)] basalt-rim p-4 sm:p-5 space-y-4">
              <div className="flex flex-col sm:flex-row sm:items-start sm:justify-between gap-3">
                <div className="space-y-1.5">
                  <div className="flex flex-wrap items-center gap-2 font-mono text-[11px]">
                    <span className="border border-[var(--oculus)]/35 bg-[var(--oculus-dim)] px-2 py-0.5 text-[var(--oculus)]">payments-api</span>
                    <span className="border border-[var(--hairline)] bg-[var(--stone-0)] px-2 py-0.5 text-[var(--ink-secondary)]">2/2 checks passed</span>
                    <span className="border border-[var(--hairline)] bg-[var(--stone-0)] px-2 py-0.5 text-[var(--ink-muted)]">Landlock LSM</span>
                  </div>
                  <h3 className="font-display text-base sm:text-lg font-semibold text-[var(--ink-primary)]">Add rate-limit middleware and tests</h3>
                </div>
                <div className="flex items-center gap-1 font-mono text-[11px] shrink-0">
                  {([["diff", "Diff"], ["xray", "X-Ray"], ["timetravel", "Time-Travel"]] as const).map(([id, label]) => (
                    <button
                      key={id}
                      type="button"
                      onClick={() => setForgeTab(id)}
                      className={`px-2.5 py-1 border transition-colors duration-120 cursor-pointer ${forgeTab === id ? "border-[var(--oculus)] bg-[var(--oculus-dim)] text-[var(--oculus)]" : "border-[var(--hairline)] bg-[var(--stone-0)] text-[var(--ink-muted)] hover:text-[var(--ink-primary)]"}`}
                    >
                      {label}
                    </button>
                  ))}
                </div>
              </div>

              {forgeTab === "diff" && (
                <div className="space-y-3.5">
                  <div className="border border-[var(--hairline)] bg-[var(--stone-0)] px-3.5 py-2.5 grid grid-cols-2 sm:grid-cols-4 gap-3 sm:gap-2 text-xs font-mono">
                    {FORGE_STEPS.map(([name, time]) => (
                      <div key={name} className="flex items-center gap-2">
                        <CheckCircle2 className="w-3.5 h-3.5 text-[var(--oculus)] shrink-0" />
                        <div className="min-w-0">
                          <div className="text-[var(--ink-primary)] text-[11px]">{name}</div>
                          <div className="text-[10px] text-[var(--ink-muted)] truncate">{time}</div>
                        </div>
                      </div>
                    ))}
                  </div>

                  <div className="flex flex-wrap items-center gap-2">
                    {["middleware/ratelimit.go", "middleware/ratelimit_test.go"].map((file) => (
                      <button key={file} type="button" onClick={() => setForgeDiffOpen((v) => !v)} className="inline-flex items-center gap-1.5 border border-[var(--hairline-strong)] bg-[var(--stone-0)] px-2.5 py-1 font-mono text-xs text-[var(--ink-primary)] hover:border-[var(--oculus)]/60 transition-colors duration-120 cursor-pointer">
                        <FileText className="w-3 h-3 text-[var(--oculus)]" /><span>{file}</span>
                      </button>
                    ))}
                  </div>

                  {forgeDiffOpen && (
                    <pre className="border border-[var(--hairline)] bg-[var(--stone-0)] p-3.5 font-mono text-xs overflow-x-auto leading-relaxed">
                      <div className="text-[var(--oculus)]">@@ -14,6 +14,12 @@ func NewLimiter(cfg Config) Limiter {"{"}</div>
                      <div className="text-emerald-400">+  if strings.TrimSpace(cfg.RedisURL) == "" {"{"}</div>
                      <div className="text-emerald-400">+    return NewMemoryBucket(cfg.RequestsPerMin, cfg.Burst)</div>
                      <div className="text-emerald-400">+  {"}"}</div>
                      <div className="text-[var(--ink-secondary)]">   return NewRedisBucket(cfg.RedisURL, cfg.RequestsPerMin, cfg.Burst)</div>
                    </pre>
                  )}
                </div>
              )}

              {forgeTab === "xray" && (
                <div className="border border-[var(--hairline)] bg-[var(--stone-0)] divide-y divide-[var(--hairline)] font-mono text-xs">
                  {XRAY_EVENTS.map((ev) => (
                    <div key={ev.target} className="px-3.5 py-2 flex items-center justify-between gap-3">
                      <div className="flex items-center gap-2.5 min-w-0">
                        <span className={`px-1.5 py-0.5 text-[10px] border shrink-0 ${ev.blocked ? "border-[var(--amber)]/50 bg-[var(--amber)]/12 text-[var(--amber)]" : "border-[var(--hairline)] bg-[var(--stone-1)] text-[var(--oculus)]"}`}>{ev.kind}</span>
                        <span className="truncate text-[var(--ink-primary)]">{ev.target}</span>
                      </div>
                      <span className={`text-[11px] shrink-0 ${ev.blocked ? "text-[var(--amber)]" : "text-[var(--ink-muted)]"}`}>{ev.status}</span>
                    </div>
                  ))}
                </div>
              )}

              {forgeTab === "timetravel" && (
                <div className="border border-[var(--hairline)] bg-[var(--stone-0)] p-3.5 font-mono text-xs space-y-2">
                  <div className="flex flex-wrap items-center justify-between gap-2 text-[var(--ink-secondary)]">
                    <span>BLAKE3 Checkpoint Blob</span>
                    <span className="text-[var(--oculus)]">b3:9f4a8c12e7d1</span>
                  </div>
                  <div className="flex flex-wrap items-center justify-between gap-2 text-[var(--ink-secondary)]">
                    <span>CRIU + jj Operation State</span>
                    <span className="text-[var(--ink-primary)]">{forgeFrozen ? "Frozen at 0 B worker RAM" : "WarmPool ready for checkpoint"}</span>
                  </div>
                  <div className="flex flex-wrap items-center justify-between gap-2 text-[var(--ink-secondary)]">
                    <span>Parallel Fork Branch</span>
                    <span className="text-[var(--ink-primary)]">{forgeForked ? "k8m2r9-b active in Change Graph" : "Click Fork Here to branch"}</span>
                  </div>
                </div>
              )}

              <div className="flex flex-wrap items-center gap-2 pt-1">
                <Button variant="primary" size="md" onClick={() => setForgeLanded((v) => !v)}>
                  {forgeLanded && <Check className="w-3.5 h-3.5" />}
                  <span>{forgeLanded ? "Landed on main" : "Land to main"}</span>
                </Button>
                {forgeLanded && (
                  <Button variant="secondary" size="md" onClick={() => setForgeLanded(false)}>
                    <RotateCcw className="w-3.5 h-3.5 text-[var(--oculus)]" /><span>jj undo</span>
                  </Button>
                )}
                <Button variant="secondary" size="md" onClick={() => { setForgeFrozen((v) => !v); setForgeTab("timetravel"); }}>
                  <Snowflake className="w-3.5 h-3.5 text-[var(--oculus)]" /><span>{forgeFrozen ? "Resume" : "Freeze"}</span>
                </Button>
                <Button variant="secondary" size="md" onClick={() => { setForgeForked((v) => !v); setForgeTab("timetravel"); }}>
                  <GitFork className="w-3.5 h-3.5 text-[var(--oculus)]" /><span>{forgeForked ? "Drop Fork" : "Fork Here"}</span>
                </Button>
                <Button variant="secondary" size="md" onClick={() => setForgeTab((t) => (t === "xray" ? "diff" : "xray"))}>
                  <Activity className="w-3.5 h-3.5 text-[var(--oculus)]" /><span>{forgeTab === "xray" ? "Show Diff" : "X-Ray"}</span>
                </Button>
                {forgeTab === "diff" && (
                  <Button variant="secondary" size="md" onClick={() => setForgeDiffOpen((v) => !v)}>
                    <Code2 className="w-3.5 h-3.5 text-[var(--oculus)]" /><span>{forgeDiffOpen ? "Hide Diff" : "Inspect"}</span>
                  </Button>
                )}
              </div>
            </div>
          </div>
        )}

        {surface === "tui" && (
          <div className="bg-[#1e1e2e] text-[#cdd6f4] font-mono text-xs sm:text-[13px]">
            <div className="h-10 px-4 sm:px-5 border-b border-white/[0.08] bg-[#181825] flex items-center justify-between gap-2">
              <span className="text-[11px] text-[#cdd6f4] truncate">Pantheon / payments-api</span>
              <span className="text-[10px] text-[#6c7086] shrink-0">DEC 2026  OSC 9;4  OSC 99  Wish SSH</span>
            </div>
            <div className={embedded ? "p-4 sm:p-5 space-y-4 max-h-[58svh] overflow-y-auto" : "p-5 sm:p-6 space-y-5"}>
              <div className="flex items-center justify-between border-b border-white/[0.08] pb-2.5 text-xs">
                <div className="flex items-center gap-3 sm:gap-5">
                  <span className="text-[#22d3ee] font-semibold">▸ Stream</span>
                  <span className="text-[#a6adc8]">Forge <span className="text-[#f9e2af]">(1)</span></span>
                </div>
                <span className="hidden sm:inline text-[11px] text-[#6c7086]">Ctrl+K Spaces   Ctrl+U Quotas   Ctrl+/ Keys</span>
              </div>

              <div className="space-y-3.5 leading-relaxed">
                <div>
                  <span className="text-[#89b4fa] font-semibold">you</span>
                  <div className="text-[#cdd6f4] mt-0.5">Check why the staging canary paused and suggest a clean fallback.</div>
                </div>
                <div className="space-y-1.5">
                  <div className="flex items-center gap-2"><span className="text-[#f4f4f6] font-semibold">pantheon</span><span className="text-[11px] text-[#6c7086]">640 tok/s  2.1s</span></div>
                  <button type="button" onClick={() => setTuiToolsOpen((o) => !o)} className="text-[#22d3ee] hover:underline cursor-pointer text-left">
                    {tuiToolsOpen ? "▾ 3 actions (Ctrl+O)" : "▸ 3 actions (Ctrl+O)"}
                  </button>
                  {tuiToolsOpen && (
                    <div className="pl-3 border-l border-[#313244] text-[11px] text-[#a6adc8] space-y-0.5">
                      <div>1. flux.get_kustomization(staging/payments-api) -&gt; HealthCheckFailed</div>
                      <div>2. prometheus.query(http_5xx_total) -&gt; 4.2%</div>
                      <div>3. logs.tail(payments-api) -&gt; missing REDIS_URL</div>
                    </div>
                  )}
                  <div className="text-[#bac2de]">Staging has no <span className="text-[#22d3ee]">REDIS_URL</span> secret. Defaulting to an in-memory token bucket when unset fixes the rollout cleanly.</div>
                  <div className="border border-[#313244] bg-[#181825] px-2.5 py-1.5 text-[11px] text-[#a6adc8] flex items-center justify-between gap-2">
                    <span>Kitty Graphics inline preview</span>
                    <span className="text-[#22d3ee]">b3:9f4a8c12</span>
                  </div>
                </div>
              </div>

              <div className="pt-2 space-y-1">
                <div className="border-t border-[#313244] pt-3 whitespace-normal break-words leading-relaxed">
                  <span className="text-[#22d3ee] mr-2">›</span>
                  <span className="text-[#cdd6f4]">Check why the flux</span>
                  <span aria-hidden="true" className="inline-block w-[1.5px] h-[1.05em] bg-[#22d3ee] align-[-0.14em] mx-[1px]" />
                  <span className="text-[#6c7086]">deployment paused in staging.</span>
                </div>
                <div className="text-[11px] text-[#6c7086] whitespace-pre">Tab word   → accept   Esc dismiss</div>
              </div>

              <div className="border-t border-[#313244] pt-2.5 space-y-0.5 text-[11px]">
                <div className="flex items-center justify-between gap-2 text-[#a6adc8]">
                  <span className="truncate">pantheon / payments-api</span>
                  <span className="shrink-0">1 forge ready  LISTEN/NOTIFY</span>
                </div>
                <div className="flex items-center justify-between gap-2 text-[#6c7086]">
                  <span className="truncate"><span className="text-[#22d3ee]">claude-sonnet</span> [included] week 63%  5d9h</span>
                  <span className="hidden sm:inline shrink-0 whitespace-pre">z freeze   f fork   l land   u undo</span>
                </div>
              </div>
            </div>
          </div>
        )}
      </div>
    </>
  );

  if (embedded) return <div className="w-full">{stageBody}</div>;

  return (
    <section className="mx-auto max-w-6xl px-4 sm:px-6 pb-20 sm:pb-28">
      <div className="text-center max-w-2xl mx-auto mb-8">
        <h2 className="font-display text-2xl sm:text-3xl font-semibold tracking-[-0.025em] text-[var(--ink-primary)]">Two surfaces across phone, browser, and terminal</h2>
        <p className="mt-2.5 text-sm sm:text-base text-[var(--ink-secondary)]">Move between Stream and The Forge over 0ms offline-first PWA sync, native CLI, or embedded Wish SSH.</p>
      </div>
      {stageBody}
    </section>
  );
}
