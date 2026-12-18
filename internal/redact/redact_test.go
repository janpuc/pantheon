package redact

import (
	"strings"
	"testing"
)

func TestFindRedactionMatchesRedactText(t *testing.T) {
	token := "gh" + "p_" + strings.Repeat("Ab3", 10)
	for _, tc := range []struct {
		name, text, rule string
		line             int
	}{
		{name: "clean", text: "package demo\n\nconst name = \"pantheon\"\n"},
		{name: "token", text: "package demo\n\nvar sample = \"" + token + "\"\n", rule: "api-token", line: 3},
		{name: "assignment first", text: "a\nb\npassword = \"" + strings.Repeat("x9", 10) + "\"\nsample " + token + "\n", rule: "credential-assignment", line: 3},
		{name: "bearer", text: "curl -H 'Authorization: Bearer " + strings.Repeat("q7", 8) + "'\n", rule: "bearer-token", line: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := FindRedaction(tc.text)
			if ok != (RedactText(tc.text) != tc.text) {
				t.Fatalf("FindRedaction found=%v but RedactText changed=%v", ok, RedactText(tc.text) != tc.text)
			}
			if got.Rule != tc.rule || got.Line != tc.line {
				t.Fatalf("FindRedaction = %+v, want rule %q line %d", got, tc.rule, tc.line)
			}
		})
	}
}

func TestRedactTextTokenAfterUnderscore(t *testing.T) {
	tok := "ghp_" + strings.Repeat("A1b2", 6)
	for _, in := range []string{"TestAuth/with_" + tok, "TestAuth/with_" + tok + "_case", "key_" + tok + " tail", tok, "x " + tok} {
		out := RedactText(in)
		if strings.Contains(out, tok) || !strings.Contains(out, "[REDACTED_TOKEN]") {
			t.Fatalf("RedactText(%q) = %q", in, out)
		}
		if _, ok := FindRedaction(in); !ok {
			t.Fatalf("FindRedaction missed %q", in)
		}
	}
	if r, ok := FindRedaction("first line\n" + tok); !ok || r.Line != 2 || r.Rule != "api-token" {
		t.Fatalf("FindRedaction on line 2 = %+v ok=%v", r, ok)
	}
	if out := RedactText("risk-assessment plan"); out != "risk-assessment plan" {
		t.Fatalf("prose changed: %q", out)
	}
}
