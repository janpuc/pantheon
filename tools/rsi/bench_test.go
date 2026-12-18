package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBenchBuiltinFixtureRunsOffline(t *testing.T) {
	out := t.TempDir()
	suite, found := runBench(context.Background(), options{repo: t.TempDir(), out: out})
	if suite.Name != "bench" || suite.Status != StatusPass || len(found) != 0 {
		t.Fatalf("bench suite = %+v findings = %+v", suite, found)
	}
	data, err := os.ReadFile(filepath.Join(out, "bench.json"))
	if err != nil {
		t.Fatalf("read bench.json: %v", err)
	}
	var report BenchComparison
	if err := json.Unmarshal(data, &report); err != nil {
		t.Fatal(err)
	}
	if report.Candidate.Metrics.Tasks != 3 || report.Candidate.Metrics.Solved != 3 || report.Candidate.Metrics.SolvedRate != 1 {
		t.Fatalf("candidate metrics = %+v", report.Candidate.Metrics)
	}
	if !report.Accepted || len(report.DevIDs) != 3 || report.Baseline != nil {
		t.Fatalf("unexpected bench report: %+v", report)
	}
}

func TestBenchDirInsideRepositoryIsRefused(t *testing.T) {
	repo := fakeRepo(t)
	benchDir := filepath.Join(repo, "sealed-bench")
	if err := os.MkdirAll(benchDir, 0o755); err != nil {
		t.Fatal(err)
	}
	_, err := parseOptions([]string{"--suite=bench", "--repo=" + repo, "--out=" + t.TempDir(), "--bench-dir=" + benchDir}, &strings.Builder{})
	if err == nil || !strings.Contains(err.Error(), "inside the repository") {
		t.Fatalf("parseOptions inside repo err = %v", err)
	}
	if _, err := loadBenchTasks(benchDir, repo); err == nil || !strings.Contains(err.Error(), "inside the repository") {
		t.Fatalf("loadBenchTasks inside repo err = %v", err)
	}
}

func TestBenchStagedDevPreScreenStopsBeforeFullSet(t *testing.T) {
	repo := fakeRepo(t)
	benchDir := t.TempDir()
	tasks := []BenchTask{
		{ID: "dev-1", Dev: true, Prompt: "Dev task one", Check: "test -f pass.txt"},
		{ID: "dev-2", Dev: true, Prompt: "Dev task two", Check: "test -f pass.txt"},
		{ID: "dev-3", Dev: true, Prompt: "Dev task three", Check: "test -f pass.txt"},
		{ID: "full-1", Prompt: "Full task one", Check: "test -f pass.txt"},
	}
	raw, err := json.Marshal(tasks)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(benchDir, "tasks.json"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(t.TempDir(), "runs.log")
	candidateCmd := "printf '%s\\n' \"$BENCH_TASK_ID\" >> '" + logPath + "'"
	baselineCmd := "touch pass.txt"
	out := t.TempDir()
	suite, found := runBench(context.Background(), options{
		repo: repo, out: out, benchDir: benchDir, candidateCmd: candidateCmd, piCmd: baselineCmd,
	})
	if suite.Status != StatusFail || len(found) != 1 || found[0].Rule != "bench-dev-regression" {
		t.Fatalf("staged regression suite=%+v findings=%+v", suite, found)
	}
	logged, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(logged), "full-1") {
		t.Fatalf("full task ran after dev pre-screen regression: %s", logged)
	}
	var report BenchComparison
	data, err := os.ReadFile(filepath.Join(out, "bench.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &report); err != nil {
		t.Fatal(err)
	}
	if !report.EarlyStop || report.Stage != "dev" || report.Accepted {
		t.Fatalf("early stop report = %+v", report)
	}
}

func TestBenchExternalDirAcceptsParetoCandidate(t *testing.T) {
	repo := fakeRepo(t)
	benchDir := t.TempDir()
	tasks := []BenchTask{
		{ID: "task-a", Dev: true, Prompt: "Task A", ExpectedFile: "out.txt", ExpectedContent: "done"},
		{ID: "task-b", Dev: true, Prompt: "Task B", ExpectedFile: "out.txt", ExpectedContent: "done"},
		{ID: "task-c", Dev: true, Prompt: "Task C", ExpectedFile: "out.txt", ExpectedContent: "done"},
		{ID: "task-d", Prompt: "Task D", ExpectedFile: "out.txt", ExpectedContent: "done"},
	}
	raw, err := json.Marshal(map[string]any{"tasks": tasks})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(benchDir, "tasks.json"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	good := "printf 'done\\n' > out.txt; printf 'cost_usd=0.01 wall_ms=5\\n'"
	slow := "printf 'done\\n' > out.txt; printf 'cost_usd=0.08 wall_ms=40\\n'"
	out := t.TempDir()
	suite, found := runBench(context.Background(), options{
		repo: repo, out: out, benchDir: benchDir, candidateCmd: good, piCmd: slow,
	})
	if suite.Status != StatusPass || len(found) != 0 {
		t.Fatalf("pareto bench suite=%+v findings=%+v", suite, found)
	}
	var report BenchComparison
	data, err := os.ReadFile(filepath.Join(out, "bench.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &report); err != nil {
		t.Fatal(err)
	}
	if !report.Accepted || report.Candidate.Metrics.Solved != 4 || report.Baseline == nil || report.Baseline.Metrics.Solved != 4 {
		t.Fatalf("report = %+v", report)
	}
	if report.Candidate.Metrics.CostUSD >= report.Baseline.Metrics.CostUSD {
		t.Fatalf("candidate cost %.4f was not below baseline %.4f", report.Candidate.Metrics.CostUSD, report.Baseline.Metrics.CostUSD)
	}
}

func TestAcceptBenchCandidateNoiseBand(t *testing.T) {
	baseline := BenchMetrics{Tasks: 10, Solved: 8, SolvedRate: 0.8, CostUSD: 1.0, WallMS: 100, SigmaCostUSD: 0.1, SigmaWallMS: 10}
	for _, tc := range []struct {
		name      string
		candidate BenchMetrics
		accept    bool
		contains  string
	}{
		{"solved drop always rejected", BenchMetrics{SolvedRate: 0.79, CostUSD: 0.01, WallMS: 1}, false, "solved_rate dropped"},
		{"lower cost and wall accepted", BenchMetrics{SolvedRate: 0.8, CostUSD: 0.7, WallMS: 70}, true, ""},
		{"cost regression beyond two sigma rejected", BenchMetrics{SolvedRate: 0.8, CostUSD: 1.5, WallMS: 100}, false, "cost_usd regressed"},
		{"wall regression beyond two sigma rejected", BenchMetrics{SolvedRate: 0.8, CostUSD: 1.0, WallMS: 160}, false, "wall_ms regressed"},
		{"regression inside two sigma accepted", BenchMetrics{SolvedRate: 0.8, CostUSD: 1.15, WallMS: 110}, true, ""},
		{"higher solved rate accepted", BenchMetrics{SolvedRate: 0.9, CostUSD: 2.0, WallMS: 300}, true, "solved_rate improved"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, reason := AcceptBenchCandidate(tc.candidate, baseline)
			if got != tc.accept || (tc.contains != "" && !strings.Contains(reason, tc.contains)) {
				t.Fatalf("AcceptBenchCandidate = %v, %q, want %v containing %q", got, reason, tc.accept, tc.contains)
			}
		})
	}
}
