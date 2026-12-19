package agenttools

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/janpuc/pantheon/internal/redact"
	"github.com/janpuc/pantheon/internal/runtime"
	"github.com/janpuc/pantheon/internal/spotlight"
)

func (t *Toolset) confinedPath(path string) (string, error) {
	if strings.ContainsRune(path, 0) {
		return "", PolicyRefusal("path contains a NUL byte")
	}
	clean := filepath.Clean(path)
	if filepath.IsAbs(clean) {
		var err error
		clean, err = filepath.Rel(t.opts.WorkDir, clean)
		if err != nil {
			return "", PolicyRefusal("path is outside the sandbox work dir")
		}
	}
	if !filepath.IsLocal(clean) {
		return "", PolicyRefusal("path is outside the sandbox work dir")
	}
	for component := range strings.SplitSeq(clean, string(filepath.Separator)) {
		if strings.EqualFold(component, ".git") {
			return "", PolicyRefusal(".git paths are not accessible")
		}
	}
	return clean, nil
}

// Check each component in the sandbox, not on the host. This also rejects
// aliases to protected files such as go.mod and dangling links at write targets.
const rejectSymlinks = `
rest=$1
prefix=.
while [ -n "$rest" ]; do
	prefix="$prefix/${rest%%/*}"
	if [ -L "$prefix" ]; then
		printf '%s\n' "` + PolicyRefusalPrefix + `symlink paths are not accessible: $prefix" >&2
		exit 1
	fi
	case "$rest" in
		*/*) rest=${rest#*/} ;;
		*) break ;;
	esac
done
`

func (t *Toolset) fileExec(ctx context.Context, path, script string, opts runtime.ExecOpts, args ...string) (string, error) {
	cmd := append([]string{"sh", "-c", rejectSymlinks + script, "agenttools", "./" + path}, args...)
	return t.output(ctx, cmd, opts)
}

type listFilesArgs struct {
	Path     string `json:"path"`
	MaxDepth int    `json:"max_depth"`
}

func (t *Toolset) listFiles(ctx context.Context, args listFilesArgs) (string, error) {
	path, err := t.confinedPath(args.Path)
	if err != nil {
		return "", err
	}
	out, err := t.fileExec(ctx, path, `
exec git --literal-pathspecs ls-files -z --cached --others --exclude-standard -- "$1"
`, runtime.ExecOpts{})
	if err != nil {
		return "", err
	}
	var files []string
	for file := range strings.SplitSeq(out, "\x00") {
		if file == "" {
			continue
		}
		if args.MaxDepth > 0 {
			rel, err := filepath.Rel(path, file)
			if err != nil || strings.Count(rel, string(filepath.Separator))+1 > args.MaxDepth {
				continue
			}
		}
		files = append(files, file)
	}
	slices.Sort(files)
	files = slices.Compact(files)
	limit := t.opts.Limits.MaxListFiles
	if len(files) > limit {
		return strings.Join(files[:limit], "\n") + "\n[file list truncated]", nil
	}
	return strings.Join(files, "\n"), nil
}

func (t *Toolset) findFiles(ctx context.Context, args struct {
	Query string `json:"query"`
	Path  string `json:"path"`
	Limit int    `json:"limit"`
}) (string, error) {
	query := strings.TrimSpace(args.Query)
	if query == "" {
		return "", fmt.Errorf("query is required")
	}
	path, err := t.confinedPath(args.Path)
	if err != nil {
		return "", err
	}
	out, err := t.fileExec(ctx, path, `
exec git --literal-pathspecs ls-files -z --cached --others --exclude-standard -- "$1"
`, runtime.ExecOpts{})
	if err != nil {
		return "", err
	}
	var files []string
	for file := range strings.SplitSeq(out, "\x00") {
		if file != "" {
			files = append(files, file)
		}
	}
	slices.Sort(files)
	files = slices.Compact(files)
	limit := positiveOr(args.Limit, 15)
	if limit > 50 {
		limit = 50
	}
	ranked, backend, err := spotlight.RankPaths(ctx, t.opts.Spotlight, query, files, limit)
	if err != nil {
		return "", err
	}
	if len(ranked) == 0 {
		return "No matching files.", nil
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Ranked %d files (%s):\n", len(files), backend)
	for _, item := range ranked {
		fmt.Fprintf(&b, "%.2f  %s\n", item.Score, item.Text)
	}
	return strings.TrimRight(b.String(), "\n"), nil
}

func (t *Toolset) spotFile(ctx context.Context, args struct {
	Path  string `json:"path"`
	Query string `json:"query"`
	Limit int    `json:"limit"`
}) (string, error) {
	query := strings.TrimSpace(args.Query)
	if query == "" {
		return "", fmt.Errorf("query is required")
	}
	path, err := t.requiredFilePath(args.Path)
	if err != nil {
		return "", err
	}
	data, _, err := t.readExistingFile(ctx, path, false)
	if err != nil {
		return "", err
	}
	limit := positiveOr(args.Limit, 20)
	if limit > 80 {
		limit = 80
	}
	scored, backend, err := spotlight.SpotLines(ctx, t.opts.Spotlight, query, "spot "+path, redact.RedactText(strings.ToValidUTF8(data, "\uFFFD")), limit)
	if err != nil {
		return "", err
	}
	if len(scored) == 0 {
		return "No lines to score.", nil
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Top lines in %s (%s):\n", path, backend)
	for _, sl := range scored {
		fmt.Fprintf(&b, "%5d  %.2f  %s\n", sl.Line, sl.Score, sl.Text)
	}
	return strings.TrimRight(b.String(), "\n"), nil
}

func (t *Toolset) readOutput(_ context.Context, args struct {
	ID         string `json:"id"`
	OffsetLine int    `json:"offset_line"`
	LimitLines int    `json:"limit_lines"`
}) (string, error) {
	if t.opts.ShapeState == nil {
		return "", fmt.Errorf("no spilled outputs in this run")
	}
	return t.opts.ShapeState.ReadSpill(args.ID, args.OffsetLine, args.LimitLines)
}

type readFileArgs struct {
	Path       string `json:"path"`
	OffsetLine int    `json:"offset_line"`
	LimitLines int    `json:"limit_lines"`
}

func (t *Toolset) readFile(ctx context.Context, args readFileArgs) (string, error) {
	path, err := t.requiredFilePath(args.Path)
	if err != nil {
		return "", err
	}
	data, _, err := t.readExistingFile(ctx, path, false)
	if err != nil {
		return "", err
	}
	lines := fileLines(redact.RedactText(strings.ToValidUTF8(data, "\uFFFD")))
	start := min(positiveOr(args.OffsetLine, 1)-1, len(lines))
	end := start + min(positiveOr(args.LimitLines, 400), t.opts.Limits.MaxReadLines, len(lines)-start)
	body := numberedLines(lines, start, end)
	summary := fmt.Sprintf("Total lines: %d, truncated: false\n", len(lines))
	if end < len(lines) || len(summary)+len(body) > t.opts.Limits.MaxOutputBytes {
		summary = fmt.Sprintf("Total lines: %d, truncated: true\n", len(lines))
	}
	return summary + body, nil
}

func (t *Toolset) requiredFilePath(path string) (string, error) {
	clean, err := t.confinedPath(path)
	if err != nil {
		return "", err
	}
	if clean == "." {
		return "", fmt.Errorf("a file path is required")
	}
	return clean, nil
}

func (t *Toolset) readExistingFile(ctx context.Context, path string, allowMissing bool) (content string, exists bool, err error) {
	missing := "no"
	if allowMissing {
		missing = "yes"
	}
	out, err := t.fileExec(ctx, path, `
if [ -f "$1" ]; then
	printf '1'
	exec cat -- "$1"
fi
if [ "$2" = yes ] && [ ! -e "$1" ]; then
	printf '0'
	exit 0
fi
printf '%s\n' "not a regular file: $1" >&2
exit 1
`, runtime.ExecOpts{}, missing)
	if err != nil {
		return "", false, err
	}
	switch {
	case strings.HasPrefix(out, "1"):
		return out[1:], true, nil
	case out == "0" && allowMissing:
		return "", false, nil
	default:
		return "", false, fmt.Errorf("invalid file read result")
	}
}

type writeFileArgs struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

func (t *Toolset) writeFile(ctx context.Context, args writeFileArgs) (string, error) {
	path, err := t.requiredFilePath(args.Path)
	if err != nil {
		return "", err
	}
	if filepath.Base(path) == "go.mod" {
		old, exists, err := t.readExistingFile(ctx, path, true)
		if err != nil {
			return "", err
		}
		if exists {
			if err := protectModuleLine(path, old, args.Content); err != nil {
				return "", err
			}
		}
	}
	if err := t.checkPublish(path, args.Content); err != nil {
		return "", err
	}
	if err := t.write(ctx, path, args.Content); err != nil {
		return "", err
	}
	return "Wrote " + path, nil
}

type editFileArgs struct {
	Path    string `json:"path"`
	OldText string `json:"old_text"`
	NewText string `json:"new_text"`
}

func (t *Toolset) editFile(ctx context.Context, args editFileArgs) (string, error) {
	path, err := t.requiredFilePath(args.Path)
	if err != nil {
		return "", err
	}
	if args.OldText == "" {
		return "", fmt.Errorf("old_text must not be empty")
	}
	before, _, err := t.readExistingFile(ctx, path, false)
	if err != nil {
		return "", err
	}
	index := strings.Index(before, args.OldText)
	if index < 0 {
		return "", fmt.Errorf("old_text has zero matches in %s", path)
	}
	if strings.Contains(before[index+1:], args.OldText) {
		return "", fmt.Errorf("old_text has multiple matches in %s", path)
	}
	after := before[:index] + args.NewText + before[index+len(args.OldText):]
	if err := protectModuleLine(path, before, after); err != nil {
		return "", err
	}
	if err := t.checkPublish(path, after); err != nil {
		return "", err
	}
	if err := t.write(ctx, path, after); err != nil {
		return "", err
	}
	line := strings.Count(before[:index], "\n")
	lines := fileLines(redact.RedactText(after))
	return "Edited " + path + "\n" + numberedLines(lines, max(0, line-2), min(len(lines), line+5)), nil
}

func (t *Toolset) write(ctx context.Context, path, content string) error {
	_, err := t.fileExec(ctx, path, `
if [ -e "$1" ] && [ ! -f "$1" ]; then
	printf '%s\n' "not a regular file: $1" >&2
	exit 1
fi
mkdir -p -- "${1%/*}" && cat > "$1"
`, runtime.ExecOpts{Stdin: strings.NewReader(content)})
	return err
}

func (t *Toolset) checkPublish(path, content string) error {
	if t.opts.CheckPublish == nil {
		return nil
	}
	return t.opts.CheckPublish(path, content)
}

func protectModuleLine(path, before, after string) error {
	if filepath.Base(path) == "go.mod" && !slices.Equal(moduleLines(before), moduleLines(after)) {
		return PolicyRefusal("cannot change the module line of an existing go.mod because it defines the repository's module identity")
	}
	return nil
}

func moduleLines(content string) []string {
	var lines []string
	inBlock := false
	for line := range strings.SplitSeq(content, "\n") {
		trimmed := strings.TrimSpace(line)
		if inBlock {
			lines = append(lines, line)
			inBlock = !strings.HasPrefix(trimmed, ")")
			continue
		}
		rest, ok := strings.CutPrefix(trimmed, "module")
		if !ok {
			continue
		}
		spec := strings.TrimSpace(rest)
		if spec == "" || spec != rest || strings.HasPrefix(spec, "(") {
			lines = append(lines, line)
			directive, _, _ := strings.Cut(spec, "//")
			inBlock = strings.TrimSpace(directive) == "("
		}
	}
	return lines
}

func fileLines(content string) []string {
	if content == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(content, "\n"), "\n")
}

func numberedLines(lines []string, start, end int) string {
	var out strings.Builder
	for i := start; i < end; i++ {
		fmt.Fprintf(&out, "%6d | %s\n", i+1, lines[i])
	}
	return out.String()
}
