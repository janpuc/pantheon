import React, { useState } from "react";
import {
  Check,
  CheckCircle2,
  ChevronDown,
  ChevronRight,
  Code2,
  Cpu,
  FileText,
  Inbox,
  MessageSquare,
  Terminal,
} from "lucide-react";
import { Button, Kbd, SegmentedTabs } from "@pantheon/ui";

type StageSurface = "stream" | "inbox" | "tui";

export interface ProductStageProps {
  embedded?: boolean;
}

const DEMO_PREFIX = "Check why the flux";
const DEMO_GHOST = " deployment paused in staging.";

export const ProductStage: React.FC<ProductStageProps> = ({ embedded = false }) => {
  const [surface, setSurface] = useState<StageSurface>("stream");
  const [streamToolsOpen, setStreamToolsOpen] = useState(false);
  const [tuiToolsOpen, setTuiToolsOpen] = useState(false);
  const [inboxApproved, setInboxApproved] = useState(false);
  const [inboxDiffOpen, setInboxDiffOpen] = useState(false);
  const [demoTyped, setDemoTyped] = useState(DEMO_PREFIX);
  const [demoGhost, setDemoGhost] = useState(DEMO_GHOST);

  const acceptNextGhostWord = () => {
    if (!demoGhost) return;
    const match = demoGhost.match(/^(\s*\S+)/);
    if (!match) return;
    setDemoTyped((t) => t + match[1]);
    setDemoGhost((g) => g.slice(match[1].length));
  };

  const acceptAllGhost = () => {
    if (!demoGhost) return;
    setDemoTyped((t) => t + demoGhost);
    setDemoGhost("");
  };

  const resetDemoGhost = () => {
    setDemoTyped(DEMO_PREFIX);
    setDemoGhost(DEMO_GHOST);
  };

  const handleDemoComposerKeyDown = (e: React.KeyboardEvent<HTMLDivElement>) => {
    if (e.key === "Tab" && demoGhost) {
      e.preventDefault();
      acceptNextGhostWord();
    } else if (e.key === "ArrowRight" && demoGhost) {
      e.preventDefault();
      acceptAllGhost();
    } else if (e.key === "Escape" && demoGhost) {
      e.preventDefault();
      setDemoGhost("");
    }
  };

  const stageBody = (
    <>
      {/* Segmented Surface Switcher */}
      <div className={embedded ? "flex justify-start mb-3" : "flex justify-center mb-6"}>
        <SegmentedTabs
          value={surface}
          onChange={setSurface}
          ariaLabel="Product surface preview"
          options={[
            { value: "stream", label: "Stream", icon: <MessageSquare className="w-3.5 h-3.5" /> },
            { value: "inbox", label: "Inbox", icon: <Inbox className="w-3.5 h-3.5" /> },
            { value: "tui", label: "Terminal TUI", icon: <Terminal className="w-3.5 h-3.5" /> },
          ]}
        />
      </div>

      {/* Framed Product Stage */}
      <div className={`${embedded ? "w-full" : "mx-auto max-w-5xl"} rounded-none border border-[var(--hairline-strong)] bg-[var(--stone-1)]/92 backdrop-blur-sm basalt-rim overflow-hidden`}>
        {surface === "stream" && (
          <div className="flex flex-col">
            {/* Stream Window Top Bar */}
            <div className={`${embedded ? "h-10 px-3 sm:px-4" : "h-12 px-3 sm:px-6"} border-b border-[var(--hairline)] bg-[var(--stone-2)]/75 flex items-center justify-between gap-2 sm:gap-3`}>
              <div className="flex items-center gap-2 sm:gap-2.5 min-w-0">
                <img src="/icon.svg" alt="" className="w-4 h-4 shrink-0" />
                <span className="hidden sm:inline font-display text-xs font-semibold text-[var(--ink-primary)] shrink-0">Stream</span>
                <span className="rounded-[2px] border border-[var(--hairline-strong)] bg-[var(--stone-0)] px-2 sm:px-2.5 py-0.5 sm:py-1 font-mono text-[10px] sm:text-[11px] text-[var(--ink-primary)] min-w-0 truncate">
                  /in payments-api
                </span>
              </div>
              <div className="flex items-center gap-2 shrink-0">
                <span className="inline-flex items-center gap-1.5 rounded-[2px] border border-[var(--hairline-strong)] bg-[var(--stone-0)] px-2 sm:px-2.5 py-0.5 sm:py-1 font-mono text-[10px] sm:text-[11px] text-[var(--ink-secondary)]">
                  <Cpu className="w-3 h-3 text-[var(--oculus)] shrink-0" />
                  <span>claude-sonnet</span>
                </span>
              </div>
            </div>

            {/* Stream Body */}
            <div className={`${embedded ? "p-4 sm:p-5 space-y-4 max-h-[42svh] overflow-y-auto" : "p-5 sm:p-7 space-y-6"} bg-[var(--stone-0)]/55`}>
              {/* User turn */}
              <div className="flex justify-end">
                <div className="max-w-xl rounded-none border border-[var(--hairline-strong)] bg-[var(--stone-2)] px-4 py-2.5 text-sm text-[var(--ink-primary)]">
                  Why did the payments-api canary rollout pause in staging?
                </div>
              </div>

              {/* Assistant turn with clickable tool trace */}
              <div className="space-y-3 max-w-3xl">
                <div className="flex items-center gap-2 text-xs">
                  <span className="font-mono font-semibold text-[var(--ink-primary)]">pantheon</span>
                  <span className="font-mono text-[11px] text-[var(--ink-muted)]">640 tok/s · 2.1s</span>
                </div>

                <div>
                  <button
                    type="button"
                    onClick={() => setStreamToolsOpen((o) => !o)}
                    className="inline-flex items-center gap-1.5 rounded-[2px] border border-[var(--hairline-strong)] bg-[var(--stone-1)] px-3 py-1.5 font-mono text-xs text-[var(--ink-secondary)] hover:border-[var(--oculus)]/60 hover:text-[var(--ink-primary)] transition-colors duration-120 cursor-pointer"
                  >
                    {streamToolsOpen ? (
                      <ChevronDown className="w-3.5 h-3.5 text-[var(--oculus)]" />
                    ) : (
                      <ChevronRight className="w-3.5 h-3.5 text-[var(--oculus)]" />
                    )}
                    <span>3 actions · click or Ctrl+O</span>
                  </button>

                  {streamToolsOpen && (
                    <div className="mt-2.5 rounded-none border border-[var(--hairline-strong)] bg-[var(--stone-0)] p-4 space-y-3 font-mono text-xs">
                      <div className="flex items-center justify-between text-[11px] text-[var(--ink-muted)]">
                        <span className="text-[var(--oculus)]">execute_code</span>
                        <span>3/3 ok · 410ms</span>
                      </div>
                      <pre className="overflow-x-auto text-[var(--ink-primary)] leading-relaxed">
{`const ks = await mcp.flux.get_kustomization({ namespace: "staging", name: "payments-api" })
const errs = await mcp.prometheus.query({ expr: 'rate(http_5xx_total{app="payments-api"}[5m])' })
const logs = await mcp.logs.tail({ app: "payments-api", level: "error", limit: 5 })
return { status: ks.condition, errorRate: errs.value, sample: logs[0].msg }`}
                      </pre>
                      <div className="rounded-none border border-[var(--hairline)] bg-[var(--stone-1)] px-3 py-2 text-[11px] text-[var(--ink-secondary)]">
                        {`{"status":"HealthCheckFailed","errorRate":0.042,"sample":"rate limiter store missing REDIS_URL"}`}
                      </div>
                    </div>
                  )}
                </div>

                <div className="text-sm leading-relaxed text-[var(--ink-primary)]/90 space-y-2">
                  <p>
                    The staging rollout paused on <code className="font-mono text-xs text-[var(--oculus)] bg-[var(--stone-2)] border border-[var(--hairline)] px-1.5 py-0.5 rounded-[2px]">HealthCheckFailed</code> after the new rate-limit middleware raised a 4.2% 5xx rate on startup.
                  </p>
                  <p className="text-[var(--ink-secondary)]">
                    Logs show <code className="font-mono text-xs text-[var(--ink-primary)] bg-[var(--stone-2)] border border-[var(--hairline)] px-1.5 py-0.5 rounded-[2px]">REDIS_URL</code> is unset on the staging Deployment, so the middleware falls back to an error instead of an in-memory bucket.
                  </p>
                </div>
              </div>
            </div>

            {/* Interactive Composer Preview with Live Ghost-Text Autocomplete */}
            <div className={`${embedded ? "px-4 sm:px-5 pb-3.5 pt-3" : "px-5 sm:px-7 pb-5 pt-3.5"} border-t border-[var(--hairline)] bg-[var(--stone-1)]`}>
              <div
                tabIndex={0}
                role="textbox"
                aria-label="Interactive ghost-text preview"
                onKeyDown={handleDemoComposerKeyDown}
                className="rounded-[2px] border border-[var(--hairline-strong)] bg-[var(--stone-0)] px-4 py-3 flex items-center justify-between gap-3 focus:outline-none focus:border-[var(--oculus)] transition-colors"
              >
                <div className="font-sans text-sm whitespace-normal break-words leading-snug min-w-0">
                  <span className="text-[var(--ink-primary)]">{demoTyped}</span>
                  <span
                    aria-hidden="true"
                    className="inline-block w-[1.5px] h-[1.05em] bg-[#22d3ee] align-[-0.14em] mx-[1px]"
                  />
                  {demoGhost && (
                    <button
                      type="button"
                      onClick={acceptAllGhost}
                      className="text-[var(--ink-muted)] hover:text-[var(--ink-secondary)] transition-colors cursor-pointer text-left"
                      title="Click or press Right Arrow to accept"
                    >
                      {demoGhost}
                    </button>
                  )}
                </div>
                {demoGhost ? (
                  <button
                    type="button"
                    onClick={acceptAllGhost}
                    aria-label="Accept inline suggestion"
                    className="shrink-0 cursor-pointer"
                  >
                    <Kbd>→</Kbd>
                  </button>
                ) : (
                  <button
                    type="button"
                    onClick={resetDemoGhost}
                    className="shrink-0 rounded-[2px] border border-[var(--hairline-strong)] bg-[var(--stone-2)] px-2 py-0.5 font-mono text-[10px] text-[var(--ink-secondary)] hover:text-[var(--ink-primary)] transition-colors cursor-pointer"
                  >
                    Reset
                  </button>
                )}
              </div>
              <div className="mt-2.5 flex items-center justify-end gap-2 text-[11px] font-mono text-[var(--ink-muted)]">
                <button
                  type="button"
                  onClick={demoGhost ? acceptNextGhostWord : resetDemoGhost}
                  className="inline-flex items-center gap-1 hover:text-[var(--ink-primary)] transition-colors cursor-pointer"
                >
                  <Kbd>Tab</Kbd>
                  <span>word</span>
                </button>
                <span>·</span>
                <button
                  type="button"
                  onClick={demoGhost ? acceptAllGhost : resetDemoGhost}
                  className="inline-flex items-center gap-1 hover:text-[var(--ink-primary)] transition-colors cursor-pointer"
                >
                  <Kbd>→</Kbd>
                  <span>accept</span>
                </button>
                <span>·</span>
                <button
                  type="button"
                  onClick={() => (demoGhost ? setDemoGhost("") : resetDemoGhost())}
                  className="inline-flex items-center gap-1 hover:text-[var(--ink-primary)] transition-colors cursor-pointer"
                >
                  <Kbd>Esc</Kbd>
                  <span>dismiss</span>
                </button>
              </div>
            </div>
          </div>
        )}

        {surface === "inbox" && (
          <div className={`${embedded ? "p-4 sm:p-5 space-y-4 max-h-[62svh] overflow-y-auto" : "p-5 sm:p-7 space-y-5"} bg-[var(--stone-0)]/55`}>
            <div className="flex items-center justify-between">
              <div className="flex items-center gap-2.5">
                <span className="font-display text-sm font-semibold text-[var(--ink-primary)]">Inbox</span>
                <span className="rounded-[2px] border border-[var(--amber)]/40 bg-[var(--amber)]/12 px-2 py-0.5 font-mono text-[11px] text-[var(--amber)]">
                  1 waiting
                </span>
              </div>
              <span className="font-mono text-[11px] text-[var(--ink-muted)]">Waiting for review</span>
            </div>

            <div className="rounded-none border border-[var(--hairline-strong)] border-l-2 border-l-[var(--oculus)] bg-[var(--stone-1)] basalt-rim p-5 sm:p-6 space-y-5">
              <div className="flex flex-col sm:flex-row sm:items-start sm:justify-between gap-3">
                <div className="space-y-1.5">
                  <div className="flex flex-wrap items-center gap-2">
                    <span className="rounded-[2px] border border-[var(--oculus)]/35 bg-[var(--oculus-dim)] px-2 py-0.5 font-mono text-[11px] text-[var(--oculus)]">
                      payments-api
                    </span>
                    <span className="rounded-[2px] border border-[var(--hairline)] bg-[var(--stone-0)] px-2 py-0.5 font-mono text-[11px] text-[var(--ink-secondary)]">
                      2/2 checks passed
                    </span>
                    <span className="rounded-[2px] border border-[var(--hairline)] bg-[var(--stone-0)] px-2 py-0.5 font-mono text-[11px] text-[var(--ink-muted)]">
                      $0.00 included
                    </span>
                  </div>
                  <h3 className="font-display text-base sm:text-lg font-semibold text-[var(--ink-primary)]">
                    Add rate-limit middleware and tests
                  </h3>
                </div>
                <span className="font-mono text-[11px] text-[var(--ink-muted)] shrink-0">finished 4m ago</span>
              </div>

              <p className="text-sm text-[var(--ink-secondary)] leading-relaxed">
                Added a token-bucket HTTP middleware with automatic in-memory fallback when <code className="font-mono text-xs text-[var(--ink-primary)]">REDIS_URL</code> is empty, plus unit and race tests covering burst limits and header reporting.
              </p>

              {/* Compact Horizontal Step Rail */}
              <div className="rounded-none border border-[var(--hairline)] bg-[var(--stone-0)] px-3.5 sm:px-4 py-3">
                <div className="grid grid-cols-2 sm:grid-cols-4 gap-3 sm:gap-2 text-xs font-mono">
                  {[
                    { name: "Plan", time: "2.4s" },
                    { name: "Code", time: "19.8s" },
                    { name: "Test", time: "6.1s" },
                    { name: "Ready", time: "verified" },
                  ].map((step) => (
                    <div key={step.name} className="flex items-center gap-2">
                      <CheckCircle2 className="w-3.5 h-3.5 text-[var(--oculus)] shrink-0" />
                      <div className="min-w-0">
                        <div className="text-[var(--ink-primary)] text-[11px]">{step.name}</div>
                        <div className="text-[10px] text-[var(--ink-muted)] truncate">{step.time}</div>
                      </div>
                    </div>
                  ))}
                </div>
              </div>

              {/* Verified files */}
              <div className="flex flex-wrap items-center gap-2">
                {["middleware/ratelimit.go", "middleware/ratelimit_test.go"].map((file) => (
                  <button
                    key={file}
                    type="button"
                    onClick={() => setInboxDiffOpen((v) => !v)}
                    className="inline-flex items-center gap-1.5 rounded-[2px] border border-[var(--hairline-strong)] bg-[var(--stone-0)] px-2.5 py-1 font-mono text-xs text-[var(--ink-primary)] hover:border-[var(--oculus)]/60 transition-colors duration-120 cursor-pointer"
                  >
                    <FileText className="w-3 h-3 text-[var(--oculus)]" />
                    <span>{file}</span>
                  </button>
                ))}
              </div>

              {inboxDiffOpen && (
                <pre className="rounded-none border border-[var(--hairline)] bg-[var(--stone-0)] p-3.5 font-mono text-xs overflow-x-auto leading-relaxed">
                  <div className="text-[var(--oculus)]">@@ -14,6 +14,12 @@ func NewLimiter(cfg Config) Limiter {"{"}</div>
                  <div className="text-emerald-400">+  if strings.TrimSpace(cfg.RedisURL) == "" {"{"}</div>
                  <div className="text-emerald-400">+    return NewMemoryBucket(cfg.RequestsPerMin, cfg.Burst)</div>
                  <div className="text-emerald-400">+  {"}"}</div>
                  <div className="text-[var(--ink-secondary)]">   return NewRedisBucket(cfg.RedisURL, cfg.RequestsPerMin, cfg.Burst)</div>
                </pre>
              )}

              {/* Action Buttons */}
              <div className="flex flex-wrap items-center gap-2.5 pt-1">
                <Button variant="primary" size="md" onClick={() => setInboxApproved((a) => !a)}>
                  {inboxApproved ? <Check className="w-3.5 h-3.5" /> : null}
                  <span>{inboxApproved ? "PR #418 Opened" : "Approve & Ship PR"}</span>
                </Button>
                <Button variant="secondary" size="md" onClick={() => setInboxApproved(false)}>
                  Request Changes
                </Button>
                <Button variant="secondary" size="md" onClick={() => setInboxDiffOpen((v) => !v)}>
                  <Code2 className="w-3.5 h-3.5 text-[var(--oculus)]" />
                  <span>{inboxDiffOpen ? "Hide Diff" : "Inspect"}</span>
                </Button>
              </div>
            </div>
          </div>
        )}

        {surface === "tui" && (
          <div className="bg-[#1e1e2e] text-[#cdd6f4] font-mono text-xs sm:text-[13px]">
            {/* Flat Architectural Title Bar */}
            <div className="h-10 px-4 sm:px-5 border-b border-white/[0.08] bg-[#181825] flex items-center justify-between">
              <span className="text-[11px] text-[#cdd6f4]">Pantheon · payments-api</span>
              <span className="text-[10px] text-[#6c7086]">OSC 7501</span>
            </div>

            {/* TUI Body */}
            <div className={`${embedded ? "p-4 sm:p-5 space-y-4 max-h-[58svh] overflow-y-auto" : "p-5 sm:p-6 space-y-5"}`}>
              {/* Top Tabs */}
              <div className="flex items-center justify-between border-b border-white/[0.08] pb-2.5 text-xs">
                <div className="flex items-center gap-3 sm:gap-5">
                  <span className="text-[#a6adc8]">
                    Inbox <span className="text-[#f9e2af]">(2)</span>
                  </span>
                  <span className="text-[#22d3ee] font-semibold">▸ Stream</span>
                  <span className="text-[#a6adc8]">Projects</span>
                </div>
                <span className="hidden sm:inline text-[11px] text-[#6c7086]">Ctrl+K picker · Ctrl+/ keys</span>
              </div>

              {/* TUI Conversation */}
              <div className="space-y-3.5 leading-relaxed">
                <div>
                  <span className="text-[#89b4fa] font-semibold">you</span>
                  <div className="text-[#cdd6f4] mt-0.5">
                    Check why the staging canary paused and suggest a clean fallback.
                  </div>
                </div>

                <div className="space-y-1.5">
                  <div className="flex items-center gap-2">
                    <span className="text-[#f4f4f6] font-semibold">pantheon</span>
                    <span className="text-[11px] text-[#6c7086]">640 tok/s · 2.1s</span>
                  </div>
                  <button
                    type="button"
                    onClick={() => setTuiToolsOpen((o) => !o)}
                    className="text-[#22d3ee] hover:underline cursor-pointer text-left"
                  >
                    {tuiToolsOpen ? "▾ 3 actions · click or Ctrl+O" : "▸ 3 actions · click or Ctrl+O"}
                  </button>
                  {tuiToolsOpen && (
                    <div className="pl-3 border-l border-[#313244] text-[11px] text-[#a6adc8] space-y-0.5">
                      <div>1. flux.get_kustomization(staging/payments-api) -&gt; HealthCheckFailed</div>
                      <div>2. prometheus.query(http_5xx_total) -&gt; 4.2%</div>
                      <div>3. logs.tail(payments-api) -&gt; missing REDIS_URL</div>
                    </div>
                  )}
                  <div className="text-[#bac2de]">
                    Staging has no <span className="text-[#22d3ee]">REDIS_URL</span> secret. Defaulting to an in-memory token bucket when unset fixes the rollout cleanly.
                  </div>
                </div>
              </div>

              {/* TUI Composer with Ghost Cursor */}
              <div className="pt-2 space-y-1">
                <div className="border-t border-[#313244] pt-3 whitespace-normal break-words leading-relaxed">
                  <span className="text-[#22d3ee] mr-2">›</span>
                  <span className="text-[#cdd6f4]">Check why the flux</span>
                  <span
                    aria-hidden="true"
                    className="inline-block w-[1.5px] h-[1.05em] bg-[#22d3ee] align-[-0.14em] mx-[1px]"
                  />
                  <span className="text-[#6c7086]">deployment paused in staging.</span>
                </div>
                <div className="text-[11px] text-[#6c7086]">Tab word · → accept · Esc dismiss</div>
              </div>

              {/* Transparent 2-Line Footer */}
              <div className="border-t border-[#313244] pt-2.5 space-y-0.5 text-[11px]">
                <div className="flex items-center justify-between gap-2 text-[#a6adc8]">
                  <span className="truncate">pantheon · payments-api</span>
                  <span className="shrink-0">2 inbox · 0 active</span>
                </div>
                <div className="flex items-center justify-between gap-2 text-[#6c7086]">
                  <span className="truncate">
                    <span className="text-[#22d3ee]">claude-sonnet</span> [included] week 63% · 5d9h
                  </span>
                  <span className="hidden sm:inline shrink-0">↑↓ history · ? peek</span>
                </div>
              </div>
            </div>
          </div>
        )}
      </div>
    </>
  );

  if (embedded) {
    return <div className="w-full">{stageBody}</div>;
  }

  return (
    <section className="mx-auto max-w-6xl px-4 sm:px-6 pb-20 sm:pb-28">
      <div className="text-center max-w-2xl mx-auto mb-8">
        <h2 className="font-display text-2xl sm:text-3xl font-semibold tracking-[-0.025em] text-[var(--ink-primary)]">
          Same workspace on phone, browser, and terminal
        </h2>
        <p className="mt-2.5 text-sm sm:text-base text-[var(--ink-secondary)]">
          Inspect live tool traces, review verified builds at your own pace, and keep the exact same workspace in your terminal.
        </p>
      </div>
      {stageBody}
    </section>
  );
};
