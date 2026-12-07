package httpapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

func get(h http.Handler, path string) (int, string, http.Header) {
	rec := do(h, "GET", path, "")
	return rec.Code, rec.Body.String(), rec.Header()
}

func TestDocsAndDemoPerRole(t *testing.T) {
	for _, role := range []string{"face", "speech", "ocr", "all"} {
		h := newTestServer(t, base, role)
		for _, p := range []string{"/openapi.json", "/docs", "/redoc", "/docs/oauth2-redirect", "/docs/assets/swagger-ui-bundle.js", "/docs/assets/swagger-ui.css", "/docs/assets/redoc.standalone.js"} {
			if c, _, _ := get(h, p); c != 200 {
				t.Errorf("role %s: %s = %d, want 200 (the baseline serves the docs on every role, without a key)", role, p, c)
			}
		}
		serves := role == "face" || role == "all"
		c, _, hdr := get(h, "/")
		if serves && (c != 307 || hdr.Get("Location") != "/demo") {
			t.Errorf("role %s: / = %d %q, want 307 /demo", role, c, hdr.Get("Location"))
		}
		if c, body, _ := get(h, "/demo"); serves && (c != 200 || !strings.Contains(body, "<html")) || !serves && c != 404 {
			t.Errorf("role %s: /demo = %d", role, c)
		}
	}
}

func TestDocsAndDemoCanBeSwitchedOff(t *testing.T) {
	off := map[string]string{"FSA_API_KEYS": "laravel:secret", "FSA_CHALLENGE_SECRET": "x", "FSA_ENABLE_DOCS": "false", "FSA_ENABLE_DEMO": "false"}
	h := newTestServer(t, off, "all")
	for _, p := range []string{"/", "/demo", "/docs", "/redoc", "/openapi.json", "/docs/assets/init.js", "/docs/oauth2-redirect"} {
		if c, body, _ := get(h, p); c != 404 || !strings.Contains(body, `"detail":"Not Found"`) {
			t.Errorf("%s with docs+demo off = %d %s, want a plain 404", p, c, body)
		}
	}
	// the API itself is unaffected
	if c, _, _ := get(h, "/api/v1/health"); c != 200 {
		t.Errorf("health = %d", c)
	}
	// each switch is independent
	h = newTestServer(t, map[string]string{"FSA_API_KEYS": "laravel:secret", "FSA_ENABLE_DEMO": "false"}, "face")
	if c, _, _ := get(h, "/demo"); c != 404 {
		t.Errorf("demo off: /demo = %d", c)
	}
	if c, _, _ := get(h, "/docs"); c != 200 {
		t.Errorf("demo off must not touch /docs: %d", c)
	}
	h = newTestServer(t, map[string]string{"FSA_API_KEYS": "laravel:secret", "FSA_ENABLE_DOCS": "false"}, "face")
	if c, _, _ := get(h, "/openapi.json"); c != 404 {
		t.Errorf("docs off: /openapi.json = %d", c)
	}
	if c, _, _ := get(h, "/demo"); c != 200 {
		t.Errorf("docs off must not touch /demo: %d", c)
	}
}

// No page may reach for a CDN: documentation must work on an isolated network.
func TestDocsPagesAreSelfContained(t *testing.T) {
	h := newTestServer(t, base, "face")
	ext := regexp.MustCompile(`(?i)(src|href)\s*=\s*["'](https?:)?//`)
	for _, p := range []string{"/docs", "/redoc", "/demo", "/docs/assets/init.js"} {
		_, body, _ := get(h, p)
		if ext.MatchString(body) {
			t.Errorf("%s references an external resource", p)
		}
		for _, host := range []string{"cdn.jsdelivr.net", "unpkg.com", "fonts.googleapis.com", "cdnjs.cloudflare.com"} {
			if strings.Contains(body, host) {
				t.Errorf("%s mentions %s", p, host)
			}
		}
	}
}

func openapiDoc(t *testing.T, role string) map[string]any {
	t.Helper()
	h := newTestServer(t, base, role)
	c, body, _ := get(h, "/openapi.json")
	if c != 200 {
		t.Fatalf("openapi.json = %d", c)
	}
	var doc map[string]any
	if err := json.Unmarshal([]byte(body), &doc); err != nil {
		t.Fatal(err)
	}
	return doc
}

// Drift: the document and the router are the same table; prove it from the outside, role by role.
func TestOpenAPIListsExactlyTheServedRoutes(t *testing.T) {
	for _, role := range []string{"face", "speech", "ocr", "all"} {
		h := newTestServer(t, base, role)
		doc := openapiDoc(t, role)
		paths := doc["paths"].(map[string]any)
		documented := map[string]bool{}
		for p, item := range paths {
			for m := range item.(map[string]any) {
				documented[strings.ToUpper(m)+" "+p] = true
			}
		}
		universe := map[string]bool{}
		for _, r := range []string{"face", "speech", "ocr"} {
			for p, item := range openapiDoc(t, r)["paths"].(map[string]any) {
				for m := range item.(map[string]any) {
					universe[strings.ToUpper(m)+" "+p] = true
				}
			}
		}
		for route := range universe {
			m, p, _ := strings.Cut(route, " ")
			rec := do(h, m, p, "")
			served := rec.Code != 404 && rec.Code != 405
			if served != documented[route] {
				t.Errorf("role %s: %s served=%v documented=%v (%d)", role, route, served, documented[route], rec.Code)
			}
		}
	}
}

// ---- parity with the baseline's exported OpenAPI (contract/openapi-python-<role>.json) ----

type spec struct{ d map[string]any }

func (s spec) resolve(v any) any {
	m, ok := v.(map[string]any)
	if !ok {
		return v
	}
	if r, ok := m["$ref"].(string); ok {
		name := strings.TrimPrefix(r, "#/components/schemas/")
		return s.d["components"].(map[string]any)["schemas"].(map[string]any)[name]
	}
	return v
}

func refName(v any) string {
	if m, ok := v.(map[string]any); ok {
		if r, ok := m["$ref"].(string); ok {
			return strings.TrimPrefix(r, "#/components/schemas/")
		}
	}
	return ""
}

// shape reduces a schema to what a client depends on: types, property names, required, nullability, enums, bounds.
func (s spec) shape(v any, depth int, seen map[string]bool) any {
	if depth > 8 {
		return "…"
	}
	if n := refName(v); n != "" {
		if seen[n] {
			return "ref:" + n
		}
		seen = copySet(seen)
		seen[n] = true
		return map[string]any{"$": n, "s": s.shape(s.resolve(v), depth+1, seen)}
	}
	m, ok := v.(map[string]any)
	if !ok {
		return v
	}
	out := map[string]any{}
	for _, k := range []string{"type", "enum", "minimum", "maximum", "contentMediaType", "default"} {
		if x, ok := m[k]; ok {
			out[k] = x
		}
	}
	if p, ok := m["properties"].(map[string]any); ok {
		props := map[string]any{}
		for k, x := range p {
			props[k] = s.shape(x, depth+1, seen)
		}
		out["properties"] = props
	}
	if r, ok := m["required"].([]any); ok {
		out["required"] = r
	}
	if x, ok := m["items"]; ok {
		out["items"] = s.shape(x, depth+1, seen)
	}
	if x, ok := m["additionalProperties"]; ok {
		out["additionalProperties"] = s.shape(x, depth+1, seen)
	}
	if a, ok := m["anyOf"].([]any); ok {
		var parts []any
		for _, x := range a {
			parts = append(parts, s.shape(x, depth+1, seen))
		}
		out["anyOf"] = parts
	}
	return out
}

func copySet(m map[string]bool) map[string]bool {
	o := map[string]bool{}
	for k, v := range m {
		o[k] = v
	}
	return o
}

func diffShape(path string, py, gox any, out *[]string) {
	pm, pok := py.(map[string]any)
	gm, gok := gox.(map[string]any)
	if pok && gok {
		keys := map[string]bool{}
		for k := range pm {
			keys[k] = true
		}
		for k := range gm {
			keys[k] = true
		}
		var ks []string
		for k := range keys {
			ks = append(ks, k)
		}
		sort.Strings(ks)
		for _, k := range ks {
			p, pin := pm[k]
			g, gin := gm[k]
			switch {
			case !pin:
				*out = append(*out, fmt.Sprintf("%s/%s: only in Go", path, k))
			case !gin:
				*out = append(*out, fmt.Sprintf("%s/%s: only in Python", path, k))
			default:
				diffShape(path+"/"+k, p, g, out)
			}
		}
		return
	}
	pa, pok := py.([]any)
	ga, gok := gox.([]any)
	if pok && gok {
		if k := len(pa); k != len(ga) {
			*out = append(*out, fmt.Sprintf("%s: %d vs %d entries", path, k, len(ga)))
			return
		}
		ps, gs := stringsOf(pa), stringsOf(ga)
		if _, isReq := map[bool]bool{true: true}[strings.HasSuffix(path, "/required") || strings.HasSuffix(path, "/enum")]; isReq {
			sort.Strings(ps)
			sort.Strings(gs)
		}
		if strings.HasSuffix(path, "/anyOf") {
			for i := range pa {
				diffShape(fmt.Sprintf("%s[%d]", path, i), pa[i], ga[i], out)
			}
			return
		}
		if strings.Join(ps, "|") != strings.Join(gs, "|") {
			*out = append(*out, fmt.Sprintf("%s: %v vs %v", path, ps, gs))
		}
		return
	}
	if fmt.Sprint(py) != fmt.Sprint(gox) {
		*out = append(*out, fmt.Sprintf("%s: %v vs %v", path, py, gox))
	}
}

func stringsOf(a []any) []string {
	var o []string
	for _, x := range a {
		o = append(o, fmt.Sprint(x))
	}
	return o
}

func paramNames(op map[string]any) []string {
	var o []string
	if ps, ok := op["parameters"].([]any); ok {
		for _, p := range ps {
			pm := p.(map[string]any)
			o = append(o, fmt.Sprintf("%v:%v:%v", pm["in"], pm["name"], pm["required"]))
		}
	}
	sort.Strings(o)
	return o
}

func responseCodes(op map[string]any) []string {
	var o []string
	for c := range op["responses"].(map[string]any) {
		o = append(o, c)
	}
	sort.Strings(o)
	return o
}

// bodyShape returns the request body's content type and normalised schema shape.
func (s spec) bodyShape(op map[string]any) (string, any) {
	rb, ok := op["requestBody"].(map[string]any)
	if !ok {
		return "", nil
	}
	for ct, c := range rb["content"].(map[string]any) {
		return ct, s.shape(c.(map[string]any)["schema"], 0, map[string]bool{})
	}
	return "", nil
}

func (s spec) responseShape(op map[string]any, code string) any {
	r := op["responses"].(map[string]any)[code].(map[string]any)
	c, ok := r["content"].(map[string]any)
	if !ok {
		return nil
	}
	for _, x := range c {
		return s.shape(x.(map[string]any)["schema"], 0, map[string]bool{})
	}
	return nil
}

// knownDifferences are documented, deliberate or not-yet-closed deviations from the baseline's document.
// Every entry needs a reason; the list is part of the API Contract Report and must shrink, not grow.
var knownDifferences = map[string]string{}

func TestOpenAPIParityWithPythonBaseline(t *testing.T) {
	for _, role := range []string{"face", "speech", "ocr"} {
		raw, err := os.ReadFile(filepath.Join("..", "..", "contract", "openapi-python-"+role+".json"))
		if err != nil {
			t.Fatal(err)
		}
		var pyd map[string]any
		if err := json.Unmarshal(raw, &pyd); err != nil {
			t.Fatal(err)
		}
		py, gx := spec{pyd}, spec{openapiDoc(t, role)}
		if pyd["info"].(map[string]any)["title"] != gx.d["info"].(map[string]any)["title"] || pyd["info"].(map[string]any)["description"] != gx.d["info"].(map[string]any)["description"] {
			t.Errorf("role %s: info.title/description differ from the baseline", role)
		}
		pp, gp := pyd["paths"].(map[string]any), gx.d["paths"].(map[string]any)
		if len(pp) != len(gp) {
			t.Errorf("role %s: %d paths in the baseline, %d here", role, len(pp), len(gp))
		}
		for path, item := range pp {
			for method, pop := range item.(map[string]any) {
				name := strings.ToUpper(method) + " " + path
				t.Run(role+"/"+name, func(t *testing.T) {
					gi, ok := gp[path].(map[string]any)
					if !ok || gi[method] == nil {
						t.Fatalf("not documented by Go")
					}
					gop, pop := gi[method].(map[string]any), pop.(map[string]any)
					if gop["x-fsa-implementation"] == "pending" {
						t.Skipf("SKIPPED: %s is registered but not implemented yet (x-fsa-implementation=pending); parity not asserted", name)
					}
					var d []string
					if a, b := paramNames(pop), paramNames(gop); strings.Join(a, ",") != strings.Join(b, ",") {
						d = append(d, fmt.Sprintf("parameters: %v vs %v", a, b))
					}
					if a, b := responseCodes(pop), responseCodes(gop); strings.Join(a, ",") != strings.Join(b, ",") {
						d = append(d, fmt.Sprintf("response codes: %v vs %v", a, b))
					}
					pct, pb := py.bodyShape(pop)
					gct, gb := gx.bodyShape(gop)
					if pct != gct {
						d = append(d, fmt.Sprintf("request content type %q vs %q", pct, gct))
					} else if pb != nil {
						diffShape("requestBody", pb, gb, &d)
					}
					for _, code := range responseCodes(pop) {
						if _, ok := gop["responses"].(map[string]any)[code]; ok {
							diffShape("responses/"+code, py.responseShape(pop, code), gx.responseShape(gop, code), &d)
						}
					}
					var real []string
					for _, x := range d {
						if why, known := knownDifferences[name+" "+x]; known {
							t.Logf("KNOWN DIFFERENCE: %s (%s)", x, why)
							continue
						}
						real = append(real, x)
					}
					if len(real) > 0 {
						t.Errorf("%s differs from the baseline document:\n  %s", name, strings.Join(real, "\n  "))
					}
				})
			}
		}
	}
}

// The demo handles an API key: nothing it displays may be read as markup, the key must not outlive
// the tab, and the page may only run its own script.
func TestDemoPageIsLockedDown(t *testing.T) {
	h := newTestServer(t, base, "face")
	_, page, header := get(h, "/demo")
	code, script, scriptHeader := get(h, "/demo/app.js")
	if code != 200 || !strings.HasPrefix(scriptHeader.Get("Content-Type"), "text/javascript") {
		t.Fatalf("/demo/app.js = %d %q", code, scriptHeader.Get("Content-Type"))
	}
	for _, sink := range []string{"innerHTML", "outerHTML", "insertAdjacentHTML", "document.write", "eval(", "localStorage"} {
		if strings.Contains(page+script, sink) {
			t.Errorf("the demo uses %s", sink)
		}
	}
	if strings.Contains(page, "<script>") || !strings.Contains(page, `<script src="/demo/app.js"></script>`) {
		t.Error("the page has an inline script")
	}
	csp := header.Get("Content-Security-Policy")
	for _, want := range []string{"default-src 'self'", "script-src 'self';", "frame-ancestors 'none'"} {
		if !strings.Contains(csp, want) {
			t.Errorf("policy lacks %q: %q", want, csp)
		}
	}
	if header.Get("X-Content-Type-Options") != "nosniff" || header.Get("X-Frame-Options") != "DENY" {
		t.Errorf("headers: %v", header)
	}
	if c, _, _ := get(newTestServer(t, map[string]string{"FSA_API_KEYS": "laravel:secret", "FSA_ENABLE_DEMO": "false"}, "face"), "/demo/app.js"); c != 404 {
		t.Errorf("demo off: /demo/app.js = %d", c)
	}
}
