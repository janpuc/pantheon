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

type StageSurface = "stream" | "inbox" | "tui";

export const ProductStage: React.FC = () => {
  const [surface, setSurface] = useState<StageSurface>("stream");
  const [streamToolsOpen, setStreamToolsOpen] = useState(false);
  const [tuiToolsOpen, setTuiToolsOpen] = useState(false);
  const [inboxApproved, setInboxApproved] = useState(false);
  const [inboxDiffOpen, setInboxDiffOpen] = useState(false);

  return (
    <section className="mx-auto max-w-6xl px-4 sm:px-6 pb-20 sm:pb-28">
      <div className="text-center max-w-2xl mx-auto mb-8">
        <h2 className="font-display text-2xl sm:text-3xl font-semibold tracking-[-0.025em] text-[#f4f4f6]">
          One control plane across phone, browser, and terminal
        </h2>
        <p className="mt-2.5 text-sm sm:text-base text-[#8b92a1]">
          Inspect live tool traces, review verified builds at your own pace, and keep the exact same workspace in your terminal.
        </p>
      </div>

      {/* Calm Segmented Surface Switcher */}
      <div className="flex justify-center mb-6">
        <div
          role="tablist"
          aria-label="Product surface preview"
          className="inline-flex items-center gap-1 rounded-xl border border-white/[0.09] bg-[#0c0e15] p-1"
        >
          {(
            [
              { id: "stream", label: "Stream", icon: <MessageSquare className="w-3.5 h-3.5" /> },
              { id: "inbox", label: "Inbox", icon: <Inbox className="w-3.5 h-3.5" /> },
              { id: "tui", label: "Terminal TUI", icon: <Terminal className="w-3.5 h-3.5" /> },
            ] as const
          ).map((tab) => {
            const active = surface === tab.id;
            return (
              <button
                key={tab.id}
                type="button"
                role="tab"
                aria-selected={active}
                onClick={() => setSurface(tab.id)}
                className={`inline-flex items-center gap-2 rounded-lg px-4 py-2 text-xs sm:text-sm font-medium transition-all cursor-pointer ${
                  active
                    ? "bg-[#181c28] text-[#f4f4f6] shadow-sm ring-1 ring-white/[0.08]"
                    : "text-[#8b92a1] hover:text-[#f4f4f6]"
                }`}
              >
                {tab.icon}
                <span>{tab.label}</span>
              </button>
            );
          })}
        </div>
      </div>

      {/* Framed Product Stage */}
      <div className="mx-auto max-w-5xl rounded-2xl border border-white/[0.1] bg-[#0b0d13] shadow-[0_32px_120px_rgba(0,0,0,0.75),inset_0_1px_0_rgba(255,255,255,0.07)] overflow-hidden">
        {surface === "stream" && (
          <div className="flex flex-col">
            {/* Stream Window Top Bar */}
            <div className="h-12 px-4 sm:px-6 border-b border-white/[0.08] bg-[#10131c]/80 flex items-center justify-between gap-3">
              <div className="flex items-center gap-2.5 min-w-0">
                <img src="/icon.svg" alt="" className="w-4 h-4 shrink-0" />
                <span className="font-display text-xs font-semibold text-[#f4f4f6]">Stream</span>
                <span className="rounded-md border border-white/[0.09] bg-[#0a0b0e] px-2.5 py-1 font-mono text-[11px] text-[#f4f4f6]">
                  /in payments-api
                </span>
              </div>
              <div className="flex items-center gap-2">
                <span className="inline-flex items-center gap-1.5 rounded-md border border-white/[0.09] bg-[#0a0b0e] px-2.5 py-1 font-mono text-[11px] text-[#b4bccb]">
                  <Cpu className="w-3 h-3 text-[#22d3ee]" />
                  <span>gemini-4-neon</span>
                </span>
              </div>
            </div>

            {/* Stream Body */}
            <div className="p-5 sm:p-7 space-y-6">
              {/* User turn */}
              <div className="flex justify-end">
                <div className="max-w-xl rounded-xl border border-white/[0.09] bg-[#151822] px-4 py-2.5 text-sm text-[#f4f4f6]">
                  Why did the payments-api canary rollout pause in staging?
                </div>
              </div>

              {/* Assistant turn with clickable Code Mode trace */}
              <div className="space-y-3 max-w-3xl">
                <div className="flex items-center gap-2 text-xs">
                  <span className="font-mono font-semibold text-[#f4f4f6]">pantheon</span>
                  <span className="font-mono text-[11px] text-[#8b92a1]">640 tok/s · 2.1s</span>
                </div>

                <div>
                  <button
                    type="button"
                    onClick={() => setStreamToolsOpen((o) => !o)}
                    className="inline-flex items-center gap-1.5 rounded-md border border-white/[0.09] bg-[#11141d] px-3 py-1.5 font-mono text-xs text-[#b4bccb] hover:border-[#22d3ee]/40 hover:text-[#f4f4f6] transition-colors cursor-pointer"
                  >
                    {streamToolsOpen ? (
                      <ChevronDown className="w-3.5 h-3.5 text-[#22d3ee]" />
                    ) : (
                      <ChevronRight className="w-3.5 h-3.5 text-[#22d3ee]" />
                    )}
                    <span>{streamToolsOpen ? "▾" : "▸"} 3 actions · click or Ctrl+O</span>
                  </button>

                  {streamToolsOpen && (
                    <div className="mt-2.5 rounded-xl border border-white/[0.08] bg-[#090b10] p-4 space-y-3 font-mono text-xs">
                      <div className="flex items-center justify-between text-[11px] text-[#8b92a1]">
                        <span className="text-[#22d3ee]">execute_code (QuickJS-WASM · 64 MiB sandbox)</span>
                        <span>3/3 ok · 410ms</span>
                      </div>
                      <pre className="overflow-x-auto text-[#d6dce8] leading-relaxed">
{`const ks = await mcp.flux.get_kustomization({ namespace: "staging", name: "payments-api" })
const errs = await mcp.prometheus.query({ expr: 'rate(http_5xx_total{app="payments-api"}[5m])' })
const logs = await mcp.logs.tail({ app: "payments-api", level: "error", limit: 5 })
return { status: ks.condition, errorRate: errs.value, sample: logs[0].msg }`}
                      </pre>
                      <div className="rounded-lg border border-white/[0.06] bg-[#11141d] px-3 py-2 text-[11px] text-[#9aa3b2]">
                        {`{"status":"HealthCheckFailed","errorRate":0.042,"sample":"rate limiter store missing REDIS_URL"}`}
                      </div>
                    </div>
                  )}
                </div>

                <div className="text-sm leading-relaxed text-[#d9dfe9] space-y-2">
                  <p>
                    The staging rollout paused on <code className="font-mono text-xs text-[#22d3ee] bg-white/[0.05] px-1.5 py-0.5 rounded">HealthCheckFailed</code> after the new rate-limit middleware raised a 4.2% 5xx rate on startup.
                  </p>
                  <p className="text-[#9aa3b2]">
                    Logs show <code className="font-mono text-xs text-[#f4f4f6] bg-white/[0.05] px-1.5 py-0.5 rounded">REDIS_URL</code> is unset on the staging Deployment, so the middleware falls back to an error instead of an in-memory bucket.
                  </p>
                </div>
              </div>
            </div>

            {/* Live Composer Preview with Ghost-Text Autocomplete */}
            <div className="px-5 sm:px-7 pb-5 pt-3 border-t border-white/[0.08] bg-[#0e1018]">
              <div className="rounded-xl border border-white/[0.1] bg-[#08090e] px-4 py-3 flex items-center justify-between gap-3">
                <div className="font-sans text-sm truncate">
                  <span className="text-[#f4f4f6]">Check why the flux</span>
                  <span className="inline-block bg-[#22d3ee] text-[#061318] px-[2px] mx-[1px] font-mono text-xs align-baseline">
                    &nbsp;
                  </span>
                  <span className="text-[#8b92a1]/65">deployment paused in staging.</span>
                </div>
                <span className="shrink-0 rounded-md border border-white/[0.09] bg-[#141722] px-2 py-0.5 font-mono text-[11px] text-[#8b92a1]">
                  →
                </span>
              </div>
              <div className="mt-2 flex items-center justify-between text-[11px] font-mono text-[#8b92a1]">
                <span>local micro-task · 180ms</span>
                <span>Tab word · → accept · Esc dismiss</span>
              </div>
            </div>
          </div>
        )}

        {surface === "inbox" && (
          <div className="p-5 sm:p-7 space-y-5">
            <div className="flex items-center justify-between">
              <div className="flex items-center gap-2.5">
                <span className="font-display text-sm font-semibold text-[#f4f4f6]">Inbox</span>
                <span className="rounded-full border border-amber-500/35 bg-amber-500/15 px-2 py-0.5 font-mono text-[11px] text-[#f59e0b]">
                  1 waiting
                </span>
              </div>
              <span className="font-mono text-[11px] text-[#8b92a1]">Restate Human Gate · 0 B RAM while waiting</span>
            </div>

            <div className="rounded-xl border border-white/[0.1] bg-[#11131b] p-5 sm:p-6 space-y-5">
              <div className="flex flex-col sm:flex-row sm:items-start sm:justify-between gap-3">
                <div className="space-y-1.5">
                  <div className="flex flex-wrap items-center gap-2">
                    <span className="rounded-md bg-[#22d3ee]/12 px-2 py-0.5 font-mono text-[11px] text-[#22d3ee]">
                      payments-api
                    </span>
                    <span className="rounded-md border border-white/[0.08] bg-[#0b0d13] px-2 py-0.5 font-mono text-[11px] text-[#b4bccb]">
                      2/2 checks passed
                    </span>
                    <span className="rounded-md border border-white/[0.08] bg-[#0b0d13] px-2 py-0.5 font-mono text-[11px] text-[#8b92a1]">
                      $0.00 included
                    </span>
                  </div>
                  <h3 className="font-display text-base sm:text-lg font-semibold text-[#f4f4f6]">
                    Add rate-limit middleware and tests
                  </h3>
                </div>
                <span className="font-mono text-[11px] text-[#8b92a1] shrink-0">finished 4m ago</span>
              </div>

              <p className="text-sm text-[#b4bccb] leading-relaxed">
                Added a token-bucket HTTP middleware with automatic in-memory fallback when <code className="font-mono text-xs text-[#f4f4f6]">REDIS_URL</code> is empty, plus unit and race tests covering burst limits and header reporting.
              </p>

              {/* Compact Horizontal Step Rail */}
              <div className="rounded-lg border border-white/[0.08] bg-[#0a0c12] px-4 py-3">
                <div className="grid grid-cols-4 gap-2 text-xs font-mono">
                  {[
                    { name: "Plan", time: "2.4s" },
                    { name: "Code", time: "19.8s" },
                    { name: "Test", time: "6.1s" },
                    { name: "Ready", time: "verified" },
                  ].map((step) => (
                    <div key={step.name} className="flex items-center gap-2">
                      <CheckCircle2 className="w-3.5 h-3.5 text-[#22d3ee] shrink-0" />
                      <div className="min-w-0">
                        <div className="text-[#f4f4f6] text-[11px]">{step.name}</div>
                        <div className="text-[10px] text-[#8b92a1] truncate">{step.time}</div>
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
                    className="inline-flex items-center gap-1.5 rounded-md border border-white/[0.09] bg-[#0a0c12] px-2.5 py-1 font-mono text-xs text-[#d9dfe9] hover:border-[#22d3ee]/40 transition-colors cursor-pointer"
                  >
                    <FileText className="w-3 h-3 text-[#22d3ee]" />
                    <span>{file}</span>
                  </button>
                ))}
              </div>

              {inboxDiffOpen && (
                <pre className="rounded-lg border border-white/[0.08] bg-[#08090e] p-3.5 font-mono text-xs overflow-x-auto leading-relaxed">
                  <div className="text-[#22d3ee]">@@ -14,6 +14,12 @@ func NewLimiter(cfg Config) Limiter {"{"}</div>
                  <div className="text-emerald-400">+  if strings.TrimSpace(cfg.RedisURL) == "" {"{"}</div>
                  <div className="text-emerald-400">+    return NewMemoryBucket(cfg.RequestsPerMin, cfg.Burst)</div>
                  <div className="text-emerald-400">+  {"}"}</div>
                  <div className="text-[#9aa3b2]">   return NewRedisBucket(cfg.RedisURL, cfg.RequestsPerMin, cfg.Burst)</div>
                </pre>
              )}

              {/* Uniform Action Buttons */}
              <div className="flex flex-wrap items-center gap-2.5 pt-1">
                <button
                  type="button"
                  onClick={() => setInboxApproved((a) => !a)}
                  className="inline-flex items-center gap-1.5 h-9 rounded-md bg-[#22d3ee] px-4 text-xs font-semibold text-[#061318] hover:bg-[#38dcf4] transition-colors cursor-pointer"
                >
                  {inboxApproved ? <Check className="w-3.5 h-3.5" /> : null}
                  <span>{inboxApproved ? "PR #418 Opened" : "Approve & Ship PR"}</span>
                </button>
                <button
                  type="button"
                  onClick={() => setInboxApproved(false)}
                  className="inline-flex items-center h-9 rounded-md border border-white/[0.1] bg-[#0a0c12] px-3.5 text-xs font-medium text-[#f4f4f6] hover:bg-white/[0.05] transition-colors cursor-pointer"
                >
                  Request Changes
                </button>
                <button
                  type="button"
                  onClick={() => setInboxDiffOpen((v) => !v)}
                  className="inline-flex items-center gap-1.5 h-9 rounded-md border border-white/[0.1] bg-[#0a0c12] px-3.5 text-xs font-medium text-[#f4f4f6] hover:bg-white/[0.05] transition-colors cursor-pointer"
                >
                  <Code2 className="w-3.5 h-3.5 text-[#22d3ee]" />
                  <span>{inboxDiffOpen ? "Hide Diff" : "Inspect"}</span>
                </button>
              </div>
            </div>
          </div>
        )}

        {surface === "tui" && (
          <div className="bg-[#1e1e2e] text-[#cdd6f4] font-mono text-xs sm:text-[13px]">
            {/* Terminal Window Chrome */}
            <div className="h-10 px-4 border-b border-white/[0.08] bg-[#181825] flex items-center justify-between">
              <div className="flex items-center gap-2">
                <span className="w-2.5 h-2.5 rounded-full bg-[#45475a]" />
                <span className="w-2.5 h-2.5 rounded-full bg-[#45475a]" />
                <span className="w-2.5 h-2.5 rounded-full bg-[#45475a]" />
              </div>
              <span className="text-[11px] text-[#a6adc8]">Pantheon · payments-api</span>
              <span className="text-[10px] text-[#6c7086]">OSC 7501</span>
            </div>

            {/* TUI Body (Zero Hardcoded Black Patches) */}
            <div className="p-5 sm:p-6 space-y-5">
              {/* Top Tabs */}
              <div className="flex items-center justify-between border-b border-white/[0.08] pb-2.5 text-xs">
                <div className="flex items-center gap-5">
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

              {/* TUI Composer with Fish-shell Ghost Cursor */}
              <div className="pt-2 space-y-1">
                <div className="border-t border-[#313244] pt-3">
                  <span className="text-[#22d3ee] mr-2">›</span>
                  <span className="text-[#cdd6f4]">Check why the flux</span>
                  <span className="bg-[#cdd6f4] text-[#1e1e2e]">&nbsp;</span>
                  <span className="text-[#6c7086]">deployment paused in staging.</span>
                </div>
                <div className="text-[11px] text-[#6c7086]">Tab word · → accept · Esc dismiss</div>
              </div>

              {/* Transparent 2-Line Footer */}
              <div className="border-t border-[#313244] pt-2.5 space-y-0.5 text-[11px]">
                <div className="flex items-center justify-between text-[#a6adc8]">
                  <span>pantheon · payments-api</span>
                  <span>2 inbox · 0 active</span>
                </div>
                <div className="flex items-center justify-between text-[#6c7086]">
                  <span>
                    <span className="text-[#22d3ee]">gemini-4-neon</span> [included] week 63% · 5d9h
                  </span>
                  <span>↑↓ history · ? peek</span>
                </div>
              </div>
            </div>
          </div>
        )}
      </div>
    </section>
  );
};
