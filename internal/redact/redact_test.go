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

// literal joins parts so this test source never holds a redactable literal.
func literal(parts ...string) string { return strings.Join(parts, "") }

// jwtSegments returns the three parts of a JWT shaped value.
func jwtSegments(seed string) []string {
	return []string{"eyJ" + strings.Repeat(seed, 5), "eyJ" + strings.Repeat(seed, 5), strings.Repeat(seed, 5)}
}

// TestRedactTextLeavesCodeIdentifiers guards the false positive that corrupted
// Go source: an unquoted selector chain is a code reference, not a credential.
func TestRedactTextLeavesCodeIdentifiers(t *testing.T) {
	for _, in := range []string{
		literal("brainEngine.EmbedAPIKey", " = ", "srvCfg.Brain.EmbedAPIKey"),
		literal("Token", ": ", "srvCfg.Spotlight.Token"),
		literal("EmbedAPIKey", ": ", "cfg.Brain.EmbedAPIKey"),
		"Authorization: req.Header.Authorization",
		"password = os.Getenv",
	} {
		if out := RedactText(in); out != in {
			t.Fatalf("RedactText(%q) = %q, want unchanged", in, out)
		}
		if r, ok := FindRedaction(in); ok {
			t.Fatalf("FindRedaction(%q) = %+v, want no redaction", in, r)
		}
	}
}

// TestRedactTextStillRedactsRealSecrets keeps the code identifier exemption
// narrow, so genuine credentials and JWTs are still scrubbed.
func TestRedactTextStillRedactsRealSecrets(t *testing.T) {
	passwordValue := strings.Repeat("x9", 10)
	tokenValue := literal("abc123", "def456", "ghi789")
	liveValue := literal("sk_", "live_", "1234567890", "abcdef")
	dottedValue := literal("9f8e7d6c5b4a", ".", "3c2b1a09f8e7d6c5")
	jwt := literal(jwtSegments("a1B2")...)
	for _, tc := range []struct {
		name, text, leaked string
	}{
		{name: "quoted password", text: literal("password = \"", passwordValue, "\""), leaked: passwordValue},
		{name: "unquoted token", text: literal("token", "=", tokenValue), leaked: tokenValue},
		{name: "unquoted live secret", text: literal("secret: ", liveValue), leaked: liveValue},
		{name: "assigned jwt", text: literal("secret", ": ", jwt), leaked: jwt},
		{name: "quoted jwt secret", text: literal("password", " = \"", jwt, "\""), leaked: jwt},
		{name: "dotted api key", text: literal("api_key", " = ", dottedValue), leaked: dottedValue},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := RedactText(tc.text)
			if out == tc.text {
				t.Fatalf("RedactText(%q) did not change the text", tc.text)
			}
			if strings.Contains(out, tc.leaked) {
				t.Fatalf("RedactText(%q) = %q, still holds %q", tc.text, out, tc.leaked)
			}
			if !strings.Contains(out, "[REDACTED") {
				t.Fatalf("RedactText(%q) = %q, want a redaction marker", tc.text, out)
			}
			if _, ok := FindRedaction(tc.text); !ok {
				t.Fatalf("FindRedaction(%q) missed the secret RedactText removed", tc.text)
			}
		})
	}
}

// TestFindRedactionKeepsLockstepWithRedactText checks the shared invariant on a
// mixed corpus: FindRedaction reports a span exactly when RedactText rewrites.
func TestFindRedactionKeepsLockstepWithRedactText(t *testing.T) {
	jwt := literal(jwtSegments("Z9y8")...)
	for _, in := range []string{
		"",
		"package redact\n",
		literal(literal("brainEngine.EmbedAPIKey", " = ", "srvCfg.Brain.EmbedAPIKey"), "\n", literal("Token", ": ", "srvCfg.Spotlight.Token"), "\n"),
		literal("embedKey := ", "srvCfg.Brain.EmbedAPIKey", "\n"),
		literal("password = \"", strings.Repeat("x9", 10), "\""),
		literal("token", "=", "abc123", "def456", "ghi789"),
		literal("secret: ", "sk_", "live_", "1234567890", "abcdef"),
		literal("secret", strings.Repeat(" ", 12), jwt),
		literal("Authorization: Bearer ", strings.Repeat("q7", 8)),
		literal("var sample = \"", "gh", "p_", strings.Repeat("Ab3", 10), "\""),
	} {
		_, ok := FindRedaction(in)
		changed := RedactText(in) != in
		if ok != changed {
			t.Fatalf("FindRedaction(%q) found=%v but RedactText changed=%v (%q)", in, ok, changed, RedactText(in))
		}
	}
}
