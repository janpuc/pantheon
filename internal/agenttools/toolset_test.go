package agenttools

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/runtime"
	"github.com/janpuc/pantheon/internal/spotlight"
)

func localToolset(t *testing.T, opts Options) (*Toolset, string) {
	t.Helper()
	dir := t.TempDir()
	tools, err := NewToolset(&runtime.LocalRuntime{}, runtime.SandboxHandle{WorkDir: dir}, opts)
	if err != nil {
		t.Fatal(err)
	}
	return tools, dir
}

func callTool(t *testing.T, tools *Toolset, name string, args map[string]any, isError bool, contains string) string {
	t.Helper()
	raw := "{}"
	if args != nil {
		b, err := json.Marshal(args)
		if err != nil {
			t.Fatal(err)
		}
		raw = string(b)
	}
	out, failed, finished := tools.Dispatch(t.Context(), name, raw)
	if failed != isError || finished != (name == "finish" && !isError) || !strings.Contains(out, contains) {
		t.Fatalf("%s: output %q, error %v, finished %v. Want output containing %q and error %v", name, out, failed, finished, contains, isError)
	}
	return out
}

func TestNewToolRejectsUnexpectedArgumentWithValidNames(t *testing.T) {
	tools, _ := localToolset(t, Options{})
	out, failed, _ := tools.Dispatch(t.Context(), "read_file", `{"path":"go.mod","file":"go.mod"}`)
	if !failed {
		t.Fatalf("read_file accepted an unexpected argument: %q", out)
	}
	for _, want := range []string{`"file"`, "valid arguments are", "limit_lines", "offset_line", "path"} {
		if !strings.Contains(out, want) {
			t.Fatalf("rejected key error %q missing %q", out, want)
		}
	}
	if strings.Contains(out, "unexpected argument\"") {
		t.Fatalf("rejected key error is bare: %q", out)
	}
	out, failed, _ = tools.Dispatch(t.Context(), "run_sensors", `{"zeta":1,"alpha":2}`)
	if !failed || !strings.Contains(out, `unexpected arguments "alpha", "zeta"`) || !strings.Contains(out, "takes no arguments") {
		t.Fatalf("run_sensors unexpected argument error = %q, failed %v", out, failed)
	}
}

func TestNewToolCoercesStringifiedIntegers(t *testing.T) {
	tools, dir := localToolset(t, Options{})
	body := "alpha\nbravo\n"
	if err := os.WriteFile(filepath.Join(dir, "coerce.txt"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	out, failed, _ := tools.Dispatch(t.Context(), "read_file", `{"path":"coerce.txt","offset_line":"2","limit_lines":"5"}`)
	if failed {
		t.Fatalf("stringified integers were rejected: %q", out)
	}
	if !strings.Contains(out, "Total lines: 2") || !strings.Contains(out, "bravo") || strings.Contains(out, "alpha") {
		t.Fatalf("stringified offset and limit were not applied: %q", out)
	}
	out, failed, _ = tools.Dispatch(t.Context(), "read_file", `{"path":"coerce.txt","offset_line":"two"}`)
	if !failed || !strings.Contains(out, "invalid arguments") {
		t.Fatalf("non numeric integer argument was accepted: %q, failed %v", out, failed)
	}
}

func TestCodeToolDescriptionListsToolArguments(t *testing.T) {
	for _, want := range []string{
		"repo.read_file({path, offset_line?, limit_lines?})",
		"repo.search({pattern, path?, glob?, max_results?})",
		"top-level tool calls",
		"tools and use",
	} {
		if !strings.Contains(codeToolDescription, want) {
			t.Fatalf("codeToolDescription missing %q: %s", want, codeToolDescription)
		}
	}
	// The listed names must match the arguments the repo tools declare.
	declared := map[string][]string{
		"read_file": {"limit_lines", "offset_line", "path"},
		"search":    {"glob", "max_results", "path", "pattern"},
	}
	for _, d := range (&Toolset{}).tools() {
		want, ok := declared[d.name]
		if !ok {
			continue
		}
		if got := validArgumentNames(d.arguments); !slices.Equal(got, want) {
			t.Fatalf("%s arguments = %v, want %v", d.name, got, want)
		}
	}
}

func TestDispatchPathConfinement(t *testing.T) {
	tools, dir := localToolset(t, Options{})
	if err := os.Symlink(t.TempDir(), filepath.Join(dir, "outside")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(t.TempDir(), "missing"), filepath.Join(dir, "dangling")); err != nil {
		t.Fatal(err)
	}
	for path, message := range map[string]string{
		"../x": "outside", "/etc/passwd": "outside", ".git/config": ".git",
		"nested/.git": ".git", "outside/x": "symlink", "dangling": "symlink",
	} {
		t.Run(path, func(t *testing.T) {
			callTool(t, tools, "read_file", map[string]any{"path": path}, true, message)
			callTool(t, tools, "write_file", map[string]any{"path": path, "content": "data"}, true, message)
		})
	}
	callTool(t, tools, "write_file", map[string]any{"path": filepath.Join(dir, "inside/a"), "content": "data"}, false, "inside/a")
	callTool(t, tools, "read_file", map[string]any{"path": "inside/./a"}, false, "1 | data")
}

func TestDispatchReadAndEditFile(t *testing.T) {
	tools, _ := localToolset(t, Options{})
	path := "nested/notes.txt"
	callTool(t, tools, "write_file", map[string]any{
		"path": path, "content": "aaa\none\ntwo\n" + strings.Repeat("extra\n", 402),
	}, false, "Wrote")
	callTool(t, tools, "edit_file", map[string]any{"path": path, "old_text": "missing", "new_text": "new"}, true, "zero matches")
	callTool(t, tools, "edit_file", map[string]any{"path": path, "old_text": "aa", "new_text": "new"}, true, "multiple matches")
	callTool(t, tools, "edit_file", map[string]any{"path": path, "old_text": "one", "new_text": "new"}, false, "2 | new")
	out := callTool(t, tools, "read_file", map[string]any{"path": path}, false, "Total lines: 405, truncated: true")
	if !strings.Contains(out, "400 | extra") || strings.Contains(out, "401 | extra") {
		t.Fatal("read_file did not default to 400 lines")
	}
	callTool(t, tools, "read_file", map[string]any{"path": path, "offset_line": 405}, false, "Total lines: 405, truncated: false\n   405 | extra")
	callTool(t, tools, "write_file", map[string]any{"path": path}, true, "missing argument")
}

func TestDispatchProtectsModuleLine(t *testing.T) {
	tools, _ := localToolset(t, Options{})
	for path, content := range map[string]string{
		"go.mod":        "module example.com/original\n\ngo 1.27\n",
		"nested/go.mod": "module(\n example.com/original\n)\n\ngo 1.27\n",
	} {
		callTool(t, tools, "write_file", map[string]any{"path": path, "content": content}, false, "Wrote")
		callTool(t, tools, "write_file", map[string]any{
			"path": path, "content": strings.ReplaceAll(content, "original", "changed"),
		}, true, "defines the repository's module identity")
		callTool(t, tools, "edit_file", map[string]any{
			"path": path, "old_text": "example.com/original", "new_text": "example.com/changed",
		}, true, "cannot change the module line")
		callTool(t, tools, "edit_file", map[string]any{"path": path, "old_text": "1.27", "new_text": "1.28"}, false, "go 1.28")
		callTool(t, tools, "read_file", map[string]any{"path": path}, false, "example.com/original")
	}
}

type execFunc func(context.Context, runtime.SandboxHandle, []string, runtime.ExecOpts) (runtime.ExecResult, error)

func (f execFunc) Exec(ctx context.Context, h runtime.SandboxHandle, cmd []string, opts runtime.ExecOpts) (runtime.ExecResult, error) {
	return f(ctx, h, cmd, opts)
}

func TestDispatchRunCapsRedactedOutputAndChecksGuard(t *testing.T) {
	handle := runtime.SandboxHandle{ID: "test-run", WorkDir: "/workspace"}
	secret := "sk-" + strings.Repeat("x", 30)
	calls := 0
	tools, err := NewToolset(execFunc(func(_ context.Context, h runtime.SandboxHandle, cmd []string, opts runtime.ExecOpts) (runtime.ExecResult, error) {
		calls++
		if h != handle || opts.WorkDir != "/workspace/repo" || opts.Timeout != 900*time.Second ||
			len(cmd) < 4 || !reflect.DeepEqual(cmd[4:], []string{"sh", "-c", "test command"}) {
			t.Fatalf("unexpected execution: %+v %q %+v", h, cmd, opts)
		}
		return runtime.ExecResult{
			Stdout: "HEAD\n" + secret + "\n" + strings.Repeat("a", 9000) + "OMIT_ME" + strings.Repeat("b", 15000),
			Stderr: "TAIL\n" + secret, ExitCode: 7,
		}, nil
	}), handle, Options{WorkDir: "/workspace/repo"})
	if err != nil {
		t.Fatal(err)
	}
	callTool(t, tools, "run", map[string]any{"command": "kubectl delete namespace example"}, true, "hard-deny")
	out := callTool(t, tools, "run", map[string]any{"command": "test command", "timeout_sec": 5000}, true, "Exit code: 7\nHEAD")
	if calls != 1 || len(out) > 16*1024 || !strings.Contains(out, "[output truncated]") ||
		strings.Contains(out, "OMIT_ME") || strings.Contains(out, secret) || !strings.Contains(out, "TAIL\n[REDACTED_TOKEN]") {
		t.Fatalf("run did not guard, cap or redact output as expected")
	}
}

func TestDispatchRunAppendsSafeDirectory(t *testing.T) {
	tools, _ := localToolset(t, Options{})
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "test.existing")
	t.Setenv("GIT_CONFIG_VALUE_0", "preserved")
	callTool(t, tools, "run", map[string]any{
		"command": "git config --get test.existing && git config --get safe.directory",
	}, false, "preserved\n*")
}

func TestDispatchGitListAndDiff(t *testing.T) {
	tools, dir := localToolset(t, Options{Limits: Limits{MaxListFiles: 3}})
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %s (%v)", args, out, err)
		}
		return strings.TrimSpace(string(out))
	}
	write := func(path, content string) {
		t.Helper()
		callTool(t, tools, "write_file", map[string]any{"path": path, "content": content}, false, "Wrote")
	}
	git("init")
	write("tracked.txt", "base\n")
	write(".gitignore", "ignored.txt\n")
	git("add", ".")
	git("-c", "user.name=Test", "-c", "user.email=test@example.com", "-c", "commit.gpgsign=false", "commit", "-m", "Base")
	tools.opts.BaseCommit = git("rev-parse", "HEAD")
	write("new.txt", "new line\n")
	write("nested/child.txt", "nested\n")
	write("ignored.txt", "ignored\n")
	out := callTool(t, tools, "list_files", nil, false, ".gitignore\nnested/child.txt\nnew.txt\n[file list truncated]")
	if strings.Contains(out, "ignored.txt") {
		t.Fatalf("ignored file listed: %q", out)
	}
	callTool(t, tools, "list_files", map[string]any{"max_depth": 1}, false, ".gitignore\nnew.txt\ntracked.txt")
	write("tracked.txt", "second\n")
	git("add", "tracked.txt")
	git("-c", "user.name=Test", "-c", "user.email=test@example.com", "-c", "commit.gpgsign=false", "commit", "-m", "Second")
	out = callTool(t, tools, "git_diff", nil, false, "+new line")
	if !strings.Contains(out, "-base\n+second") || strings.Contains(out, "ignored.txt") || git("diff", "--cached", "--name-only") != "" {
		t.Fatalf("unexpected base diff or staged files: %q", out)
	}
	callTool(t, tools, "git_diff", map[string]any{"stat_only": true}, false, "3 files changed")
}

func TestDispatchSearch(t *testing.T) {
	tools, dir := localToolset(t, Options{})
	for _, path := range []string{"a.txt", "b.txt", "c.go"} {
		callTool(t, tools, "write_file", map[string]any{"path": path, "content": "ant\nneedle\nneedle\n"}, false, "Wrote")
	}
	if err := os.Mkdir(filepath.Join(dir, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".git", "secret.txt"), []byte("needle\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	check := func() {
		t.Helper()
		callTool(t, tools, "search", map[string]any{"pattern": "needle", "path": "a.txt", "max_results": 1}, false, "a.txt:2:needle\n[search results truncated]")
		out := callTool(t, tools, "search", map[string]any{"pattern": "needle", "glob": "*.txt"}, false, "b.txt:2:needle")
		if strings.Contains(out, ".git/") || strings.Contains(out, "c.go") {
			t.Fatalf("search should skip Git metadata and nonmatching files: %q", out)
		}
	}
	check()

	bin := t.TempDir()
	for _, name := range []string{"sh", "find", "grep"} {
		binary, err := exec.LookPath(name)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(binary, filepath.Join(bin, name)); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin)
	check()
}

func TestDispatchOptionalToolsAndFinish(t *testing.T) {
	tools, _ := localToolset(t, Options{
		RunSensors: func(context.Context) ([]brain.SensorVerdict, bool) {
			return []brain.SensorVerdict{{Name: "go-test", Passed: true}}, true
		},
		QueryMetrics: func(_ context.Context, promql string) (string, error) {
			return promql, nil
		},
	})
	callTool(t, tools, "run_sensors", nil, false, "go-test: passed")
	callTool(t, tools, "query_metrics", map[string]any{"promql": "up"}, false, "up")
	callTool(t, tools, "query_logs", map[string]any{"logsql": "query"}, true, "unavailable")
	callTool(t, tools, "finish", map[string]any{"summary": "done"}, false, "done")
}

func TestToolNamesCoverEveryTool(t *testing.T) {
	tools, _ := localToolset(t, Options{
		QueryMetrics: func(context.Context, string) (string, error) { return "", nil },
		QueryLogs:    func(context.Context, string, int) (string, error) { return "", nil },
		ExecCode: func(_ context.Context, script string, _ map[string]func(context.Context, json.RawMessage) (string, error)) (string, error) {
			return "ran " + script, nil
		},
		PublishPreview: func(_ context.Context, req PreviewRequest) (PreviewResult, error) {
			return PreviewResult{ID: "prv-1", Kind: req.Kind, URL: "/preview/agent-1/"}, nil
		},
		ForkAgent: func(_ context.Context, spaceID, intent, model string) (string, error) {
			return "forked " + spaceID + " " + intent + " " + model, nil
		},
		AskAdvisor: func(_ context.Context, kind, question, evidence string) (string, error) {
			return kind + " " + question + " " + evidence, nil
		},
		AskUser: func(context.Context, string, []string, string) (string, error) { return "", nil },
	})
	var got []string
	for _, d := range tools.tools() {
		got = append(got, d.name)
	}
	if !slices.Equal(got, ToolNames()) {
		t.Fatalf("ToolNames() = %v, want %v", ToolNames(), got)
	}
}

func TestDispatchCodeAndAskAdvisor(t *testing.T) {
	tools, _ := localToolset(t, Options{
		ExecCode: func(_ context.Context, script string, _ map[string]func(context.Context, json.RawMessage) (string, error)) (string, error) {
			return "script:" + script, nil
		},
		PublishPreview: func(_ context.Context, req PreviewRequest) (PreviewResult, error) {
			return PreviewResult{ID: "prv-1", Kind: req.Kind, URL: "/preview/agent-1/"}, nil
		},
		AskAdvisor: func(_ context.Context, kind, question, evidence string) (string, error) {
			return kind + ":" + question + ":" + evidence, nil
		},
	})
	callTool(t, tools, "code", map[string]any{"script": "return 1"}, false, "script:return 1")
	callTool(t, tools, "code", map[string]any{"script": "  "}, true, "script is required")
	callTool(t, tools, "preview", map[string]any{"kind": "static", "path": "."}, false, "/preview/agent-1/")
	callTool(t, tools, "ask_advisor", map[string]any{"kind": "debug", "question": "why", "evidence": "stack"}, false, "debug:why:stack")
	if out, failed, _ := tools.Dispatch(t.Context(), "ask_advisor", `{"kind":"debug"}`); !failed || !strings.Contains(out, "missing argument") {
		t.Fatalf("ask_advisor accepted missing arguments: %q %v", out, failed)
	}
}

// sampleToken builds a secret shaped value at runtime so this source has none.
func sampleToken() string { return "gh" + "p_" + strings.Repeat("Ab3", 10) }

func TestDispatchWriteAndEditRejectUnpublishableContent(t *testing.T) {
	tools, dir := localToolset(t, Options{CheckPublish: PublishContentError})
	secret := "package demo\n\nvar sample = \"" + sampleToken() + "\"\n"
	out := callTool(t, tools, "write_file", map[string]any{"path": "hygiene.go", "content": secret}, true, `Forge cannot publish "hygiene.go" because line 3 contains sensitive content (rule api-token)`)
	if !strings.Contains(out, "build it at runtime") || strings.Contains(out, sampleToken()) {
		t.Fatalf("rejection is not actionable or leaks the value: %q", out)
	}
	if _, err := os.Stat(filepath.Join(dir, "hygiene.go")); !os.IsNotExist(err) {
		t.Fatalf("rejected write reached the sandbox: %v", err)
	}
	callTool(t, tools, "write_file", map[string]any{"path": "hygiene.go", "content": "package demo\n\nvar sample = \"\"\n"}, false, "Wrote")
	callTool(t, tools, "edit_file", map[string]any{"path": "hygiene.go", "old_text": `sample = ""`, "new_text": `sample = "` + sampleToken() + `"`}, true, "line 3 contains sensitive content")
	if data, _ := os.ReadFile(filepath.Join(dir, "hygiene.go")); strings.Contains(string(data), sampleToken()) {
		t.Fatal("rejected edit reached the sandbox")
	}
}

func TestCollectChangeKeepsWorkAndReportsPublishRejections(t *testing.T) {
	tools, dir := localToolset(t, Options{})
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %s (%v)", args, out, err)
		}
		return strings.TrimSpace(string(out))
	}
	git("init")
	callTool(t, tools, "write_file", map[string]any{"path": "keep.txt", "content": "base\n"}, false, "Wrote")
	git("add", ".")
	git("-c", "user.name=Test", "-c", "user.email=test@example.com", "-c", "commit.gpgsign=false", "commit", "-m", "Base")
	tools.opts.BaseCommit = git("rev-parse", "HEAD")
	callTool(t, tools, "write_file", map[string]any{"path": "keep.txt", "content": "changed\n"}, false, "Wrote")
	if err := os.WriteFile(filepath.Join(dir, "fixture.go"), []byte("package demo\n\nvar sample = \""+sampleToken()+"\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "tool.sh"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	change, err := tools.CollectChange(t.Context(), func(string) bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	if change.Files["keep.txt"] != "changed\n" || strings.Contains(change.Files["fixture.go"], sampleToken()) || !strings.Contains(change.Files["fixture.go"], "[REDACTED") {
		t.Fatalf("change did not keep the work with redacted content: %+v", change.Files)
	}
	if _, ok := change.Files["tool.sh"]; ok || len(change.Rejected) != 2 ||
		!strings.Contains(change.Rejected[0], `"fixture.go" because line 3`) || !strings.Contains(change.Rejected[1], `mode change at "tool.sh"`) {
		t.Fatalf("unexpected rejections: %q", change.Rejected)
	}
}

func TestDispatchAbortsWhenObserveRejects(t *testing.T) {
	ran := false
	tools, _ := localToolset(t, Options{
		ExecCode: func(context.Context, string, map[string]func(context.Context, json.RawMessage) (string, error)) (string, error) {
			ran = true
			return "ran", nil
		},
		Observe: func(context.Context, string, string) (func(string, bool, bool), error) {
			return nil, brain.ErrLeaseLost
		},
	})
	out, failed, finished := tools.Dispatch(t.Context(), "code", `{"script":"return 1"}`)
	if !failed || finished || ran || !strings.Contains(out, brain.ErrLeaseLost.Error()) {
		t.Fatalf("rejected Observe ran tool: output=%q failed=%v finished=%v ran=%v", out, failed, finished, ran)
	}
}

func TestDispatchGateRunsBeforeObserve(t *testing.T) {
	ts, _ := localToolset(t, Options{})
	observed, refused := 0, 0
	ts.opts.Observe = func(context.Context, string, string) (func(string, bool, bool), error) {
		observed++
		return nil, nil
	}
	ts.opts.Gate = func(name, _ string) (string, bool) {
		if name == "write_file" {
			return "Pantheon repeat guard: blocked", true
		}
		return "", false
	}
	ts.opts.GateRefused = func(_ context.Context, _, _, refusal string, _ bool) {
		refused++
	}
	out, failed, _ := ts.Dispatch(t.Context(), "write_file", `{"path":"a.go","content":"package a\n"}`)
	if !failed || out != "Pantheon repeat guard: blocked" {
		t.Fatalf("gate refusal not returned: %q", out)
	}
	if observed != 0 || refused != 1 {
		t.Fatalf("refused call opened a durable record: observed=%d refused=%d", observed, refused)
	}
	if _, _, _ = ts.Dispatch(t.Context(), "list_files", `{"path":"."}`); observed != 1 {
		t.Fatalf("allowed call was not observed: observed=%d", observed)
	}
}

func visibleToolNames(tools *Toolset) []string {
	var names []string
	for _, raw := range tools.OpenAITools() {
		names = append(names, raw["function"].(map[string]any)["name"].(string))
	}
	return names
}

func TestToolSchemaIsFixedAndUseCallsAnyTool(t *testing.T) {
	var repoTools []string
	var readOut string
	tools, dir := localToolset(t, Options{
		ExecCode: func(ctx context.Context, _ string, repo map[string]func(context.Context, json.RawMessage) (string, error)) (string, error) {
			for name := range repo {
				repoTools = append(repoTools, name)
			}
			out, err := repo["read_file"](ctx, json.RawMessage(`{"path":"a.txt"}`))
			readOut = out
			return "ok", err
		},
	})
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	before, _ := json.Marshal(tools.OpenAITools())
	if got := visibleToolNames(tools); !slices.Equal(got, []string{"code", "tools", "use", "finish"}) {
		t.Fatalf("an agent sees code, tools, use and finish only, got %v", got)
	}
	callTool(t, tools, "tools", nil, false, "edit_file(")
	callTool(t, tools, "tools", map[string]any{"query": "edit run"}, false, "use({name, args})")
	callTool(t, tools, "use", map[string]any{"name": "write_file", "args": map[string]any{"path": "b.txt", "content": "x"}}, false, "")
	if b, err := os.ReadFile(filepath.Join(dir, "b.txt")); err != nil || string(b) != "x" {
		t.Fatalf("use write_file wrote %q, %v", b, err)
	}
	if out, failed, finished := tools.Dispatch(t.Context(), "use", `{"name":"finish","args":{"summary":"done"}}`); out != "done" || failed || !finished {
		t.Fatalf("use finish must finish, got %q %v %v", out, failed, finished)
	}
	after, _ := json.Marshal(tools.OpenAITools())
	if string(before) != string(after) {
		t.Fatal("the tool schema must not change inside a run, or the prompt cache misses")
	}
	if name, args := UnwrapUse("use", `{"name":"use","args":{}}`); name != "use" || args == "{}" {
		t.Fatalf("use cannot call use, got %s %s", name, args)
	}
	callTool(t, tools, "code", map[string]any{"script": "return 1"}, false, "ok")
	slices.Sort(repoTools)
	if !slices.Equal(repoTools, []string{"find_files", "git_diff", "list_files", "read_file", "read_output", "search", "spot"}) {
		t.Fatalf("code gets the read only repository tools, got %v", repoTools)
	}
	if !strings.Contains(readOut, "hello") {
		t.Fatalf("repo.read_file reads the work dir, got %q", readOut)
	}
}

func TestSpotlightFindSpotAndOutputFolding(t *testing.T) {
	state := spotlight.NewShapeState()
	tools, dir := localToolset(t, Options{
		Spotlight:  spotlight.LexicalScorer{},
		ShapeState: state,
		ShapeContext: func() spotlight.State {
			return spotlight.State{Task: "Fix glob timeout failure", Intent: "find failing glob timeout test"}
		},
	})
	for rel, body := range map[string]string{
		"apps/auth/handoff.go": "package auth\nfunc verifyHandoffCode(c string) bool { return len(c) == 6 }\n",
		"docs/about.md":        "# About\nGeneral project documentation.\n",
	} {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command("git", "-C", dir, "init", "-q")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}

	found := callTool(t, tools, "find_files", map[string]any{"query": "where does handoff verify codes"}, false, "apps/auth/handoff.go")
	if strings.Index(found, "apps/auth/handoff.go") > strings.Index(found, "docs/about.md") && strings.Contains(found, "docs/about.md") {
		t.Fatalf("expected handoff.go ahead of about.md:\n%s", found)
	}
	callTool(t, tools, "spot", map[string]any{"path": "apps/auth/handoff.go", "query": "verifyHandoffCode"}, false, "verifyHandoffCode")

	// Long noisy command output gets shaped and spilled; read_output recovers any folded line.
	longCmd := `i=1; while [ $i -le 140 ]; do if [ $i -eq 75 ]; then echo "FAIL: TestGlobTimeout timed out waiting on future.result"; else echo "ok   pkg/mod$i  0.01s passing verbose unit test log entry number $i"; fi; i=$((i+1)); done`
	shaped := callTool(t, tools, "run", map[string]any{"command": longCmd}, false, "FAIL: TestGlobTimeout")
	if !strings.Contains(shaped, "[spotlight:") || !strings.Contains(shaped, `read_output(id="out-1"`) {
		t.Fatalf("expected spotlight fold marker with read_output pointer:\n%s", shaped)
	}
	callTool(t, tools, "read_output", map[string]any{"id": "out-1", "offset_line": 20, "limit_lines": 5}, false, "pkg/mod20")
}
