package server

import (
	"net/http"
	"regexp"
	"strings"
	"testing"
)

var mapScriptRe = regexp.MustCompile(`<script[^>]*map\.js`)

func TestMapViewerLazy(t *testing.T) {
	app, token := setupDemoProto(t)
	rec := get(app, "/p/"+token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("viewer: %d", rec.Code)
	}
	body := rec.Body.String()
	if mapScriptRe.MatchString(body) || strings.Contains(body, `href="/static/map.css"`) {
		t.Fatal("viewer page must not load the map bundle before the map is opened")
	}
	at := strings.Index(body, `id="btnMap"`)
	if at < 0 {
		t.Fatal("viewer has no map button")
	}
	end := strings.Index(body[at:], "</button>")
	if end < 0 {
		t.Fatal("map button is not closed")
	}
	button := body[at : at+end]
	for _, want := range []string{`data-map-js="/static/map.js"`, `data-map-css="/static/map.css"`, `aria-label="Карта версий"`} {
		if !strings.Contains(button, want) {
			t.Fatalf("map button missing %q: %s", want, button)
		}
	}
	if versions := strings.Index(body, `id="versionSelect"`); versions < 0 || versions > at {
		t.Fatalf("map button must follow versionSelect (%d), got %d", versions, at)
	}
}

func TestMapAdminPage(t *testing.T) {
	app, token := setupDemoProto(t)
	rec := get(app, "/admin/protos/demo-proto/map", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("map page: %d %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	header := headerHTML(t, body)
	if !strings.Contains(header, `<a class="tab" href="/" aria-current="page">`) {
		t.Fatalf("map page must mark the prototypes tab as current: %s", header)
	}
	for _, want := range []string{
		`data-proto-map`, `data-mode="admin"`, `data-slug="demo-proto"`, `data-token="` + token + `"`,
		`href="/static/map.css"`, `<script src="/static/map.js" defer>`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("map page missing %q", want)
		}
	}

	if rec := get(app, "/admin/protos/nope/map", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown slug: expected 404, got %d", rec.Code)
	}

	list := getAdmin(t, app)
	if !strings.Contains(list, `<a href="/admin/protos/demo-proto/map">карта версий</a>`) {
		t.Fatal("admin row has no link to the version map")
	}
	if !strings.Contains(list, `class="branch-form"`) {
		t.Fatal("admin row lost the new-branch form")
	}
}

func TestMapStaticFiles(t *testing.T) {
	app := newTestApp(t)
	for path, want := range map[string]string{
		"/static/map.js":           "text/javascript",
		"/static/map.css":          "text/css",
		"/static/map.licenses.txt": "text/plain",
	} {
		rec := get(app, path, nil)
		if rec.Code != http.StatusOK || rec.Body.Len() == 0 {
			t.Fatalf("%s: %d, %d bytes", path, rec.Code, rec.Body.Len())
		}
		if got := rec.Header().Get("Content-Type"); !strings.HasPrefix(got, want) {
			t.Fatalf("%s: Content-Type %q, want %s", path, got, want)
		}
		if path != "/static/map.licenses.txt" {
			continue
		}
		for _, pkg := range []string{"@xyflow/react@", "react@", "react-dom@", "@dagrejs/dagre@"} {
			if !strings.Contains(rec.Body.String(), "\n"+pkg) {
				t.Fatalf("licences file does not name %s", pkg)
			}
		}
	}
}
