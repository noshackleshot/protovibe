package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const pinLayerMarker = `<script data-proto-pins="2">`

func getContent(t *testing.T, app *App, path string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	app.routes().ServeHTTP(rec, req)
	return rec
}

func TestContentInjectsPinLayer(t *testing.T) {
	app := newTestApp(t)
	rec := uploadVersion(t, app, "demo-proto", basicManifest(), tarGZ(t, map[string]string{
		"index.html": `<!doctype html><html><head><script>bundle()</script></head><body>demo</body></html>`,
		"b/page.htm": `<!doctype html><p>без head</p>`,
	}))
	if rec.Code != http.StatusCreated {
		t.Fatalf("upload: %d %s", rec.Code, rec.Body.String())
	}
	token := mustProto(t, app, "demo-proto").Token

	rec = getContent(t, app, "/c/"+token+"/v1/index.html", nil)
	body := rec.Body.String()
	layer, bundle := strings.Index(body, pinLayerMarker), strings.Index(body, "bundle()")
	if rec.Code != http.StatusOK || strings.Count(body, pinLayerMarker) != 1 || layer > bundle {
		t.Fatalf("pin layer must precede bundle scripts: %d %.200s", rec.Code, body)
	}
	if !strings.Contains(body, "pins:hello") {
		t.Fatal("pin layer body missing")
	}
	csp := rec.Header().Get("Content-Security-Policy")
	if !strings.Contains(csp, "connect-src 'self'") || !strings.Contains(csp, "sandbox allow-scripts allow-popups allow-forms") ||
		strings.Contains(csp, "allow-same-origin") {
		t.Fatalf("content CSP changed: %q", csp)
	}

	body = getContent(t, app, "/c/"+token+"/v1/b/page.htm", nil).Body.String()
	if !strings.HasPrefix(body, "<!doctype html>"+pinLayerMarker) {
		t.Fatalf("without <head> the layer goes right after doctype: %.80s", body)
	}

	app.cfg.RybbitURL, app.cfg.RybbitSiteID = "http://rybbit.invalid", "site8"
	body = getContent(t, app, "/c/"+token+"/v1/index.html", nil).Body.String()
	layer, replay := strings.Index(body, pinLayerMarker), strings.Index(body, `data-site-id="site8"`)
	if layer < 0 || replay < layer {
		t.Fatal("pin layer must come before the replay snippet")
	}
}

func TestContentPreviewSkipsPinLayer(t *testing.T) {
	app, token := setupDemoProto(t)
	rec := getContent(t, app, "/c/"+token+"/v1/index.html?preview=1", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "demo") {
		t.Fatalf("preview: %d %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "data-proto-pins") {
		t.Fatal("preview must not carry the pin layer")
	}
}

// Браузер, закешировавший HTML версии до выкладки слоя, приходит с If-Modified-Since:
// ответ 304 оставил бы его без слоя пинов.
func TestContentInjectedHTMLIgnoresIfModifiedSince(t *testing.T) {
	app, token := setupDemoProto(t)
	future := time.Now().Add(24 * time.Hour).UTC().Format(http.TimeFormat)
	rec := getContent(t, app, "/c/"+token+"/v1/index.html", map[string]string{"If-Modified-Since": future})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), pinLayerMarker) {
		t.Fatalf("expected 200 with the layer, got %d", rec.Code)
	}
	etag := rec.Header().Get("ETag")
	if etag == "" || rec.Header().Get("Last-Modified") != "" {
		t.Fatalf("injected html must carry ETag and no Last-Modified: %q %q", etag, rec.Header().Get("Last-Modified"))
	}
	if rec := getContent(t, app, "/c/"+token+"/v1/index.html", map[string]string{"If-None-Match": etag}); rec.Code != http.StatusNotModified {
		t.Fatalf("same snippet and file must revalidate with 304, got %d", rec.Code)
	}
}

func TestPinLayerScriptIsInlineSafe(t *testing.T) {
	js, err := staticFS.ReadFile("static/pinlayer.js")
	if err != nil {
		t.Fatal(err)
	}
	if !inlineSafe(js) {
		t.Fatal("static/pinlayer.js closes its own <script> tag")
	}
	for _, bad := range []string{"</script>", "x</SCRIPT x", "a<!--b"} {
		if inlineSafe([]byte(bad)) {
			t.Fatalf("inlineSafe accepted %q", bad)
		}
	}
}
