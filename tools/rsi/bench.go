package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	benchDevTasks     = 3
	benchTaskTimeout  = 60 * time.Second
	benchOutputDetail = 400
)

// BenchTask is one sealed benchmark task loaded outside the public repository.
type BenchTask struct {
	ID              string            `json:"id"`
	Prompt          string            `json:"prompt"`
	Brief           string            `json:"brief,omitempty"`
	Dev             bool              `json:"dev,omitempty"`
	SetupFiles      map[string]string `json:"setup_files,omitempty"`
	Files           map[string]string `json:"files,omitempty"`
	SolutionFiles   map[string]string `json:"solution_files,omitempty"`
	Check           string            `json:"check,omitempty"`
	CheckCommand    []string          `json:"check_command,omitempty"`
	ExpectedFile    string            `json:"expected_file,omitempty"`
	ExpectedContent string            `json:"expected_content,omitempty"`
	CostUSD         float64           `json:"cost_usd,omitempty"`
	TimeoutSec      int               `json:"timeout_sec,omitempty"`
}

// BenchMetrics are the Pareto metrics for one benchmark run.
type BenchMetrics struct {
	Tasks           int     `json:"tasks"`
	Solved          int     `json:"solved"`
	SolvedRate      float64 `json:"solved_rate"`
	CostUSD         float64 `json:"cost_usd"`
	WallMS          int64   `json:"wall_ms"`
	SigmaSolvedRate float64 `json:"sigma_solved_rate,omitempty"`
	SigmaCostUSD    float64 `json:"sigma_cost_usd,omitempty"`
	SigmaWallMS     float64 `json:"sigma_wall_ms,omitempty"`
}

// BenchTaskOutcome is one graded task result.
type BenchTaskOutcome struct {
	TaskID string  `json:"task_id"`
	Dev    bool    `json:"dev"`
	Solved bool    `json:"solved"`
	Cost   float64 `json:"cost_usd"`
	WallMS int64   `json:"wall_ms"`
	Detail string  `json:"detail,omitempty"`
}

// BenchRun summarizes one runner across a task set.
type BenchRun struct {
	Runner    string             `json:"runner"`
	Metrics   BenchMetrics       `json:"metrics"`
	Dev       BenchMetrics       `json:"dev_metrics"`
	Outcomes  []BenchTaskOutcome `json:"outcomes"`
	EarlyStop bool               `json:"early_stop,omitempty"`
}

// BenchComparison is the sealed candidate versus baseline yardstick report.
type BenchComparison struct {
	Candidate BenchRun       `json:"candidate"`
	Baseline  *BenchRun      `json:"baseline,omitempty"`
	Accepted  bool           `json:"accepted"`
	Reason    string         `json:"reason"`
	Stage     string         `json:"stage"`
	EarlyStop bool           `json:"early_stop,omitempty"`
	Pareto    map[string]any `json:"pareto,omitempty"`
	Tasks     []string       `json:"task_ids"`
	DevIDs    []string       `json:"dev_task_ids"`
}

type benchConfig struct {
	BenchDir     string
	PiCmd        string
	CandidateCmd string
	Repo         string
}

type benchFile struct {
	Tasks []BenchTask `json:"tasks"`
}

var (
	benchCostRE = regexp.MustCompile(`(?i)cost_usd\s*[=:]\s*([0-9]+(?:\.[0-9]+)?)`)
	benchWallRE = regexp.MustCompile(`(?i)wall_ms\s*[=:]\s*([0-9]+)`)
)

func benchFixture() []BenchTask {
	return []BenchTask{
		{
			ID: "smoke-greeting", Dev: true, Prompt: "Write greeting.txt with the word ready",
			SolutionFiles: map[string]string{"greeting.txt": "ready\n"},
			Check:         `test "$(cat greeting.txt)" = ready`,
		},
		{
			ID: "smoke-json", Dev: true, Prompt: "Write config.json containing ok true",
			SolutionFiles: map[string]string{"config.json": "{\"ok\": true}\n"},
			Check:         `grep -q '"ok": true' config.json`,
		},
		{
			ID: "smoke-script", Dev: true, Prompt: "Write run.sh that prints done",
			SolutionFiles: map[string]string{"run.sh": "#!/bin/sh\necho done\n"},
			Check:         `sh run.sh | grep -qx done`,
		},
	}
}

func loadBenchTasks(benchDir, repo string) ([]BenchTask, error) {
	if strings.TrimSpace(benchDir) == "" {
		return benchFixture(), nil
	}
	resolved, err := resolvePath(benchDir)
	if err != nil {
		return nil, fmt.Errorf("resolve bench dir: %w", err)
	}
	if isInside(repo, resolved) {
		return nil, fmt.Errorf("bench dir %s is inside the repository %s, choose a directory outside of it", resolved, repo)
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("bench dir %s is not a directory", resolved)
	}
	var tasks []BenchTask
	index := filepath.Join(resolved, "tasks.json")
	if _, statErr := os.Stat(index); statErr == nil {
		loaded, err := readBenchTaskFile(index)
		if err != nil {
			return nil, err
		}
		tasks = append(tasks, loaded...)
	} else {
		entries, err := filepath.Glob(filepath.Join(resolved, "*.json"))
		if err != nil {
			return nil, err
		}
		sort.Strings(entries)
		for _, entry := range entries {
			base := strings.ToLower(filepath.Base(entry))
			if base == "baseline.json" || base == "bench.json" || base == "report.json" {
				continue
			}
			loaded, err := readBenchTaskFile(entry)
			if err != nil {
				return nil, err
			}
			tasks = append(tasks, loaded...)
		}
	}
	if len(tasks) == 0 {
		return nil, fmt.Errorf("bench dir %s has no task json files", resolved)
	}
	seen := map[string]bool{}
	for i := range tasks {
		task := &tasks[i]
		task.ID = strings.TrimSpace(task.ID)
		task.Prompt = strings.TrimSpace(task.Prompt)
		task.Brief = strings.TrimSpace(task.Brief)
		if task.ID == "" {
			return nil, fmt.Errorf("bench task %d is missing id", i+1)
		}
		if seen[task.ID] {
			return nil, fmt.Errorf("duplicate bench task id %q", task.ID)
		}
		seen[task.ID] = true
		if task.Check == "" && len(task.CheckCommand) == 0 && (task.ExpectedFile == "" || task.ExpectedContent == "") {
			return nil, fmt.Errorf("bench task %s has no grader", task.ID)
		}
		for _, files := range []map[string]string{task.SetupFiles, task.Files, task.SolutionFiles} {
			for name := range files {
				if _, ok := safeBenchPath(name); !ok {
					return nil, fmt.Errorf("bench task %s has unsafe file path %q", task.ID, name)
				}
			}
		}
		if task.ExpectedFile != "" {
			if _, ok := safeBenchPath(task.ExpectedFile); !ok {
				return nil, fmt.Errorf("bench task %s has unsafe expected_file %q", task.ID, task.ExpectedFile)
			}
		}
	}
	return tasks, nil
}

func readBenchTaskFile(path string) ([]BenchTask, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var arr []BenchTask
	if err := json.Unmarshal(data, &arr); err == nil {
		return arr, nil
	}
	var wrapper benchFile
	if err := json.Unmarshal(data, &wrapper); err == nil && len(wrapper.Tasks) > 0 {
		return wrapper.Tasks, nil
	}
	var single BenchTask
	if err := json.Unmarshal(data, &single); err == nil && strings.TrimSpace(single.ID) != "" {
		return []BenchTask{single}, nil
	}
	return nil, fmt.Errorf("decode bench task file %s", path)
}

func safeBenchPath(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || filepath.IsAbs(trimmed) || strings.ContainsAny(trimmed, "\\\x00") {
		return "", false
	}
	clean := filepath.Clean(trimmed)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", false
	}
	return clean, true
}

func selectBenchDevTasks(tasks []BenchTask, max int) []BenchTask {
	var dev []BenchTask
	for _, task := range tasks {
		if task.Dev {
			dev = append(dev, task)
			if len(dev) == max {
				return dev
			}
		}
	}
	if len(dev) > 0 {
		return dev
	}
	if len(tasks) < max {
		return append([]BenchTask(nil), tasks...)
	}
	return append([]BenchTask(nil), tasks[:max]...)
}

func benchMetricsFromOutcomes(outcomes []BenchTaskOutcome) BenchMetrics {
	metrics := BenchMetrics{Tasks: len(outcomes)}
	if len(outcomes) == 0 {
		return metrics
	}
	var costs, walls []float64
	for _, outcome := range outcomes {
		if outcome.Solved {
			metrics.Solved++
		}
		metrics.CostUSD += outcome.Cost
		metrics.WallMS += outcome.WallMS
		costs = append(costs, outcome.Cost)
		walls = append(walls, float64(outcome.WallMS))
	}
	metrics.SolvedRate = float64(metrics.Solved) / float64(metrics.Tasks)
	if n := float64(metrics.Tasks); n > 0 {
		p := metrics.SolvedRate
		metrics.SigmaSolvedRate = math.Sqrt(p * (1 - p) / n)
		metrics.SigmaCostUSD = benchStandardError(costs)
		metrics.SigmaWallMS = benchStandardError(walls)
	}
	return metrics
}

func benchStandardError(values []float64) float64 {
	n := len(values)
	if n < 2 {
		return 0
	}
	var sum float64
	for _, value := range values {
		sum += value
	}
	mean := sum / float64(n)
	var variance float64
	for _, value := range values {
		delta := value - mean
		variance += delta * delta
	}
	if n > 1 {
		variance /= float64(n - 1)
	}
	return math.Sqrt(variance / float64(n))
}

// AcceptBenchCandidate applies Pareto scoring with a two-sigma noise band.
// Solved rate may never drop below the baseline. Cost or wall regressions are
// accepted only inside noise or when the candidate improves the other metric.
func AcceptBenchCandidate(candidate, baseline BenchMetrics) (bool, string) {
	if candidate.SolvedRate+1e-9 < baseline.SolvedRate {
		return false, fmt.Sprintf("solved_rate dropped from %.4f to %.4f", baseline.SolvedRate, candidate.SolvedRate)
	}
	sigmaCost := math.Max(candidate.SigmaCostUSD, baseline.SigmaCostUSD)
	sigmaWall := math.Max(float64(candidate.SigmaWallMS), float64(baseline.SigmaWallMS))
	costRegress := candidate.CostUSD > baseline.CostUSD+2*sigmaCost
	wallRegress := float64(candidate.WallMS) > float64(baseline.WallMS)+2*sigmaWall
	costImprove := candidate.CostUSD < baseline.CostUSD-2*sigmaCost
	wallImprove := float64(candidate.WallMS) < float64(baseline.WallMS)-2*sigmaWall
	if candidate.SolvedRate > baseline.SolvedRate+1e-9 {
		return true, fmt.Sprintf("solved_rate improved from %.4f to %.4f", baseline.SolvedRate, candidate.SolvedRate)
	}
	if costRegress && !wallImprove {
		return false, fmt.Sprintf("cost_usd regressed beyond two sigma from %.4f to %.4f", baseline.CostUSD, candidate.CostUSD)
	}
	if wallRegress && !costImprove {
		return false, fmt.Sprintf("wall_ms regressed beyond two sigma from %d to %d", baseline.WallMS, candidate.WallMS)
	}
	if costImprove || wallImprove {
		return true, "candidate Pareto improves the baseline inside the noise band"
	}
	return true, "candidate is within the two-sigma noise band with no solved_rate drop"
}

func benchRunTasks(ctx context.Context, tasks []BenchTask, runner, command string) (BenchRun, error) {
	run := BenchRun{Runner: runner, Outcomes: make([]BenchTaskOutcome, 0, len(tasks))}
	for _, task := range tasks {
		outcome, err := runBenchTask(ctx, task, runner, command)
		if err != nil {
			return run, err
		}
		run.Outcomes = append(run.Outcomes, outcome)
	}
	run.Metrics = benchMetricsFromOutcomes(run.Outcomes)
	var devOutcomes []BenchTaskOutcome
	for _, outcome := range run.Outcomes {
		if outcome.Dev {
			devOutcomes = append(devOutcomes, outcome)
		}
	}
	run.Dev = benchMetricsFromOutcomes(devOutcomes)
	return run, nil
}

func runBenchTask(ctx context.Context, task BenchTask, runner, command string) (BenchTaskOutcome, error) {
	dir, err := os.MkdirTemp("", "pantheon-bench-")
	if err != nil {
		return BenchTaskOutcome{}, err
	}
	defer os.RemoveAll(dir)
	files := map[string]string{}
	for name, content := range task.Files {
		files[name] = content
	}
	for name, content := range task.SetupFiles {
		files[name] = content
	}
	if err := writeBenchFiles(dir, files); err != nil {
		return BenchTaskOutcome{}, err
	}
	start := time.Now()
	var runnerOutput string
	cost := task.CostUSD
	if strings.TrimSpace(command) == "" {
		if err := writeBenchFiles(dir, task.SolutionFiles); err != nil {
			return BenchTaskOutcome{}, err
		}
	} else {
		timeout := time.Duration(task.TimeoutSec) * time.Second
		if timeout <= 0 {
			timeout = benchTaskTimeout
		}
		runCtx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		cmd := exec.CommandContext(runCtx, "sh", "-c", command)
		cmd.Dir = dir
		cmd.Env = benchTaskEnv(task, dir, runner)
		var out bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &out
		runErr := cmd.Run()
		runnerOutput = out.String()
		if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
			runnerOutput += "\nrunner timed out"
		} else if runErr != nil {
			var exitErr *exec.ExitError
			if !errors.As(runErr, &exitErr) {
				runnerOutput += "\nrunner error: " + runErr.Error()
			}
		}
		if parsed := benchCostRE.FindStringSubmatch(runnerOutput); len(parsed) == 2 {
			if value, perr := strconv.ParseFloat(parsed[1], 64); perr == nil {
				cost = value
			}
		}
	}
	wall := time.Since(start).Milliseconds()
	if wall < 1 {
		wall = 1
	}
	if parsed := benchWallRE.FindStringSubmatch(runnerOutput); len(parsed) == 2 {
		if value, perr := strconv.ParseInt(parsed[1], 10, 64); perr == nil && value > 0 {
			wall = value
		}
	}
	solved, detail, err := gradeBenchTask(ctx, dir, task)
	if err != nil {
		return BenchTaskOutcome{}, err
	}
	detail = strings.TrimSpace(detail)
	if runnerOutput != "" {
		detail = strings.TrimSpace(detail + " " + runnerOutput)
	}
	detail = clipBenchDetail(detail, benchOutputDetail)
	return BenchTaskOutcome{TaskID: task.ID, Dev: task.Dev, Solved: solved, Cost: cost, WallMS: wall, Detail: detail}, nil
}

func benchTaskEnv(task BenchTask, dir, runner string) []string {
	prompt := strings.TrimSpace(task.Prompt)
	if prompt == "" {
		prompt = strings.TrimSpace(task.Brief)
	}
	return []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + dir,
		"TMPDIR=" + dir,
		"LANG=C.UTF-8",
		"BENCH_TASK_ID=" + task.ID,
		"BENCH_TASK_DIR=" + dir,
		"BENCH_PROMPT=" + prompt,
		"BENCH_RUNNER=" + runner,
		"PANTHEON_BENCH_TASK_ID=" + task.ID,
		"PANTHEON_BENCH_TASK_DIR=" + dir,
	}
}

func writeBenchFiles(dir string, files map[string]string) error {
	for name, content := range files {
		clean, ok := safeBenchPath(name)
		if !ok {
			return fmt.Errorf("unsafe bench file path %q", name)
		}
		full := filepath.Join(dir, clean)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			return err
		}
		mode := os.FileMode(0o644)
		if strings.HasSuffix(clean, ".sh") {
			mode = 0o755
		}
		if err := os.WriteFile(full, []byte(content), mode); err != nil {
			return err
		}
	}
	return nil
}

func gradeBenchTask(ctx context.Context, dir string, task BenchTask) (bool, string, error) {
	if strings.TrimSpace(task.Check) != "" {
		checkCtx, cancel := context.WithTimeout(ctx, benchTaskTimeout)
		defer cancel()
		cmd := exec.CommandContext(checkCtx, "sh", "-c", task.Check)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			return false, string(out), nil
		}
		return true, string(out), nil
	}
	if len(task.CheckCommand) > 0 {
		checkCtx, cancel := context.WithTimeout(ctx, benchTaskTimeout)
		defer cancel()
		cmd := exec.CommandContext(checkCtx, task.CheckCommand[0], task.CheckCommand[1:]...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			return false, string(out), nil
		}
		return true, string(out), nil
	}
	if task.ExpectedFile != "" {
		data, err := os.ReadFile(filepath.Join(dir, task.ExpectedFile))
		if err != nil {
			return false, err.Error(), nil
		}
		return strings.TrimSpace(string(data)) == strings.TrimSpace(task.ExpectedContent), string(data), nil
	}
	return false, "task has no grader", nil
}

func clipBenchDetail(text string, limit int) string {
	trimmed := strings.Join(strings.Fields(text), " ")
	if limit > 0 && len(trimmed) > limit {
		return trimmed[:limit] + " [truncated]"
	}
	return trimmed
}

func benchOutcomeSummary(outcomes []BenchTaskOutcome) string {
	var parts []string
	for _, outcome := range outcomes {
		status := "fail"
		if outcome.Solved {
			status = "pass"
		}
		parts = append(parts, outcome.TaskID+"="+status)
	}
	return strings.Join(parts, ", ")
}

func writeBenchReport(outDir string, comparison BenchComparison) error {
	if strings.TrimSpace(outDir) == "" {
		return nil
	}
	data, err := json.MarshalIndent(comparison, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(filepath.Join(outDir, "bench.json"), append(data, '\n'))
}

func runBench(ctx context.Context, opts options) (Suite, []Shortcoming) {
	suite := Suite{Name: "bench", Status: StatusPass}
	var all []Shortcoming
	addCheck := func(name string, begin time.Time, err error, detail string, found []Shortcoming) {
		check := Check{Name: name, Status: StatusPass, DurationMS: time.Since(begin).Milliseconds(), OutputTail: tail(maskSecrets(detail), tailBytes)}
		if err != nil {
			check.Status, suite.Status = StatusFail, StatusFail
		}
		suite.Checks = append(suite.Checks, check)
		all = append(all, found...)
	}
	begin := time.Now()
	tasks, err := loadBenchTasks(opts.benchDir, opts.repo)
	if err != nil {
		found := []Shortcoming{{Rule: "bench-load", Severity: SeverityHigh, Message: cleanProse(maskSecrets(err.Error())), Hint: "Check the external bench directory task json files"}}
		addCheck("load", begin, err, err.Error(), found)
		return suite, all
	}
	devTasks := selectBenchDevTasks(tasks, benchDevTasks)
	devIDs := map[string]bool{}
	var devIDList []string
	for _, task := range devTasks {
		devIDs[task.ID] = true
		devIDList = append(devIDList, task.ID)
	}
	var taskIDs []string
	for _, task := range tasks {
		taskIDs = append(taskIDs, task.ID)
	}
	addCheck("load", begin, nil, fmt.Sprintf("loaded %d tasks with %d dev tasks", len(tasks), len(devTasks)), nil)

	runnerName := "pantheon"
	candidateCmd := strings.TrimSpace(opts.candidateCmd)
	if candidateCmd != "" {
		runnerName = "pantheon-command"
	}
	piCmd := strings.TrimSpace(opts.piCmd)
	comparison := BenchComparison{Stage: "dev", Tasks: taskIDs, DevIDs: devIDList}

	begin = time.Now()
	candidateDev, err := benchRunTasks(ctx, devTasks, runnerName, candidateCmd)
	if err != nil {
		found := []Shortcoming{{Rule: "bench-run", Severity: SeverityHigh, Message: cleanProse(maskSecrets(err.Error())), Hint: "Fix the candidate bench runner"}}
		addCheck("dev pre-screen", begin, err, err.Error(), found)
		return suite, all
	}
	comparison.Candidate = candidateDev
	comparison.Candidate.Dev = candidateDev.Metrics
	var baselineDev *BenchRun
	if piCmd != "" {
		run, berr := benchRunTasks(ctx, devTasks, "pi", piCmd)
		if berr != nil {
			found := []Shortcoming{{Rule: "bench-baseline", Severity: SeverityHigh, Message: cleanProse(maskSecrets(berr.Error())), Hint: "Fix the optional Pi yardstick command"}}
			addCheck("dev pre-screen", begin, berr, berr.Error(), found)
			return suite, all
		}
		baselineDev = &run
		comparison.Baseline = &run
	}
	if baselineDev != nil && candidateDev.Metrics.SolvedRate < baselineDev.Metrics.SolvedRate {
		comparison.EarlyStop = true
		comparison.Stage = "dev"
		comparison.Accepted = false
		comparison.Reason = fmt.Sprintf("dev pre-screen regressed: candidate solved %.4f below baseline %.4f", candidateDev.Metrics.SolvedRate, baselineDev.Metrics.SolvedRate)
		found := []Shortcoming{{Rule: "bench-dev-regression", Severity: SeverityHigh, Message: cleanProse(comparison.Reason), Hint: "Fix the dev pre-screen regression before running the full sealed bench"}}
		addCheck("dev pre-screen", begin, errors.New(comparison.Reason), benchOutcomeSummary(candidateDev.Outcomes), found)
		_ = writeBenchReport(opts.out, comparison)
		return suite, all
	}
	addCheck("dev pre-screen", begin, nil, fmt.Sprintf("dev %d/%d", candidateDev.Metrics.Solved, candidateDev.Metrics.Tasks), nil)

	var remaining []BenchTask
	for _, task := range tasks {
		if !devIDs[task.ID] {
			remaining = append(remaining, task)
		}
	}
	begin = time.Now()
	candidateRest, err := benchRunTasks(ctx, remaining, runnerName, candidateCmd)
	if err != nil {
		found := []Shortcoming{{Rule: "bench-run", Severity: SeverityHigh, Message: cleanProse(maskSecrets(err.Error())), Hint: "Fix the candidate bench runner"}}
		addCheck("full set", begin, err, err.Error(), found)
		return suite, all
	}
	candidateFull := BenchRun{
		Runner: runnerName, Outcomes: append(append([]BenchTaskOutcome(nil), candidateDev.Outcomes...), candidateRest.Outcomes...),
	}
	candidateFull.Metrics = benchMetricsFromOutcomes(candidateFull.Outcomes)
	candidateFull.Dev = candidateDev.Metrics
	comparison.Candidate = candidateFull
	comparison.Stage = "full"
	comparison.Accepted = true
	comparison.Reason = "no baseline Pi yardstick configured"

	if piCmd != "" {
		baselineRest, berr := benchRunTasks(ctx, remaining, "pi", piCmd)
		if berr != nil {
			found := []Shortcoming{{Rule: "bench-baseline", Severity: SeverityHigh, Message: cleanProse(maskSecrets(berr.Error())), Hint: "Fix the optional Pi yardstick command"}}
			addCheck("full set", begin, berr, berr.Error(), found)
			return suite, all
		}
		baselineFull := &BenchRun{
			Runner: "pi", Outcomes: append(append([]BenchTaskOutcome(nil), baselineDev.Outcomes...), baselineRest.Outcomes...),
		}
		baselineFull.Metrics = benchMetricsFromOutcomes(baselineFull.Outcomes)
		baselineFull.Dev = baselineDev.Metrics
		comparison.Baseline = baselineFull
		accepted, reason := AcceptBenchCandidate(candidateFull.Metrics, baselineFull.Metrics)
		comparison.Accepted, comparison.Reason = accepted, reason
		comparison.Pareto = map[string]any{
			"candidate_solved_rate": candidateFull.Metrics.SolvedRate,
			"baseline_solved_rate":  baselineFull.Metrics.SolvedRate,
			"candidate_cost_usd":    candidateFull.Metrics.CostUSD,
			"baseline_cost_usd":     baselineFull.Metrics.CostUSD,
			"candidate_wall_ms":     candidateFull.Metrics.WallMS,
			"baseline_wall_ms":      baselineFull.Metrics.WallMS,
		}
	}
	addCheck("full set", begin, nil, fmt.Sprintf("full %d/%d cost %.4f wall %d ms", candidateFull.Metrics.Solved, candidateFull.Metrics.Tasks, candidateFull.Metrics.CostUSD, candidateFull.Metrics.WallMS), nil)

	begin = time.Now()
	if comparison.Baseline != nil && !comparison.Accepted {
		found := []Shortcoming{{Rule: "bench-gate", Severity: SeverityHigh, Message: cleanProse(comparison.Reason), Hint: "Reject the candidate because the sealed bench did not pass the Pareto noise gate"}}
		addCheck("pareto gate", begin, errors.New(comparison.Reason), comparison.Reason, found)
	} else {
		addCheck("pareto gate", begin, nil, comparison.Reason, nil)
	}
	_ = writeBenchReport(opts.out, comparison)
	return suite, all
}
