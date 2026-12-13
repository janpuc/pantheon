package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

// Symbol describes a discovered code symbol for repo mapping and navigation.
type Symbol struct {
	File      string `json:"file"`
	Line      int    `json:"line"`
	Kind      string `json:"kind"` // func, method, type, interface, class, const
	Name      string `json:"name"`
	Signature string `json:"signature,omitempty"`
}

// Match records one symbol reference location.
type Match struct {
	File string `json:"file"`
	Line int    `json:"line"`
	Text string `json:"text"`
}

var (
	reGenericDef = regexp.MustCompile(`^\s*(?:export\s+)?(?:async\s+)?(function|class|interface|type|def|fn|struct|enum)\s+([A-Za-z_][A-Za-z0-9_]*)`)
	skipDirs     = map[string]bool{".git": true, "node_modules": true, "vendor": true, "dist": true, ".worktrees": true}
)

func main() {
	if len(os.Args) < 2 {
		printUsage()
		os.Exit(1)
	}
	sub := os.Args[1]
	args := os.Args[2:]

	switch sub {
	case "outline":
		root := "."
		if len(args) > 0 {
			root = args[0]
		}
		syms, err := collectSymbols(root)
		if err != nil {
			fatal(err)
		}
		emitJSON(map[string]any{"symbols": syms, "count": len(syms)})

	case "def":
		if len(args) < 1 {
			fatal(fmt.Errorf("usage: code-intel def <symbol> [dir]"))
		}
		target := args[0]
		root := "."
		if len(args) > 1 {
			root = args[1]
		}
		syms, err := collectSymbols(root)
		if err != nil {
			fatal(err)
		}
		var hits []Symbol
		for _, s := range syms {
			if s.Name == target || strings.EqualFold(s.Name, target) {
				hits = append(hits, s)
			}
		}
		emitJSON(map[string]any{"symbol": target, "definitions": hits})

	case "refs":
		if len(args) < 1 {
			fatal(fmt.Errorf("usage: code-intel refs <symbol> [dir]"))
		}
		target := args[0]
		root := "."
		if len(args) > 1 {
			root = args[1]
		}
		matches, err := findRefs(root, target)
		if err != nil {
			fatal(err)
		}
		emitJSON(map[string]any{"symbol": target, "references": matches, "count": len(matches)})

	case "diag":
		root := "."
		if len(args) > 0 {
			root = args[0]
		}
		runDiag(root)

	default:
		printUsage()
		os.Exit(1)
	}
}

func collectSymbols(root string) ([]Symbol, error) {
	var out []Symbol
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if skipDirs[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		ext := strings.ToLower(filepath.Ext(path))
		switch ext {
		case ".go":
			syms, perr := parseGoSymbols(path)
			if perr == nil {
				out = append(out, syms...)
			}
		case ".ts", ".tsx", ".js", ".jsx", ".py", ".rs":
			syms, perr := parseGenericSymbols(path)
			if perr == nil {
				out = append(out, syms...)
			}
		}
		return nil
	})
	return out, err
}

func parseGoSymbols(path string) ([]Symbol, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, nil, 0)
	if err != nil {
		return nil, err
	}
	var out []Symbol
	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			kind := "func"
			if d.Recv != nil {
				kind = "method"
			}
			out = append(out, Symbol{
				File: path,
				Line: fset.Position(d.Pos()).Line,
				Kind: kind,
				Name: d.Name.Name,
			})
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				if ts, ok := spec.(*ast.TypeSpec); ok {
					kind := "type"
					if _, isIface := ts.Type.(*ast.InterfaceType); isIface {
						kind = "interface"
					}
					out = append(out, Symbol{
						File: path,
						Line: fset.Position(ts.Pos()).Line,
						Kind: kind,
						Name: ts.Name.Name,
					})
				}
			}
		}
	}
	return out, nil
}

func parseGenericSymbols(path string) ([]Symbol, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []Symbol
	sc := bufio.NewScanner(f)
	lineNum := 0
	for sc.Scan() {
		lineNum++
		line := sc.Text()
		if m := reGenericDef.FindStringSubmatch(line); len(m) == 3 {
			out = append(out, Symbol{
				File: path,
				Line: lineNum,
				Kind: m[1],
				Name: m[2],
			})
		}
	}
	return out, sc.Err()
}

func findRefs(root, symbol string) ([]Match, error) {
	re, err := regexp.Compile(`\b` + regexp.QuoteMeta(symbol) + `\b`)
	if err != nil {
		return nil, err
	}
	var matches []Match
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if skipDirs[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		ext := strings.ToLower(filepath.Ext(path))
		switch ext {
		case ".go", ".ts", ".tsx", ".js", ".jsx", ".py", ".rs":
		default:
			return nil
		}
		f, err := os.Open(path)
		if err != nil {
			return nil
		}
		defer f.Close()
		sc := bufio.NewScanner(f)
		lineNum := 0
		for sc.Scan() {
			lineNum++
			txt := sc.Text()
			if re.MatchString(txt) {
				matches = append(matches, Match{
					File: path,
					Line: lineNum,
					Text: strings.TrimSpace(txt),
				})
				if len(matches) >= 200 {
					return filepath.SkipAll
				}
			}
		}
		return nil
	})
	return matches, err
}

func runDiag(root string) {
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err == nil {
		cmd := exec.Command("go", "vet", "./...")
		cmd.Dir = root
		out, err := cmd.CombinedOutput()
		emitJSON(map[string]any{
			"tool":   "go vet",
			"passed": err == nil,
			"output": strings.TrimSpace(string(out)),
		})
		return
	}
	emitJSON(map[string]any{"tool": "none", "passed": true, "output": "no go.mod found"})
}

func emitJSON(v any) {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
}

func printUsage() {
	fmt.Fprintln(os.Stderr, "Usage: code-intel <outline|def|refs|diag> [args]")
}

func fatal(err error) {
	fmt.Fprintf(os.Stderr, "code-intel error: %v\n", err)
	os.Exit(1)
}
