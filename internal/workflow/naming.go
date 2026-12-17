package workflow

import (
	"strings"
	"unicode"
)

var agentNameStopWords = map[string]bool{
	"a": true, "an": true, "and": true, "are": true, "as": true, "at": true, "be": true, "by": true,
	"for": true, "from": true, "i": true, "in": true, "into": true, "is": true, "it": true, "of": true,
	"on": true, "or": true, "our": true, "please": true, "that": true, "the": true, "this": true,
	"to": true, "we": true, "with": true, "you": true, "your": true,
}

const maxAgentNameLen = 28

// DeriveAgentName produces a concise readable lowercase slug from an intent, never a raw ID.
func DeriveAgentName(intent string, existing []string) string {
	words := agentNameWords(intent)
	if len(words) == 0 {
		words = []string{"agent", "task"}
	}
	if len(words) == 1 {
		words = append(words, "task")
	}
	kept := make([]string, 0, 3)
	for _, word := range words {
		if len(kept) == 3 {
			break
		}
		candidate := strings.Join(append(append([]string(nil), kept...), word), "-")
		if len(candidate) > maxAgentNameLen {
			if len(kept) == 0 {
				kept = append(kept, trimAgentName(word, maxAgentNameLen))
			}
			break
		}
		kept = append(kept, word)
	}
	base := strings.Join(kept, "-")
	if base == "" {
		base = "agent-task"
	}
	used := make(map[string]bool, len(existing))
	for _, name := range existing {
		if trimmed := strings.ToLower(strings.TrimSpace(name)); trimmed != "" {
			used[trimmed] = true
		}
	}
	if !used[base] {
		return base
	}
	for n := 2; ; n++ {
		suffix := "-" + itoa(n)
		head := trimAgentName(base, maxAgentNameLen-len(suffix))
		candidate := head + suffix
		if !used[candidate] {
			return candidate
		}
	}
}

func agentNameWords(intent string) []string {
	var tokens []string
	var current strings.Builder
	flush := func() {
		if current.Len() == 0 {
			return
		}
		word := strings.ToLower(current.String())
		current.Reset()
		if len(word) < 2 || agentNameStopWords[word] || isAllDigits(word) || looksLikeRawID(word) {
			return
		}
		if len(word) > 16 {
			word = word[:16]
		}
		tokens = append(tokens, word)
	}
	for _, r := range intent {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			if r <= unicode.MaxASCII {
				current.WriteRune(unicode.ToLower(r))
			}
		} else {
			flush()
		}
	}
	flush()
	return tokens
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if !unicode.IsDigit(r) {
			return false
		}
	}
	return true
}

func looksLikeRawID(s string) bool {
	if len(s) != 26 {
		return false
	}
	for _, r := range s {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			return false
		}
	}
	return true
}

func trimAgentName(s string, limit int) string {
	if limit <= 0 {
		return ""
	}
	if len(s) > limit {
		s = s[:limit]
	}
	return strings.Trim(s, "-")
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}
