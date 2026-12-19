import { useEffect, useMemo, useState, type FormEvent } from "react";
import { Code2, Scale } from "lucide-react";
import { apiFetch, CompareResponse, Project } from "../api";
import { Button, pickDefaultCompareModels, SegmentedTabs, Select, SelectOption, shortModelName, SlideDrawer } from "../ui";
import { formatHumanDuration, runWithToast } from "../utils";

interface RaceOutcome {
  winner_model?: string;
  winner_run_id?: string;
  card_id?: string;
  duration_ms_a?: number;
  duration_ms_b?: number;
}

interface CompareDrawerProps {
  open: boolean;
  onClose: () => void;
  distinctModels: string[];
  groupedModelOptions: SelectOption[];
  projects: Project[];
  mountedProject: string;
  onRefresh: () => Promise<void>;
  showToast: (msg: string) => void;
}

export default function CompareDrawer({
  open,
  onClose,
  distinctModels,
  groupedModelOptions,
  projects,
  mountedProject,
  onRefresh,
  showToast,
}: CompareDrawerProps) {
  const [prompt, setPrompt] = useState("");
  const [modelA, setModelA] = useState("");
  const [modelB, setModelB] = useState("");
  const [mode, setMode] = useState<"chat" | "race">("chat");
  const [raceProjectId, setRaceProjectId] = useState("");
  const [raceOutcome, setRaceOutcome] = useState<RaceOutcome | null>(null);
  const [busy, setBusy] = useState(false);
  const [result, setResult] = useState<CompareResponse | null>(null);
  const [voted, setVoted] = useState("");

  useEffect(() => {
    if (!distinctModels.length) return;
    const [defaultA, defaultB] = pickDefaultCompareModels(distinctModels, groupedModelOptions);
    setModelA((cur) => (cur && distinctModels.includes(cur) ? cur : defaultA));
    setModelB((cur) => (cur && distinctModels.includes(cur) ? cur : defaultB));
  }, [distinctModels, groupedModelOptions]);

  const raceProjectOptions = useMemo(
    () => projects.map((p) => ({ value: p.id, label: p.id, sublabel: p.name !== p.id ? p.name : undefined, title: `${p.id} (${p.name})` })),
    [projects]
  );

  const handleRun = async (e: FormEvent) => {
    e.preventDefault();
    if (!prompt.trim() || busy) return;
    setBusy(true);
    setResult(null);
    setRaceOutcome(null);
    setVoted("");
    await runWithToast(
      async () => {
        if (mode === "race") {
          const pid = raceProjectId || mountedProject || projects[0]?.id || "spark-race";
          const res = await apiFetch<RaceOutcome>("/api/v1/runs/race", {
            method: "POST",
            json: { project_id: pid, prompt: prompt.trim(), model_a: modelA, model_b: modelB },
          });
          setRaceOutcome(res);
          showToast(`Race winner: ${shortModelName(res.winner_model) || "done"}`);
          await onRefresh();
        } else {
          setResult(
            await apiFetch<CompareResponse>("/api/v1/stream/compare", {
              method: "POST",
              json: { project_id: mountedProject, message: prompt.trim(), model_a: modelA, model_b: modelB },
            })
          );
        }
      },
      "Compare failed",
      showToast
    );
    setBusy(false);
  };

  const handleVote = (winner: "champion" | "challenger" | "tie") => {
    if (!result) return;
    void runWithToast(
      async () => {
        await apiFetch("/api/v1/evaluations", {
          method: "POST",
          json: {
            project_id: mountedProject || "global",
            category: "stream-compare",
            champion_run_id: result.a.model,
            challenger_run_id: result.b.model,
            champion_sensors_ok: !result.a.error,
            challenger_sensors_ok: !result.b.error,
            human_winner: winner,
            notes: result.prompt.slice(0, 140),
          },
        });
        if (winner !== "tie") {
          await apiFetch("/api/v1/compare/vote", {
            method: "POST",
            json: { role: "chat", model: winner === "champion" ? result.a.model : result.b.model },
          });
        }
        setVoted(winner);
      },
      "Vote failed",
      showToast
    );
  };

  return (
    <SlideDrawer
      open={open}
      onClose={onClose}
      closeOnEscape={false}
      loading={busy}
      loadingTone="oculus"
      headerLeft={
        <SegmentedTabs
          value={mode}
          onChange={setMode}
          options={[
            { value: "chat", label: "A/B Compare", icon: <Scale className="w-3.5 h-3.5" /> },
            { value: "race", label: "Race two models", icon: <Code2 className="w-3.5 h-3.5" /> },
          ]}
        />
      }
    >
      <form onSubmit={handleRun} className="space-y-3 pb-4 border-b border-[var(--hairline)]">
        <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
          <Select prefix="A:" value={modelA} onChange={setModelA} options={groupedModelOptions} ariaLabel="Model A" />
          <Select prefix="B:" value={modelB} onChange={setModelB} options={groupedModelOptions} align="right" ariaLabel="Model B" />
        </div>
        {mode === "race" && raceProjectOptions.length > 0 && (
          <Select prefix="Project:" value={raceProjectId || mountedProject || projects[0]?.id || ""} onChange={setRaceProjectId} options={raceProjectOptions} ariaLabel="Race project" />
        )}
        <div className="flex gap-2">
          <input
            value={prompt}
            onChange={(e) => setPrompt(e.target.value)}
            placeholder={mode === "race" ? "Describe the build brief to race both models in isolated workers" : "Enter prompt to compare both models side by side"}
            className="flex-1 border border-[var(--hairline-strong)] bg-[var(--stone-0)] px-3 py-2 text-base sm:text-xs focus:outline-none focus:border-[var(--oculus)]"
          />
          <Button type="submit" variant="primary" disabled={busy || !prompt.trim()} className="shrink-0">
            {busy ? "Running" : mode === "race" ? "Start Race" : "Compare"}
          </Button>
        </div>
      </form>

      <div>
        {mode === "race" ? (
          raceOutcome ? (
            <div className="border border-[var(--oculus)]/40 bg-[var(--oculus-dim)] p-4 space-y-2 text-xs">
              <div className="font-semibold text-[var(--oculus)]">Winner: {raceOutcome.winner_model || "completed"}</div>
              <div className="tabular-nums text-[var(--ink-secondary)] space-y-1">
                <div>Timings: {formatHumanDuration(raceOutcome.duration_ms_a || 0)} vs {formatHumanDuration(raceOutcome.duration_ms_b || 0)}</div>
                {raceOutcome.card_id && <div>Result promoted to the change history.</div>}
              </div>
            </div>
          ) : (
            <p className="text-xs text-[var(--ink-secondary)] text-center py-8">Runs two isolated worker builds in parallel and promotes the first verified result to the change history.</p>
          )
        ) : result ? (
          <div className="space-y-4">
            <div className="grid grid-cols-1 gap-3">
              {([["A", result.a], ["B", result.b]] as const).map(([label, side]) => (
                <div key={label} className="border border-[var(--hairline-strong)] bg-[var(--stone-0)] p-4 space-y-2">
                  <div className="flex items-center justify-between text-xs tabular-nums">
                    <span className="font-semibold" title={side.model}>[{label}] {shortModelName(side.model)}</span>
                    <span className="text-[var(--ink-secondary)]">{formatHumanDuration(side.duration_ms)}  {side.tokens} tok</span>
                  </div>
                  <div className="text-sm whitespace-pre-wrap text-[var(--ink-primary)]/90 leading-relaxed">
                    {side.error ? `Error: ${side.error}` : side.text}
                  </div>
                </div>
              ))}
            </div>
            <div className="flex items-center justify-center gap-2 pt-1">
              {([["champion", "A Wins"], ["tie", "Tie"], ["challenger", "B Wins"]] as const).map(([val, label]) => (
                <Button key={val} variant="secondary" size="sm" onClick={() => handleVote(val)}>{label}</Button>
              ))}
              {voted && <span className="text-xs tabular-nums text-[var(--oculus)] ml-2">Saved ({voted})</span>}
            </div>
          </div>
        ) : (
          <p className="text-xs text-[var(--ink-secondary)] text-center py-8">Runs both models side by side without changing your thread.</p>
        )}
      </div>
    </SlideDrawer>
  );
}
