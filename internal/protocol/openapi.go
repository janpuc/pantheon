package protocol

import (
	_ "embed"
	"encoding/json"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"
)

//go:embed api_docs.html
var apiDocsHTML []byte

type apiParamSpec struct {
	Name, Type, Description string
	Required                bool
}

type apiRouteSpec struct {
	OperationID, Tag, Method, Path, Summary string
	Query, Body                             []apiParamSpec
}

var pathParamPattern = regexp.MustCompile(`\{([^}]+)\}`)

// parseParams parses compact parameter descriptors of the form "name[*][|type]|description".
func parseParams(defs ...string) []apiParamSpec {
	out := make([]apiParamSpec, len(defs))
	for i, d := range defs {
		parts := strings.SplitN(d, "|", 3)
		name, req := strings.CutSuffix(parts[0], "*")
		typ, desc := "string", ""
		if len(parts) == 2 {
			desc = parts[1]
		} else if len(parts) == 3 {
			typ, desc = parts[1], parts[2]
		}
		out[i] = apiParamSpec{Name: name, Type: typ, Description: desc, Required: req}
	}
	return out
}

func jsonSchemaObj(typ string) map[string]any {
	return map[string]any{"type": firstNonEmptyStr(typ, "string")}
}

// BuildOpenAPISpec generates an OpenAPI 3.1.0 document directly from registered server routes.
func (s *Server) BuildOpenAPISpec() map[string]any {
	paths, tagSet := make(map[string]map[string]any, len(s.routeSpecs)), make(map[string]bool)
	for _, spec := range s.routeSpecs {
		if spec.Tag != "" {
			tagSet[spec.Tag] = true
		}
		if paths[spec.Path] == nil {
			paths[spec.Path] = make(map[string]any)
		}
		respCT, respType := "application/json", "object"
		if spec.Path == "/api/v1/realtime" {
			respCT, respType = "text/event-stream", "string"
		}
		op := map[string]any{
			"operationId": spec.OperationID, "summary": spec.Summary, "tags": []string{spec.Tag},
			"responses": map[string]any{"200": map[string]any{"description": "Success", "content": map[string]any{respCT: map[string]any{"schema": jsonSchemaObj(respType)}}}},
		}
		var params []map[string]any
		addParam := func(name, in, typ, desc string, req bool) {
			params = append(params, map[string]any{"name": name, "in": in, "required": req, "description": desc, "schema": jsonSchemaObj(typ)})
		}
		for _, m := range pathParamPattern.FindAllStringSubmatch(spec.Path, -1) {
			pname := strings.TrimSuffix(m[1], "...")
			desc := "Path parameter " + pname
			if pname == "id" && strings.HasPrefix(spec.Path, "/api/v1/forge/changes/{id}") {
				desc = "Forge change reference: full ID, <space>#<number>, or a number with space_id"
			}
			addParam(pname, "path", "string", desc, true)
		}
		for _, q := range spec.Query {
			addParam(q.Name, "query", q.Type, q.Description, q.Required)
		}
		if len(params) > 0 {
			op["parameters"] = params
		}
		if len(spec.Body) > 0 {
			props, reqFields := make(map[string]any, len(spec.Body)), []string(nil)
			for _, b := range spec.Body {
				schema := jsonSchemaObj(b.Type)
				schema["description"] = b.Description
				if b.Type == "array" {
					schema["items"] = jsonSchemaObj("string")
				}
				props[b.Name] = schema
				if b.Required {
					reqFields = append(reqFields, b.Name)
				}
			}
			bodySchema := map[string]any{"type": "object", "properties": props}
			if len(reqFields) > 0 {
				bodySchema["required"] = reqFields
			}
			op["requestBody"] = map[string]any{"required": len(reqFields) > 0, "content": map[string]any{"application/json": map[string]any{"schema": bodySchema}}}
		}
		paths[spec.Path][strings.ToLower(spec.Method)] = op
	}
	tags := make([]map[string]any, 0, len(tagSet))
	for _, t := range slices.Sorted(maps.Keys(tagSet)) {
		tags = append(tags, map[string]any{"name": t})
	}
	return map[string]any{
		"openapi":    "3.1.0",
		"info":       map[string]any{"title": "Pantheon API", "version": firstNonEmptyStr(s.Version, "dev"), "description": "Self-hosted Kubernetes AI operating system HTTP API."},
		"servers":    []map[string]any{{"url": "/"}},
		"security":   []map[string]any{{"bearerAuth": []string{}}},
		"components": map[string]any{"securitySchemes": map[string]any{"bearerAuth": map[string]any{"type": "http", "scheme": "bearer"}}},
		"tags":       tags,
		"paths":      paths,
	}
}

func (s *Server) handleOpenAPISpec(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(s.BuildOpenAPISpec())
}

func (s *Server) handleAPIDocsHTML(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = w.Write(apiDocsHTML)
}
