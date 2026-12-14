package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const openAPICacheTTL = 10 * time.Minute

type openAPIDoc struct {
	OpenAPI string                                `json:"openapi"`
	Info    struct {
		Title   string `json:"title"`
		Version string `json:"version"`
	} `json:"info"`
	Paths map[string]map[string]openAPIOperation `json:"paths"`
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
	Resource    string
	Action      string
	OperationID string
	Method      string
	Path        string
	Summary     string
	PathParams  []openAPIParameter
	QueryParams []openAPIParameter
	BodyProps   map[string]openAPISchema
	BodyReq     map[string]bool
}

type opFlagToken struct {
	Name   string
	HasVal bool
	Value  string
}

type apiInvocation struct {
	Positional   []string
	OpFlags      []opFlagToken
	Method       string
	ExplicitMeth bool
	RawFields    []string
	TypedFields  []string
	Headers      []string
	InputFile    string
	RawOutput    bool
	DryRun       bool
	Refresh      bool
	List         bool
	Help         bool
}

var openAPIPathParamRe = regexp.MustCompile(`\{([^}]+)\}`)

func runAPI(client *apiClient, args []string) {
	inv, err := parseAPIInvocation(args)
	if err != nil {
		fatal(err)
	}
	if err := executeOpenAPI(client, inv, os.Stdin, os.Stdout, isStdoutTTY(), defaultOpenAPICacheDir()); err != nil {
		fatal(err)
	}
}

func isHTTPMethod(s string) bool {
	switch strings.ToUpper(strings.TrimSpace(s)) {
	case http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodHead, http.MethodOptions:
		return true
	default:
		return false
	}
}

func normalizeAPIPath(raw string) string {
	p := strings.TrimSpace(raw)
	if p == "" {
		return "/api/v1/openapi.json"
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	if strings.HasPrefix(p, "/api/") || p == "/healthz" || p == "/readyz" || p == "/metrics" || strings.HasPrefix(p, "/preview/") || strings.HasPrefix(p, "/mcp") {
		return p
	}
	return "/api/v1" + p
}

func parseAPIInvocation(args []string) (apiInvocation, error) {
	var inv apiInvocation
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-h" || a == "--help":
			inv.Help = true
		case a == "--list" || a == "-l":
			inv.List = true
		case a == "--raw":
			inv.RawOutput = true
		case a == "--dry-run":
			inv.DryRun = true
		case a == "--refresh":
			inv.Refresh = true
		case a == "-X" || a == "--method":
			if i+1 >= len(args) {
				return inv, fmt.Errorf("%s requires an HTTP method", a)
			}
			i++
			inv.Method = strings.ToUpper(strings.TrimSpace(args[i]))
			inv.ExplicitMeth = true
		case strings.HasPrefix(a, "--method="):
			inv.Method = strings.ToUpper(strings.TrimSpace(strings.TrimPrefix(a, "--method=")))
			inv.ExplicitMeth = true
		case a == "-f" || a == "--raw-field":
			if i+1 >= len(args) {
				return inv, fmt.Errorf("%s requires key=value", a)
			}
			i++
			inv.RawFields = append(inv.RawFields, args[i])
		case strings.HasPrefix(a, "-f="):
			inv.RawFields = append(inv.RawFields, strings.TrimPrefix(a, "-f="))
		case strings.HasPrefix(a, "--raw-field="):
			inv.RawFields = append(inv.RawFields, strings.TrimPrefix(a, "--raw-field="))
		case a == "-F" || a == "--field":
			if i+1 >= len(args) {
				return inv, fmt.Errorf("%s requires key=value", a)
			}
			i++
			inv.TypedFields = append(inv.TypedFields, args[i])
		case strings.HasPrefix(a, "-F="):
			inv.TypedFields = append(inv.TypedFields, strings.TrimPrefix(a, "-F="))
		case strings.HasPrefix(a, "--field="):
			inv.TypedFields = append(inv.TypedFields, strings.TrimPrefix(a, "--field="))
		case a == "--input":
			if i+1 >= len(args) {
				return inv, fmt.Errorf("--input requires a file path or -")
			}
			i++
			inv.InputFile = args[i]
		case strings.HasPrefix(a, "--input="):
			inv.InputFile = strings.TrimPrefix(a, "--input=")
		case a == "-H" || a == "--header":
			if i+1 >= len(args) {
				return inv, fmt.Errorf("%s requires 'Name: Value'", a)
			}
			i++
			inv.Headers = append(inv.Headers, args[i])
		case strings.HasPrefix(a, "--header="):
			inv.Headers = append(inv.Headers, strings.TrimPrefix(a, "--header="))
		case strings.HasPrefix(a, "--") && len(a) > 2:
			flagBody := strings.TrimPrefix(a, "--")
			if k, v, ok := strings.Cut(flagBody, "="); ok {
				inv.OpFlags = append(inv.OpFlags, opFlagToken{Name: k, HasVal: true, Value: v})
			} else if i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
				// Provisionally capture next token as value; boolean schema checks decide later if needed.
				i++
				inv.OpFlags = append(inv.OpFlags, opFlagToken{Name: flagBody, HasVal: true, Value: args[i]})
			} else {
				inv.OpFlags = append(inv.OpFlags, opFlagToken{Name: flagBody, HasVal: false})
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
	cachePath := ""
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

	req, err := http.NewRequest(http.MethodGet, client.baseURL+"/api/v1/openapi.json", nil)
	if err != nil {
		return nil, err
	}
	if client.token != "" {
		req.Header.Set("Authorization", "Bearer "+client.token)
	}
	resp, err := client.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("HTTP %d fetching /api/v1/openapi.json: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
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
				if len(def.Tags) > 0 {
					res = def.Tags[0]
				} else {
					res = "api"
				}
				act = strings.ToLower(m)
			}
			op := resolvedOp{
				Resource:    res,
				Action:      act,
				OperationID: def.OperationID,
				Method:      strings.ToUpper(m),
				Path:        p,
				Summary:     def.Summary,
				BodyProps:   make(map[string]openAPISchema),
				BodyReq:     make(map[string]bool),
			}
			for _, prm := range def.Parameters {
				switch prm.In {
				case "path":
					op.PathParams = append(op.PathParams, prm)
				case "query":
					op.QueryParams = append(op.QueryParams, prm)
				}
			}
			// Preserve exact left-to-right path param order from path template.
			if len(op.PathParams) > 1 {
				order := make(map[string]int)
				for idx, match := range openAPIPathParamRe.FindAllStringSubmatch(p, -1) {
					if len(match) >= 2 {
						order[strings.TrimSuffix(match[1], "...")] = idx
					}
				}
				sort.Slice(op.PathParams, func(i, j int) bool {
					return order[op.PathParams[i].Name] < order[op.PathParams[j].Name]
				})
			}
			if def.RequestBody != nil {
				if ct, ok := def.RequestBody.Content["application/json"]; ok {
					for k, v := range ct.Schema.Properties {
						op.BodyProps[k] = v
					}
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
	if inv.List {
		return false
	}
	if len(inv.Positional) == 0 {
		return false
	}
	first := inv.Positional[0]
	if strings.HasPrefix(first, "/") {
		return true
	}
	if inv.ExplicitMeth {
		return true
	}
	if len(inv.Positional) >= 2 && isHTTPMethod(first) {
		return true
	}
	if strings.Contains(first, "/") {
		return true
	}
	return false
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

	// 1. 'pantheon api' or 'pantheon api --list': print grouped operations.
	if len(inv.Positional) == 0 || inv.List {
		return renderOperationCatalog(ops, stdout, prettyTTY && !inv.RawOutput)
	}

	// 2. 'pantheon api describe <resource> <action>'
	if strings.EqualFold(inv.Positional[0], "describe") {
		if len(inv.Positional) < 2 {
			return fmt.Errorf("usage: pantheon api describe <resource> [action]")
		}
		resName := inv.Positional[1]
		actName := ""
		if len(inv.Positional) >= 3 {
			actName = inv.Positional[2]
		}
		op, ok := findOperation(ops, resName, actName)
		if !ok {
			return fmt.Errorf("operation %q not found (run 'pantheon api' to list operations)", strings.TrimSpace(resName+" "+actName))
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

	// 3. 'pantheon api <resource>'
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

	// 4. 'pantheon api <resource> <action> [path-args...] [--flag value]'
	action := inv.Positional[1]
	op, ok := findOperation(resOps, resource, action)
	if !ok {
		return fmt.Errorf("unknown action %q for resource %q (run 'pantheon api %s' to list actions)", action, resource, resource)
	}
	if inv.Help {
		renderOperationHelp(op, stdout)
		return nil
	}
	return executeResolvedOp(client, op, inv.Positional[2:], inv, stdin, stdout, prettyTTY)
}

func findOperation(ops []resolvedOp, resource, action string) (resolvedOp, bool) {
	if action == "" {
		var matches []resolvedOp
		for _, op := range ops {
			if op.Resource == resource {
				matches = append(matches, op)
			}
		}
		if len(matches) == 1 {
			return matches[0], true
		}
		return resolvedOp{}, false
	}
	for _, op := range ops {
		if op.Resource == resource && op.Action == action {
			return op, true
		}
	}
	return resolvedOp{}, false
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

	// If a bare boolean flag appeared right before a positional path argument (e.g. '--draft task-42'),
	// recover the non-boolean token back into pathArgs cleanly.
	resolvedFlags := make([]opFlagToken, 0, len(inv.OpFlags))
	for _, tok := range inv.OpFlags {
		norm := normalizeFieldKey(tok.Name)
		isBool := false
		if qp, ok := queryIndex[norm]; ok && qp.Schema.Type == "boolean" {
			isBool = true
		} else if bk, ok := bodyIndex[norm]; ok && op.BodyProps[bk].Type == "boolean" {
			isBool = true
		}
		if isBool && tok.HasVal {
			if _, err := strconv.ParseBool(strings.TrimSpace(tok.Value)); err != nil && len(pathArgs) < len(op.PathParams) {
				pathArgs = append(pathArgs, tok.Value)
				tok.HasVal = false
				tok.Value = ""
			}
		}
		resolvedFlags = append(resolvedFlags, tok)
	}

	resolvedPath := op.Path
	for idx, pp := range op.PathParams {
		if idx < len(pathArgs) {
			resolvedPath = strings.Replace(resolvedPath, "{"+pp.Name+"}", url.PathEscape(pathArgs[idx]), 1)
		} else if inv.DryRun {
			// Keep {id} placeholder visible during --dry-run preview.
			continue
		} else {
			return fmt.Errorf("missing required path argument <%s> (run 'pantheon api %s %s --help')", pp.Name, op.Resource, op.Action)
		}
	}

	queryVals := url.Values{}
	bodyMap := make(map[string]any)

	for _, tok := range resolvedFlags {
		norm := normalizeFieldKey(tok.Name)
		if qp, ok := queryIndex[norm]; ok {
			val := tok.Value
			if !tok.HasVal && qp.Schema.Type == "boolean" {
				val = "true"
			}
			queryVals.Set(qp.Name, val)
			continue
		}
		if bodyKey, ok := bodyIndex[norm]; ok {
			schema := op.BodyProps[bodyKey]
			val, err := coerceFlagValue(tok, schema.Type)
			if err != nil {
				return fmt.Errorf("invalid --%s: %w", tok.Name, err)
			}
			bodyMap[bodyKey] = val
			continue
		}
		// Allow arbitrary body flag even if schema is open-ended.
		if !tok.HasVal {
			bodyMap[strings.ReplaceAll(tok.Name, "-", "_")] = true
		} else {
			bodyMap[strings.ReplaceAll(tok.Name, "-", "_")] = parseTypedJSONValue(tok.Value)
		}
	}

	// Merge any explicit -f / -F overrides.
	if err := applyManualFields(bodyMap, inv.RawFields, inv.TypedFields); err != nil {
		return err
	}

	var reqBody []byte
	contentType := ""
	if inv.InputFile != "" {
		var err error
		reqBody, contentType, err = readInputBody(inv.InputFile, stdin)
		if err != nil {
			return err
		}
	} else if len(bodyMap) > 0 {
		var err error
		reqBody, err = json.Marshal(bodyMap)
		if err != nil {
			return err
		}
		contentType = "application/json"
	}

	fullURL := client.baseURL + resolvedPath
	if encoded := queryVals.Encode(); encoded != "" {
		fullURL += "?" + encoded
	}
	return sendOrDryRun(client, op.Method, fullURL, reqBody, contentType, inv, stdout, prettyTTY)
}

func executeRawPath(client *apiClient, inv apiInvocation, stdin io.Reader, stdout io.Writer, prettyTTY bool) error {
	method := inv.Method
	pathArg := ""
	if len(inv.Positional) >= 2 && isHTTPMethod(inv.Positional[0]) && !inv.ExplicitMeth {
		method = strings.ToUpper(inv.Positional[0])
		inv.ExplicitMeth = true
		pathArg = inv.Positional[1]
	} else {
		pathArg = inv.Positional[0]
	}

	bodyMap := make(map[string]any)
	if err := applyManualFields(bodyMap, inv.RawFields, inv.TypedFields); err != nil {
		return err
	}
	for _, tok := range inv.OpFlags {
		key := strings.ReplaceAll(tok.Name, "-", "_")
		if !tok.HasVal {
			bodyMap[key] = true
		} else {
			bodyMap[key] = parseTypedJSONValue(tok.Value)
		}
	}

	var reqBody []byte
	contentType := ""
	if inv.InputFile != "" {
		var err error
		reqBody, contentType, err = readInputBody(inv.InputFile, stdin)
		if err != nil {
			return err
		}
	} else if len(bodyMap) > 0 {
		var err error
		reqBody, err = json.Marshal(bodyMap)
		if err != nil {
			return err
		}
		contentType = "application/json"
	}

	if !inv.ExplicitMeth {
		if len(reqBody) > 0 {
			method = http.MethodPost
		} else {
			method = http.MethodGet
		}
	}
	fullURL := client.baseURL + normalizeAPIPath(pathArg)
	return sendOrDryRun(client, method, fullURL, reqBody, contentType, inv, stdout, prettyTTY)
}

func sendOrDryRun(client *apiClient, method, fullURL string, reqBody []byte, contentType string, inv apiInvocation, stdout io.Writer, prettyTTY bool) error {
	if inv.DryRun {
		_, _ = fmt.Fprintf(stdout, "%s %s\n", method, fullURL)
		if contentType != "" {
			_, _ = fmt.Fprintf(stdout, "Content-Type: %s\n", contentType)
		}
		if client.token != "" {
			_, _ = fmt.Fprintln(stdout, "Authorization: Bearer <redacted>")
		}
		if len(reqBody) > 0 {
			var buf bytes.Buffer
			if json.Indent(&buf, reqBody, "", "  ") == nil {
				_, _ = fmt.Fprintf(stdout, "\n%s\n", buf.String())
			} else {
				_, _ = fmt.Fprintf(stdout, "\n%s\n", string(reqBody))
			}
		}
		return nil
	}

	var bodyReader io.Reader
	if len(reqBody) > 0 {
		bodyReader = bytes.NewReader(reqBody)
	}
	req, err := http.NewRequest(method, fullURL, bodyReader)
	if err != nil {
		return err
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if client.token != "" {
		req.Header.Set("Authorization", "Bearer "+client.token)
	}
	for _, h := range inv.Headers {
		k, v, ok := strings.Cut(h, ":")
		if !ok || strings.TrimSpace(k) == "" {
			return fmt.Errorf("invalid header %q (expected 'Name: Value')", h)
		}
		req.Header.Add(strings.TrimSpace(k), strings.TrimSpace(v))
	}

	resp, err := client.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode >= 300 {
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	if len(raw) == 0 {
		return nil
	}
	if inv.RawOutput {
		_, err = stdout.Write(raw)
		return err
	}
	trimmed := bytes.TrimSpace(raw)
	if json.Valid(trimmed) {
		var buf bytes.Buffer
		if prettyTTY {
			if err := json.Indent(&buf, trimmed, "", "  "); err == nil {
				_, err = fmt.Fprintln(stdout, buf.String())
				return err
			}
		} else {
			if err := json.Compact(&buf, trimmed); err == nil {
				_, err = fmt.Fprintln(stdout, buf.String())
				return err
			}
		}
	}
	_, err = stdout.Write(raw)
	if err == nil && raw[len(raw)-1] != '\n' {
		_, err = fmt.Fprintln(stdout)
	}
	return err
}

func renderOperationCatalog(ops []resolvedOp, stdout io.Writer, human bool) error {
	if !human {
		type item struct {
			Resource string `json:"resource"`
			Action   string `json:"action"`
			Method   string `json:"method"`
			Path     string `json:"path"`
			Summary  string `json:"summary"`
		}
		out := make([]item, 0, len(ops))
		for _, o := range ops {
			out = append(out, item{Resource: o.Resource, Action: o.Action, Method: o.Method, Path: o.Path, Summary: o.Summary})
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
				_, _ = fmt.Fprintln(stdout)
			}
			_, _ = fmt.Fprintf(stdout, "%s\n", op.Resource)
			curRes = op.Resource
		}
		cmd := op.Resource + " " + op.Action
		_, _ = fmt.Fprintf(stdout, "  %-24s  %-6s  %s\n", cmd, op.Method, op.Summary)
	}
	_, _ = fmt.Fprintln(stdout, "\nRun 'pantheon api <resource> <action> --help' for flags and examples.")
	return nil
}

func renderResourceActions(resource string, ops []resolvedOp, stdout io.Writer, human bool) error {
	if !human {
		return renderOperationCatalog(ops, stdout, false)
	}
	_, _ = fmt.Fprintf(stdout, "%s operations:\n", resource)
	for _, op := range ops {
		_, _ = fmt.Fprintf(stdout, "  %-16s  %-6s  %-34s  %s\n", op.Action, op.Method, op.Path, op.Summary)
	}
	_, _ = fmt.Fprintf(stdout, "\nRun 'pantheon api %s <action> --help' for flags and examples.\n", resource)
	return nil
}

func renderOperationHelp(op resolvedOp, stdout io.Writer) {
	_, _ = fmt.Fprintf(stdout, "%s %s (%s %s)\n", op.Resource, op.Action, op.Method, op.Path)
	if op.Summary != "" {
		_, _ = fmt.Fprintf(stdout, "  %s\n", op.Summary)
	}
	usage := fmt.Sprintf("pantheon api %s %s", op.Resource, op.Action)
	for _, pp := range op.PathParams {
		usage += fmt.Sprintf(" <%s>", pp.Name)
	}
	if len(op.QueryParams) > 0 || len(op.BodyProps) > 0 {
		usage += " [flags]"
	}
	_, _ = fmt.Fprintf(stdout, "\nUsage:\n  %s\n", usage)

	if len(op.PathParams) > 0 {
		_, _ = fmt.Fprintln(stdout, "\nPositional Arguments:")
		for _, pp := range op.PathParams {
			_, _ = fmt.Fprintf(stdout, "  <%-12s>  %s\n", pp.Name, pp.Description)
		}
	}
	if len(op.QueryParams) > 0 {
		_, _ = fmt.Fprintln(stdout, "\nQuery Flags:")
		for _, qp := range op.QueryParams {
			req := ""
			if qp.Required {
				req = " (required)"
			}
			_, _ = fmt.Fprintf(stdout, "  --%-20s  %-8s  %s%s\n", strings.ReplaceAll(qp.Name, "_", "-"), nonEmptyType(qp.Schema.Type), qp.Description, req)
		}
	}
	if len(op.BodyProps) > 0 {
		_, _ = fmt.Fprintln(stdout, "\nBody Flags:")
		keys := make([]string, 0, len(op.BodyProps))
		for k := range op.BodyProps {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			sc := op.BodyProps[k]
			req := ""
			if op.BodyReq[k] {
				req = " (required)"
			}
			_, _ = fmt.Fprintf(stdout, "  --%-20s  %-8s  %s%s\n", strings.ReplaceAll(k, "_", "-"), nonEmptyType(sc.Type), sc.Description, req)
		}
	}

	// Build a crisp concrete example.
	ex := fmt.Sprintf("pantheon api %s %s", op.Resource, op.Action)
	for _, pp := range op.PathParams {
		ex += fmt.Sprintf(" <%s>", pp.Name)
	}
	keys := make([]string, 0, len(op.BodyProps))
	for k := range op.BodyProps {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	shown := 0
	for _, k := range keys {
		if shown >= 2 {
			break
		}
		if len(op.BodyReq) > 0 && !op.BodyReq[k] {
			continue
		}
		ex += exampleFlag(k, op.BodyProps[k].Type)
		shown++
	}
	if shown == 0 && len(keys) > 0 {
		ex += exampleFlag(keys[0], op.BodyProps[keys[0]].Type)
	}
	_, _ = fmt.Fprintf(stdout, "\nExample:\n  %s\n", ex)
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

func nonEmptyType(t string) string {
	if t == "" {
		return "string"
	}
	return t
}

func normalizeFieldKey(s string) string {
	return strings.ToLower(strings.ReplaceAll(strings.TrimSpace(s), "-", "_"))
}

func coerceFlagValue(tok opFlagToken, typ string) (any, error) {
	switch typ {
	case "boolean":
		if !tok.HasVal {
			return true, nil
		}
		b, err := strconv.ParseBool(strings.TrimSpace(tok.Value))
		if err != nil {
			return nil, fmt.Errorf("expected boolean (true or false), got %q", tok.Value)
		}
		return b, nil
	case "integer":
		if !tok.HasVal {
			return nil, fmt.Errorf("expected integer value")
		}
		n, err := strconv.ParseInt(strings.TrimSpace(tok.Value), 10, 64)
		if err != nil {
			return nil, fmt.Errorf("expected integer, got %q", tok.Value)
		}
		return n, nil
	case "number":
		if !tok.HasVal {
			return nil, fmt.Errorf("expected number value")
		}
		f, err := strconv.ParseFloat(strings.TrimSpace(tok.Value), 64)
		if err != nil {
			return nil, fmt.Errorf("expected number, got %q", tok.Value)
		}
		return f, nil
	case "array":
		if !tok.HasVal {
			return []string{}, nil
		}
		trimmed := strings.TrimSpace(tok.Value)
		if strings.HasPrefix(trimmed, "[") {
			var arr any
			if err := json.Unmarshal([]byte(trimmed), &arr); err == nil {
				return arr, nil
			}
		}
		parts := strings.Split(trimmed, ",")
		out := make([]string, 0, len(parts))
		for _, p := range parts {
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

func readInputBody(inputFile string, stdin io.Reader) ([]byte, string, error) {
	var data []byte
	var err error
	if inputFile == "-" {
		data, err = io.ReadAll(io.LimitReader(stdin, 16<<20))
	} else {
		data, err = os.ReadFile(inputFile)
	}
	if err != nil {
		return nil, "", err
	}
	return data, "application/json", nil
}

func applyManualFields(payload map[string]any, rawFields, typedFields []string) error {
	for _, kv := range rawFields {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || strings.TrimSpace(k) == "" {
			return fmt.Errorf("invalid -f field %q (expected key=value)", kv)
		}
		if strings.HasPrefix(v, "@") && len(v) > 1 {
			fileBytes, err := os.ReadFile(v[1:])
			if err != nil {
				return err
			}
			v = string(fileBytes)
		}
		payload[k] = v
	}
	for _, kv := range typedFields {
		k, rawVal, ok := strings.Cut(kv, "=")
		if !ok || strings.TrimSpace(k) == "" {
			return fmt.Errorf("invalid -F field %q (expected key=value)", kv)
		}
		payload[k] = parseTypedJSONValue(rawVal)
	}
	return nil
}

func parseTypedJSONValue(raw string) any {
	trimmed := strings.TrimSpace(raw)
	switch trimmed {
	case "true":
		return true
	case "false":
		return false
	case "null":
		return nil
	}
	var parsed any
	if err := json.Unmarshal([]byte(trimmed), &parsed); err == nil {
		return parsed
	}
	return raw
}

func isStdoutTTY() bool {
	fi, err := os.Stdout.Stat()
	if err != nil {
		return false
	}
	return (fi.Mode() & os.ModeCharDevice) != 0
}

func printAPIHelpTo(w io.Writer) {
	_, _ = fmt.Fprint(w, `Call any Pantheon API operation dynamically from OpenAPI 3.1.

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
  pantheon api runs steer <id> --message "Keep it minimal"
  pantheon api inbox ship <id> --draft
  pantheon api harvest set --enabled true
  pantheon api inbox ship --dry-run
  pantheon api POST /inbox/<id>/ship -F draft=true
`)
}
