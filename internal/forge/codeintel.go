package forge

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode"

	"github.com/janpuc/pantheon/internal/brain"
)

const (
	maxSymbolsPerSpace = 500
	maxCallersPerSym   = 8
	maxSignatureLen    = 160
)

// IndexFiles extracts SCIP, Go AST, and multi-language structural symbols plus
// cross-file caller references for a Space in deterministic order.
func IndexFiles(spaceID string, files map[string]string) []brain.SpaceSymbol {
	if len(files) == 0 {
		return nil
	}

	paths := make([]string, 0, len(files))
	for p := range files {
		paths = append(paths, p)
	}
	sort.Strings(paths)

	var symbols []brain.SpaceSymbol
	seen := make(map[string]int) // "file\x00line\x00name" -> index in symbols

	addSymbol := func(sym brain.SpaceSymbol) {
		sym.SpaceID = spaceID
		sym.SymbolName = strings.TrimSpace(sym.SymbolName)
		sym.FilePath = strings.TrimSpace(sym.FilePath)
		sym.Signature = collapseSpaces(truncateUTF8(strings.TrimSpace(sym.Signature), maxSignatureLen))
		if sym.SymbolName == "" || sym.SymbolName == "_" || sym.FilePath == "" {
			return
		}
		if sym.Kind == "" {
			sym.Kind = "symbol"
		}
		key := fmt.Sprintf("%s\x00%d\x00%s", sym.FilePath, sym.Line, sym.SymbolName)
		if idx, exists := seen[key]; exists {
			// Merge any additional callers from SCIP into existing symbol.
			if len(sym.Callers) > 0 {
				symbols[idx].Callers = mergeCallers(symbols[idx].Callers, sym.Callers, maxCallersPerSym)
			}
			return
		}
		seen[key] = len(symbols)
		symbols = append(symbols, sym)
	}

	// Pass 1: SCIP JSON indexes if present.
	for _, p := range paths {
		if isSCIPJSONPath(p) {
			for _, sym := range parseSCIPJSON(spaceID, files[p]) {
				addSymbol(sym)
			}
		}
	}

	// Pass 2: Language AST and structural regex extractors.
	for _, p := range paths {
		if isSCIPJSONPath(p) {
			continue
		}
		ext := strings.ToLower(filepath.Ext(p))
		content := files[p]
		switch ext {
		case ".go":
			for _, sym := range extractGoSymbols(p, content) {
				addSymbol(sym)
			}
		case ".ts", ".tsx", ".js", ".jsx":
			for _, sym := range extractJSTSSymbols(p, content) {
				addSymbol(sym)
			}
		case ".py":
			for _, sym := range extractPythonSymbols(p, content) {
				addSymbol(sym)
			}
		case ".rs":
			for _, sym := range extractRustSymbols(p, content) {
				addSymbol(sym)
			}
		}
	}

	if len(symbols) == 0 {
		return nil
	}

	// Deterministic sort before capping so caller scanning targets the retained symbols.
	sort.Slice(symbols, func(i, j int) bool {
		if symbols[i].FilePath != symbols[j].FilePath {
			return symbols[i].FilePath < symbols[j].FilePath
		}
		if symbols[i].Line != symbols[j].Line {
			return symbols[i].Line < symbols[j].Line
		}
		return symbols[i].SymbolName < symbols[j].SymbolName
	})
	if len(symbols) > maxSymbolsPerSpace {
		symbols = symbols[:maxSymbolsPerSpace]
	}

	// Pass 3: Single-pass cross-file identifier caller scanning.
	populateCallers(symbols, paths, files)

	for i := range symbols {
		if symbols[i].Callers == nil {
			symbols[i].Callers = []string{}
		}
	}
	return symbols
}

func isSCIPJSONPath(path string) bool {
	lower := strings.ToLower(filepath.Base(path))
	return lower == "index.scip.json" || strings.HasSuffix(lower, ".scip.json")
}

type scipIndexDoc struct {
	Documents []scipDocument `json:"documents"`
}

type scipDocument struct {
	RelativePath      string           `json:"relative_path"`
	RelativePathCamel string           `json:"relativePath"`
	Symbols           []scipSymbolInfo `json:"symbols"`
	Occurrences       []scipOccurrence `json:"occurrences"`
}

type scipSymbolInfo struct {
	Symbol            string      `json:"symbol"`
	DisplayName       string      `json:"display_name"`
	DisplayNameCamel  string      `json:"displayName"`
	Kind              any         `json:"kind"`
	SignatureDoc      *scipSigDoc `json:"signature_documentation"`
	SignatureDocCamel *scipSigDoc `json:"signatureDocumentation"`
	Documentation     []string    `json:"documentation"`
}

type scipSigDoc struct {
	Text string `json:"text"`
}

type scipOccurrence struct {
	Range            []int  `json:"range"`
	Symbol           string `json:"symbol"`
	SymbolRoles      int    `json:"symbol_roles"`
	SymbolRolesCamel int    `json:"symbolRoles"`
}

func parseSCIPJSON(spaceID, raw string) []brain.SpaceSymbol {
	var idx scipIndexDoc
	if err := json.Unmarshal([]byte(raw), &idx); err != nil {
		return nil
	}

	type symMeta struct {
		displayName string
		kind        string
		signature   string
		defFile     string
		defLine     int
		hasDef      bool
		callers     []string
	}
	byID := make(map[string]*symMeta)
	getMeta := func(id string) *symMeta {
		m, ok := byID[id]
		if !ok {
			m = &symMeta{}
			byID[id] = m
		}
		return m
	}

	for _, doc := range idx.Documents {
		relPath := doc.RelativePath
		if relPath == "" {
			relPath = doc.RelativePathCamel
		}
		for _, si := range doc.Symbols {
			if si.Symbol == "" {
				continue
			}
			m := getMeta(si.Symbol)
			if dn := firstNonEmpty(si.DisplayName, si.DisplayNameCamel); dn != "" {
				m.displayName = dn
			}
			if k := scipKindString(si.Kind); k != "" {
				m.kind = k
			}
			if si.SignatureDoc != nil && si.SignatureDoc.Text != "" {
				m.signature = si.SignatureDoc.Text
			} else if si.SignatureDocCamel != nil && si.SignatureDocCamel.Text != "" {
				m.signature = si.SignatureDocCamel.Text
			}
			if m.defFile == "" && relPath != "" {
				m.defFile = relPath
			}
		}

		for _, occ := range doc.Occurrences {
			if occ.Symbol == "" || len(occ.Range) == 0 {
				continue
			}
			line := occ.Range[0] + 1
			roles := occ.SymbolRoles | occ.SymbolRolesCamel
			m := getMeta(occ.Symbol)
			if roles&1 != 0 {
				if !m.hasDef {
					m.defFile = relPath
					m.defLine = line
					m.hasDef = true
				}
			} else if relPath != "" {
				ref := fmt.Sprintf("%s:%d", relPath, line)
				m.callers = mergeCallers(m.callers, []string{ref}, maxCallersPerSym)
			}
		}
	}

	out := make([]brain.SpaceSymbol, 0, len(byID))
	for id, m := range byID {
		if m.defFile == "" {
			continue
		}
		name := m.displayName
		if name == "" {
			name = scipSymbolName(id)
		}
		if name == "" {
			continue
		}
		kind := m.kind
		if kind == "" {
			kind = "symbol"
		}
		sig := m.signature
		if sig == "" {
			sig = kind + " " + name
		}
		out = append(out, brain.SpaceSymbol{
			SpaceID:    spaceID,
			FilePath:   m.defFile,
			SymbolName: name,
			Kind:       kind,
			Signature:  sig,
			Line:       m.defLine,
			Callers:    m.callers,
		})
	}
	return out
}

func scipKindString(raw any) string {
	switch v := raw.(type) {
	case string:
		return strings.ToLower(strings.TrimSpace(v))
	case float64:
		switch int(v) {
		case 17:
			return "func"
		case 26:
			return "method"
		case 7:
			return "class"
		case 21:
			return "interface"
		case 49:
			return "struct"
		case 8:
			return "const"
		case 54:
			return "type"
		}
	}
	return ""
}

func scipSymbolName(symbol string) string {
	// SCIP descriptors end in ., #, (), etc. Extract the trailing identifier token.
	s := strings.TrimSpace(symbol)
	if idx := strings.LastIndexAny(s, " /#"); idx >= 0 {
		s = s[idx+1:]
	}
	s = strings.TrimRight(s, ".():#[]")
	if idx := strings.LastIndexAny(s, ".#/"); idx >= 0 {
		s = s[idx+1:]
	}
	return s
}

func extractGoSymbols(filePath, content string) []brain.SpaceSymbol {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, filePath, content, 0)
	if err != nil {
		return nil
	}

	var out []brain.SpaceSymbol
	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if d.Name == nil || d.Name.Name == "_" {
				continue
			}
			kind := "func"
			if d.Recv != nil && len(d.Recv.List) > 0 {
				kind = "method"
			}
			sigDecl := &ast.FuncDecl{
				Recv: d.Recv,
				Name: d.Name,
				Type: d.Type,
			}
			sig := formatGoNode(fset, sigDecl)
			out = append(out, brain.SpaceSymbol{
				FilePath:   filePath,
				SymbolName: d.Name.Name,
				Kind:       kind,
				Signature:  sig,
				Line:       fset.Position(d.Pos()).Line,
			})

		case *ast.GenDecl:
			switch d.Tok {
			case token.TYPE:
				for _, spec := range d.Specs {
					ts, ok := spec.(*ast.TypeSpec)
					if !ok || ts.Name == nil || ts.Name.Name == "_" {
						continue
					}
					kind := "type"
					sig := "type " + ts.Name.Name
					switch ts.Type.(type) {
					case *ast.StructType:
						kind = "struct"
						sig += " struct"
					case *ast.InterfaceType:
						kind = "interface"
						sig += " interface"
					default:
						underlying := formatGoNode(fset, ts.Type)
						if underlying != "" {
							sig += " " + underlying
						}
					}
					out = append(out, brain.SpaceSymbol{
						FilePath:   filePath,
						SymbolName: ts.Name.Name,
						Kind:       kind,
						Signature:  sig,
						Line:       fset.Position(ts.Pos()).Line,
					})
				}

			case token.CONST:
				for _, spec := range d.Specs {
					vs, ok := spec.(*ast.ValueSpec)
					if !ok {
						continue
					}
					typeStr := ""
					if vs.Type != nil {
						typeStr = formatGoNode(fset, vs.Type)
					}
					for _, ident := range vs.Names {
						if ident == nil || ident.Name == "_" {
							continue
						}
						sig := "const " + ident.Name
						if typeStr != "" {
							sig += " " + typeStr
						}
						out = append(out, brain.SpaceSymbol{
							FilePath:   filePath,
							SymbolName: ident.Name,
							Kind:       "const",
							Signature:  sig,
							Line:       fset.Position(ident.Pos()).Line,
						})
					}
				}
			}
		}
	}
	return out
}

func formatGoNode(fset *token.FileSet, node any) string {
	var buf bytes.Buffer
	if err := printer.Fprint(&buf, fset, node); err != nil {
		return ""
	}
	return collapseSpaces(buf.String())
}

var (
	reJSFunc      = regexp.MustCompile(`^\s*(?:export\s+(?:default\s+)?)?(?:async\s+)?function\s+([A-Za-z_$][A-Za-z0-9_$]*)\s*\(([^)]*)\)`)
	reJSClass     = regexp.MustCompile(`^\s*(?:export\s+(?:default\s+)?)?(?:abstract\s+)?class\s+([A-Za-z_$][A-Za-z0-9_$]*)`)
	reTSInterface = regexp.MustCompile(`^\s*(?:export\s+)?interface\s+([A-Za-z_$][A-Za-z0-9_$]*)`)
	reTSType      = regexp.MustCompile(`^\s*(?:export\s+)?type\s+([A-Za-z_$][A-Za-z0-9_$]*)\s*(?:<[^>]*>)?\s*=`)
	reJSConstFn   = regexp.MustCompile(`^\s*export\s+const\s+([A-Za-z_$][A-Za-z0-9_$]*)\s*(?::[^=]+)?=\s*(?:async\s+)?(?:\([^)]*\)\s*=>|function\b)`)

	rePyDef   = regexp.MustCompile(`^\s*(?:async\s+)?def\s+([A-Za-z_][A-Za-z0-9_]*)\s*\(([^)]*)\)`)
	rePyClass = regexp.MustCompile(`^\s*class\s+([A-Za-z_][A-Za-z0-9_]*)`)

	reRsFn     = regexp.MustCompile(`^\s*(?:pub(?:\([^)]*\))?\s+)?(?:async\s+)?fn\s+([A-Za-z_][A-Za-z0-9_]*)\s*(?:<[^>]*>)?\s*\(([^)]*)\)`)
	reRsStruct = regexp.MustCompile(`^\s*(?:pub(?:\([^)]*\))?\s+)?struct\s+([A-Za-z_][A-Za-z0-9_]*)`)
	reRsEnum   = regexp.MustCompile(`^\s*(?:pub(?:\([^)]*\))?\s+)?enum\s+([A-Za-z_][A-Za-z0-9_]*)`)
	reRsTrait  = regexp.MustCompile(`^\s*(?:pub(?:\([^)]*\))?\s+)?trait\s+([A-Za-z_][A-Za-z0-9_]*)`)
	reRsImpl   = regexp.MustCompile(`^\s*impl(?:<[^>]*>)?\s+(?:[A-Za-z0-9_:<>]+\s+for\s+)?([A-Za-z_][A-Za-z0-9_]*)`)
)

func extractJSTSSymbols(filePath, content string) []brain.SpaceSymbol {
	var out []brain.SpaceSymbol
	lines := strings.Split(content, "\n")
	for i, line := range lines {
		lineNum := i + 1
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "//") || strings.HasPrefix(trimmed, "*") {
			continue
		}
		switch {
		case reJSFunc.MatchString(line):
			m := reJSFunc.FindStringSubmatch(line)
			out = append(out, brain.SpaceSymbol{FilePath: filePath, SymbolName: m[1], Kind: "func", Signature: strings.TrimSuffix(trimmed, "{"), Line: lineNum})
		case reJSClass.MatchString(line):
			m := reJSClass.FindStringSubmatch(line)
			out = append(out, brain.SpaceSymbol{FilePath: filePath, SymbolName: m[1], Kind: "class", Signature: strings.TrimSuffix(trimmed, "{"), Line: lineNum})
		case reTSInterface.MatchString(line):
			m := reTSInterface.FindStringSubmatch(line)
			out = append(out, brain.SpaceSymbol{FilePath: filePath, SymbolName: m[1], Kind: "interface", Signature: strings.TrimSuffix(trimmed, "{"), Line: lineNum})
		case reTSType.MatchString(line):
			m := reTSType.FindStringSubmatch(line)
			out = append(out, brain.SpaceSymbol{FilePath: filePath, SymbolName: m[1], Kind: "type", Signature: trimmed, Line: lineNum})
		case reJSConstFn.MatchString(line):
			m := reJSConstFn.FindStringSubmatch(line)
			out = append(out, brain.SpaceSymbol{FilePath: filePath, SymbolName: m[1], Kind: "func", Signature: strings.TrimSuffix(trimmed, "{"), Line: lineNum})
		}
	}
	return out
}

func extractPythonSymbols(filePath, content string) []brain.SpaceSymbol {
	var out []brain.SpaceSymbol
	lines := strings.Split(content, "\n")
	for i, line := range lines {
		lineNum := i + 1
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if m := rePyDef.FindStringSubmatch(line); len(m) > 1 {
			kind := "func"
			if strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t") {
				kind = "method"
			}
			out = append(out, brain.SpaceSymbol{FilePath: filePath, SymbolName: m[1], Kind: kind, Signature: strings.TrimSuffix(trimmed, ":"), Line: lineNum})
		} else if m := rePyClass.FindStringSubmatch(line); len(m) > 1 {
			out = append(out, brain.SpaceSymbol{FilePath: filePath, SymbolName: m[1], Kind: "class", Signature: strings.TrimSuffix(trimmed, ":"), Line: lineNum})
		}
	}
	return out
}

func extractRustSymbols(filePath, content string) []brain.SpaceSymbol {
	var out []brain.SpaceSymbol
	lines := strings.Split(content, "\n")
	for i, line := range lines {
		lineNum := i + 1
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "//") {
			continue
		}
		switch {
		case reRsFn.MatchString(line):
			m := reRsFn.FindStringSubmatch(line)
			out = append(out, brain.SpaceSymbol{FilePath: filePath, SymbolName: m[1], Kind: "func", Signature: strings.TrimSuffix(trimmed, "{"), Line: lineNum})
		case reRsStruct.MatchString(line):
			m := reRsStruct.FindStringSubmatch(line)
			out = append(out, brain.SpaceSymbol{FilePath: filePath, SymbolName: m[1], Kind: "struct", Signature: strings.TrimSuffix(trimmed, "{"), Line: lineNum})
		case reRsEnum.MatchString(line):
			m := reRsEnum.FindStringSubmatch(line)
			out = append(out, brain.SpaceSymbol{FilePath: filePath, SymbolName: m[1], Kind: "enum", Signature: strings.TrimSuffix(trimmed, "{"), Line: lineNum})
		case reRsTrait.MatchString(line):
			m := reRsTrait.FindStringSubmatch(line)
			out = append(out, brain.SpaceSymbol{FilePath: filePath, SymbolName: m[1], Kind: "trait", Signature: strings.TrimSuffix(trimmed, "{"), Line: lineNum})
		case reRsImpl.MatchString(line):
			m := reRsImpl.FindStringSubmatch(line)
			out = append(out, brain.SpaceSymbol{FilePath: filePath, SymbolName: m[1], Kind: "impl", Signature: strings.TrimSuffix(trimmed, "{"), Line: lineNum})
		}
	}
	return out
}

func populateCallers(symbols []brain.SpaceSymbol, sortedPaths []string, files map[string]string) {
	byName := make(map[string][]int, len(symbols))
	for i := range symbols {
		name := symbols[i].SymbolName
		if len(name) < 2 {
			continue
		}
		byName[name] = append(byName[name], i)
	}
	if len(byName) == 0 {
		return
	}

	callerSeen := make([]map[string]struct{}, len(symbols))
	for i := range symbols {
		m := make(map[string]struct{}, len(symbols[i].Callers))
		for _, c := range symbols[i].Callers {
			m[c] = struct{}{}
		}
		callerSeen[i] = m
	}

	for _, p := range sortedPaths {
		if isSCIPJSONPath(p) {
			continue
		}
		lines := strings.Split(files[p], "\n")
		for lineIdx, line := range lines {
			lineNum := lineIdx + 1
			for start := 0; start < len(line); {
				if !isIdentStart(line[start]) {
					start++
					continue
				}
				end := start + 1
				for end < len(line) && isIdentPart(line[end]) {
					end++
				}
				tok := line[start:end]
				start = end

				symIdxs, ok := byName[tok]
				if !ok {
					continue
				}
				ref := fmt.Sprintf("%s:%d", p, lineNum)
				for _, idx := range symIdxs {
					if len(symbols[idx].Callers) >= maxCallersPerSym {
						continue
					}
					if symbols[idx].FilePath == p && symbols[idx].Line == lineNum {
						continue
					}
					if _, dup := callerSeen[idx][ref]; dup {
						continue
					}
					callerSeen[idx][ref] = struct{}{}
					symbols[idx].Callers = append(symbols[idx].Callers, ref)
				}
			}
		}
	}
}

func isIdentStart(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_'
}

func isIdentPart(b byte) bool {
	return isIdentStart(b) || (b >= '0' && b <= '9')
}

// BuildSymbolContext extracts identifier keywords from query, searches indexed Space symbols,
// deduplicates matches, and returns a compact markdown table for worker/Stream pre-flight context.
func BuildSymbolContext(ctx context.Context, store *brain.Store, spaceID, query string, maxSymbols int) string {
	spaceID = strings.TrimSpace(spaceID)
	if store == nil || spaceID == "" {
		return ""
	}
	if maxSymbols <= 0 {
		maxSymbols = 12
	}

	keywords := extractQueryKeywords(query, 8)
	seen := make(map[string]struct{}, maxSymbols)
	var matched []brain.SpaceSymbol

	addResults := func(syms []brain.SpaceSymbol) {
		for _, s := range syms {
			if len(matched) >= maxSymbols {
				return
			}
			key := fmt.Sprintf("%s:%d:%s", s.FilePath, s.Line, s.SymbolName)
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			matched = append(matched, s)
		}
	}

	if len(keywords) == 0 {
		if syms, err := store.SearchSpaceSymbols(ctx, spaceID, "", maxSymbols); err == nil {
			addResults(syms)
		}
	} else {
		for _, kw := range keywords {
			if len(matched) >= maxSymbols {
				break
			}
			syms, err := store.SearchSpaceSymbols(ctx, spaceID, kw, maxSymbols)
			if err == nil {
				addResults(syms)
			}
		}
	}

	if len(matched) == 0 {
		return ""
	}

	var sb strings.Builder
	sb.WriteString("## Indexed Space Symbols\n")
	sb.WriteString("| Symbol | File:Line | Signature | Callers |\n")
	sb.WriteString("| --- | --- | --- | --- |\n")
	for _, s := range matched {
		sig := escapeMarkdownCell(s.Signature)
		if sig == "" {
			sig = escapeMarkdownCell(s.Kind + " " + s.SymbolName)
		}
		callers := "-"
		if len(s.Callers) > 0 {
			callers = escapeMarkdownCell(strings.Join(s.Callers, ", "))
		}
		fmt.Fprintf(&sb, "| `%s` | `%s:%d` | `%s` | %s |\n",
			escapeMarkdownCell(s.SymbolName),
			escapeMarkdownCell(s.FilePath),
			s.Line,
			sig,
			callers,
		)
	}
	return strings.TrimSpace(sb.String())
}

var queryStopWords = map[string]struct{}{
	"the": {}, "and": {}, "for": {}, "with": {}, "from": {}, "that": {}, "this": {},
	"into": {}, "have": {}, "has": {}, "are": {}, "was": {}, "were": {}, "will": {},
	"should": {}, "would": {}, "could": {}, "about": {}, "what": {}, "when": {},
	"where": {}, "which": {}, "make": {}, "update": {}, "change": {}, "fix": {},
	"add": {}, "remove": {}, "please": {}, "need": {}, "want": {}, "use": {},
	"using": {}, "how": {}, "does": {}, "can": {}, "all": {}, "not": {},
}

func extractQueryKeywords(query string, limit int) []string {
	var raw []string
	var cur strings.Builder
	flush := func() {
		if cur.Len() > 0 {
			raw = append(raw, cur.String())
			cur.Reset()
		}
	}
	for _, r := range query {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' {
			cur.WriteRune(r)
		} else {
			flush()
		}
	}
	flush()

	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, limit)
	for _, tok := range raw {
		if len(tok) < 3 {
			continue
		}
		lower := strings.ToLower(tok)
		if _, stop := queryStopWords[lower]; stop {
			continue
		}
		if _, dup := seen[lower]; dup {
			continue
		}
		seen[lower] = struct{}{}
		out = append(out, tok)
		if len(out) >= limit {
			break
		}
	}
	return out
}

func mergeCallers(dst, add []string, maxCount int) []string {
	seen := make(map[string]struct{}, len(dst)+len(add))
	out := make([]string, 0, min(len(dst)+len(add), maxCount))
	for _, c := range dst {
		if len(out) >= maxCount {
			return out
		}
		if _, ok := seen[c]; !ok {
			seen[c] = struct{}{}
			out = append(out, c)
		}
	}
	for _, c := range add {
		if len(out) >= maxCount {
			return out
		}
		if _, ok := seen[c]; !ok {
			seen[c] = struct{}{}
			out = append(out, c)
		}
	}
	return out
}

func collapseSpaces(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func escapeMarkdownCell(s string) string {
	s = strings.ReplaceAll(s, "|", "/")
	s = strings.ReplaceAll(s, "`", "'")
	return strings.TrimSpace(s)
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
