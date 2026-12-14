package protocol

import (
	"encoding/json"
	"net/http"
	"regexp"
	"sort"
	"strings"
)

type apiParamSpec struct {
	Name        string
	Type        string
	Description string
	Required    bool
}

type apiRouteSpec struct {
	OperationID string
	Tag         string
	Method      string
	Path        string
	Summary     string
	Query       []apiParamSpec
	Body        []apiParamSpec
}

var pathParamPattern = regexp.MustCompile(`\{([^}]+)\}`)

// BuildOpenAPISpec generates a real OpenAPI 3.1.0 document directly from registered server routes.
func (s *Server) BuildOpenAPISpec() map[string]any {
	ver := strings.TrimSpace(s.Version)
	if ver == "" {
		ver = "dev"
	}

	paths := make(map[string]map[string]any, len(s.routeSpecs))
	tagSet := make(map[string]bool)
	var tagNames []string

	for _, spec := range s.routeSpecs {
		if spec.Tag != "" && !tagSet[spec.Tag] {
			tagSet[spec.Tag] = true
			tagNames = append(tagNames, spec.Tag)
		}
		if paths[spec.Path] == nil {
			paths[spec.Path] = make(map[string]any)
		}

		op := map[string]any{
			"operationId": spec.OperationID,
			"summary":     spec.Summary,
			"tags":        []string{spec.Tag},
			"responses": map[string]any{
				"200": map[string]any{
					"description": "Success",
					"content": map[string]any{
						"application/json": map[string]any{
							"schema": map[string]any{"type": "object"},
						},
					},
				},
			},
		}

		var params []map[string]any
		for _, m := range pathParamPattern.FindAllStringSubmatch(spec.Path, -1) {
			if len(m) < 2 {
				continue
			}
			pname := strings.TrimSuffix(m[1], "...")
			params = append(params, map[string]any{
				"name":        pname,
				"in":          "path",
				"required":    true,
				"description": "Path parameter " + pname,
				"schema":      map[string]any{"type": "string"},
			})
		}
		for _, q := range spec.Query {
			typ := q.Type
			if typ == "" {
				typ = "string"
			}
			params = append(params, map[string]any{
				"name":        q.Name,
				"in":          "query",
				"required":    q.Required,
				"description": q.Description,
				"schema":      map[string]any{"type": typ},
			})
		}
		if len(params) > 0 {
			op["parameters"] = params
		}

		if len(spec.Body) > 0 {
			props := make(map[string]any, len(spec.Body))
			var reqFields []string
			for _, b := range spec.Body {
				typ := b.Type
				if typ == "" {
					typ = "string"
				}
				schema := map[string]any{
					"type":        typ,
					"description": b.Description,
				}
				if typ == "array" {
					schema["items"] = map[string]any{"type": "string"}
				}
				props[b.Name] = schema
				if b.Required {
					reqFields = append(reqFields, b.Name)
				}
			}
			bodySchema := map[string]any{
				"type":       "object",
				"properties": props,
			}
			if len(reqFields) > 0 {
				bodySchema["required"] = reqFields
			}
			op["requestBody"] = map[string]any{
				"required": len(reqFields) > 0,
				"content": map[string]any{
					"application/json": map[string]any{
						"schema": bodySchema,
					},
				},
			}
		}

		paths[spec.Path][strings.ToLower(spec.Method)] = op
	}

	sort.Strings(tagNames)
	tags := make([]map[string]any, 0, len(tagNames))
	for _, t := range tagNames {
		tags = append(tags, map[string]any{"name": t})
	}

	return map[string]any{
		"openapi": "3.1.0",
		"info": map[string]any{
			"title":       "Pantheon API",
			"version":     ver,
			"description": "Self-hosted Kubernetes AI operating system HTTP API.",
		},
		"servers": []map[string]any{
			{"url": "/"},
		},
		"security": []map[string]any{
			{"bearerAuth": []string{}},
		},
		"components": map[string]any{
			"securitySchemes": map[string]any{
				"bearerAuth": map[string]any{
					"type":   "http",
					"scheme": "bearer",
				},
			},
		},
		"tags":  tags,
		"paths": paths,
	}
}

func (s *Server) handleOpenAPISpec(w http.ResponseWriter, _ *http.Request) {
	spec := s.BuildOpenAPISpec()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(spec)
}

func (s *Server) handleAPIDocsHTML(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(apiDocsHTML))
}

const apiDocsHTML = `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8" />
<meta name="viewport" content="width=device-width,initial-scale=1" />
<title>Pantheon API Reference</title>
<style>
:root {
  --bg: #0a0b0e;
  --surface: #111319;
  --elevated: #171a22;
  --border: rgba(244,244,246,0.10);
  --text: #f4f4f6;
  --muted: #8b92a1;
  --accent: #22d3ee;
  --warn: #f59e0b;
  --danger: #ef4444;
  --mono: ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, monospace;
  --sans: -apple-system, BlinkMacSystemFont, "Inter", "Segoe UI", Roboto, sans-serif;
}
* { box-sizing: border-box; }
body { margin: 0; background: var(--bg); color: var(--text); font-family: var(--sans); font-size: 14px; line-height: 1.5; }
header { position: sticky; top: 0; z-index: 10; background: rgba(10,11,14,0.92); backdrop-filter: blur(8px); border-bottom: 1px solid var(--border); padding: 14px 20px; display: flex; align-items: center; justify-content: space-between; gap: 16px; flex-wrap: wrap; }
.brand { display: flex; align-items: center; gap: 10px; font-weight: 600; letter-spacing: -0.01em; }
.brand a { color: var(--text); text-decoration: none; }
.ver { font-family: var(--mono); font-size: 12px; color: var(--muted); }
.controls { display: flex; align-items: center; gap: 10px; flex-wrap: wrap; }
input[type="search"], input[type="password"], input[type="text"], textarea {
  background: var(--surface); color: var(--text); border: 1px solid var(--border); border-radius: 6px; padding: 7px 10px; font-size: 13px; font-family: inherit;
}
input:focus, textarea:focus { outline: none; border-color: var(--accent); }
button { background: var(--elevated); color: var(--text); border: 1px solid var(--border); border-radius: 6px; padding: 7px 12px; font-size: 12px; font-weight: 500; cursor: pointer; }
button:hover { border-color: rgba(244,244,246,0.25); }
button.primary { background: var(--accent); color: #061318; border-color: var(--accent); font-weight: 600; }
.layout { display: grid; grid-template-columns: 220px 1fr; max-width: 1280px; margin: 0 auto; min-height: calc(100vh - 60px); }
@media (max-width: 820px) { .layout { grid-template-columns: 1fr; } aside { border-right: none; border-bottom: 1px solid var(--border); } }
aside { border-right: 1px solid var(--border); padding: 16px; }
.nav-item { display: flex; justify-content: space-between; width: 100%; text-align: left; background: transparent; border: none; color: var(--muted); padding: 6px 8px; border-radius: 6px; font-size: 13px; cursor: pointer; }
.nav-item:hover, .nav-item.active { background: var(--surface); color: var(--text); }
.nav-item.active { color: var(--accent); }
main { padding: 20px 24px 64px; }
.auth-box { background: var(--surface); border: 1px solid var(--border); border-radius: 8px; padding: 20px; max-width: 460px; margin: 40px auto; }
.group { margin-bottom: 28px; }
.group h2 { font-size: 15px; font-weight: 600; margin: 0 0 10px; color: var(--text); }
.op { background: var(--surface); border: 1px solid var(--border); border-radius: 8px; margin-bottom: 8px; overflow: hidden; }
.op-head { display: flex; align-items: center; gap: 10px; padding: 10px 14px; cursor: pointer; flex-wrap: wrap; }
.op-head:hover { background: var(--elevated); }
.method { font-family: var(--mono); font-size: 11px; font-weight: 700; min-width: 54px; text-align: center; padding: 2px 6px; border-radius: 4px; border: 1px solid var(--border); }
.m-get { color: var(--accent); border-color: rgba(34,211,238,0.35); }
.m-post { color: #f4f4f6; border-color: rgba(244,244,246,0.28); }
.m-put { color: var(--warn); border-color: rgba(245,158,11,0.35); }
.m-delete { color: var(--danger); border-color: rgba(239,68,68,0.35); }
.op-id { font-family: var(--mono); font-size: 12px; color: var(--accent); }
.op-path { font-family: var(--mono); font-size: 12px; color: var(--muted); }
.op-sum { color: var(--text); font-size: 13px; margin-left: auto; }
.op-body { border-top: 1px solid var(--border); padding: 14px; display: none; background: var(--bg); }
.op.open .op-body { display: block; }
.cli-row { display: flex; align-items: center; justify-content: space-between; gap: 8px; background: var(--surface); border: 1px solid var(--border); border-radius: 6px; padding: 8px 10px; font-family: var(--mono); font-size: 12px; margin-bottom: 12px; overflow-x: auto; }
table { width: 100%; border-collapse: collapse; margin-bottom: 12px; font-size: 12px; }
th, td { text-align: left; padding: 6px 8px; border-bottom: 1px solid var(--border); }
th { color: var(--muted); font-weight: 500; }
.mono { font-family: var(--mono); }
.muted { color: var(--muted); }
pre { background: var(--surface); border: 1px solid var(--border); border-radius: 6px; padding: 10px; overflow-x: auto; font-family: var(--mono); font-size: 12px; margin: 10px 0 0; max-height: 320px; }
.try-grid { display: grid; gap: 8px; margin-top: 10px; }
</style>
</head>
<body>
<header>
  <div class="brand">
    <a href="/">Pantheon</a>
    <span class="muted">API Reference</span>
    <span id="api-ver" class="ver"></span>
  </div>
  <div class="controls">
    <input id="search" type="search" placeholder="Filter operations or paths" />
    <a href="/api/v1/openapi.json" style="color:var(--accent);font-family:var(--mono);font-size:12px;text-decoration:none;">openapi.json</a>
  </div>
</header>
<div class="layout">
  <aside id="nav"></aside>
  <main id="content"><p class="muted">Loading OpenAPI 3.1 specification</p></main>
</div>
<script>
const state = { spec: null, tag: "all", query: "", token: "" };
const esc = (s) => String(s || "").replace(/[&<>"']/g, (c) => ({ "&":"&amp;","<":"&lt;",">":"&gt;",'"':"&quot;","'":"&#39;" }[c]));

function headers() {
  const h = { "Accept": "application/json" };
  if (state.token) h["Authorization"] = "Bearer " + state.token;
  return h;
}

function cliExample(op) {
  const parts = (op.operationId || "").split(".");
  let cmd = parts.length === 2 ? "pantheon api " + parts[0] + " " + parts[1] : "pantheon api " + op.method + " " + op.path;
  for (const p of (op.parameters || [])) {
    if (p.in === "path") cmd += " <" + p.name + ">";
  }
  const props = op.requestBody && op.requestBody.content && op.requestBody.content["application/json"] && op.requestBody.content["application/json"].schema && op.requestBody.content["application/json"].schema.properties || {};
  const keys = Object.keys(props);
  for (const k of keys.slice(0, 2)) {
    const t = props[k].type || "string";
    if (t === "boolean") cmd += " --" + k.replace(/_/g, "-");
    else if (t === "integer" || t === "number") cmd += " --" + k.replace(/_/g, "-") + " 1";
    else cmd += " --" + k.replace(/_/g, "-") + ' "..."';
  }
  return cmd;
}

function collectOps(spec) {
  const ops = [];
  for (const [path, methods] of Object.entries(spec.paths || {})) {
    for (const [m, def] of Object.entries(methods || {})) {
      const tag = (def.tags && def.tags[0]) || "other";
      ops.push({ method: m.toUpperCase(), path, tag, ...def });
    }
  }
  ops.sort((a, b) => a.tag.localeCompare(b.tag) || (a.operationId || a.path).localeCompare(b.operationId || b.path));
  return ops;
}

function render() {
  const spec = state.spec;
  const content = document.getElementById("content");
  const nav = document.getElementById("nav");
  if (!spec) return;
  document.getElementById("api-ver").textContent = "OpenAPI " + (spec.openapi || "3.1.0") + " · " + ((spec.info && spec.info.version) || "");
  const allOps = collectOps(spec);
  const counts = {};
  for (const o of allOps) counts[o.tag] = (counts[o.tag] || 0) + 1;
  const tags = Object.keys(counts).sort();

  nav.innerHTML = ['<button class="nav-item' + (state.tag === "all" ? " active" : "") + '" data-tag="all"><span>All operations</span><span class="mono">' + allOps.length + '</span></button>']
    .concat(tags.map((t) => '<button class="nav-item' + (state.tag === t ? " active" : "") + '" data-tag="' + esc(t) + '"><span>' + esc(t) + '</span><span class="mono">' + counts[t] + '</span></button>')).join("");
  nav.querySelectorAll("button").forEach((b) => b.addEventListener("click", () => { state.tag = b.dataset.tag; render(); }));

  const q = state.query.trim().toLowerCase();
  const filtered = allOps.filter((o) => {
    if (state.tag !== "all" && o.tag !== state.tag) return false;
    if (!q) return true;
    return (o.operationId || "").toLowerCase().includes(q) || o.path.toLowerCase().includes(q) || (o.summary || "").toLowerCase().includes(q) || o.tag.toLowerCase().includes(q);
  });

  const grouped = {};
  for (const o of filtered) { (grouped[o.tag] = grouped[o.tag] || []).push(o); }
  if (filtered.length === 0) {
    content.innerHTML = '<p class="muted">No matching operations.</p>';
    return;
  }

  content.innerHTML = Object.keys(grouped).sort().map((tag) => {
    const items = grouped[tag].map((op, idx) => {
      const mClass = "m-" + op.method.toLowerCase();
      const cli = cliExample(op);
      const params = op.parameters || [];
      const bodySchema = op.requestBody && op.requestBody.content && op.requestBody.content["application/json"] && op.requestBody.content["application/json"].schema;
      const bodyProps = (bodySchema && bodySchema.properties) || {};
      const reqSet = new Set((bodySchema && bodySchema.required) || []);
      let paramTable = "";
      if (params.length > 0 || Object.keys(bodyProps).length > 0) {
        const rows = [];
        for (const p of params) {
          rows.push('<tr><td class="mono">' + esc(p.name) + (p.required ? " *" : "") + '</td><td class="mono muted">' + esc(p.in) + '</td><td class="mono">' + esc((p.schema && p.schema.type) || "string") + '</td><td>' + esc(p.description || "") + '</td></tr>');
        }
        for (const [k, v] of Object.entries(bodyProps)) {
          rows.push('<tr><td class="mono">' + esc(k) + (reqSet.has(k) ? " *" : "") + '</td><td class="mono muted">body</td><td class="mono">' + esc(v.type || "string") + '</td><td>' + esc(v.description || "") + '</td></tr>');
        }
        paramTable = '<table><thead><tr><th>Field</th><th>Location</th><th>Type</th><th>Description</th></tr></thead><tbody>' + rows.join("") + '</tbody></table>';
      }
      const opKey = esc(tag + "-" + idx);
      return '<div class="op" id="op-' + opKey + '">' +
        '<div class="op-head">' +
          '<span class="method ' + mClass + '">' + esc(op.method) + '</span>' +
          '<span class="op-id">' + esc(op.operationId || "") + '</span>' +
          '<span class="op-path">' + esc(op.path) + '</span>' +
          '<span class="op-sum">' + esc(op.summary || "") + '</span>' +
        '</div>' +
        '<div class="op-body">' +
          '<div class="cli-row"><code>' + esc(cli) + '</code><button type="button" class="copy-btn" data-cli="' + esc(cli) + '">Copy</button></div>' +
          paramTable +
          '<div class="try-grid">' +
            '<input type="text" class="try-path" value="' + esc(op.path) + '" />' +
            (op.method !== "GET" && op.method !== "DELETE" ? '<textarea rows="3" class="try-body" placeholder="{}">{}</textarea>' : '') +
            '<div><button type="button" class="primary try-btn" data-method="' + esc(op.method) + '">Send request</button></div>' +
            '<pre class="try-out" style="display:none"></pre>' +
          '</div>' +
        '</div>' +
      '</div>';
    }).join("");
    return '<section class="group"><h2>' + esc(tag) + '</h2>' + items + '</section>';
  }).join("");

  content.querySelectorAll(".op-head").forEach((el) => el.addEventListener("click", () => el.parentElement.classList.toggle("open")));
  content.querySelectorAll(".copy-btn").forEach((btn) => btn.addEventListener("click", () => {
    navigator.clipboard && navigator.clipboard.writeText(btn.dataset.cli);
    btn.textContent = "Copied";
    setTimeout(() => { btn.textContent = "Copy"; }, 1200);
  }));
  content.querySelectorAll(".try-btn").forEach((btn) => btn.addEventListener("click", async () => {
    const body = btn.closest(".op-body");
    const pathVal = body.querySelector(".try-path").value.trim();
    const textArea = body.querySelector(".try-body");
    const out = body.querySelector(".try-out");
    out.style.display = "block";
    out.textContent = "Running request";
    try {
      const init = { method: btn.dataset.method, credentials: "same-origin", headers: headers() };
      if (textArea && textArea.value.trim()) {
        init.headers["Content-Type"] = "application/json";
        init.body = textArea.value;
      }
      const res = await fetch(pathVal, init);
      const raw = await res.text();
      let formatted = raw;
      try { formatted = JSON.stringify(JSON.parse(raw), null, 2); } catch {}
      out.textContent = "HTTP " + res.status + "\n" + formatted;
    } catch (e) {
      out.textContent = String(e);
    }
  }));
}

async function loadSpec() {
  const content = document.getElementById("content");
  try {
    const res = await fetch("/api/v1/openapi.json", { credentials: "same-origin", headers: headers() });
    if (res.status === 401 || res.status === 403) {
      content.innerHTML = '<div class="auth-box"><h2 style="margin-top:0">Sign in required</h2><p class="muted">This Pantheon instance requires authentication to load the OpenAPI 3.1 specification.</p><p><a href="/" style="color:var(--accent)">Open Pantheon to sign in</a> or paste an API token below:</p><div style="display:flex;gap:8px;margin-top:12px"><input id="tok-in" type="password" placeholder="API token" style="flex:1" /><button id="tok-go" class="primary">Load</button></div></div>';
      document.getElementById("tok-go").addEventListener("click", () => {
        state.token = document.getElementById("tok-in").value.trim();
        loadSpec();
      });
      return;
    }
    if (!res.ok) throw new Error("HTTP " + res.status);
    state.spec = await res.json();
    render();
  } catch (e) {
    content.innerHTML = '<p class="muted">Failed to load OpenAPI spec: ' + esc(e) + '</p>';
  }
}

document.getElementById("search").addEventListener("input", (e) => { state.query = e.target.value; render(); });
loadSpec();
</script>
</body>
</html>
`
