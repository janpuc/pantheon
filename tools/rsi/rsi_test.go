package main

import (
	"bytes"
	"context"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Every offending sample is assembled from parts so this file passes the scan.
var (
	emDash   = "\u2014"
	enDash   = "\u2013"
	ellipsis = "\u2026"
	dots     = strings.Repeat(".", 3)

	ghToken    = "gh" + "p_" + "a1B2c3D4e5F6g7H8i9J0k1L2m3N4"
	patToken   = "github" + "_pat_" + "11ABCDEFG0123456789_abcdefghij"
	skToken    = "s" + "k-" + "proj-9fQ2mZ7xLp4Rt8Wc1Vb6Nd3"
	awsKey     = "AK" + "IA" + "Q3EGR7XK2MZP9WTB"
	slackToken = "xo" + "xb-" + "2817364950-aZbYcXdW"
	keyHeader  = "-----" + "BEGIN RSA PRIVATE KEY" + "-----"
	entropic   = "f9K2mQ7x" + "Lp4Rt8Wc1V"

	// Assignment names, split so no line here reads as a credential.
	apiTok  = "API_TOK" + "EN"
	lowTok  = "api_tok" + "en"
	cliSec  = "client_sec" + "ret"
	passKey = "pass" + "word"
	tokSec  = "token_sec" + "ret"

	lanIP     = "192." + "168.4.20"
	tenIP     = "10." + "1.2.3"
	midIP     = "172." + "20.0.9"
	lanHost   = "nas." + "lan"
	arpaHost  = "printer." + "home.arpa"
	svcHost   = "db.corp." + "internal"
	gptSlug   = "gp" + "t-4o-mini"
	claude    = "clau" + "de-sonnet-4-5"
	gemini    = "gemi" + "ni-2.5-pro"
	llama     = "lla" + "ma3.1:8b"
	mistral   = "mist" + "ral-large-latest"
	qwen      = "qw" + "en2.5-coder"
	allowNote = "rsi:" + "allow "
)

func rules(found []Shortcoming) []string {
	var out []string
	for _, s := range found {
		out = append(out, s.Rule+":"+strconv.Itoa(s.Line))
	}
	slices.Sort(out)
	return out
}

func TestScanRules(t *testing.T) {
	q := strconv.Quote
	secret := []string{"secrets:1"}
	private := []string{"private-network:1"}
	prose := []string{"prose:1"}
	tests := []struct {
		name, file, body string
		want             []string
	}{
		{"github token", "a.txt", ghToken, secret},
		{"fine grained token", "a.txt", patToken, secret},
		{"api key", "a.go", "var k = " + q(skToken), secret},
		{"aws key", "a.yaml", "id: " + awsKey, secret},
		{"slack token", "a.env", "X=" + slackToken, secret},
		{"private key", "a.pem", keyHeader, secret},
		{"token assignment", ".env.sample", apiTok + "=" + entropic, secret},
		{"secret assignment", "a.yaml", cliSec + ": " + q(entropic), secret},
		{"password assignment", "a.go", passKey + " := " + q(entropic), secret},
		{"secret allowed", "a.go", "var k = " + q(skToken) + " // " + allowNote + "secrets", nil},
		{"placeholder token", "a.md", "gh" + "p_" + strings.Repeat("x", 30), nil},
		{"kebab words", "a.css", ".s" + "k-loading-skeleton-placeholder-row {}", nil},
		{"expression value", "a.go", passKey + " := r.FormValue(name)", nil},
		{"unquoted code value", "a.ts", "const x = { " + lowTok + ": sessionToken2Value }", nil},
		{"env reference", "a.sh", apiTok + "=${PANTHEON_API_V2_VALUE}", nil},
		{"env var name", "a.go", tokSec + " := " + q("PANTHEON_"+"SIGNING_V2"), nil},

		{"short shell default", "a.yaml", "dsn: x://u:${DB_" + passKey + ":-pantheon}@db:5432/pantheon", nil},
		{"random shell default", "a.sh", "X=${" + apiTok + ":-" + entropic + "}", secret},
		{"toml table header", "a.md", "[profiles." + "home]", nil},

		{"rfc1918 192", "a.md", "open http://" + lanIP + ":8080", private},
		{"rfc1918 10 and 172", "a.yaml", "a: " + tenIP + "\nb: " + midIP, []string{"private-network:1", "private-network:2"}},
		{"lan host", "a.md", "ssh me@" + lanHost, private},
		{"arpa host", "a.yaml", "host: " + arpaHost, private},
		{"internal host in code", "a.go", "u := " + q("https://"+svcHost+"/x"), private},
		{"host allowed", "a.yaml", "host: " + lanHost + " # " + allowNote + "private-network", nil},
		{"public and loopback", "a.md", "8.8.8.8 and 127.0.0.1 and 203.0.113.5 and example.com", nil},
		{"whole ranges", "a.go", `var c = "10.0.0.0/8 172.16.0.0/12 192.168.0.0/16"`, nil},
		{"version string", "a.md", "version " + tenIP + ".4", nil},
		{"field access", "a.ts", "const x = props." + "home + cfg." + "internal", nil},
		{"longer domain", "a.md", "see docs." + "home.example.com", nil},

		{"markdown dashes", "docs/a.md", "one " + emDash + " two\nthree " + enDash + " four", []string{"prose:1", "prose:2"}},
		{"markdown ellipsis", "README.md", "wait" + ellipsis + "\nwait" + dots, []string{"prose:1", "prose:2"}},
		{"mdx", "site/a.mdx", "wait" + dots, prose},
		{"markdown code", "docs/a.md", "run `go vet ./" + dots + "`\n```sh\necho " + dots + " " + emDash + "\n```\n~~~~\n" + emDash + "\n~~~\n" + emDash + "\n~~~~\nrun go test ./" + dots, nil},
		{"after fence", "docs/a.md", "```\n```\n" + emDash, []string{"prose:3"}},
		{"prose allowed", "docs/a.md", emDash + " <!-- " + allowNote + "prose -->", nil},
		{"tui string", "internal/tui/a.go", "var s = " + q("Loading"+dots), prose},
		{"tui raw string", "internal/tui/a.go", "var s = `a\nb " + emDash + "`", []string{"prose:2"}},
		{"tui variadic and comment", "internal/tui/a.go", "// wait" + dots + "\nfunc f(a " + dots + "int) { f(a" + dots + ") }\nvar p = [" + dots + "]int{1}", nil},
		{"non ui go", "internal/brain/a.go", "var s = " + q("Loading"+dots), nil},
		{"tsx string", "web/src/a.tsx", "const s = 'Search" + dots + "'", prose},
		{"tsx template", "web/src/a.tsx", "const s = `${n} more" + ellipsis + "`", prose},
		{"tsx jsx text", "web/src/a.tsx", "<p>Loading" + dots + "</p>\n<p>\n  " + dots + " and more\n</p>\n<p>It's " + emDash + " fine</p>", []string{"prose:1", "prose:3", "prose:5"}},
		{"tsx spread", "web/src/a.tsx", "const a = [" + dots + "b]\nfn(" + dots + "args)\n<A {" + dots + "props} />\nconst c = { " + dots + "(x ? y : z) }\nconst s = `${[" + dots + "a].join()} ok`\nconst r = /`/g\nconst d = [" + dots + "e]", nil},
		{"tsx comments", "web/src/a.tsx", "// wait" + dots + "\n/* a\n " + emDash + " */\n{/* b" + dots + " */}", nil},

		{"model slugs", "internal/a/a.go", "var m = []string{\n" + q(gptSlug) + ",\n" + q(claude) + ",\n" + q(gemini) + ",\n" + q(llama) + ",\n" + q(mistral) + ",\n" + q(qwen) + ",\n}",
			[]string{"model-slug:2", "model-slug:3", "model-slug:4", "model-slug:5", "model-slug:6", "model-slug:7"}},
		{"model slug tsx", "web/src/a.ts", "const m = 'sub/x/" + claude + "'", []string{"model-slug:1"}},
		{"model slug allowed", "internal/a/a.go", "var m = " + q(claude) + " // " + allowNote + "model-slug", nil},
		{"model in go test", "internal/a/a_test.go", "var m = " + q(claude), nil},
		{"model in ts test", "web/src/a.test.tsx", "const m = " + q(claude), nil},
		{"model in testdata", "internal/a/testdata/a.go", "var m = " + q(claude), nil},
		{"model in config", "internal/config/a.go", "var m = " + q(claude), nil},
		{"model in chart", "charts/pantheon/values.yaml", "model: " + claude, nil},
		{"tool names", "internal/a/a.go", `var m = []string{"claude-code", "claude-cli", "qwen-code", "mistral", "gpt-oss"}`, nil},

		{"forge change file", "x/FORGE_CHANGE.md", "hi", []string{"forbidden-file:1"}},
		{"report file", "RSI_REPORT.md", "", []string{"forbidden-file:1"}},
		{"similar name", "docs/rsi_report_format.md", "hi", nil},
		{"binary", "a.png", "\x00" + ghToken, nil},
		{"wrong allow rule", "a.txt", ghToken + " " + allowNote + "prose", secret},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := rules(scanFile(tt.file, []byte(tt.body))); !slices.Equal(got, tt.want) {
				t.Errorf("scanFile(%s) = %v, want %v", tt.file, got, tt.want)
			}
		})
	}
}

func TestSnippetsHideSecretsAndClip(t *testing.T) {
	long := strings.Repeat("word ", 60)
	for _, value := range []string{ghToken, skToken, entropic} {
		found := scanFile("a.env", []byte(long+apiTok+"="+value+" "+long))
		if len(found) != 1 {
			t.Fatalf("findings = %v", found)
		}
		got := found[0].Snippet
		if strings.Contains(got, value[:8]) || !strings.HasPrefix(got, clipMarker) || !strings.HasSuffix(got, clipMarker) {
			t.Errorf("snippet = %q", got)
		}
	}
	if got := maskSecrets("x\n" + keyHeader + "MIIEowIBAAKCAQEA"); strings.Contains(got, "MIIE") {
		t.Errorf("key material leaked: %q", got)
	}
}

func TestSortAndTotals(t *testing.T) {
	r := Report{Shortcomings: []Shortcoming{
		{Severity: SeverityLow, File: "a", Line: 1},
		{Severity: SeverityHigh, File: "b", Line: 9},
		{Severity: SeverityMedium, File: "a", Line: 1},
		{Severity: SeverityHigh, File: "b", Line: 2},
		{Severity: SeverityCritical, File: "z", Line: 1},
		{Severity: SeverityHigh, File: "a", Line: 30},
	}}
	r.finalize()
	var got []string
	for _, s := range r.Shortcomings {
		got = append(got, s.Severity+" "+s.File+" "+strconv.Itoa(s.Line))
	}
	want := []string{"critical z 1", "high a 30", "high b 2", "high b 9", "medium a 1", "low a 1"}
	if !slices.Equal(got, want) {
		t.Errorf("order = %v", got)
	}
	if r.Totals != (Totals{Critical: 1, High: 3, Medium: 1, Low: 1}) || !r.failed() {
		t.Errorf("totals = %+v", r.Totals)
	}
	medium := Report{Shortcomings: []Shortcoming{{Severity: SeverityMedium}}}
	medium.finalize()
	if medium.failed() {
		t.Error("a medium finding alone must not fail the run")
	}
}

func fakeRepo(t *testing.T) string {
	t.Helper()
	repo := t.TempDir()
	if err := os.WriteFile(filepath.Join(repo, "go.mod"), []byte("module example.com/x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return repo
}

func TestOutInsideRepoIsRefused(t *testing.T) {
	repo := fakeRepo(t)
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(repo, link); err != nil {
		t.Fatal(err)
	}
	for _, out := range []string{repo, filepath.Join(repo, "reports"), filepath.Join(link, "new", "dir")} {
		var stdout, stderr bytes.Buffer
		code := run(context.Background(), []string{"--suite=tui", "--repo=" + repo, "--out=" + out}, &stdout, &stderr)
		if code != exitUsage || !strings.Contains(stderr.String(), "inside the repository") {
			t.Errorf("out %s: code %d, stderr %q", out, code, stderr.String())
		}
	}
	entries, err := os.ReadDir(repo)
	if err != nil || len(entries) != 1 {
		t.Errorf("the repository was written to: %v %v", entries, err)
	}
}

func TestStubSuitesAndUsage(t *testing.T) {
	repo := fakeRepo(t)
	for suite, reason := range map[string]string{"tui": "lands in Change 2", "web": "lands in Change 3"} {
		out := filepath.Join(t.TempDir(), "out")
		var stdout, stderr bytes.Buffer
		if code := run(context.Background(), []string{"--suite=" + suite, "--repo=" + repo, "--out=" + out}, &stdout, &stderr); code != exitOK {
			t.Fatalf("code %d: %s", code, stderr.String())
		}
		data, err := os.ReadFile(filepath.Join(out, "report.json"))
		if err != nil {
			t.Fatal(err)
		}
		var r Report
		if err := json.Unmarshal(data, &r); err != nil {
			t.Fatal(err)
		}
		if len(r.Suites) != 1 || r.Suites[0].Status != StatusSkipped || r.Suites[0].Reason != reason {
			t.Errorf("suites = %+v", r.Suites)
		}
	}
	for _, args := range [][]string{{"--suite=nope"}, {"--bogus"}, {"extra"}, {"--pkgs=-exec=x"}, {"--pkgs=,"}, {"--repo=" + t.TempDir()}} {
		var stdout, stderr bytes.Buffer
		if code := run(context.Background(), args, &stdout, &stderr); code != exitUsage {
			t.Errorf("%v: code %d", args, code)
		}
	}
}

func TestScanRepoWithoutGit(t *testing.T) {
	repo := fakeRepo(t)
	t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(repo))
	for name, body := range map[string]string{
		"docs/a.md":           "a " + emDash + " b",
		"node_modules/x/a.md": emDash,
		"testdata/a.env":      ghToken,
	} {
		full := filepath.Join(repo, name)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	found, scanned, err := scanRepo(context.Background(), repo)
	if err != nil {
		t.Fatal(err)
	}
	if scanned != 2 || len(found) != 1 || found[0].File != "docs/a.md" {
		t.Errorf("scanned %d, found %+v", scanned, found)
	}
}

func sampleReport() Report {
	r := Report{
		SchemaVersion: schemaVersion,
		StartedAt:     time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
		DurationMS:    12,
		RepoHead:      "abc123",
		Suites: []Suite{
			{Name: "core", Status: StatusFail, DurationMS: 10, Checks: []Check{{Name: "go vet", Status: StatusFail, DurationMS: 3, OutputTail: "x"}}},
			{Name: "tui", Status: StatusSkipped, Reason: "lands in Change 2", Checks: []Check{}},
		},
	}
	for i := 1; i <= 100; i++ {
		r.Shortcomings = append(r.Shortcomings, Shortcoming{Rule: ruleProse, Severity: SeverityMedium, File: "a|b" + dots + ".md", Line: i,
			Message: "bad " + emDash + enDash + ellipsis + dots, Snippet: "s " + emDash, Hint: "h"})
	}
	r.finalize()
	return r
}

func TestReportRoundTripAndSummary(t *testing.T) {
	dir := t.TempDir()
	want := sampleReport()
	if err := writeReports(dir, want); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "report.json"))
	if err != nil {
		t.Fatal(err)
	}
	var got Report
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("round trip differs:\n%+v\n%+v", got, want)
	}
	summary, err := os.ReadFile(filepath.Join(dir, "summary.md"))
	if err != nil {
		t.Fatal(err)
	}
	if hasProse(string(summary)) || strings.Contains(string(summary), dots) {
		t.Errorf("summary carries forbidden prose:\n%s", summary)
	}
	if n := strings.Count(string(summary), "\n"); n > 60 {
		t.Errorf("summary has %d lines", n)
	}
	if !strings.Contains(string(summary), "80 more in report.json") {
		t.Errorf("summary does not say what it left out:\n%s", summary)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 2 {
		t.Errorf("temporary files remain: %v %v", entries, err)
	}
}

func TestParseVetAndTest(t *testing.T) {
	vet := "# example.com/x/a\n# [example.com/x/a]\nvet: a/a.go:3:2: undefined: y\n/repo/b/b.go:7:1: bad call\n"
	got := parseVet("/repo", vet)
	if len(got) != 2 || got[0].File != "a/a.go" || got[0].Line != 3 || got[1].File != "b/b.go" {
		t.Errorf("vet = %+v", got)
	}

	out := strings.Join([]string{
		"--- FAIL: TestA (0.00s)",
		"    --- FAIL: TestA/sub (0.00s)",
		"        a_test.go:12: got 1",
		"FAIL",
		"FAIL\texample.com/x/a\t0.01s",
		"ok  \texample.com/x/ok\t0.01s",
		"# example.com/x/b",
		"b/b.go:4:2: undefined: z",
		"FAIL\texample.com/x/b [build failed]",
		"panic: boom",
		"FAIL\texample.com/x/c\t0.02s",
		"FAIL",
	}, "\n")
	got = parseTest("/repo", "example.com/x", out)
	if len(got) != 3 {
		t.Fatalf("test = %+v", got)
	}
	if got[0].File != "a/a_test.go" || got[0].Line != 12 || !strings.Contains(got[0].Message, "TestA/sub") {
		t.Errorf("failing test = %+v", got[0])
	}
	if got[1].File != "b/b.go" || got[1].Line != 4 {
		t.Errorf("build error = %+v", got[1])
	}
	if !strings.Contains(got[2].Message, "panic: boom") {
		t.Errorf("panic = %+v", got[2])
	}
}

// TestOwnSourcesAreClean keeps the runner from flagging itself.
func TestOwnSourcesAreClean(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil || len(files) < 4 {
		t.Fatalf("sources = %v %v", files, err)
	}
	for _, name := range files {
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		// Scan under the real path and under a TUI path, so every rule applies.
		for _, as := range []string{"tools/rsi/" + name, "internal/tui/" + strings.TrimSuffix(name, "_test.go") + ".go"} {
			for _, s := range scanFile(as, data) {
				if s.Rule != ruleProse {
					t.Errorf("%s:%d %s %s", name, s.Line, s.Rule, s.Snippet)
				}
			}
		}
		if bytes.ContainsAny(data, forbiddenGlyphs) {
			t.Errorf("%s carries a forbidden glyph", name)
		}
		file, err := parser.ParseFile(token.NewFileSet(), name, data, parser.ParseComments)
		if err != nil {
			t.Fatal(err)
		}
		for _, group := range file.Comments {
			if text := group.Text(); strings.Contains(text, dots) || strings.Contains(text, ";") {
				t.Errorf("%s comment breaks the copy law: %q", name, text)
			}
		}
		ast.Inspect(file, func(n ast.Node) bool {
			if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.STRING {
				if value, err := strconv.Unquote(lit.Value); err == nil && strings.Contains(value, dots) {
					t.Errorf("%s string carries three dots: %s", name, lit.Value)
				}
			}
			return true
		})
	}
}
