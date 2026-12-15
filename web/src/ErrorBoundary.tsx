import React from "react";

interface ErrorBoundaryState {
  hasError: boolean;
  error: Error | null;
  componentStack: string;
}

export class ErrorBoundary extends React.Component<
  { children: React.ReactNode },
  ErrorBoundaryState
> {
  constructor(props: { children: React.ReactNode }) {
    super(props);
    this.state = { hasError: false, error: null, componentStack: "" };
  }

  static getDerivedStateFromError(error: Error): Partial<ErrorBoundaryState> {
    return { hasError: true, error };
  }

  componentDidCatch(error: Error, info: React.ErrorInfo): void {
    this.setState({
      error,
      componentStack: info.componentStack || "",
    });
  }

  handleReload = (): void => {
    window.location.reload();
  };

  render(): React.ReactNode {
    if (!this.state.hasError) {
      return this.props.children;
    }

    const message = this.state.error?.message || "Unexpected rendering error";
    const details = [this.state.error?.stack, this.state.componentStack]
      .filter(Boolean)
      .join("\n\n");

    return (
      <div className="min-h-dvh w-full flex items-center justify-center bg-[#07080b] text-[#f4f4f6] p-6">
        <div className="w-full max-w-lg border border-white/12 border-l-2 border-l-[#ef4444] bg-[#0e1017] p-6 space-y-4">
          <div className="flex items-center gap-3">
            <img src="/icon.svg" alt="Pantheon" className="w-6 h-6" />
            <h1 className="font-display text-base font-semibold tracking-tight text-[#f4f4f6]">
              Workspace interrupted
            </h1>
          </div>

          <p className="text-sm text-[#a1a8b8] leading-relaxed">
            Pantheon hit an unexpected display error. Your server state, active runs, and memory remain safe.
          </p>

          <div className="text-xs font-mono text-[#fca5a5] bg-[#161923] border border-white/8 px-3 py-2 break-words">
            {message}
          </div>

          <div className="flex items-center gap-2 pt-1">
            <button
              type="button"
              onClick={this.handleReload}
              className="rounded-[2px] bg-[#22d3ee] text-[#061318] px-4 py-2 text-xs font-semibold hover:opacity-90 transition cursor-pointer"
            >
              Reload workspace
            </button>
          </div>

          {details && (
            <details className="pt-2 border-t border-white/8">
              <summary className="text-[11px] font-mono text-[#7c8496] hover:text-[#cbd2df] cursor-pointer select-none">
                Technical details
              </summary>
              <pre className="mt-2 max-h-56 overflow-auto bg-[#07080b] border border-white/8 p-3 text-[11px] font-mono text-[#9ba3b4] whitespace-pre-wrap break-all">
                {details}
              </pre>
            </details>
          )}
        </div>
      </div>
    );
  }
}
