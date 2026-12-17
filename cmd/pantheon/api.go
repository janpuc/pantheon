package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

const openAPICacheTTL = 10 * time.Minute

type openAPIDoc struct {
	OpenAPI string                                 `json:"openapi"`
	Info    struct{ Title, Version string }        `json:"info"`
	Paths   map[string]map[string]openAPIOperation `json:"paths"`
}

type openAPIOperation struct {
	OperationID string              `json:"operationId"`
	Summary     string              `json:"summary"`
	Tags        []string            `json:"tags"`
	Parameters  []openAPIParameter  `json:"parameters"`
	RequestBody *openAPIRequestBody `json:"requestBody"`
}

type openAPIParameter struct {
	Name        string        `json:"name"`
	In          string        `json:"in"`
	Required    bool          `json:"required"`
	Description string        `json:"description"`
	Schema      openAPISchema `json:"schema"`
}

type openAPIRequestBody struct {
	Required bool `json:"required"`
	Content  map[string]struct {
		Schema openAPISchema `json:"schema"`
	} `json:"content"`
}

type openAPISchema struct {
	Type        string                   `json:"type"`
	Description string                   `json:"description"`
	Required    []string                 `json:"required"`
	Properties  map[string]openAPISchema `json:"properties"`
}

type resolvedOp struct {
	Resource, Action, OperationID, Method, Path, Summary string
	PathParams, QueryParams                              []openAPIParameter
	BodyProps                                            map[string]openAPISchema
	BodyReq                                              map[string]bool
}

type opFlagToken struct {
	Name, Value string
	HasVal      bool
}

type apiInvocation struct {
	Positional, RawFields, TypedFields, Headers          []string
	OpFlags                                              []opFlagToken
	Method, InputFile                                    string
	ExplicitMeth, RawOutput, DryRun, Refresh, List, Help bool
}

var openAPIPathParamRe = regexp.MustCompile(`\{([^}]+)\}`)

const forgeChangesPath = "/api/v1/forge/changes"

func runAPI(client *apiClient, args []string) {
	inv, err := parseAPIInvocation(args)
	if err != nil {
		fatal(err)
	}
	if err := executeOpenAPI(client, inv, os.Stdin, os.Stdout, isTTY(os.Stdout), defaultOpenAPICacheDir()); err != nil {
		fatal(err)
	}
}

func isHTTPMethod(s string) bool {
	switch strings.ToUpper(strings.TrimSpace(s)) {
	case http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodHead, http.MethodOptions:
		return true
	}
	return false
}

func normalizeAPIPath(raw string) string {
	p := strings.TrimSpace(raw)
	if p == "" {
		return "/api/v1/openapi.json"
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	if !(strings.HasPrefix(p, "/api/") || strings.HasPrefix(p, "/preview/") || strings.HasPrefix(p, "/mcp") || p == "/healthz" || p == "/readyz" || p == "/metrics") {
		p = "/api/v1" + p
	}
	if rest, ok := strings.CutPrefix(p, forgeChangesPath+"/"); ok {
		end := strings.IndexAny(rest, "/?")
		if end < 0 {
			end = len(rest)
		}
		p = forgeChangesPath + "/" + strings.ReplaceAll(rest[:end], "#", "%23") + rest[end:]
	}
	return p
}

func parseAPIInvocation(args []string) (apiInvocation, error) {
	var inv apiInvocation
	valSpecs := []struct {
		names []string
		hint  string
		set   func(string)
	}{
		{[]string{"-X", "--method"}, "an HTTP method", func(v string) { inv.Method, inv.ExplicitMeth = strings.ToUpper(strings.TrimSpace(v)), true }},
		{[]string{"-f", "--raw-field"}, "key=value", func(v string) { inv.RawFields = append(inv.RawFields, v) }},
		{[]string{"-F", "--field"}, "key=value", func(v string) { inv.TypedFields = append(inv.TypedFields, v) }},
		{[]string{"--input"}, "a file path or -", func(v string) { inv.InputFile = v }},
		{[]string{"-H", "--header"}, "'Name: Value'", func(v string) { inv.Headers = append(inv.Headers, v) }},
	}
	boolFlags := map[string]*bool{
		"-h": &inv.Help, "--help": &inv.Help, "-l": &inv.List, "--list": &inv.List,
		"--raw": &inv.RawOutput, "--dry-run": &inv.DryRun, "--refresh": &inv.Refresh,
	}

	for i := 0; i < len(args); i++ {
		a := args[i]
		if bp, ok := boolFlags[a]; ok {
			*bp = true
			continue
		}
		matched := false
		for _, sp := range valSpecs {
			for _, name := range sp.names {
				if a == name {
					if i+1 >= len(args) {
						return inv, fmt.Errorf("%s requires %s", a, sp.hint)
					}
					i++
					sp.set(args[i])
					matched = true
					break
				}
				if v, ok := strings.CutPrefix(a, name+"="); ok {
					sp.set(v)
					matched = true
					break
				}
			}
			if matched {
				break
			}
		}
		if matched {
			continue
		}
		switch {
		case strings.HasPrefix(a, "--") && len(a) > 2:
			body := a[2:]
			if k, v, ok := strings.Cut(body, "="); ok {
				inv.OpFlags = append(inv.OpFlags, opFlagToken{Name: k, HasVal: true, Value: v})
			} else if i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
				i++
				inv.OpFlags = append(inv.OpFlags, opFlagToken{Name: body, HasVal: true, Value: args[i]})
			} else {
				inv.OpFlags = append(inv.OpFlags, opFlagToken{Name: body})
			}
		case strings.HasPrefix(a, "-") && a != "-":
			return inv, fmt.Errorf("unknown flag %q (run 'pantheon api --help')", a)
		default:
			inv.Positional = append(inv.Positional, a)
		}
	}
	return inv, nil
}

func defaultOpenAPICacheDir() string {
	if xdg := strings.TrimSpace(os.Getenv("XDG_CACHE_HOME")); xdg != "" {
		return filepath.Join(xdg, "pantheon")
	}
	if dir, err := os.UserCacheDir(); err == nil && dir != "" {
		return filepath.Join(dir, "pantheon")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".cache", "pantheon")
}

func openAPICacheFile(cacheDir, baseURL string) string {
	sum := sha256.Sum256([]byte(strings.TrimRight(baseURL, "/")))
	return filepath.Join(cacheDir, "openapi-"+hex.EncodeToString(sum[:8])+".json")
}

func loadOpenAPIDoc(client *apiClient, cacheDir string, refresh bool) (*openAPIDoc, error) {
	var cachePath string
	if cacheDir != "" {
		cachePath = openAPICacheFile(cacheDir, client.baseURL)
		if !refresh {
			if st, err := os.Stat(cachePath); err == nil && time.Since(st.ModTime()) < openAPICacheTTL {
				if raw, err := os.ReadFile(cachePath); err == nil {
					var doc openAPIDoc
					if json.Unmarshal(raw, &doc) == nil && len(doc.Paths) > 0 {
						return &doc, nil
					}
				}
			}
		}
	}
	raw, err := client.doRaw(http.MethodGet, client.baseURL+"/api/v1/openapi.json", nil, "", nil, 8<<20)
	if err != nil {
		return nil, fmt.Errorf("fetching /api/v1/openapi.json: %w", err)
	}
	var doc openAPIDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("invalid OpenAPI JSON: %w", err)
	}
	if cachePath != "" {
		_ = os.MkdirAll(cacheDir, 0o755)
		_ = os.WriteFile(cachePath, raw, 0o600)
	}
	return &doc, nil
}

func indexOpenAPIOperations(doc *openAPIDoc) []resolvedOp {
	var ops []resolvedOp
	for p, methods := range doc.Paths {
		for m, def := range methods {
			res, act, ok := strings.Cut(def.OperationID, ".")
			if !ok {
				res, act = "api", strings.ToLower(m)
				if len(def.Tags) > 0 {
					res = def.Tags[0]
				}
			}
			op := resolvedOp{
				Resource: res, Action: act, OperationID: def.OperationID, Method: strings.ToUpper(m),
				Path: p, Summary: def.Summary, BodyProps: make(map[string]openAPISchema), BodyReq: make(map[string]bool),
			}
			for _, prm := range def.Parameters {
				if prm.In == "path" {
					op.PathParams = append(op.PathParams, prm)
				} else if prm.In == "query" {
					op.QueryParams = append(op.QueryParams, prm)
				}
			}
			if len(op.PathParams) > 1 {
				order := make(map[string]int)
				for idx, match := range openAPIPathParamRe.FindAllStringSubmatch(p, -1) {
					order[strings.TrimSuffix(match[1], "...")] = idx
				}
				sort.Slice(op.PathParams, func(i, j int) bool { return order[op.PathParams[i].Name] < order[op.PathParams[j].Name] })
			}
			if def.RequestBody != nil {
				if ct, ok := def.RequestBody.Content["application/json"]; ok {
					maps.Copy(op.BodyProps, ct.Schema.Properties)
					for _, r := range ct.Schema.Required {
						op.BodyReq[r] = true
					}
				}
			}
			ops = append(ops, op)
		}
	}
	sort.Slice(ops, func(i, j int) bool {
		if ops[i].Resource != ops[j].Resource {
			return ops[i].Resource < ops[j].Resource
		}
		return ops[i].Action < ops[j].Action
	})
	return ops
}

func isRawPathMode(inv apiInvocation) bool {
	if inv.List || len(inv.Positional) == 0 {
		return false
	}
	first := inv.Positional[0]
	return strings.HasPrefix(first, "/") || inv.ExplicitMeth || (len(inv.Positional) >= 2 && isHTTPMethod(first)) || strings.Contains(first, "/")
}

func executeOpenAPI(client *apiClient, inv apiInvocation, stdin io.Reader, stdout io.Writer, prettyTTY bool, cacheDir string) error {
	if inv.Help && len(inv.Positional) == 0 {
		printAPIHelpTo(stdout)
		return nil
	}
	if isRawPathMode(inv) {
		return executeRawPath(client, inv, stdin, stdout, prettyTTY)
	}
	doc, err := loadOpenAPIDoc(client, cacheDir, inv.Refresh)
	if err != nil {
		return err
	}
	ops := indexOpenAPIOperations(doc)
	if len(inv.Positional) == 0 || inv.List {
		return renderOperationCatalog(ops, stdout, prettyTTY && !inv.RawOutput)
	}
	if strings.EqualFold(inv.Positional[0], "describe") {
		if len(inv.Positional) < 2 {
			return fmt.Errorf("usage: pantheon api describe <resource> [action]")
		}
		act := ""
		if len(inv.Positional) >= 3 {
			act = inv.Positional[2]
		}
		op, ok := findOperation(ops, inv.Positional[1], act)
		if !ok {
			return fmt.Errorf("operation %q not found (run 'pantheon api' to list operations)", strings.TrimSpace(inv.Positional[1]+" "+act))
		}
		renderOperationHelp(op, stdout)
		return nil
	}
	resource := inv.Positional[0]
	var resOps []resolvedOp
	for _, op := range ops {
		if op.Resource == resource {
			resOps = append(resOps, op)
		}
	}
	if len(resOps) == 0 {
		return fmt.Errorf("unknown resource %q (run 'pantheon api' to list operations, or pass a path like '/api/v1/...')", resource)
	}
	if len(inv.Positional) == 1 {
		if len(resOps) == 1 && resOps[0].Method == http.MethodGet && len(resOps[0].PathParams) == 0 {
			if inv.Help {
				renderOperationHelp(resOps[0], stdout)
				return nil
			}
			return executeResolvedOp(client, resOps[0], nil, inv, stdin, stdout, prettyTTY)
		}
		return renderResourceActions(resource, resOps, stdout, prettyTTY && !inv.RawOutput)
	}
	op, ok := findOperation(resOps, resource, inv.Positional[1])
	if !ok {
		return fmt.Errorf("unknown action %q for resource %q (run 'pantheon api %s' to list actions)", inv.Positional[1], resource, resource)
	}
	if inv.Help {
		renderOperationHelp(op, stdout)
		return nil
	}
	return executeResolvedOp(client, op, inv.Positional[2:], inv, stdin, stdout, prettyTTY)
}

func findOperation(ops []resolvedOp, resource, action string) (resolvedOp, bool) {
	var matches []resolvedOp
	for _, op := range ops {
		if op.Resource == resource && (action == "" || op.Action == action) {
			matches = append(matches, op)
		}
	}
	if (action == "" && len(matches) == 1) || (action != "" && len(matches) > 0) {
		return matches[0], true
	}
	return resolvedOp{}, false
}

func encodeRequestBody(inputFile string, bodyMap map[string]any, stdin io.Reader) ([]byte, string, error) {
	if inputFile == "-" {
		b, err := io.ReadAll(io.LimitReader(stdin, 16<<20))
		return b, "application/json", err
	}
	if inputFile != "" {
		b, err := os.ReadFile(inputFile)
		return b, "application/json", err
	}
	if len(bodyMap) == 0 {
		return nil, "", nil
	}
	b, err := json.Marshal(bodyMap)
	return b, "application/json", err
}

func applyUnmatchedOpFlag(bodyMap map[string]any, tok opFlagToken) {
	key := strings.ReplaceAll(tok.Name, "-", "_")
	if !tok.HasVal {
		bodyMap[key] = true
	} else {
		bodyMap[key] = parseTypedJSONValue(tok.Value)
	}
}

func executeResolvedOp(client *apiClient, op resolvedOp, pathArgs []string, inv apiInvocation, stdin io.Reader, stdout io.Writer, prettyTTY bool) error {
	queryIndex := make(map[string]openAPIParameter, len(op.QueryParams))
	for _, q := range op.QueryParams {
		queryIndex[normalizeFieldKey(q.Name)] = q
	}
	bodyIndex := make(map[string]string, len(op.BodyProps))
	for k := range op.BodyProps {
		bodyIndex[normalizeFieldKey(k)] = k
	}
	resolvedFlags := make([]opFlagToken, len(inv.OpFlags))
	for i, tok := range inv.OpFlags {
		norm := normalizeFieldKey(tok.Name)
		qp, isQ := queryIndex[norm]
		bk, isB := bodyIndex[norm]
		if ((isQ && qp.Schema.Type == "boolean") || (isB && op.BodyProps[bk].Type == "boolean")) && tok.HasVal {
			if _, err := strconv.ParseBool(strings.TrimSpace(tok.Value)); err != nil && len(pathArgs) < len(op.PathParams) {
				pathArgs = append(pathArgs, tok.Value)
				tok.HasVal, tok.Value = false, ""
			}
		}
		resolvedFlags[i] = tok
	}
	resolvedPath := op.Path
	for idx, pp := range op.PathParams {
		if idx < len(pathArgs) {
			resolvedPath = strings.Replace(resolvedPath, "{"+pp.Name+"}", url.PathEscape(pathArgs[idx]), 1)
		} else if !inv.DryRun {
			return fmt.Errorf("missing required path argument <%s> (run 'pantheon api %s %s --help')", pp.Name, op.Resource, op.Action)
		}
	}
	queryVals, bodyMap := url.Values{}, make(map[string]any)
	for _, tok := range resolvedFlags {
		norm := normalizeFieldKey(tok.Name)
		if qp, ok := queryIndex[norm]; ok {
			val := tok.Value
			if !tok.HasVal && qp.Schema.Type == "boolean" {
				val = "true"
			}
			queryVals.Set(qp.Name, val)
		} else if bodyKey, ok := bodyIndex[norm]; ok {
			val, err := coerceFlagValue(tok, op.BodyProps[bodyKey].Type)
			if err != nil {
				return fmt.Errorf("invalid --%s: %w", tok.Name, err)
			}
			bodyMap[bodyKey] = val
		} else {
			applyUnmatchedOpFlag(bodyMap, tok)
		}
	}
	if err := applyManualFields(bodyMap, inv.RawFields, inv.TypedFields); err != nil {
		return err
	}
	reqBody, contentType, err := encodeRequestBody(inv.InputFile, bodyMap, stdin)
	if err != nil {
		return err
	}
	fullURL := client.baseURL + resolvedPath
	if enc := queryVals.Encode(); enc != "" {
		fullURL += "?" + enc
	}
	return sendOrDryRun(client, op.Method, fullURL, reqBody, contentType, inv, stdout, prettyTTY)
}

func executeRawPath(client *apiClient, inv apiInvocation, stdin io.Reader, stdout io.Writer, prettyTTY bool) error {
	method, pathArg := inv.Method, inv.Positional[0]
	if len(inv.Positional) >= 2 && isHTTPMethod(inv.Positional[0]) && !inv.ExplicitMeth {
		method, inv.ExplicitMeth, pathArg = strings.ToUpper(inv.Positional[0]), true, inv.Positional[1]
	}
	bodyMap := make(map[string]any)
	if err := applyManualFields(bodyMap, inv.RawFields, inv.TypedFields); err != nil {
		return err
	}
	for _, tok := range inv.OpFlags {
		applyUnmatchedOpFlag(bodyMap, tok)
	}
	reqBody, contentType, err := encodeRequestBody(inv.InputFile, bodyMap, stdin)
	if err != nil {
		return err
	}
	if !inv.ExplicitMeth {
		method = http.MethodGet
		if len(reqBody) > 0 {
			method = http.MethodPost
		}
	}
	return sendOrDryRun(client, method, client.baseURL+normalizeAPIPath(pathArg), reqBody, contentType, inv, stdout, prettyTTY)
}

func sendOrDryRun(client *apiClient, method, fullURL string, reqBody []byte, contentType string, inv apiInvocation, stdout io.Writer, prettyTTY bool) error {
	if inv.DryRun {
		fmt.Fprintf(stdout, "%s %s\n", method, fullURL)
		if contentType != "" {
			fmt.Fprintf(stdout, "Content-Type: %s\n", contentType)
		}
		if client.token != "" {
			fmt.Fprintln(stdout, "Authorization: Bearer <redacted>")
		}
		if len(reqBody) > 0 {
			var buf bytes.Buffer
			if json.Indent(&buf, reqBody, "", "  ") == nil {
				fmt.Fprintf(stdout, "\n%s\n", buf.String())
			} else {
				fmt.Fprintf(stdout, "\n%s\n", string(reqBody))
			}
		}
		return nil
	}
	raw, err := client.doRaw(method, fullURL, reqBody, contentType, inv.Headers, 16<<20)
	if err != nil || len(raw) == 0 {
		return err
	}
	if inv.RawOutput {
		_, err = stdout.Write(raw)
		return err
	}
	if u, err := url.Parse(fullURL); err == nil && (u.Path == forgeChangesPath || strings.HasPrefix(u.Path, forgeChangesPath+"/")) {
		raw = omitForgeShortID(raw)
	}
	if trimmed := bytes.TrimSpace(raw); json.Valid(trimmed) {
		var buf bytes.Buffer
		if (prettyTTY && json.Indent(&buf, trimmed, "", "  ") == nil) || (!prettyTTY && json.Compact(&buf, trimmed) == nil) {
			_, err = fmt.Fprintln(stdout, buf.String())
			return err
		}
	}
	if _, err = stdout.Write(raw); err == nil && raw[len(raw)-1] != '\n' {
		_, err = fmt.Fprintln(stdout)
	}
	return err
}

// omitForgeShortID hides the deprecated field from formatted CLI output without changing raw API JSON.
func omitForgeShortID(raw []byte) []byte {
	type fields = map[string]json.RawMessage
	var payload fields
	if json.Unmarshal(raw, &payload) != nil {
		return raw
	}
	switch {
	case payload["short_id"] != nil:
		delete(payload, "short_id")
	case payload["change"] != nil:
		var change fields
		if json.Unmarshal(payload["change"], &change) != nil || change["short_id"] == nil {
			return raw
		}
		delete(change, "short_id")
		payload["change"], _ = json.Marshal(change)
	case payload["changes"] != nil:
		var changes []fields
		if json.Unmarshal(payload["changes"], &changes) != nil || len(changes) == 0 {
			return raw
		}
		for _, change := range changes {
			delete(change, "short_id")
		}
		payload["changes"], _ = json.Marshal(changes)
	default:
		return raw
	}
	out, err := json.Marshal(payload)
	if err != nil {
		return raw
	}
	return out
}

func renderOperationCatalog(ops []resolvedOp, stdout io.Writer, human bool) error {
	if !human {
		out := make([]map[string]string, len(ops))
		for i, o := range ops {
			out[i] = map[string]string{"resource": o.Resource, "action": o.Action, "method": o.Method, "path": o.Path, "summary": o.Summary}
		}
		b, err := json.Marshal(map[string]any{"operations": out})
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(stdout, string(b))
		return err
	}
	curRes := ""
	for _, op := range ops {
		if op.Resource != curRes {
			if curRes != "" {
				fmt.Fprintln(stdout)
			}
			fmt.Fprintln(stdout, op.Resource)
			curRes = op.Resource
		}
		fmt.Fprintf(stdout, "  %-24s  %-6s  %s\n", op.Resource+" "+op.Action, op.Method, op.Summary)
	}
	fmt.Fprintln(stdout, "\nRun 'pantheon api <resource> <action> --help' for flags and examples.")
	return nil
}

func renderResourceActions(resource string, ops []resolvedOp, stdout io.Writer, human bool) error {
	if !human {
		return renderOperationCatalog(ops, stdout, false)
	}
	fmt.Fprintf(stdout, "%s operations:\n", resource)
	for _, op := range ops {
		fmt.Fprintf(stdout, "  %-16s  %-6s  %-34s  %s\n", op.Action, op.Method, op.Path, op.Summary)
	}
	fmt.Fprintf(stdout, "\nRun 'pantheon api %s <action> --help' for flags and examples.\n", resource)
	return nil
}

func renderOperationHelp(op resolvedOp, stdout io.Writer) {
	fmt.Fprintf(stdout, "%s %s (%s %s)\n", op.Resource, op.Action, op.Method, op.Path)
	if op.Summary != "" {
		fmt.Fprintf(stdout, "  %s\n", op.Summary)
	}
	baseCmd := fmt.Sprintf("pantheon api %s %s", op.Resource, op.Action)
	for _, pp := range op.PathParams {
		baseCmd += " <" + pp.Name + ">"
	}
	usageLine := baseCmd
	if len(op.QueryParams) > 0 || len(op.BodyProps) > 0 {
		usageLine += " [flags]"
	}
	fmt.Fprintf(stdout, "\nUsage:\n  %s\n", usageLine)
	if len(op.PathParams) > 0 {
		fmt.Fprintln(stdout, "\nPositional Arguments:")
		for _, pp := range op.PathParams {
			fmt.Fprintf(stdout, "  <%-12s>  %s\n", pp.Name, pp.Description)
		}
	}
	printFlag := func(name, typ, desc string, req bool) {
		if typ == "" {
			typ = "string"
		}
		suffix := ""
		if req {
			suffix = " (required)"
		}
		fmt.Fprintf(stdout, "  --%-20s  %-8s  %s%s\n", strings.ReplaceAll(name, "_", "-"), typ, desc, suffix)
	}
	if len(op.QueryParams) > 0 {
		fmt.Fprintln(stdout, "\nQuery Flags:")
		for _, qp := range op.QueryParams {
			printFlag(qp.Name, qp.Schema.Type, qp.Description, qp.Required)
		}
	}
	keys := slices.Sorted(maps.Keys(op.BodyProps))
	if len(keys) > 0 {
		fmt.Fprintln(stdout, "\nBody Flags:")
		for _, k := range keys {
			printFlag(k, op.BodyProps[k].Type, op.BodyProps[k].Description, op.BodyReq[k])
		}
	}
	ex, shown := baseCmd, 0
	for _, k := range keys {
		if shown < 2 && (len(op.BodyReq) == 0 || op.BodyReq[k]) {
			ex += exampleFlag(k, op.BodyProps[k].Type)
			shown++
		}
	}
	if shown == 0 && len(keys) > 0 {
		ex += exampleFlag(keys[0], op.BodyProps[keys[0]].Type)
	}
	fmt.Fprintf(stdout, "\nExample:\n  %s\n", ex)
}

func exampleFlag(name, typ string) string {
	flagName := strings.ReplaceAll(name, "_", "-")
	switch typ {
	case "boolean":
		return " --" + flagName
	case "integer", "number":
		return " --" + flagName + " 1"
	default:
		return fmt.Sprintf(` --%s "value"`, flagName)
	}
}

func normalizeFieldKey(s string) string {
	return strings.ToLower(strings.ReplaceAll(strings.TrimSpace(s), "-", "_"))
}

func coerceFlagValue(tok opFlagToken, typ string) (any, error) {
	v := strings.TrimSpace(tok.Value)
	switch typ {
	case "boolean":
		if !tok.HasVal {
			return true, nil
		}
		b, err := strconv.ParseBool(v)
		if err != nil {
			return nil, fmt.Errorf("expected boolean (true or false), got %q", tok.Value)
		}
		return b, nil
	case "integer":
		if !tok.HasVal {
			return nil, fmt.Errorf("expected integer value")
		}
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("expected integer, got %q", tok.Value)
		}
		return n, nil
	case "number":
		if !tok.HasVal {
			return nil, fmt.Errorf("expected number value")
		}
		f, err := strconv.ParseFloat(v, 64)
		if err != nil {
			return nil, fmt.Errorf("expected number, got %q", tok.Value)
		}
		return f, nil
	case "object":
		var obj map[string]any
		if !tok.HasVal || json.Unmarshal([]byte(v), &obj) != nil || obj == nil {
			return nil, fmt.Errorf("expected JSON object, got %q", tok.Value)
		}
		return obj, nil
	case "array":
		if !tok.HasVal {
			return []string{}, nil
		}
		if strings.HasPrefix(v, "[") {
			var arr any
			if json.Unmarshal([]byte(v), &arr) == nil {
				return arr, nil
			}
		}
		var out []string
		for p := range strings.SplitSeq(v, ",") {
			if s := strings.TrimSpace(p); s != "" {
				out = append(out, s)
			}
		}
		return out, nil
	default:
		if !tok.HasVal {
			return nil, fmt.Errorf("expected string value")
		}
		return tok.Value, nil
	}
}

func applyManualFields(payload map[string]any, rawFields, typedFields []string) error {
	apply := func(fields []string, flagName string, parse func(string) (any, error)) error {
		for _, kv := range fields {
			k, v, ok := strings.Cut(kv, "=")
			if !ok || strings.TrimSpace(k) == "" {
				return fmt.Errorf("invalid %s field %q (expected key=value)", flagName, kv)
			}
			val, err := parse(v)
			if err != nil {
				return err
			}
			payload[k] = val
		}
		return nil
	}
	if err := apply(rawFields, "-f", func(v string) (any, error) {
		if strings.HasPrefix(v, "@") && len(v) > 1 {
			b, err := os.ReadFile(v[1:])
			return string(b), err
		}
		return v, nil
	}); err != nil {
		return err
	}
	return apply(typedFields, "-F", func(v string) (any, error) { return parseTypedJSONValue(v), nil })
}

func parseTypedJSONValue(raw string) any {
	var parsed any
	if json.Unmarshal([]byte(strings.TrimSpace(raw)), &parsed) == nil {
		return parsed
	}
	return raw
}

func printAPIHelpTo(w io.Writer) {
	fmt.Fprint(w, `Call any Pantheon API operation dynamically from OpenAPI 3.1.

Usage:
  pantheon api                              List grouped operations from OpenAPI 3.1
  pantheon api <resource>                   List actions under a resource (or run single-action GET)
  pantheon api <resource> <action> [args]   Invoke an operation with positional args and typed --flags
  pantheon api describe <resource> <action> Inspect method, path, params, and typed flags
  pantheon api [METHOD] </path> [flags]     Raw path fallback (auto-prefixes /api/v1/)

Flags:
  --list, -l            List all operations grouped by resource
  --refresh             Bypass 10-minute OpenAPI schema cache
  --dry-run             Print exact HTTP method, URL, and JSON body without sending
  --input file|-        Read raw JSON request body from file or stdin (-)
  -X, --method METHOD   Explicit HTTP method for raw path calls
  -f, --raw-field k=v   Add a string JSON field (supports k=@file)
  -F, --field k=val     Add a typed JSON field (bool, number, null, JSON, or string)
  -H, --header k:v      Add a custom HTTP header
  --raw                 Print raw response bytes without JSON formatting

Examples:
  pantheon api
  pantheon api status
  pantheon api projects create --id demo --name "Demo App"
  pantheon api inbox decide <id> --choice approve --ship-pr
  pantheon api POST /sparks -f idea="Build a CLI" -F auto_build=true
`)
}
