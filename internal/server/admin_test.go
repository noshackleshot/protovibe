package server

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func adminDelete(app *App, slug string, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/admin/protos/"+slug+"/delete", nil)
	req.Host = "proto.example"
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	app.routes().ServeHTTP(rec, req)
	return rec
}

func TestAdminListShowsArchivedAndAllComments(t *testing.T) {
	app, token := setupDemoProto(t)
	for _, text := range []string{"первый", "второй"} {
		if rec := postComment(app, token, `{"version":1,"screen":"home","x":0.5,"y":10,"text":"`+text+`","author":"катя"}`); rec.Code != http.StatusCreated {
			t.Fatalf("comment: %d %s", rec.Code, rec.Body.String())
		}
	}
	comments, _ := app.st.Comments(mustProto(t, app, "demo-proto").ID, CommentFilter{})
	if err := app.st.ResolveComment(comments[0].ID, "поправил в v2", comments[0].CreatedAt); err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if err := app.st.ArchiveProto(mustProto(t, app, "demo-proto").ID); err != nil {
		t.Fatalf("archive: %v", err)
	}

	rec := httptest.NewRecorder()
	app.routes().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{"Demo", "архив", "первый", "второй", "поправил в v2", "Главная", "/admin/protos/demo-proto/delete", "?v=1#/home"} {
		if !strings.Contains(body, want) {
			t.Fatalf("admin page missing %q", want)
		}
	}
}

func TestAdminDeletePurgesProto(t *testing.T) {
	app, token := setupDemoProto(t)
	if rec := postComment(app, token, `{"version":1,"screen":"home","x":0.5,"y":10,"text":"x","author":"катя"}`); rec.Code != http.StatusCreated {
		t.Fatalf("comment: %d", rec.Code)
	}
	id := mustProto(t, app, "demo-proto").ID

	rec := adminDelete(app, "demo-proto", map[string]string{"Sec-Fetch-Site": "same-origin"})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("expected 303, got %d: %s", rec.Code, rec.Body.String())
	}
	if _, err := app.st.ProtoBySlug("demo-proto"); !errors.Is(err, errNotFound) {
		t.Fatalf("proto still in db: %v", err)
	}
	var left int
	_ = app.st.db.QueryRow(`SELECT (SELECT COUNT(*) FROM comments WHERE proto_id = ?) + (SELECT COUNT(*) FROM versions WHERE proto_id = ?)`, id, id).Scan(&left)
	if left != 0 {
		t.Fatalf("%d comment/version rows left", left)
	}
	if _, err := os.Stat(filepath.Join(app.cfg.DataDir, "protos", "demo-proto")); !os.IsNotExist(err) {
		t.Fatalf("files left: %v", err)
	}
	if rec := uploadVersion(t, app, "demo-proto", basicManifest(), demoBundle(t)); rec.Code != http.StatusCreated {
		t.Fatalf("slug not reusable after delete: %d %s", rec.Code, rec.Body.String())
	}
}

func TestAdminDeleteRejectsCrossOrigin(t *testing.T) {
	app, _ := setupDemoProto(t)
	for _, h := range []map[string]string{
		{"Sec-Fetch-Site": "cross-site"},
		{"Origin": "https://evil.example"},
	} {
		if rec := adminDelete(app, "demo-proto", h); rec.Code != http.StatusForbidden {
			t.Fatalf("%v: expected 403, got %d", h, rec.Code)
		}
	}
	mustProto(t, app, "demo-proto")
}

func TestAdminDeleteUnknown404(t *testing.T) {
	app := newTestApp(t)
	if rec := adminDelete(app, "nope", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d", rec.Code)
	}
}

func mustProto(t *testing.T, app *App, slug string) Proto {
	t.Helper()
	p, err := app.st.ProtoBySlug(slug)
	if err != nil {
		t.Fatalf("proto %s: %v", slug, err)
	}
	return p
}

func getAdmin(t *testing.T, app *App) string {
	t.Helper()
	rec := httptest.NewRecorder()
	app.routes().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	return rec.Body.String()
}

func TestAdminListPreviewIframes(t *testing.T) {
	app, token := setupDemoProto(t)
	if rec := uploadVersion(t, app, "demo-proto", basicManifest(), demoBundle(t)); rec.Code != http.StatusCreated {
		t.Fatalf("v2: %d %s", rec.Code, rec.Body.String())
	}
	old := `{"project":"legacy","title":"Old","platform":"mobile","start":"home","screens":[{"id":"home","title":"Главная"}]}`
	if rec := uploadVersion(t, app, "old-proto", old, demoBundle(t)); rec.Code != http.StatusCreated {
		t.Fatalf("old-proto: %d %s", rec.Code, rec.Body.String())
	}
	oldProto := mustProto(t, app, "old-proto")
	if err := app.st.ArchiveProto(oldProto.ID); err != nil {
		t.Fatalf("archive: %v", err)
	}

	body := getAdmin(t, app)
	iframes := regexp.MustCompile(`<iframe[^>]*>`).FindAllString(body, -1)
	if len(iframes) == 0 {
		t.Fatal("no preview iframes")
	}
	suffix := "/c/" + token + "/v2/index.html?preview=1\""
	for _, f := range iframes {
		src := regexp.MustCompile(`src="([^"]*)"`).FindStringSubmatch(f)
		if src == nil || !strings.HasSuffix(src[0], suffix) {
			t.Fatalf("iframe src must end with %s: %s", suffix, f)
		}
		for _, want := range []string{`sandbox="allow-scripts"`, `loading="lazy"`, `tabindex="-1"`, `aria-hidden="true"`} {
			if !strings.Contains(f, want) {
				t.Fatalf("iframe missing %s: %s", want, f)
			}
		}
		for _, bad := range []string{"allow-popups", "allow-forms"} {
			if strings.Contains(f, bad) {
				t.Fatalf("iframe must not have %s: %s", bad, f)
			}
		}
	}
	if strings.Contains(body, "/c/"+oldProto.Token+"/") {
		t.Fatal("archived proto must not have a preview iframe")
	}
	if !strings.Contains(body, "архив") {
		t.Fatal("archived placeholder missing")
	}
	live := strings.Index(body, `data-slug="demo-proto"`)
	group := strings.Index(body, ">Архив<")
	archived := strings.Index(body, `data-slug="old-proto"`)
	if live < 0 || group < live || archived < group {
		t.Fatalf("archive group must follow live rows: live=%d group=%d archived=%d", live, group, archived)
	}
}

func TestAdminVersionsLinkToViewer(t *testing.T) {
	app, token := setupDemoProto(t)
	for range 2 {
		if rec := uploadVersion(t, app, "demo-proto", basicManifest(), demoBundle(t)); rec.Code != http.StatusCreated {
			t.Fatalf("upload: %d %s", rec.Code, rec.Body.String())
		}
	}
	body := getAdmin(t, app)
	for _, n := range []string{"1", "2", "3"} {
		if !strings.Contains(body, `href="/p/`+token+`?v=`+n+`"`) {
			t.Fatalf("version %s link missing", n)
		}
	}
	if !strings.Contains(body, `class="latest"`) {
		t.Fatal("latest version not marked")
	}
	if strings.Index(body, "?v=3\"") > strings.Index(body, "?v=1\"") {
		t.Fatal("versions must go newest first")
	}
}

func TestAdminCommentsOpenFirst(t *testing.T) {
	app, token := setupDemoProto(t)
	for _, text := range []string{"старый", "новый"} {
		if rec := postComment(app, token, `{"version":1,"screen":"home","x":0.5,"y":10,"text":"`+text+`","author":"катя"}`); rec.Code != http.StatusCreated {
			t.Fatalf("comment: %d %s", rec.Code, rec.Body.String())
		}
	}
	comments, _ := app.st.Comments(mustProto(t, app, "demo-proto").ID, CommentFilter{})
	if err := app.st.ResolveComment(comments[0].ID, "поправлено", comments[0].CreatedAt); err != nil {
		t.Fatalf("resolve: %v", err)
	}
	body := getAdmin(t, app)
	if strings.Index(body, "новый") > strings.Index(body, "старый") {
		t.Fatal("open comments must go before resolved ones")
	}
	if !strings.Contains(body, "поправлено") {
		t.Fatal("reply to resolved comment missing")
	}
}

func TestAdminEmptyState(t *testing.T) {
	body := getAdmin(t, newTestApp(t))
	if !strings.Contains(body, "Прототипов пока нет.") {
		t.Fatal("empty state text missing")
	}
	if strings.Contains(body, "<iframe") {
		t.Fatal("empty admin must not have iframes")
	}
}

func TestAdminShowsCommentElement(t *testing.T) {
	app, token := setupDemoProto(t)
	postComment(app, token, commentWithTarget)
	postComment(app, token, `{"version":1,"screen":"home","x":0.5,"y":10,"text":"без привязки","author":"a"}`)
	rec := httptest.NewRecorder()
	app.routes().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	body := rec.Body.String()
	if !strings.Contains(body, `<p class="c-el mono">button «Остановить»</p>`) {
		t.Fatalf("admin must show the element of a targeted comment: %s", body)
	}
	if strings.Count(body, `class="c-el`) != 1 {
		t.Fatal("a comment without target must not get an element line")
	}
}

func TestAdminMarksUserComments(t *testing.T) {
	app, token := setupDemoProto(t)
	_, password := createUser(t, app, "Анна", "anna")
	if rec := postCommentAs(app, token, `{"version":1,"screen":"home","x":0.5,"y":10,"text":"от пользователя"}`, signIn(t, app, "anna", password)); rec.Code != http.StatusCreated {
		t.Fatalf("user comment: %d %s", rec.Code, rec.Body.String())
	}
	if rec := postComment(app, token, `{"version":1,"screen":"home","x":0.5,"y":10,"text":"без входа","author":"катя"}`); rec.Code != http.StatusCreated {
		t.Fatalf("anonymous comment: %d", rec.Code)
	}
	body := getAdmin(t, app)
	if !strings.Contains(body, `<span class="c-who user mono">@anna</span>`) {
		t.Fatal("user comment must be marked with the login")
	}
	if strings.Count(body, `class="c-who user`) != 1 || strings.Count(body, `<span class="c-who anon">аноним</span>`) != 1 {
		t.Fatal("exactly one comment of each kind expected")
	}
	user := strings.Index(body, "от пользователя")
	anon := strings.Index(body, "без входа")
	mark := strings.Index(body, "@anna")
	if mark > user || user > anon {
		t.Fatalf("login mark must belong to the user comment: mark=%d user=%d anon=%d", mark, user, anon)
	}
}
