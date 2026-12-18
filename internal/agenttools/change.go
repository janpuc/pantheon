package agenttools

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/janpuc/pantheon/internal/redact"
	"github.com/janpuc/pantheon/internal/runtime"
)

type Change struct {
	Files        map[string]string `json:"files,omitempty"`
	DeletedFiles []string          `json:"deleted_files,omitempty"`
	// Rejected explains each file Forge cannot publish. A file with sensitive
	// content stays in Files with that content redacted. Binary files and mode
	// changes are left out of Files.
	Rejected []string `json:"rejected,omitempty"`
}

// PublishContentError returns the Forge publish rejection for content that
// contains a secret shaped value, naming the rule and the line.
func PublishContentError(path, content string) error {
	found, ok := redact.FindRedaction(content)
	if !ok {
		return nil
	}
	return PolicyRefusal("Forge cannot publish %q because line %d contains sensitive content (rule %s). Remove the secret shaped value or build it at runtime from parts so the source has no literal secret", path, found.Line, found.Rule)
}

// CollectChange exports the sandbox changes representable as Forge file contents and deletions.
func (t *Toolset) CollectChange(ctx context.Context, include func(string) bool) (Change, error) {
	diff, err := t.diff(ctx, "--raw", "-z", "--no-renames", "--", ".")
	if err != nil {
		return Change{}, err
	}
	out := Change{Files: make(map[string]string)}
	if diff == "" {
		return out, nil
	}
	records := strings.Split(strings.TrimSuffix(diff, "\x00"), "\x00")
	if len(records)%2 != 0 {
		return Change{}, fmt.Errorf("invalid sandbox Git diff")
	}
	const maxChangeBytes = 2 << 20
	total := 0
	for i := 0; i < len(records); i += 2 {
		raw := records[i+1]
		if !include(raw) {
			continue
		}
		path, err := t.requiredFilePath(raw)
		if err != nil || path != raw || !utf8.ValidString(path) {
			return Change{}, fmt.Errorf("invalid sandbox change path: %q", raw)
		}
		fields := strings.Fields(records[i])
		if len(fields) != 5 {
			return Change{}, fmt.Errorf("invalid sandbox Git diff for %q", path)
		}
		oldMode, newMode, status := strings.TrimPrefix(fields[0], ":"), fields[1], fields[4]
		isRegular := func(mode string) bool { return mode == "100644" || mode == "100755" }
		if status == "D" && isRegular(oldMode) {
			out.DeletedFiles = append(out.DeletedFiles, path)
			continue
		}
		if !(status == "A" && newMode == "100644" || status == "M" && isRegular(oldMode) && newMode == oldMode) {
			out.Rejected = append(out.Rejected, PolicyRefusalMessage("Forge cannot publish the file type or mode change at %q. Keep regular files at their original mode and add new files as mode 644", path))
			continue
		}
		body, err := t.fileExec(ctx, path, `
if [ ! -f "$1" ]; then
	printf '%s\n' "not a regular file: $1" >&2
	exit 1
fi
exec head -c "$2" -- "$1"
`, runtime.ExecOpts{}, strconv.Itoa(maxChangeBytes-total+1))
		if err != nil {
			return Change{}, err
		}
		total += len(body)
		if total > maxChangeBytes {
			return Change{}, PolicyRefusal("Forge agent changes exceed 2 MiB of file contents")
		}
		if !utf8.ValidString(body) || strings.ContainsRune(body, 0) {
			out.Rejected = append(out.Rejected, PolicyRefusalMessage("Forge cannot publish the binary file %q", path))
			continue
		}
		if err := PublishContentError(path, body); err != nil {
			out.Rejected = append(out.Rejected, err.Error())
			body = redact.RedactText(body)
		}
		out.Files[path] = body
	}
	return out, nil
}

// ChangePatch reads the text diff of an already validated change.
func (t *Toolset) ChangePatch(ctx context.Context, paths []string) string {
	if len(paths) == 0 {
		return ""
	}
	patch, err := t.diff(ctx, append([]string{"--no-renames", "--"}, paths...)...)
	if err != nil {
		return ""
	}
	return capOutput(redact.RedactText(strings.ToValidUTF8(patch, "�")), 32*1024, 16*1024)
}
