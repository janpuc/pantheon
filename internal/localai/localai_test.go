package localai

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestClassifyCommandFastPath(t *testing.T) {
	cases := []struct {
		cmd  string
		risk RiskLevel
		auth bool
	}{
		{"git status", RiskReadOnly, true},
		{"git diff --stat", RiskReadOnly, true},
		{"kubectl get pods -n ai", RiskReadOnly, true},
		{"kubectl logs deploy/pantheon | grep error | tail -n 20", RiskReadOnly, true},
		{"helm template pantheon charts/pantheon", RiskReadOnly, true},
		{"git commit -m 'fix'", RiskMutating, true},
		{"kubectl apply -f manifest.yaml", RiskMutating, true},
		{"npm install", RiskMutating, true},
		{"rm -rf /tmp/build", RiskDestructive, true},
		{"git reset --hard HEAD~1", RiskDestructive, true},
		{"git push --force origin main", RiskDestructive, true},
		{"kubectl delete pod foo -n ai", RiskDestructive, true},
		{"psql -c 'DROP TABLE users;'", RiskDestructive, true},
		{"dd if=/dev/zero of=/dev/sda", RiskDestructive, true},
		{"./scripts/custom-deploy.sh", RiskMutating, false},
	}
	for _, tc := range cases {
		got, auth := ClassifyCommandFast(tc.cmd)
		if got.Risk != tc.risk || auth != tc.auth {
			t.Errorf("ClassifyCommandFast(%q) = (%s, auth=%v), want (%s, auth=%v)", tc.cmd, got.Risk, auth, tc.risk, tc.auth)
		}
		if strings.TrimSpace(got.Gloss) == "" {
			t.Errorf("ClassifyCommandFast(%q) returned empty gloss", tc.cmd)
		}
	}
}

func TestScanSecretsAndAttachmentGuard(t *testing.T) {
	awsKey := "AKIA" + "IOSFODNN7EXAMPLE"
	ghTok := "ghp_" + "1234567890abcdef1234567890abcdef1234"
	pem := "-----BEGIN RSA " + "PRIVATE KEY-----\nMIIEowIBAAKCAQEA..."
	jwt := "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.dozjgNryP4J3jVmNHl0w5N_XgL0n3I9PlFUP0THsR8U"
	passSample := "db_" + "password" + " = \"" + "X9#kL2!pQ7@mR4&vW8" + "\""

	for name, sample := range map[string]string{
		"aws":  "export AWS_ACCESS_KEY_ID=" + awsKey,
		"gh":   "token=" + ghTok,
		"pem":  pem,
		"jwt":  "Authorization: Bearer " + jwt,
		"pass": passSample,
	} {
		findings := ScanSecrets(sample)
		if len(findings) == 0 {
			t.Errorf("expected secret finding for %s sample", name)
		}
	}

	// Placeholders and normal code must NOT trigger false positives.
	cleanSamples := []string{
		"password = <your_password_here>",
		"token = example_placeholder_value",
		"func main() { fmt.Println(\"hello world\") }",
	}
	for _, s := range cleanSamples {
		if findings := ScanSecrets(s); len(findings) != 0 {
			t.Errorf("unexpected false positive for %q: %+v", s, findings)
		}
	}

	// Attachment scan on a text file containing a GitHub token flags it cleanly.
	tmp := t.TempDir()
	envPath := filepath.Join(tmp, "creds.env")
	if err := os.WriteFile(envPath, []byte("GITHUB_TOKEN="+ghTok+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	res := ScanAttachment(context.Background(), nil, envPath, true)
	if res.IsImage || len(res.Findings) == 0 {
		t.Fatalf("expected secret finding on creds.env, got %+v", res)
	}
}

func TestSanitizersAndDeterministicTriage(t *testing.T) {
	if got := SanitizeTabTitle(`"Fix SQLite · Lock — Now..."`); got != "Fix SQLite Lock Now" {
		t.Fatalf("SanitizeTabTitle = %q, want %q", got, "Fix SQLite Lock Now")
	}
	if got := SanitizeTabTitle("One"); got != "" {
		t.Fatalf("single-word title should be rejected, got %q", got)
	}
	if got := SanitizeNextStep("`run go test now.`"); got != "run go test now" {
		t.Fatalf("SanitizeNextStep = %q", got)
	}
	out := "=== RUN TestAuth\npanic: runtime error: invalid memory address or nil pointer dereference\nFAIL\tpkg/auth\n"
	triage := DeterministicTriageOutput(out)
	if !strings.Contains(strings.ToLower(triage), "panic:") {
		t.Fatalf("expected deterministic triage to capture panic line, got %q", triage)
	}
}

func TestProviderResolutionAndOffMode(t *testing.T) {
	stOff := InspectStatus("off")
	if stOff.Active != "off" || stOff.Available {
		t.Fatalf("unexpected off status: %+v", stOff)
	}
	pOff := NewProvider("off", nil)
	if pOff.Name() != "off" {
		t.Fatalf("expected off provider, got %q", pOff.Name())
	}
	// Off provider still gives deterministic 0ms command risk classification.
	risk, err := pOff.ClassifyCommand(context.Background(), ClassifyCommandRequest{Command: "rm -rf /tmp/x"})
	if err != nil || risk.Risk != RiskDestructive {
		t.Fatalf("expected destructive fast-path even when provider=off, got %+v err=%v", risk, err)
	}

	stAuto := InspectStatus("auto")
	if stAuto.Active != "apple" && stAuto.Active != "remote" {
		t.Fatalf("expected auto to resolve to apple or remote, got %+v", stAuto)
	}
}

func TestSanitizeGhostSuffixFirewall(t *testing.T) {
	cases := []struct {
		name   string
		prefix string
		raw    string
		want   string
	}{
		{
			name:   "single uppercase letter valid completion passes",
			prefix: "T",
			raw:    "ell me what changed on this branch",
			want:   "ell me what changed on this branch",
		},
		{
			name:   "single lowercase letter valid completion passes",
			prefix: "c",
			raw:    "heck the pod logs in the ai namespace",
			want:   "heck the pod logs in the ai namespace",
		},
		{
			name:   "single letter command completion passes",
			prefix: "g",
			raw:    "it status -sb",
			want:   "it status -sb",
		},
		{
			name:   "single letter repeated initial letter suffix is preserved",
			prefix: "s",
			raw:    "sh devbox",
			want:   "sh devbox",
		},
		{
			name:   "single letter boilerplate uppercase glue rejected",
			prefix: "T",
			raw:    "Continue with next action prompt",
			want:   "",
		},
		{
			name:   "single letter non-boilerplate uppercase glue rejected",
			prefix: "T",
			raw:    "Check the pod logs",
			want:   "",
		},
		{
			name:   "single letter unfinished draft boilerplate rejected",
			prefix: "T",
			raw:    "Unfinished draft",
			want:   "",
		},
		{
			name:   "lowercase meta boilerplate rejected",
			prefix: "check ",
			raw:    "missing continuation for prompt",
			want:   "",
		},
		{
			name:   "all-caps acronym >= 2 letters allows uppercase continuation",
			prefix: "HT",
			raw:    "TP status",
			want:   "TP status",
		},
		{
			name:   "trailing space trims leading space cleanly",
			prefix: "why is the ingress ",
			raw:    " returning 502",
			want:   "returning 502",
		},
		{
			name:   "multi-char echoed prefix stripped cleanly",
			prefix: "git st",
			raw:    "git status -sb",
			want:   "atus -sb",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := SanitizeGhostSuffix(tc.prefix, tc.raw)
			if got != tc.want {
				t.Fatalf("SanitizeGhostSuffix(%q, %q) = %q, want %q", tc.prefix, tc.raw, got, tc.want)
			}
		})
	}
}
