package control

import (
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"
	"sync"

	"go.yaml.in/yaml/v3"
)

//go:embed openapi/openapi.yaml
var openAPIFS embed.FS

var (
	openAPIJSONMu      sync.Mutex
	openAPIJSONVersion string
	openAPIJSONRaw     []byte

	openAPIDocsCSPOnce sync.Once
	openAPIDocsCSP     string
)

const openAPIDocsScript = `
(async function () {
  const app = document.getElementById("app");
  const filterInput = document.getElementById("q");
  const tagSelect = document.getElementById("tag");
  const metaEl = document.getElementById("meta");

  function esc(s) {
    return String(s || "").replace(/[&<>"']/g, function (c) {
      return ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" })[c];
    });
  }

  let spec;
  try {
    const res = await fetch("/api/v1/openapi.json", { headers: { Accept: "application/json" } });
    if (!res.ok) throw new Error("HTTP " + res.status);
    spec = await res.json();
  } catch (err) {
    app.innerHTML = '<div class="err">No se pudo cargar /api/v1/openapi.json: ' + esc(err.message) + '</div>';
    return;
  }

  const ver = (spec.info && spec.info.version) || "";
  metaEl.textContent = (spec.info && spec.info.title ? spec.info.title : "BDR API") + (ver ? " · v" + ver : "") + " · OpenAPI " + (spec.openapi || "3.1.0");

  const tags = new Set();
  const endpoints = [];
  const methods = ["get", "post", "put", "patch", "delete"];
  for (const [path, item] of Object.entries(spec.paths || {})) {
    for (const m of methods) {
      if (!item || !item[m]) continue;
      const op = item[m];
      const opTags = op.tags && op.tags.length ? op.tags : ["General"];
      opTags.forEach(function (t) { tags.add(t); });
      endpoints.push({ method: m.toUpperCase(), path: path, op: op, tags: opTags });
    }
  }

  Array.from(tags).sort().forEach(function (t) {
    const o = document.createElement("option");
    o.value = t;
    o.textContent = t;
    tagSelect.appendChild(o);
  });

  function render() {
    const q = (filterInput.value || "").trim().toLowerCase();
    const tag = tagSelect.value;
    const filtered = endpoints.filter(function (e) {
      if (tag && !e.tags.includes(tag)) return false;
      if (!q) return true;
      return e.path.toLowerCase().includes(q) ||
        e.method.toLowerCase().includes(q) ||
        (e.op.summary || "").toLowerCase().includes(q) ||
        e.tags.some(function (t) { return t.toLowerCase().includes(q); });
    });

    if (!filtered.length) {
      app.innerHTML = '<div class="empty">Sin endpoints que coincidan con el filtro.</div>';
      return;
    }

    app.innerHTML = filtered.map(function (e) {
      const origin = window.location.origin;
      const curlCmd = "curl -sS -X " + e.method + ' -H "Authorization: Bearer bdt_REPLACE_ME" "' + origin + e.path + '"';
      const cliCmd = "bdrctl api " + e.method + " " + e.path;
      const params = (e.op.parameters || []).map(function (p) {
        return "<li><code>" + esc(p.name) + "</code> <span class=\"muted\">(" + esc(p.in) + (p.required ? ", required" : "") + ")</span></li>";
      }).join("");
      const resps = Object.entries(e.op.responses || {}).map(function (kv) {
        return '<span class="resp"><b>' + esc(kv[0]) + '</b> ' + esc(kv[1].description || "") + '</span>';
      }).join(" ");
      return '<details class="ep">' +
        '<summary>' +
          '<span class="m m-' + esc(e.method) + '">' + esc(e.method) + '</span>' +
          '<code class="p">' + esc(e.path) + '</code>' +
          '<span class="s">' + esc(e.op.summary || "") + '</span>' +
          '<span class="t">' + esc(e.tags.join(", ")) + '</span>' +
        '</summary>' +
        '<div class="body">' +
          (params ? '<div class="sec"><div class="lbl">Parámetros</div><ul>' + params + '</ul></div>' : '') +
          '<div class="sec"><div class="lbl">Respuestas</div><div class="resps">' + resps + '</div></div>' +
          '<div class="sec"><div class="lbl">Ejemplo curl</div><pre><code>' + esc(curlCmd) + '</code></pre></div>' +
          '<div class="sec"><div class="lbl">Ejemplo bdrctl</div><pre><code>' + esc(cliCmd) + '</code></pre></div>' +
        '</div>' +
      '</details>';
    }).join("");
  }

  filterInput.addEventListener("input", render);
  tagSelect.addEventListener("change", render);
  render();
})();
`

const openAPIDocsHTML = `<!doctype html>
<html lang="es">
<head>
  <meta charset="utf-8" />
  <meta name="viewport" content="width=device-width,initial-scale=1" />
  <title>BDR API Reference</title>
  <style>
    :root { color-scheme: dark; --bg:#0b0f14; --panel:#121821; --line:#233042; --txt:#e2e8f0; --muted:#94a3b8; --sig:#22d3ee; }
    * { box-sizing: border-box; }
    body { margin:0; font-family: ui-sans-serif, system-ui, -apple-system, sans-serif; background:var(--bg); color:var(--txt); line-height:1.45; }
    header { border-bottom:1px solid var(--line); background:var(--panel); padding:16px 24px; display:flex; flex-wrap:wrap; align-items:center; justify-content:space-between; gap:12px; }
    h1 { margin:0; font-size:18px; letter-spacing:.03em; }
    #meta { font-size:12px; color:var(--muted); font-family: ui-monospace, monospace; }
    .links { display:flex; gap:10px; flex-wrap:wrap; }
    .links a { color:var(--sig); text-decoration:none; font-family:ui-monospace,monospace; font-size:12px; border:1px solid var(--line); padding:5px 10px; }
    .links a:hover { border-color:var(--sig); }
    main { max-width:1100px; margin:0 auto; padding:20px 24px 48px; }
    .bar { display:flex; gap:10px; flex-wrap:wrap; margin-bottom:16px; }
    input, select { background:var(--panel); color:var(--txt); border:1px solid var(--line); padding:8px 10px; font-size:13px; font-family:ui-monospace,monospace; }
    input { flex:1; min-width:220px; }
    .ep { border:1px solid var(--line); background:var(--panel); margin-bottom:8px; }
    .ep summary { list-style:none; cursor:pointer; padding:10px 12px; display:flex; align-items:center; gap:10px; flex-wrap:wrap; }
    .ep summary::-webkit-details-marker { display:none; }
    .m { font-family:ui-monospace,monospace; font-size:11px; font-weight:700; padding:2px 7px; min-width:62px; text-align:center; border:1px solid var(--line); }
    .m-GET { color:#38bdf8; border-color:#0369a1; }
    .m-POST { color:#34d399; border-color:#047857; }
    .m-PUT, .m-PATCH { color:#fbbf24; border-color:#b45309; }
    .m-DELETE { color:#f87171; border-color:#b91c1c; }
    .p { font-family:ui-monospace,monospace; font-size:13px; color:#f8fafc; }
    .s { font-size:13px; color:var(--muted); flex:1; min-width:180px; }
    .t { font-family:ui-monospace,monospace; font-size:11px; color:var(--sig); }
    .body { border-top:1px solid var(--line); padding:12px 14px; background:#0e141c; }
    .sec { margin-bottom:10px; }
    .sec:last-child { margin-bottom:0; }
    .lbl { font-family:ui-monospace,monospace; font-size:11px; text-transform:uppercase; color:var(--muted); margin-bottom:4px; }
    pre { margin:0; padding:8px 10px; background:var(--bg); border:1px solid var(--line); overflow-x:auto; font-size:12px; }
    ul { margin:4px 0 0 18px; padding:0; font-size:13px; }
    .resps { display:flex; flex-wrap:wrap; gap:8px; font-size:12px; }
    .resp { border:1px solid var(--line); padding:3px 7px; background:var(--bg); }
    .muted { color:var(--muted); }
    .err, .empty { padding:16px; border:1px solid var(--line); background:var(--panel); color:var(--muted); }
  </style>
</head>
<body>
  <header>
    <div>
      <h1>BDR Control Plane · API Reference</h1>
      <div id="meta">Cargando especificación…</div>
    </div>
    <nav class="links">
      <a href="/api/v1/openapi.json" target="_blank" rel="noopener">openapi.json</a>
      <a href="/api/v1/openapi.yaml" target="_blank" rel="noopener">openapi.yaml</a>
      <a href="/settings">Panel Web</a>
    </nav>
  </header>
  <main>
    <div class="bar">
      <input id="q" type="search" placeholder="Filtrar por ruta, método, tag o descripción…" />
      <select id="tag"><option value="">Todos los tags</option></select>
    </div>
    <div id="app"></div>
  </main>
  <script>__SCRIPT__</script>
</body>
</html>`

func (s *Server) openAPIYAMLBytes() ([]byte, error) {
	raw, err := openAPIFS.ReadFile("openapi/openapi.yaml")
	if err != nil {
		return nil, err
	}
	ver := s.Version
	if strings.TrimSpace(ver) == "" {
		ver = "dev"
	}
	return []byte(strings.ReplaceAll(string(raw), "__BDR_VERSION__", ver)), nil
}

func (s *Server) handleOpenAPIYAML(w http.ResponseWriter, r *http.Request) {
	b, err := s.openAPIYAMLBytes()
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/yaml; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=300")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(b)
}

func (s *Server) handleOpenAPIJSON(w http.ResponseWriter, r *http.Request) {
	ver := s.Version
	if strings.TrimSpace(ver) == "" {
		ver = "dev"
	}
	openAPIJSONMu.Lock()
	cached := openAPIJSONRaw
	cachedVer := openAPIJSONVersion
	openAPIJSONMu.Unlock()

	if cached == nil || cachedVer != ver {
		yml, err := s.openAPIYAMLBytes()
		if err != nil {
			s.internalError(w, r, err)
			return
		}
		var doc map[string]any
		if err := yaml.Unmarshal(yml, &doc); err != nil {
			s.internalError(w, r, err)
			return
		}
		raw, err := json.MarshalIndent(doc, "", "  ")
		if err != nil {
			s.internalError(w, r, err)
			return
		}
		raw = append(raw, '\n')
		openAPIJSONMu.Lock()
		openAPIJSONVersion = ver
		openAPIJSONRaw = raw
		cached = raw
		openAPIJSONMu.Unlock()
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=300")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(cached)
}

func (s *Server) handleAPIDocs(w http.ResponseWriter, r *http.Request) {
	openAPIDocsCSPOnce.Do(func() {
		sum := sha256.Sum256([]byte(openAPIDocsScript))
		hash := base64.StdEncoding.EncodeToString(sum[:])
		openAPIDocsCSP = "default-src 'self'; style-src 'self' 'unsafe-inline'; script-src 'self' 'sha256-" + hash + "'; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'"
	})
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Content-Security-Policy", openAPIDocsCSP)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(strings.Replace(openAPIDocsHTML, "__SCRIPT__", openAPIDocsScript, 1)))
}
