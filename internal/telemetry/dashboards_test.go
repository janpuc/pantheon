package telemetry

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
)

func TestDashboardMetricNamesAreExportedAtStartup(t *testing.T) {
	reg := prometheus.NewRegistry()
	m := NewMetrics(reg)
	m.InitModel([]string{"chat", "code"}, "test/model", "api", "agent-sandbox")
	m.InitRuntime("agent-sandbox", []string{"gate", "ready"})
	m.InitHTTPRoute("GET", "/api/v1/status")
	families, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	metrics := map[string]bool{
		"container_memory_working_set_bytes": true,
		"container_cpu_usage_seconds_total":  true,
	}
	for _, family := range families {
		name := family.GetName()
		if family.GetType() == dto.MetricType_HISTOGRAM {
			metrics[name+"_bucket"], metrics[name+"_sum"], metrics[name+"_count"] = true, true, true
		} else {
			metrics[name] = true
		}
		for _, metric := range family.Metric {
			if metric.GetCounter().GetValue() != 0 || metric.GetHistogram().GetSampleCount() != 0 {
				t.Errorf("%s is not zero at startup", name)
			}
		}
	}
	files, err := filepath.Glob("../../charts/pantheon/dashboards/*.json")
	if err != nil || len(files) == 0 {
		t.Fatalf("no dashboard JSON: %v", err)
	}
	for _, file := range files {
		t.Run(filepath.Base(file), func(t *testing.T) {
			raw, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			var doc any
			if err := json.Unmarshal(raw, &doc); err != nil {
				t.Fatal(err)
			}
			visited := 0
			walkDashboardExprs(doc, func(expr string) {
				visited++
				for _, name := range dashboardMetricNames(expr) {
					if !metrics[name] && !deferredQuotaMetrics[name] {
						t.Errorf("%s is not exported at startup in %q", name, expr)
					}
				}
			})
			if visited == 0 {
				t.Fatal("no expressions found")
			}
		})
	}
}

// deferredQuotaMetrics are only exported after the first successful quota reading.
// A dashboard must not plot a quota value before it is known.
var deferredQuotaMetrics = map[string]bool{
	"pantheon_quota_pool_remaining_pct":     true,
	"pantheon_quota_probe_ok":               true,
	"pantheon_tank_reset_timestamp_seconds": true,
}

func TestQuotaPoolGaugesStayAbsentUntilFirstReading(t *testing.T) {
	reg := prometheus.NewRegistry()
	m := NewMetrics(reg)
	m.InitRuntime("agent-sandbox", []string{"gate"})
	families, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, family := range families {
		if strings.HasPrefix(family.GetName(), "pantheon_quota_pool_") || family.GetName() == "pantheon_quota_probe_ok" {
			t.Errorf("%s is exported before the first reading", family.GetName())
		}
	}
	m.QuotaPoolRemaining.WithLabelValues("test-pool").Set(42)
	m.QuotaProbeOK.WithLabelValues("test-pool").Set(1)
	families, err = reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, family := range families {
		if family.GetName() != "pantheon_quota_pool_remaining_pct" {
			continue
		}
		for _, metric := range family.Metric {
			if metric.GetGauge().GetValue() == 42 && len(metric.GetLabel()) == 1 {
				found = true
			}
		}
	}
	if !found {
		t.Fatal("quota pool gauge missing after the first reading")
	}
}

func walkDashboardExprs(doc any, visit func(string)) {
	switch obj := doc.(type) {
	case map[string]any:
		for key, value := range obj {
			if expr, ok := value.(string); key == "expr" && ok && expr != "" {
				visit(expr)
			} else {
				walkDashboardExprs(value, visit)
			}
		}
	case []any:
		for _, item := range obj {
			walkDashboardExprs(item, visit)
		}
	}
}

var (
	promQLNonMetric  = regexp.MustCompile(`"(?:\\.|[^"\\])*"|\{[^}]*\}|\[[^\]]*\]|\b(?:by|without|on|ignoring|group_left|group_right)\s*\([^)]*\)|\b[0-9]+(?:\.[0-9]+)?(?:e[+-]?[0-9]+)?\b`)
	promQLIdentifier = regexp.MustCompile(`[A-Za-z_:][A-Za-z0-9_:]*`)
)

func dashboardMetricNames(expr string) []string {
	expr = promQLNonMetric.ReplaceAllString(expr, " ")
	var names []string
	for _, loc := range promQLIdentifier.FindAllStringIndex(expr, -1) {
		name := expr[loc[0]:loc[1]]
		if strings.HasPrefix(strings.TrimSpace(expr[loc[1]:]), "(") {
			continue
		}
		switch name {
		case "or", "and", "unless", "bool":
		default:
			names = append(names, name)
		}
	}
	return names
}

func TestSubRunnerTurnMetricsDoNotOverlapServerMetrics(t *testing.T) {
	reg := prometheus.NewRegistry()
	m := NewSubRunnerMetrics(reg)
	m.ObserveTurn("chat", "test/model", "test-adapter", "ok", time.Second, 100, 25, 30)
	families, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	if len(families) != 4 {
		t.Fatalf("got %d families, want 4", len(families))
	}
	for _, mf := range families {
		if !strings.HasPrefix(mf.GetName(), "pantheon_sub_runner_") {
			t.Errorf("sub runner exports server metric %s", mf.GetName())
		}
	}
}

func TestSandboxClaimAndReadyAreSeparateObservations(t *testing.T) {
	reg := prometheus.NewRegistry()
	m := NewMetrics(reg)
	m.ObserveSandboxClaim("agent-sandbox", 300*time.Millisecond)
	m.ObserveSandboxReady("agent-sandbox", 900*time.Millisecond)
	families, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]float64{"pantheon_sandbox_claim_duration_seconds": 0.3, "pantheon_sandbox_ready_duration_seconds": 0.9}
	for _, f := range families {
		if seconds, ok := want[f.GetName()]; ok {
			if got := f.Metric[0].GetHistogram().GetSampleSum(); got != seconds {
				t.Errorf("%s sample sum %v, want %v", f.GetName(), got, seconds)
			}
			delete(want, f.GetName())
		}
	}
	if len(want) > 0 {
		t.Fatalf("missing histograms: %v", want)
	}
}

func TestForgeChangeGaugeAggregatesReplicasByStatus(t *testing.T) {
	files, err := filepath.Glob("../../charts/pantheon/dashboards/*.json")
	if err != nil || len(files) == 0 {
		t.Fatalf("no dashboard JSON: %v", err)
	}
	found := false
	for _, file := range files {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		var doc any
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatal(err)
		}
		walkDashboardExprs(doc, func(expr string) {
			if !strings.Contains(expr, "pantheon_forge_changes_total") {
				return
			}
			found = true
			if !strings.Contains(expr, "max by (status)") {
				t.Errorf("%s sums the shared Forge counts across replicas: %q", file, expr)
			}
		})
	}
	if !found {
		t.Fatal("no dashboard expression reads the Forge change gauge")
	}
}
