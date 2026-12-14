package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
)

type apiOptions struct {
	Method       string
	ExplicitMeth bool
	Path         string
	RawFields    []string
	TypedFields  []string
	Headers      []string
	InputFile    string
	RawOutput    bool
	List         bool
	Help         bool
}

type endpointEntry struct {
	Method  string `json:"method"`
	Path    string `json:"path"`
	Summary string `json:"summary"`
}

func runAPI(client *apiClient, args []string) {
	opts, err := parseAPIArgs(args)
	if err != nil {
		fatal(err)
	}
	if opts.Help {
		printAPIHelp()
		return
	}
	if err := executeAPI(client, opts, os.Stdin, os.Stdout, isStdoutTTY()); err != nil {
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
		return "/api/v1/endpoints"
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	if strings.HasPrefix(p, "/api/") || p == "/healthz" || p == "/readyz" || p == "/metrics" || strings.HasPrefix(p, "/preview/") || strings.HasPrefix(p, "/mcp") {
		return p
	}
	return "/api/v1" + p
}

func parseAPIArgs(args []string) (apiOptions, error) {
	var opts apiOptions
	var pos []string

	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-h" || a == "--help":
			opts.Help = true
			return opts, nil
		case a == "--list" || a == "-l":
			opts.List = true
		case a == "--raw":
			opts.RawOutput = true
		case a == "-X" || a == "--method":
			if i+1 >= len(args) {
				return opts, fmt.Errorf("%s requires an HTTP method", a)
			}
			i++
			opts.Method = strings.ToUpper(strings.TrimSpace(args[i]))
			opts.ExplicitMeth = true
		case strings.HasPrefix(a, "--method="):
			opts.Method = strings.ToUpper(strings.TrimSpace(strings.TrimPrefix(a, "--method=")))
			opts.ExplicitMeth = true
		case a == "-f" || a == "--raw-field":
			if i+1 >= len(args) {
				return opts, fmt.Errorf("%s requires key=value", a)
			}
			i++
			opts.RawFields = append(opts.RawFields, args[i])
		case strings.HasPrefix(a, "-f="):
			opts.RawFields = append(opts.RawFields, strings.TrimPrefix(a, "-f="))
		case strings.HasPrefix(a, "--raw-field="):
			opts.RawFields = append(opts.RawFields, strings.TrimPrefix(a, "--raw-field="))
		case a == "-F" || a == "--field":
			if i+1 >= len(args) {
				return opts, fmt.Errorf("%s requires key=value", a)
			}
			i++
			opts.TypedFields = append(opts.TypedFields, args[i])
		case strings.HasPrefix(a, "-F="):
			opts.TypedFields = append(opts.TypedFields, strings.TrimPrefix(a, "-F="))
		case strings.HasPrefix(a, "--field="):
			opts.TypedFields = append(opts.TypedFields, strings.TrimPrefix(a, "--field="))
		case a == "--input":
			if i+1 >= len(args) {
				return opts, fmt.Errorf("--input requires a file path or -")
			}
			i++
			opts.InputFile = args[i]
		case strings.HasPrefix(a, "--input="):
			opts.InputFile = strings.TrimPrefix(a, "--input=")
		case a == "-H" || a == "--header":
			if i+1 >= len(args) {
				return opts, fmt.Errorf("%s requires 'Name: Value'", a)
			}
			i++
			opts.Headers = append(opts.Headers, args[i])
		case strings.HasPrefix(a, "--header="):
			opts.Headers = append(opts.Headers, strings.TrimPrefix(a, "--header="))
		case strings.HasPrefix(a, "-") && a != "-":
			return opts, fmt.Errorf("unknown flag %q (run 'pantheon api --help')", a)
		default:
			pos = append(pos, a)
		}
	}

	if opts.List {
		return opts, nil
	}
	if len(pos) == 0 {
		return opts, fmt.Errorf("usage: pantheon api [METHOD] <path> [-f k=v] [-F k=val] [--input file|-] [--list]")
	}
	if len(pos) >= 2 && isHTTPMethod(pos[0]) && !opts.ExplicitMeth {
		opts.Method = strings.ToUpper(pos[0])
		opts.ExplicitMeth = true
		opts.Path = pos[1]
	} else {
		opts.Path = pos[0]
	}

	hasBody := len(opts.RawFields) > 0 || len(opts.TypedFields) > 0 || opts.InputFile != ""
	if !opts.ExplicitMeth {
		if hasBody {
			opts.Method = http.MethodPost
		} else {
			opts.Method = http.MethodGet
		}
	}
	return opts, nil
}

func buildAPIBody(opts apiOptions, stdin io.Reader) ([]byte, string, error) {
	if opts.InputFile != "" {
		if len(opts.RawFields) > 0 || len(opts.TypedFields) > 0 {
			return nil, "", fmt.Errorf("--input cannot be combined with -f or -F")
		}
		var data []byte
		var err error
		if opts.InputFile == "-" {
			data, err = io.ReadAll(io.LimitReader(stdin, 16<<20))
		} else {
			data, err = os.ReadFile(opts.InputFile)
		}
		if err != nil {
			return nil, "", err
		}
		return data, "application/json", nil
	}
	if len(opts.RawFields) == 0 && len(opts.TypedFields) == 0 {
		return nil, "", nil
	}
	payload := make(map[string]any, len(opts.RawFields)+len(opts.TypedFields))
	for _, kv := range opts.RawFields {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || strings.TrimSpace(k) == "" {
			return nil, "", fmt.Errorf("invalid -f field %q (expected key=value)", kv)
		}
		if strings.HasPrefix(v, "@") && len(v) > 1 {
			fileBytes, err := os.ReadFile(v[1:])
			if err != nil {
				return nil, "", err
			}
			v = string(fileBytes)
		}
		payload[k] = v
	}
	for _, kv := range opts.TypedFields {
		k, rawVal, ok := strings.Cut(kv, "=")
		if !ok || strings.TrimSpace(k) == "" {
			return nil, "", fmt.Errorf("invalid -F field %q (expected key=value)", kv)
		}
		payload[k] = parseTypedJSONValue(rawVal)
	}
	b, err := json.Marshal(payload)
	if err != nil {
		return nil, "", err
	}
	return b, "application/json", nil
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

func executeAPI(client *apiClient, opts apiOptions, stdin io.Reader, stdout io.Writer, prettyTTY bool) error {
	if opts.List {
		var resp struct {
			Endpoints []endpointEntry `json:"endpoints"`
		}
		if err := client.doJSON(http.MethodGet, "/api/v1/endpoints", nil, &resp); err != nil {
			return err
		}
		if opts.RawOutput || !prettyTTY {
			b, err := json.Marshal(resp)
			if err != nil {
				return err
			}
			_, err = fmt.Fprintln(stdout, string(b))
			return err
		}
		maxPath := 24
		for _, ep := range resp.Endpoints {
			if len(ep.Path) > maxPath {
				maxPath = len(ep.Path)
			}
		}
		for _, ep := range resp.Endpoints {
			_, _ = fmt.Fprintf(stdout, "%-6s  %-*s  %s\n", ep.Method, maxPath, ep.Path, ep.Summary)
		}
		return nil
	}

	reqBody, contentType, err := buildAPIBody(opts, stdin)
	if err != nil {
		return err
	}
	fullPath := normalizeAPIPath(opts.Path)
	var bodyReader io.Reader
	if len(reqBody) > 0 {
		bodyReader = bytes.NewReader(reqBody)
	}
	req, err := http.NewRequest(opts.Method, client.baseURL+fullPath, bodyReader)
	if err != nil {
		return err
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if client.token != "" {
		req.Header.Set("Authorization", "Bearer "+client.token)
	}
	for _, h := range opts.Headers {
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
	if opts.RawOutput {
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

func isStdoutTTY() bool {
	fi, err := os.Stdout.Stat()
	if err != nil {
		return false
	}
	return (fi.Mode() & os.ModeCharDevice) != 0
}

func printAPIHelp() {
	fmt.Print(`Call any Pantheon HTTP API endpoint (like gh api).

Usage:
  pantheon api [METHOD] <path> [flags]
  pantheon api --list

Flags:
  --list, -l            List all registered server endpoints from GET /api/v1/endpoints
  -X, --method METHOD   Explicit HTTP method (defaults to GET, or POST when body flags are set)
  -f, --raw-field k=v   Add a string JSON field (use k=@file to read value from file)
  -F, --field k=val     Add a typed JSON field (bool, number, null, JSON array/object, or string)
  --input file|-        Read raw JSON request body from file or stdin (-)
  -H, --header k:v      Add a custom HTTP request header
  --raw                 Print raw response bytes without JSON formatting

Path rules:
  Paths without /api/, /healthz, or /readyz are automatically prefixed with /api/v1/.
  Pretty-prints JSON on a TTY and outputs compact JSON when piped.

Examples:
  pantheon api --list
  pantheon api status
  pantheon api inbox | jq '.cards[].title'
  pantheon api runs -f project_id=demo -f brief="Add health endpoint"
  pantheon api PUT superpowers/harvest -F enabled=true -F min_remaining_pct=40
`)
}
