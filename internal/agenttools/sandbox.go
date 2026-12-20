package agenttools

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/janpuc/pantheon/internal/router"
	"github.com/janpuc/pantheon/internal/runtime"
)

func (t *Toolset) output(ctx context.Context, cmd []string, opts runtime.ExecOpts) (string, error) {
	res, err := t.exec(ctx, cmd, opts)
	if err != nil || res.ExitCode != 0 {
		detail := strings.TrimSpace(res.Stderr)
		if detail == "" && err != nil {
			detail = err.Error()
		}
		if detail != "" {
			if strings.HasPrefix(detail, PolicyRefusalPrefix) {
				return "", fmt.Errorf("%s", detail)
			}
			return "", fmt.Errorf("sandbox command failed (exit code %d): %s", res.ExitCode, detail)
		}
		return "", fmt.Errorf("sandbox command failed (exit code %d)", res.ExitCode)
	}
	return res.Stdout, nil
}

type searchArgs struct {
	Pattern    string `json:"pattern"`
	Path       string `json:"path"`
	Glob       string `json:"glob"`
	MaxResults int    `json:"max_results"`
}

func (t *Toolset) search(ctx context.Context, args searchArgs) (string, error) {
	path, err := t.confinedPath(args.Path)
	if err != nil {
		return "", err
	}
	out, err := t.fileExec(ctx, path, `
if command -v rg >/dev/null 2>&1; then
	if [ -n "$3" ]; then
		set -- "$1" "$2" --glob "$3"
	else
		set -- "$1" "$2"
	fi
	target=$1 pattern=$2
	shift 2
	rg --no-config --hidden -n --with-filename --no-heading --color never "$@" --glob '!.git' -e "$pattern" -- "$target"
	code=$?
	[ "$code" -le 1 ] || exit "$code"
else
	# find prunes Git metadata and never traverses symlinks.
	case "$3" in
		./*) set -- "$1" "$2" -path "$3" ;;
		*/*) set -- "$1" "$2" -path "./$3" ;;
		*) set -- "$1" "$2" -name "${3:-*}" ;;
	esac
	target=$1 pattern=$2
	shift 2
	find "$target" -name .git -prune -o -type f "$@" -exec sh -c '
		pattern=$1
		shift
		grep -HrnE -e "$pattern" -- "$@"
		code=$?
		[ "$code" -le 1 ] || exit "$code"
	' grep "$pattern" {} +
fi
`, runtime.ExecOpts{}, args.Pattern, args.Glob)
	if err != nil {
		return "", err
	}
	limit := min(positiveOr(args.MaxResults, t.opts.Limits.MaxSearchResults), t.opts.Limits.MaxSearchResults)
	matches := fileLines(out)
	if len(matches) > limit {
		return strings.Join(matches[:limit], "\n") + "\n[search results truncated]", nil
	}
	return strings.Join(matches, "\n"), nil
}

type runArgs struct {
	Command    string `json:"command"`
	TimeoutSec int    `json:"timeout_sec"`
}

func (t *Toolset) run(ctx context.Context, args runArgs) (string, error) {
	if strings.TrimSpace(args.Command) == "" {
		return "", fmt.Errorf("command must not be empty")
	}
	if t.opts.AuthorizeCommand != nil {
		authorized, err := t.opts.AuthorizeCommand(ctx, args.Command)
		if err != nil {
			return "", err
		}
		ctx = authorized
	} else if err := router.CheckCommand(args.Command); err != nil {
		if violation, ok := err.(*router.GuardViolation); ok && violation != nil {
			return "", PolicyRefusal("hard-deny [%s]: %s", violation.Rule, violation.Reason)
		}
		return "", err
	}
	timeout := time.Duration(min(positiveOr(args.TimeoutSec, 120), 900)) * time.Second
	res, err := t.exec(ctx, []string{"sh", "-c", args.Command}, runtime.ExecOpts{Timeout: timeout})
	out := appendOutput(fmt.Sprintf("Exit code: %d", res.ExitCode), appendOutput(res.Stdout, res.Stderr))
	if err != nil && res.Stdout == "" && res.Stderr == "" {
		return out, err
	}
	if err != nil || res.ExitCode != 0 {
		return out, fmt.Errorf("command did not complete successfully")
	}
	return out, nil
}

type gitDiffArgs struct {
	StatOnly bool `json:"stat_only"`
}

func (t *Toolset) gitDiff(ctx context.Context, args gitDiffArgs) (string, error) {
	if args.StatOnly {
		return t.diff(ctx, "--stat", "--", ".")
	}
	return t.diff(ctx, "--", ".")
}

func (t *Toolset) diff(ctx context.Context, args ...string) (string, error) {
	// git add -N must never touch the real index, so the diff runs against a throwaway copy
	// of it. The copy is removed on every path, including errors.
	cmd := []string{"sh", "-ec", `
index=$(git rev-parse --git-path index)
case "$index" in
	/*) ;;
	*) index="$PWD/$index" ;;
esac
tmpdir=$(mktemp -d "${TMPDIR:-/tmp}/pantheon-agenttools-index.XXXXXX")
tmp=$tmpdir/index
cleanup() { rm -rf "$tmpdir"; }
trap cleanup EXIT INT TERM
[ -f "$index" ] && cp "$index" "$tmp"
export GIT_INDEX_FILE=$tmp
if [ -n "$1" ]; then
	base=$(git rev-parse --verify --end-of-options "$1^{commit}")
else
	base=$(git rev-parse --verify HEAD 2>/dev/null || git hash-object -w -t tree --stdin </dev/null)
fi
git add -N -- .
shift
git --literal-pathspecs --no-pager diff --no-ext-diff --no-textconv --no-color "$base" "$@"
`, "agenttools", t.opts.BaseCommit}
	return t.output(ctx, append(cmd, args...), runtime.ExecOpts{})
}

func (t *Toolset) runSensors(ctx context.Context, _ struct{}) (string, error) {
	if t.opts.RunSensors == nil {
		return "", fmt.Errorf("verification sensors are not configured")
	}
	verdicts, allPassed := t.opts.RunSensors(ctx)
	var out strings.Builder
	fmt.Fprintf(&out, "All sensors passed: %t\n", allPassed)
	for _, v := range verdicts {
		status := v.Status
		if status == "" {
			status = "failed"
			if v.Passed {
				status = "passed"
			}
		}
		fmt.Fprintf(&out, "%s: %s (exit %d)\n", v.Name, status, v.ExitCode)
		if v.Reason != "" {
			fmt.Fprintln(&out, v.Reason)
		}
		if v.Output != "" {
			fmt.Fprintln(&out, v.Output)
		}
	}
	return out.String(), nil
}

func (t *Toolset) queryMetrics(ctx context.Context, args struct {
	PromQL string `json:"promql"`
}) (string, error) {
	return t.opts.QueryMetrics(ctx, args.PromQL)
}

func (t *Toolset) queryLogs(ctx context.Context, args struct {
	LogSQL string `json:"logsql"`
	Limit  int    `json:"limit"`
}) (string, error) {
	return t.opts.QueryLogs(ctx, args.LogSQL, min(positiveOr(args.Limit, 100), 1000))
}
