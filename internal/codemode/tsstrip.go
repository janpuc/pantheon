package codemode

import (
	"regexp"
	"strings"
)

var (
	reInterfaceBlock = regexp.MustCompile(`(?ms)^\s*(?:export\s+)?interface\s+[A-Za-z_$][A-Za-z0-9_$]*(?:\s*<[^>]+>)?\s*\{[^}]*\}\s*;?`)
	reTypeAlias      = regexp.MustCompile(`(?m)^\s*(?:export\s+)?type\s+[A-Za-z_$][A-Za-z0-9_$]*(?:\s*<[^>]+>)?\s*=\s*[^;\n]+;?\s*$`)
	reImportType     = regexp.MustCompile(`(?m)^\s*import\s+type\s+[^\n]+$`)
	reVarAnnot       = regexp.MustCompile(`(\b(?:const|let|var)\s+[A-Za-z_$][A-Za-z0-9_$]*)\s*:\s*[A-Za-z_$][A-Za-z0-9_$<>\[\]\s|&.?]*(\s*=)`)
	reAsCast         = regexp.MustCompile(`\s+as\s+(?:const|[A-Za-z_$][A-Za-z0-9_$<>\[\]|&.]*)`)
)

// StripTypeScript removes common TypeScript type syntax so scripts execute cleanly in QuickJS.
func StripTypeScript(src string) string {
	out := src
	out = reImportType.ReplaceAllString(out, "")
	out = reInterfaceBlock.ReplaceAllString(out, "")
	out = reTypeAlias.ReplaceAllString(out, "")
	out = reVarAnnot.ReplaceAllString(out, "$1$2")
	out = reAsCast.ReplaceAllString(out, "")
	return strings.TrimSpace(out)
}
