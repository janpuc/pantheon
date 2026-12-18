// Command rsi is Pantheon's self test runner. It runs check suites against a
// checkout and writes a ranked list of shortcomings outside of the repository.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	exitOK    = 0
	exitFail  = 1
	exitUsage = 2

	defaultOut   = "/tmp/pantheon-rsi"
	vetTimeout   = 5 * time.Minute
	testTimeout  = 5 * time.Minute
	gitTimeout   = 30 * time.Second
	tailBytes    = 4000
	processGrace = 5 * time.Second
)

// wildcard is the Go package pattern suffix, built so the source carries no
// literal run of three dots.
var wildcard = strings.Repeat(".", 3)

// defaultPkgs is the small fast set of packages the core suite tests.
func defaultPkgs() []string {
	return []string{"./tools/rsi/" + wildcard, "./internal/redact", "./internal/router", "./internal/config"}
}

type options struct {
	suite        string
	out          string
	repo         string
	pkgs         []string
	benchDir     string
	piCmd        string
	candidateCmd string
}

type suiteDef struct {
	name string
	run  func(context.Context, options) (Suite, []Shortcoming)
}

// suiteRegistry lists every suite in run order.
func suiteRegistry() []suiteDef {
	return []suiteDef{
		{"core", runCore},
		{"tui", runTUI},
		{"web", runWeb},
		{"bench", runBench},
	}
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	opts, err := parseOptions(args, stderr)
	if errors.Is(err, flag.ErrHelp) {
		return exitOK
	}
	if err != nil {
		fmt.Fprintln(stderr, "rsi:", err)
		return exitUsage
	}
	if err := os.MkdirAll(opts.out, 0o755); err != nil {
		fmt.Fprintln(stderr, "rsi: create output directory:", err)
		return exitFail
	}

	started := time.Now()
	report := Report{SchemaVersion: schemaVersion, StartedAt: started.UTC(), RepoHead: repoHead(ctx, opts.repo)}
	for _, def := range suiteRegistry() {
		if opts.suite != "all" && opts.suite != def.name {
			continue
		}
		begin := time.Now()
		suite, found := def.run(ctx, opts)
		suite.DurationMS = time.Since(begin).Milliseconds()
		report.Suites = append(report.Suites, suite)
		report.Shortcomings = append(report.Shortcomings, found...)
		fmt.Fprintf(stdout, "suite %-4s %s (%d ms)\n", suite.Name, suite.Status, suite.DurationMS)
	}
	report.DurationMS = time.Since(started).Milliseconds()
	report.finalize()

	if err := writeReports(opts.out, report); err != nil {
		fmt.Fprintln(stderr, "rsi: write reports:", err)
		return exitFail
	}
	t := report.Totals
	fmt.Fprintf(stdout, "shortcomings: critical=%d high=%d medium=%d low=%d\n", t.Critical, t.High, t.Medium, t.Low)
	fmt.Fprintf(stdout, "reports: %s\n", opts.out)
	if ctx.Err() != nil || report.failed() {
		return exitFail
	}
	return exitOK
}

func parseOptions(args []string, stderr io.Writer) (options, error) {
	var opts options
	var pkgs string
	fs := flag.NewFlagSet("rsi", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&opts.suite, "suite", "all", "suite to run: all, core, tui, web or bench")
	fs.StringVar(&opts.out, "out", defaultOut, "report directory, must be outside the repository")
	fs.StringVar(&opts.repo, "repo", "", "repository root (default: walk up to go.mod)")
	fs.StringVar(&pkgs, "pkgs", strings.Join(defaultPkgs(), ","), "comma separated Go packages to test")
	fs.StringVar(&opts.benchDir, "bench-dir", "", "external sealed bench task directory outside the repository")
	fs.StringVar(&opts.piCmd, "pi-cmd", "", "optional baseline Pi command for sealed bench comparison")
	fs.StringVar(&opts.candidateCmd, "candidate-cmd", "", "optional candidate command for sealed bench tasks")
	if err := fs.Parse(args); err != nil {
		return opts, err
	}
	if fs.NArg() > 0 {
		return opts, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}

	known := opts.suite == "all"
	for _, def := range suiteRegistry() {
		known = known || def.name == opts.suite
	}
	if !known {
		return opts, fmt.Errorf("unknown suite %q", opts.suite)
	}

	for _, p := range strings.Split(pkgs, ",") {
		p = strings.TrimSpace(p)
		if strings.HasPrefix(p, "-") {
			return opts, fmt.Errorf("package %q looks like a flag", p)
		}
		if p != "" {
			opts.pkgs = append(opts.pkgs, p)
		}
	}
	if len(opts.pkgs) == 0 {
		return opts, errors.New("--pkgs is empty")
	}

	repo, err := findRepo(opts.repo)
	if err != nil {
		return opts, err
	}
	opts.repo = repo

	if opts.out == "" {
		return opts, errors.New("--out is empty")
	}
	out, err := resolvePath(opts.out)
	if err != nil {
		return opts, fmt.Errorf("resolve --out: %w", err)
	}
	if isInside(repo, out) {
		return opts, fmt.Errorf("--out %s is inside the repository %s, choose a directory outside of it", out, repo)
	}
	opts.out = out
	if strings.TrimSpace(opts.benchDir) != "" {
		benchDir, err := resolvePath(opts.benchDir)
		if err != nil {
			return opts, fmt.Errorf("resolve --bench-dir: %w", err)
		}
		if isInside(repo, benchDir) {
			return opts, fmt.Errorf("--bench-dir %s is inside the repository %s, choose a directory outside of it", benchDir, repo)
		}
		opts.benchDir = benchDir
	}
	return opts, nil
}

// findRepo returns the resolved repository root. An empty start walks up from
// the working directory to the first go.mod.
func findRepo(start string) (string, error) {
	walk := start == ""
	if walk {
		start = "."
	}
	dir, err := filepath.Abs(start)
	if err != nil {
		return "", err
	}
	if dir, err = filepath.EvalSymlinks(dir); err != nil {
		return "", fmt.Errorf("repository root: %w", err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if !walk || parent == dir {
			return "", fmt.Errorf("no go.mod found for repository root %q", start)
		}
		dir = parent
	}
}

// resolvePath makes p absolute and resolves symlinks in the part that exists,
// so a link cannot smuggle the output back into the repository.
func resolvePath(p string) (string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	existing, rest := abs, ""
	for {
		if _, err := os.Lstat(existing); err == nil {
			break
		}
		parent := filepath.Dir(existing)
		if parent == existing {
			break
		}
		rest = filepath.Join(filepath.Base(existing), rest)
		existing = parent
	}
	resolved, err := filepath.EvalSymlinks(existing)
	if err != nil {
		return "", err
	}
	return filepath.Join(resolved, rest), nil
}

// isInside reports whether p is root or lies below it. It compares files and
// not names, so case folding file systems and bind mounts cannot fool it.
func isInside(root, p string) bool {
	rootInfo, err := os.Stat(root)
	if err != nil {
		return true
	}
	for {
		if info, err := os.Stat(p); err == nil && os.SameFile(rootInfo, info) {
			return true
		}
		parent := filepath.Dir(p)
		if parent == p {
			return false
		}
		p = parent
	}
}

func repoHead(ctx context.Context, repo string) string {
	out, err := runCommand(ctx, gitTimeout, repo, "git", "rev-parse", "HEAD")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

// runCommand runs a command with a deadline and returns its combined output.
func runCommand(ctx context.Context, timeout time.Duration, dir, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.WaitDelay = processGrace
	out, err := cmd.CombinedOutput()
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		err = fmt.Errorf("timed out after %s", timeout)
	}
	return string(out), err
}

func runCore(ctx context.Context, opts options) (Suite, []Shortcoming) {
	suite := Suite{Name: "core", Status: StatusPass}
	var all []Shortcoming
	add := func(name string, begin time.Time, failed bool, output string, found []Shortcoming) {
		check := Check{Name: name, Status: StatusPass, DurationMS: time.Since(begin).Milliseconds(), OutputTail: tail(maskSecrets(output), tailBytes)}
		if failed {
			check.Status, suite.Status = StatusFail, StatusFail
		}
		suite.Checks = append(suite.Checks, check)
		all = append(all, found...)
	}

	begin := time.Now()
	out, err := runCommand(ctx, vetTimeout, opts.repo, "go", "vet", "./"+wildcard)
	var found []Shortcoming
	if err != nil {
		found = parseVet(opts.repo, out)
		if len(found) == 0 {
			found = []Shortcoming{commandFailure("go-vet", "go vet", err, out)}
		}
	}
	add("go vet", begin, err != nil, out, found)

	begin = time.Now()
	args := append([]string{"test", "-count=1", "-timeout=" + (testTimeout - 30*time.Second).String()}, opts.pkgs...)
	out, err = runCommand(ctx, testTimeout, opts.repo, "go", args...)
	found = nil
	if err != nil {
		found = parseTest(opts.repo, modulePath(opts.repo), out)
		if len(found) == 0 {
			found = []Shortcoming{commandFailure("go-test", "go test", err, out)}
		}
	}
	add("go test", begin, err != nil, out, found)

	begin = time.Now()
	found, scanned, err := scanRepo(ctx, opts.repo)
	note := fmt.Sprintf("scanned %d files, %d findings", scanned, len(found))
	failed := err != nil
	for _, s := range found {
		failed = failed || severityRank(s.Severity) <= severityRank(SeverityHigh)
	}
	if err != nil {
		note = err.Error()
		found = append(found, commandFailure("hygiene-scan", "hygiene scan", err, ""))
	}
	add("hygiene", begin, failed, note, found)

	return suite, all
}

func commandFailure(rule, name string, err error, output string) Shortcoming {
	msg := name + " failed: " + err.Error()
	if last := tail(strings.TrimSpace(output), 200); last != "" {
		msg += ": " + strings.Join(strings.Fields(last), " ")
	}
	return Shortcoming{Rule: rule, Severity: SeverityHigh, Message: cleanProse(maskSecrets(msg)), Hint: "Run " + name + " by hand and fix the first error"}
}

var diagnosticRE = regexp.MustCompile(`^\s*(?:vet: )?([^\s:][^:]*\.go):(\d+)(?::\d+)?:\s*(.*)$`)

func diagnostic(rule, hint, file string, line int, msg string) Shortcoming {
	return Shortcoming{Rule: rule, Severity: SeverityHigh, File: file, Line: line, Message: cleanProse(maskSecrets(msg)), Hint: hint}
}

func relPath(repo, p string) string {
	if filepath.IsAbs(p) {
		if rel, err := filepath.Rel(repo, p); err == nil {
			p = rel
		}
	}
	return filepath.ToSlash(filepath.Clean(p))
}

// parseVet turns file and line diagnostics of go vet into shortcomings.
func parseVet(repo, output string) []Shortcoming {
	var found []Shortcoming
	seen := map[string]bool{}
	for _, line := range strings.Split(output, "\n") {
		m := diagnosticRE.FindStringSubmatch(line)
		if m == nil || seen[line] {
			continue
		}
		seen[line] = true
		n, _ := strconv.Atoi(m[2])
		found = append(found, diagnostic("go-vet", "Fix the vet diagnostic", relPath(repo, m[1]), n, m[3]))
	}
	return found
}

var (
	failTestRE = regexp.MustCompile(`^\s*--- FAIL: (\S+)`)
	failPkgRE  = regexp.MustCompile(`^FAIL\s+(\S+)`)
)

type testFailure struct {
	name, file, msg string
	line            int
}

// parseTest turns the plain output of go test into one shortcoming per failing
// test, build error or otherwise failing package.
func parseTest(repo, module, output string) []Shortcoming {
	const hint = "Reproduce with go test -run on the failing package"
	var (
		found    []Shortcoming
		tests    []testFailure
		builds   []Shortcoming
		current  = -1
		panicMsg string
	)
	for _, line := range strings.Split(output, "\n") {
		if m := failTestRE.FindStringSubmatch(line); m != nil {
			tests = append(tests, testFailure{name: m[1]})
			current = len(tests) - 1
			continue
		}
		if m := diagnosticRE.FindStringSubmatch(line); m != nil {
			n, _ := strconv.Atoi(m[2])
			indented := strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t")
			switch {
			case indented && current >= 0:
				if tests[current].file == "" {
					tests[current].file, tests[current].line, tests[current].msg = m[1], n, m[3]
				}
			case !indented:
				builds = append(builds, diagnostic("go-test", "Fix the build error", relPath(repo, m[1]), n, m[3]))
			}
			continue
		}
		if strings.HasPrefix(line, "panic: ") && panicMsg == "" {
			panicMsg = line
			continue
		}
		isOK := strings.HasPrefix(line, "ok ") || strings.HasPrefix(line, "ok\t")
		m := failPkgRE.FindStringSubmatch(line)
		if m == nil && !isOK {
			continue
		}
		if m != nil {
			dir := strings.TrimPrefix(strings.TrimPrefix(m[1], module), "/")
			for i, t := range tests {
				if hasFailingSubtest(tests, i) {
					continue
				}
				msg := "test " + t.name + " failed in " + m[1]
				file := ""
				if t.file != "" {
					file = path.Join(dir, t.file)
					msg += ": " + t.msg
				}
				found = append(found, diagnostic("go-test", hint, file, t.line, msg))
			}
			found = append(found, builds...)
			if len(tests) == 0 && len(builds) == 0 {
				msg := "package " + m[1] + " failed"
				if panicMsg != "" {
					msg += ": " + panicMsg
				}
				found = append(found, diagnostic("go-test", hint, "", 0, msg))
			}
		}
		tests, builds, current, panicMsg = nil, nil, -1, ""
	}
	return append(found, builds...)
}

func hasFailingSubtest(tests []testFailure, i int) bool {
	for _, other := range tests {
		if strings.HasPrefix(other.name, tests[i].name+"/") {
			return true
		}
	}
	return false
}

func modulePath(repo string) string {
	data, err := os.ReadFile(filepath.Join(repo, "go.mod"))
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(data), "\n") {
		if fields := strings.Fields(line); len(fields) == 2 && fields[0] == "module" {
			return strings.Trim(fields[1], `"`)
		}
	}
	return ""
}

// tail keeps the last n bytes of s on a rune boundary.
func tail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return clipMarker + strings.ToValidUTF8(s[len(s)-n:], "")
}
