import { Code2, Download } from "lucide-react";
import { ArtifactBundle } from "../api";
import { Button, SlideDrawer } from "../ui";
import { downloadArtifactBundle, formatHumanDuration } from "../utils";

export interface ArtifactModalState {
  id: string;
  bundle: ArtifactBundle;
  activeTab: string;
}

interface ArtifactDrawerProps {
  modal: ArtifactModalState | null;
  onChangeTab: (tab: string) => void;
  onClose: () => void;
}

export default function ArtifactDrawer({ modal, onChangeTab, onClose }: ArtifactDrawerProps) {
  const files = Object.keys(modal?.bundle.files || {}).sort();
  const tabCls = (active: boolean) =>
    `rounded-[2px] px-2.5 py-1 text-xs tabular-nums transition-colors cursor-pointer shrink-0 ${
      active ? "bg-[var(--stone-2)] text-[var(--ink-primary)] font-semibold border border-[var(--oculus)]/50" : "text-[var(--ink-secondary)] hover:bg-[var(--stone-2)]"
    }`;

  return (
    <SlideDrawer
      open={Boolean(modal)}
      onClose={onClose}
      zIndexClass="z-[60]"
      closeOnEscape={false}
      title={modal ? <><Code2 className="w-4 h-4 text-[var(--oculus)]" /><span>{modal.bundle.project_id || "Artifact"}</span></> : undefined}
      subtitle={modal ? `${files.length} verified file(s)` : undefined}
      headerActions={
        modal ? (
          <Button variant="secondary" size="sm" onClick={() => downloadArtifactBundle(modal.id, modal.bundle)}>
            <Download className="w-3.5 h-3.5" /> Download
          </Button>
        ) : undefined
      }
    >
      {modal && (
        <div className="space-y-4">
          <div className="flex items-center gap-1.5 overflow-x-auto pb-2 border-b border-[var(--hairline)]">
            {modal.bundle.diff_patch && (
              <button type="button" onClick={() => onChangeTab("__diff__")} className={tabCls(modal.activeTab === "__diff__")}>
                git diff
              </button>
            )}
            {files.map((fname) => (
              <button key={fname} type="button" onClick={() => onChangeTab(fname)} className={tabCls(modal.activeTab === fname)}>
                {fname}
              </button>
            ))}
          </div>

          {modal.activeTab === "__diff__" && modal.bundle.diff_patch && (
            <pre className="text-xs font-mono leading-relaxed rounded-none bg-[var(--stone-0)] border border-[var(--hairline-strong)] p-4 overflow-x-auto">
              {modal.bundle.diff_patch.split("\n").map((line, i) => (
                <div
                  key={i}
                  className={
                    line.startsWith("+") && !line.startsWith("+++")
                      ? "text-emerald-600 dark:text-emerald-400"
                      : line.startsWith("-") && !line.startsWith("---")
                      ? "text-red-600 dark:text-red-400"
                      : line.startsWith("@@")
                      ? "text-[var(--oculus)]"
                      : ""
                  }
                >
                  {line}
                </div>
              ))}
            </pre>
          )}

          {modal.activeTab !== "__diff__" && modal.bundle.files?.[modal.activeTab] && (
            <pre className="text-xs font-mono leading-relaxed rounded-none bg-[var(--stone-0)] border border-[var(--hairline-strong)] p-4 overflow-x-auto">
              {modal.bundle.files[modal.activeTab]}
            </pre>
          )}

          {modal.bundle.sensors && modal.bundle.sensors.length > 0 && (
            <div className="space-y-2">
              <h4 className="text-xs font-semibold text-[var(--ink-secondary)]">Checks</h4>
              {modal.bundle.sensors.map((s) => (
                <details key={s.name} open className="rounded-none border border-[var(--hairline-strong)] bg-[var(--stone-0)] p-3 space-y-1.5">
                  <summary className="flex items-center justify-between text-xs tabular-nums cursor-pointer select-none">
                    <span className="font-semibold">{s.name}</span>
                    <span className={s.passed ? "text-[var(--oculus)]" : "text-[var(--crimson)]"}>
                      {s.passed ? "PASS" : "FAIL"} (exit {s.exit_code}, {formatHumanDuration(s.duration_ms)})
                    </span>
                  </summary>
                  {s.output && <pre className="text-xs font-mono whitespace-pre-wrap text-[var(--ink-secondary)] pt-1">{s.output}</pre>}
                </details>
              ))}
            </div>
          )}
        </div>
      )}
    </SlideDrawer>
  );
}
