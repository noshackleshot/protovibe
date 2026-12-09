package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func setupDemoProto(t *testing.T) (*App, string) {
	t.Helper()
	app := newTestApp(t)
	rec := uploadVersion(t, app, "demo-proto", basicManifest(), demoBundle(t))
	if rec.Code != http.StatusCreated {
		t.Fatalf("setup upload failed: %d %s", rec.Code, rec.Body.String())
	}
	var out struct{ Token string }
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return app, out.Token
}

func TestContentServesIndexAndHeaders(t *testing.T) {
	app, token := setupDemoProto(t)
	req := httptest.NewRequest(http.MethodGet, "/c/"+token+"/v1/index.html", nil)
	rec := httptest.NewRecorder()
	app.routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "demo") {
		t.Fatalf("unexpected body: %s", rec.Body.String())
	}
	csp := rec.Header().Get("Content-Security-Policy")
	if !strings.Contains(csp, "connect-src 'self'") {
		t.Fatalf("csp missing connect-src 'self': %q", csp)
	}
	if !strings.Contains(csp, "frame-ancestors") {
		t.Fatalf("csp missing frame-ancestors: %q", csp)
	}
	// sandbox без allow-same-origin — документ получает opaque origin и не
	// может выставить куку на свой поддомен / родительский домен.
	if !strings.Contains(csp, "sandbox allow-scripts allow-popups allow-forms") {
		t.Fatalf("csp missing sandbox directive: %q", csp)
	}
	if strings.Contains(csp, "allow-same-origin") {
		t.Fatalf("csp sandbox must not include allow-same-origin: %q", csp)
	}
	if rec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("missing X-Content-Type-Options")
	}
	if got := rec.Header().Get("Cache-Control"); got != "private, max-age=86400" {
		t.Fatalf("unexpected Cache-Control: %q", got)
	}
}

func TestContentEmptyPathServesIndex(t *testing.T) {
	app, token := setupDemoProto(t)
	req := httptest.NewRequest(http.MethodGet, "/c/"+token+"/v1/", nil)
	rec := httptest.NewRecorder()
	app.routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for empty path, got %d", rec.Code)
	}
}

func TestContentDirectoryServesIndexWithCORS(t *testing.T) {
	app := newTestApp(t)
	bundle := tarGZ(t, map[string]string{
		"index.html":                 "<html>home</html>",
		"projects/tuapse/index.html": "<html>tuapse</html>",
		"_astro/client.js":           "export {}",
	})
	rec := uploadVersion(t, app, "mpa-proto", basicManifest(), bundle)
	if rec.Code != http.StatusCreated {
		t.Fatalf("upload failed: %d %s", rec.Code, rec.Body.String())
	}
	var out struct{ Token string }
	_ = json.Unmarshal(rec.Body.Bytes(), &out)

	for path, want := range map[string]string{
		"/projects/tuapse/": "tuapse",
		"/projects/tuapse":  "tuapse",
		"/_astro/client.js": "export",
	} {
		req := httptest.NewRequest(http.MethodGet, "/c/"+out.Token+"/v1"+path, nil)
		rec := httptest.NewRecorder()
		app.routes().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), want) {
			t.Fatalf("%s: got %d %q", path, rec.Code, rec.Body.String())
		}
		if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "*" {
			t.Fatalf("%s: unexpected Access-Control-Allow-Origin %q", path, got)
		}
	}

	req := httptest.NewRequest(http.MethodGet, "/c/"+out.Token+"/v1/projects/", nil)
	rec = httptest.NewRecorder()
	app.routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("directory without index.html: expected 404, got %d", rec.Code)
	}
}

func TestContentUnknownToken404(t *testing.T) {
	app, _ := setupDemoProto(t)
	req := httptest.NewRequest(http.MethodGet, "/c/does-not-exist/v1/index.html", nil)
	rec := httptest.NewRecorder()
	app.routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown token, got %d", rec.Code)
	}
}

func TestContentUnknownVersion404(t *testing.T) {
	app, token := setupDemoProto(t)
	req := httptest.NewRequest(http.MethodGet, "/c/"+token+"/v99/index.html", nil)
	rec := httptest.NewRecorder()
	app.routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown version, got %d", rec.Code)
	}
}

func TestContentArchived404(t *testing.T) {
	app, token := setupDemoProto(t)
	req := httptest.NewRequest(http.MethodDelete, "/api/protos/demo-proto", nil)
	req.Header.Set("Authorization", "Bearer "+testToken)
	rec := httptest.NewRecorder()
	app.routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("archive setup failed: %d", rec.Code)
	}

	req = httptest.NewRequest(http.MethodGet, "/c/"+token+"/v1/index.html", nil)
	rec = httptest.NewRecorder()
	app.routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for archived proto, got %d", rec.Code)
	}
}

func TestContentPathTraversalBlocked(t *testing.T) {
	app, token := setupDemoProto(t)
	for _, path := range []string{
		"/c/" + token + "/v1/../../../../etc/passwd",
		"/c/" + token + "/v1/..%2f..%2f..%2fetc%2fpasswd",
	} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		app.routes().ServeHTTP(rec, req)
		if rec.Code == http.StatusOK && strings.Contains(rec.Body.String(), "root:") {
			t.Fatalf("path traversal succeeded for %q", path)
		}
	}
}

func TestViewerCSPHeader(t *testing.T) {
	app, token := setupDemoProto(t)
	req := httptest.NewRequest(http.MethodGet, "/p/"+token, nil)
	rec := httptest.NewRecorder()
	app.routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	csp := rec.Header().Get("Content-Security-Policy")
	for _, want := range []string{"default-src 'self'", "frame-src", "script-src 'self'", "base-uri 'none'", "frame-ancestors 'none'"} {
		if !strings.Contains(csp, want) {
			t.Fatalf("viewer csp missing %q: %q", want, csp)
		}
	}
	if got := rec.Header().Get("Referrer-Policy"); got != "no-referrer" {
		t.Fatalf("unexpected Referrer-Policy on viewer: %q", got)
	}
}

func TestAdminNoReferrer(t *testing.T) {
	app, _ := setupDemoProto(t)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	app.routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	if got := rec.Header().Get("Referrer-Policy"); got != "no-referrer" {
		t.Fatalf("unexpected Referrer-Policy on admin: %q", got)
	}
}

func TestWebmanifestContentType(t *testing.T) {
	app, token := setupDemoProto(t)
	req := httptest.NewRequest(http.MethodGet, "/p/"+token+"/manifest.webmanifest", nil)
	rec := httptest.NewRecorder()
	app.routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/manifest+json" {
		t.Fatalf("unexpected content-type: %q", ct)
	}
	var m map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
		t.Fatalf("bad manifest json: %v", err)
	}
	if m["start_url"] != "/p/"+token {
		t.Fatalf("unexpected start_url: %v", m["start_url"])
	}
}

func TestStaticIcons(t *testing.T) {
	app := newTestApp(t)
	for _, path := range []string{"/static/icon-192.png", "/static/icon-512.png"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		app.routes().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: expected 200, got %d", path, rec.Code)
		}
		if ct := rec.Header().Get("Content-Type"); ct != "image/png" {
			t.Fatalf("%s: unexpected content-type %q", path, ct)
		}
		if rec.Body.Len() == 0 {
			t.Fatalf("%s: empty body", path)
		}
	}
	// статика из embed.FS должна оставаться доступной рядом с динамическими иконками
	req := httptest.NewRequest(http.MethodGet, "/static/viewer.js", nil)
	rec := httptest.NewRecorder()
	app.routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("/static/viewer.js: expected 200, got %d", rec.Code)
	}
}

func TestQRPng(t *testing.T) {
	app, token := setupDemoProto(t)
	req := httptest.NewRequest(http.MethodGet, "/p/"+token+"/qr.png", nil)
	rec := httptest.NewRecorder()
	app.routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "image/png" {
		t.Fatalf("unexpected content-type: %q", ct)
	}
	if rec.Body.Len() == 0 {
		t.Fatal("empty qr png body")
	}
}
