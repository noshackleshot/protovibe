package server

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestInjectReplayAfterHead(t *testing.T) {
	doc := []byte(`<!doctype html><html><HEAD lang="ru"><meta charset="utf-8"><script>boot()</script></head><body></body></html>`)
	out := string(injectReplay(doc, "abc"))
	head := strings.Index(out, `<HEAD lang="ru">`)
	shim := strings.Index(out, "localStorage")
	boot := strings.Index(out, "boot()")
	if head < 0 || shim < head || boot < shim {
		t.Fatalf("snippet must follow <head> and precede page scripts: %s", out)
	}
	if !strings.Contains(out, `src="/rybbit/api/script.js" data-site-id="abc"`) {
		t.Fatalf("script tag missing: %s", out)
	}
}

func TestContentInjectsReplayOnlyWhenConfigured(t *testing.T) {
	app, token := setupDemoProto(t)
	get := func() string {
		rec := httptest.NewRecorder()
		app.routes().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/c/"+token+"/v1/index.html", nil))
		return rec.Body.String()
	}
	if strings.Contains(get(), "/rybbit/api/script.js") {
		t.Fatal("snippet injected without rybbit config")
	}
	app.cfg.RybbitURL, app.cfg.RybbitSiteID = "http://rybbit.invalid", "site8"
	if !strings.Contains(get(), `data-site-id="site8"`) {
		t.Fatal("snippet not injected with rybbit config")
	}
}

func TestContentPreviewSkipsReplay(t *testing.T) {
	app, token := setupDemoProto(t)
	app.cfg.RybbitURL, app.cfg.RybbitSiteID = "http://rybbit.invalid", "site8"
	get := func(query string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		app.routes().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/c/"+token+"/v1/index.html"+query, nil))
		return rec
	}
	rec := get("?preview=1")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "demo") {
		t.Fatalf("preview: %d %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "/rybbit/api/script.js") {
		t.Fatal("preview must not carry the replay snippet")
	}
	if !strings.Contains(get("").Body.String(), `data-site-id="site8"`) {
		t.Fatal("snippet missing without preview")
	}
}

func TestReplayProxyAllowlistAndCORS(t *testing.T) {
	var gotPath, gotXFF, gotUA string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotXFF, gotUA = r.URL.Path, r.Header.Get("X-Forwarded-For"), r.UserAgent()
		_, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Access-Control-Allow-Origin", "https://upstream.example")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(upstream.Close)
	app := newTestApp(t)
	app.cfg.RybbitURL, app.cfg.RybbitSiteID = upstream.URL, "site8"

	do := func(method, path string, body io.Reader) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, body)
		req.Header.Set("X-Forwarded-For", "203.0.113.7")
		req.Header.Set("User-Agent", "reviewer-ua")
		rec := httptest.NewRecorder()
		app.routes().ServeHTTP(rec, req)
		return rec
	}

	rec := do(http.MethodPost, "/rybbit/api/session-replay/record/site8", strings.NewReader(`{"events":[]}`))
	if rec.Code != http.StatusOK || gotPath != "/api/session-replay/record/site8" {
		t.Fatalf("record not proxied: %d %s", rec.Code, gotPath)
	}
	if gotXFF != "203.0.113.7" || gotUA != "reviewer-ua" {
		t.Fatalf("reviewer identity lost: xff=%q ua=%q", gotXFF, gotUA)
	}
	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "*" {
		t.Fatalf("sandboxed document needs ACAO *, got %q", got)
	}

	for _, c := range []struct{ method, path string }{
		{http.MethodPost, "/rybbit/api/session-replay/record/other-site"},
		{http.MethodPost, "/rybbit/api/track"},
		{http.MethodGet, "/rybbit/api/sites"},
		{http.MethodGet, "/rybbit/api/site/tracking-config/other-site"},
	} {
		if rec := do(c.method, c.path, nil); rec.Code != http.StatusNotFound {
			t.Fatalf("%s %s must be refused, got %d", c.method, c.path, rec.Code)
		}
	}

	if rec := do(http.MethodOptions, "/rybbit/api/session-replay/record/site8", nil); rec.Code != http.StatusNoContent || rec.Header().Get("Access-Control-Allow-Origin") != "*" {
		t.Fatalf("preflight: %d %q", rec.Code, rec.Header().Get("Access-Control-Allow-Origin"))
	}
}
