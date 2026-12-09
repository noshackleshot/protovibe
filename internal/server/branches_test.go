package server

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"
)

func branchManifest(branch string, from int) string {
	m := strings.TrimSuffix(strings.TrimSpace(basicManifest()), "}")
	if branch != "" {
		m += fmt.Sprintf(`,"branch":%q`, branch)
	}
	if from != 0 {
		m += fmt.Sprintf(`,"from":%d`, from)
	}
	return m + "}"
}

type publishResult struct {
	Code       int
	Body       string
	Version    int    `json:"version"`
	Branch     string `json:"branch"`
	Parent     int    `json:"parent"`
	Token      string `json:"token"`
	URL        string `json:"url"`
	VersionURL string `json:"version_url"`
	ContentURL string `json:"content_url"`
}

func publish(t *testing.T, app *App, slug, manifest string) publishResult {
	t.Helper()
	rec := uploadVersion(t, app, slug, manifest, demoBundle(t))
	out := publishResult{Code: rec.Code, Body: rec.Body.String()}
	if rec.Code == http.StatusCreated {
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("publish %s: %v", slug, err)
		}
	}
	return out
}

func mustPublish(t *testing.T, app *App, slug, manifest string, version int, branch string, parent int) publishResult {
	t.Helper()
	got := publish(t, app, slug, manifest)
	if got.Code != http.StatusCreated || got.Version != version || got.Branch != branch || got.Parent != parent {
		t.Fatalf("publish %s: want 201 v%d %s parent %d, got %d v%d %q parent %d: %s",
			manifest, version, branch, parent, got.Code, got.Version, got.Branch, got.Parent, got.Body)
	}
	return got
}

// seedTree: demo-proto с v1 → v2 → v3 в main и веткой alt от v2 с v4, v5.
func seedTree(t *testing.T) (*App, string) {
	t.Helper()
	app := newTestApp(t)
	token := mustPublish(t, app, "demo-proto", basicManifest(), 1, "main", 0).Token
	mustPublish(t, app, "demo-proto", basicManifest(), 2, "main", 1)
	mustPublish(t, app, "demo-proto", basicManifest(), 3, "main", 2)
	mustPublish(t, app, "demo-proto", branchManifest("alt", 2), 4, "alt", 2)
	mustPublish(t, app, "demo-proto", branchManifest("alt", 0), 5, "alt", 4)
	return app, token
}

func branchList(t *testing.T, app *App, slug string) []string {
	t.Helper()
	branches, err := app.st.Branches(mustProto(t, app, slug).ID)
	if err != nil {
		t.Fatalf("branches: %v", err)
	}
	out := make([]string, 0, len(branches))
	for _, b := range branches {
		out = append(out, fmt.Sprintf("%s/%d/%d", b.Name, b.Base, b.Head))
	}
	return out
}

func wantBranches(t *testing.T, app *App, slug string, want ...string) {
	t.Helper()
	if got := branchList(t, app, slug); !reflect.DeepEqual(got, want) {
		t.Fatalf("branches: want %v, got %v", want, got)
	}
}

func apiCreateBranch(app *App, slug, body, bearer string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/protos/"+slug+"/branches", strings.NewReader(body))
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	rec := httptest.NewRecorder()
	app.routes().ServeHTTP(rec, req)
	return rec
}

func adminCreateBranch(app *App, slug, name, from, fetchSite string) *httptest.ResponseRecorder {
	form := url.Values{"name": {name}, "from": {from}}
	req := httptest.NewRequest(http.MethodPost, "/admin/protos/"+slug+"/branches", strings.NewReader(form.Encode()))
	req.Host = "proto.example"
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Sec-Fetch-Site", fetchSite)
	rec := httptest.NewRecorder()
	app.routes().ServeHTTP(rec, req)
	return rec
}

func versionRows(t *testing.T, db *sql.DB) []string {
	t.Helper()
	rows, err := db.Query(`SELECT n, branch, COALESCE(parent, 0) FROM versions WHERE proto_id = 'p1' ORDER BY n`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var n, parent int
		var branch string
		if err := rows.Scan(&n, &branch, &parent); err != nil {
			t.Fatal(err)
		}
		out = append(out, fmt.Sprintf("%d:%s:%d", n, branch, parent))
	}
	return out
}

// База до веток: у versions нет branch и parent, таблицы branches нет. С такой базой сервис
// работает на проде, и после выкладки она должна открыться сама.
func TestOpenStoreMigratesBranches(t *testing.T) {
	path := t.TempDir() + "/proto.db"
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(oldCommentsSchema + `
		CREATE TABLE versions (
		  proto_id TEXT NOT NULL REFERENCES protos(id) ON DELETE CASCADE, n INTEGER NOT NULL,
		  manifest TEXT NOT NULL, note TEXT NOT NULL DEFAULT '', created_at TEXT NOT NULL,
		  PRIMARY KEY (proto_id, n)
		);
		INSERT INTO versions VALUES ('p1',1,'{}','','2026-01-01T00:00:00Z');
		INSERT INTO versions VALUES ('p1',2,'{}','','2026-01-02T00:00:00Z');
		INSERT INTO versions VALUES ('p1',3,'{}','','2026-01-03T00:00:00Z');`); err != nil {
		t.Fatalf("old schema: %v", err)
	}
	db.Close()

	st, err := openStore(path)
	if err != nil {
		t.Fatalf("open 1: %v", err)
	}
	if got, want := versionRows(t, st.db), []string{"1:main:0", "2:main:1", "3:main:2"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("open 1: versions want %v, got %v", want, got)
	}
	var name string
	var base sql.NullInt64
	if err := st.db.QueryRow(`SELECT name, base FROM branches WHERE proto_id = 'p1'`).Scan(&name, &base); err != nil || name != "main" || base.Valid {
		t.Fatalf("open 1: want the only branch (main, NULL), got %q base=%v err=%v", name, base, err)
	}
	v := Version{ProtoID: "p1", Branch: "alt", CreatedAt: time.Now().UTC()}
	if err := st.CreateVersion(&v, 2); err != nil || v.N != 4 || v.Parent != 2 {
		t.Fatalf("version in alt: n=%d parent=%d err=%v", v.N, v.Parent, err)
	}
	st.Close()

	st, err = openStore(path)
	if err != nil {
		t.Fatalf("open 2: %v", err)
	}
	defer st.Close()
	if got, want := versionRows(t, st.db), []string{"1:main:0", "2:main:1", "3:main:2", "4:alt:2"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("open 2: versions want %v, got %v", want, got)
	}
	var n int
	if err := st.db.QueryRow(`SELECT COUNT(*) FROM branches`).Scan(&n); err != nil || n != 2 {
		t.Fatalf("open 2: branches=%d err=%v", n, err)
	}
}

func TestPublishWithoutBranchGoesToMain(t *testing.T) {
	app := newTestApp(t)
	for i, parent := range []int{0, 1} {
		got := mustPublish(t, app, "demo-proto", basicManifest(), i+1, "main", parent)
		if got.Token == "" || got.URL == "" || got.VersionURL == "" || got.ContentURL == "" {
			t.Fatalf("v%d: response lost a field: %s", i+1, got.Body)
		}
	}
	wantBranches(t, app, "demo-proto", "main/0/2")
}

func TestPublishNewBranchWithFrom(t *testing.T) {
	app := newTestApp(t)
	for i := range 3 {
		mustPublish(t, app, "demo-proto", basicManifest(), i+1, "main", i)
	}
	alt := strings.Replace(branchManifest("alt", 2), `"title":"Demo"`, `"title":"Вариант","platform":"mobile"`, 1)
	alt = strings.Replace(alt, `"platform":"web",`, "", 1)
	mustPublish(t, app, "demo-proto", alt, 4, "alt", 2)
	wantBranches(t, app, "demo-proto", "main/0/3", "alt/2/4")
	if p := mustProto(t, app, "demo-proto"); p.Title != "Demo" || p.Platform != PlatformWeb {
		t.Fatalf("card must follow main, got title=%q platform=%q", p.Title, p.Platform)
	}
}

func TestPublishIntoExistingBranchUsesHead(t *testing.T) {
	app, _ := seedTree(t)
	mustPublish(t, app, "demo-proto", branchManifest("alt", 0), 6, "alt", 5)
	mustPublish(t, app, "demo-proto", branchManifest("alt", 6), 7, "alt", 6)
	// Последняя по номеру версия в alt, но main продолжается от своей головы.
	mustPublish(t, app, "demo-proto", basicManifest(), 8, "main", 3)
}

func TestPublishIntoEmptyBranchUsesBase(t *testing.T) {
	app, _ := seedTree(t)
	if err := app.st.CreateBranch(mustProto(t, app, "demo-proto").ID, "draft", 3, time.Now().UTC()); err != nil {
		t.Fatalf("create branch: %v", err)
	}
	mustPublish(t, app, "demo-proto", branchManifest("draft", 0), 6, "draft", 3)
}

func TestPublishBranchInputErrors(t *testing.T) {
	app, _ := seedTree(t)
	cases := []struct {
		name, slug, branch string
		from, code         int
		inBody             string
	}{
		{"new branch without from", "demo-proto", "new", 0, http.StatusBadRequest, "from"},
		{"unknown from, existing branch", "demo-proto", "alt", 99, http.StatusBadRequest, "v99"},
		{"unknown from, main", "demo-proto", "", 99, http.StatusBadRequest, "v99"},
		{"bad branch name", "demo-proto", "Bad Name", 1, http.StatusBadRequest, "branch"},
		{"from is not the head of alt", "demo-proto", "alt", 2, http.StatusConflict, "v5"},
		{"from is not the head of main", "demo-proto", "", 1, http.StatusConflict, "v3"},
		{"first version outside main", "fresh-proto", "alt", 1, http.StatusBadRequest, "main"},
	}
	for _, c := range cases {
		got := publish(t, app, c.slug, branchManifest(c.branch, c.from))
		if got.Code != c.code || !strings.Contains(got.Body, c.inBody) {
			t.Fatalf("%s: want %d with %q, got %d %s", c.name, c.code, c.inBody, got.Code, got.Body)
		}
		if _, err := app.st.ProtoBySlug("fresh-proto"); err != errNotFound {
			t.Fatalf("%s: fresh-proto must not be created, err=%v", c.name, err)
		}
		versions, err := app.st.Versions(mustProto(t, app, "demo-proto").ID)
		if err != nil || len(versions) != 5 {
			t.Fatalf("%s: versions=%d err=%v", c.name, len(versions), err)
		}
		wantBranches(t, app, "demo-proto", "main/0/3", "alt/2/5")
	}
}

func TestViewerOpensMainHeadAndBranchHead(t *testing.T) {
	app, token := seedTree(t)
	if rec := apiCreateBranch(app, "demo-proto", `{"name":"draft","from":3}`, testToken); rec.Code != http.StatusCreated {
		t.Fatalf("draft: %d %s", rec.Code, rec.Body.String())
	}
	for _, c := range []struct {
		query   string
		version string // пусто — 404
	}{
		{"", "3"}, {"?branch=alt", "5"}, {"?branch=nope", ""}, {"?branch=draft", ""},
		{"?v=4", "4"}, {"?branch=alt&v=1", "1"}, {"?v=99", ""},
	} {
		rec := get(app, "/p/"+token+c.query, nil)
		if c.version == "" {
			if rec.Code != http.StatusNotFound {
				t.Fatalf("%q: want 404, got %d", c.query, rec.Code)
			}
			continue
		}
		body := rec.Body.String()
		if rec.Code != http.StatusOK || !strings.Contains(body, `data-version="`+c.version+`"`) {
			t.Fatalf("%q: want version %s, got %d", c.query, c.version, rec.Code)
		}
		if strings.Contains(body, "data-versions") {
			t.Fatalf("%q: data-versions must be gone", c.query)
		}
	}

	userID, _ := createUser(t, app, "Катя", "katya", "demo-proto")
	protos, err := app.st.UserProtos(userID)
	if err != nil || len(protos) != 1 || protos[0].Latest != 3 {
		t.Fatalf("/my must show the head of main: %+v err=%v", protos, err)
	}
}

func keysOf(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func TestPublicVersionsTree(t *testing.T) {
	app, token := seedTree(t)
	for range 2 {
		if rec := postComment(app, token, `{"version":2,"screen":"home","x":0.5,"y":10,"text":"t","author":"катя"}`); rec.Code != http.StatusCreated {
			t.Fatalf("comment: %d %s", rec.Code, rec.Body.String())
		}
	}
	comments, _ := app.st.Comments(mustProto(t, app, "demo-proto").ID, CommentFilter{})
	if err := app.st.ResolveComment(comments[0].ID, "", time.Now().UTC()); err != nil {
		t.Fatalf("resolve: %v", err)
	}

	rec := get(app, "/p/"+token+"/versions", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("want 200, got %d %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, leak := range []string{token, "demo-proto", "manifest", "/c/"} {
		if strings.Contains(body, leak) {
			t.Fatalf("response must not contain %q: %s", leak, body)
		}
	}
	var top map[string]any
	var tree struct {
		Versions []map[string]any `json:"versions"`
		Branches []map[string]any `json:"branches"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &top); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &tree); err != nil {
		t.Fatal(err)
	}
	if got := keysOf(top); !reflect.DeepEqual(got, []string{"branches", "versions"}) {
		t.Fatalf("top-level keys: %v", got)
	}
	var versions, branches []string
	for _, v := range tree.Versions {
		if got := keysOf(v); !reflect.DeepEqual(got, []string{"branch", "created_at", "n", "note", "open_comments", "parent"}) {
			t.Fatalf("version keys: %v", got)
		}
		versions = append(versions, fmt.Sprintf("%v:%v/%v:%v", v["n"], v["branch"], v["parent"], v["open_comments"]))
	}
	for _, b := range tree.Branches {
		if got := keysOf(b); !reflect.DeepEqual(got, []string{"base", "head", "name"}) {
			t.Fatalf("branch keys: %v", got)
		}
		branches = append(branches, fmt.Sprintf("%v %v %v", b["name"], b["base"], b["head"]))
	}
	if want := []string{"1:main/0:0", "2:main/1:1", "3:main/2:0", "4:alt/2:0", "5:alt/4:0"}; !reflect.DeepEqual(versions, want) {
		t.Fatalf("versions: want %v, got %v", want, versions)
	}
	if want := []string{"main 0 3", "alt 2 5"}; !reflect.DeepEqual(branches, want) {
		t.Fatalf("branches: want %v, got %v", want, branches)
	}

	if rec := get(app, "/p/unknown-token/versions", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown token: want 404, got %d", rec.Code)
	}
	if err := app.st.ArchiveProto(mustProto(t, app, "demo-proto").ID); err != nil {
		t.Fatal(err)
	}
	if rec := get(app, "/p/"+token+"/versions", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("archived: want 404, got %d", rec.Code)
	}
}

func TestAPICreateBranch(t *testing.T) {
	app, _ := seedTree(t)
	rec := apiCreateBranch(app, "demo-proto", `{"name":"draft","from":3}`, testToken)
	var b Branch
	if err := json.Unmarshal(rec.Body.Bytes(), &b); rec.Code != http.StatusCreated || err != nil || b.Name != "draft" || b.Base != 3 || b.Head != 0 {
		t.Fatalf("create: %d %s", rec.Code, rec.Body.String())
	}
	for _, c := range []struct {
		name, slug, body, bearer string
		code                     int
	}{
		{"repeat", "demo-proto", `{"name":"draft","from":3}`, testToken, http.StatusConflict},
		{"main is taken", "demo-proto", `{"name":"main","from":1}`, testToken, http.StatusConflict},
		{"bad name", "demo-proto", `{"name":"Bad","from":1}`, testToken, http.StatusBadRequest},
		{"no from", "demo-proto", `{"name":"x"}`, testToken, http.StatusBadRequest},
		{"unknown from", "demo-proto", `{"name":"x","from":99}`, testToken, http.StatusBadRequest},
		{"unknown slug", "no-such-proto", `{"name":"x","from":1}`, testToken, http.StatusNotFound},
		{"no bearer", "demo-proto", `{"name":"x","from":1}`, "", http.StatusUnauthorized},
	} {
		if rec := apiCreateBranch(app, c.slug, c.body, c.bearer); rec.Code != c.code {
			t.Fatalf("%s: want %d, got %d %s", c.name, c.code, rec.Code, rec.Body.String())
		}
	}
	wantBranches(t, app, "demo-proto", "main/0/3", "alt/2/5", "draft/3/0")
}

func TestAdminCreateBranchForm(t *testing.T) {
	app, _ := seedTree(t)
	rec := adminCreateBranch(app, "demo-proto", "draft", "3", "same-origin")
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/?open=demo-proto" {
		t.Fatalf("want 303 to /?open=demo-proto, got %d %q %s", rec.Code, rec.Header().Get("Location"), rec.Body.String())
	}
	wantBranches(t, app, "demo-proto", "main/0/3", "alt/2/5", "draft/3/0")
	if rec := adminCreateBranch(app, "demo-proto", "draft", "3", "same-origin"); rec.Code != http.StatusConflict {
		t.Fatalf("repeat: want 409, got %d", rec.Code)
	}
}

func TestAdminCreateBranchRejectsCrossOrigin(t *testing.T) {
	app, _ := seedTree(t)
	if rec := adminCreateBranch(app, "demo-proto", "draft", "3", "cross-site"); rec.Code != http.StatusForbidden {
		t.Fatalf("want 403, got %d", rec.Code)
	}
	wantBranches(t, app, "demo-proto", "main/0/3", "alt/2/5")
}

func TestPurgeProtoRemovesBranches(t *testing.T) {
	app, _ := seedTree(t)
	id := mustProto(t, app, "demo-proto").ID
	if rec := adminDelete(app, "demo-proto", map[string]string{"Sec-Fetch-Site": "same-origin"}); rec.Code != http.StatusSeeOther {
		t.Fatalf("delete: %d %s", rec.Code, rec.Body.String())
	}
	if n := countRows(t, app, `SELECT COUNT(*) FROM branches WHERE proto_id = ?`, id); n != 0 {
		t.Fatalf("branches left after delete: %d", n)
	}
	mustPublish(t, app, "demo-proto", basicManifest(), 1, "main", 0)
}

func TestAPIProtoExposesBranches(t *testing.T) {
	app, _ := seedTree(t)
	apiGet := func(path string, into any) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer "+testToken)
		rec := httptest.NewRecorder()
		app.routes().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body.String())
		}
		if err := json.Unmarshal(rec.Body.Bytes(), into); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
	}
	var one struct {
		Branches []Branch `json:"branches"`
		Versions []struct {
			N      int
			Branch string
			Parent int
		} `json:"versions"`
	}
	apiGet("/api/protos/demo-proto", &one)
	if len(one.Branches) != 2 || one.Branches[0] != (Branch{Name: "main", Head: 3}) || one.Branches[1] != (Branch{Name: "alt", Base: 2, Head: 5}) {
		t.Fatalf("branches: %+v", one.Branches)
	}
	if len(one.Versions) != 5 || one.Versions[3].N != 4 || one.Versions[3].Branch != "alt" || one.Versions[3].Parent != 2 {
		t.Fatalf("versions: %+v", one.Versions)
	}
	var list []struct {
		Slug   string `json:"slug"`
		Latest int    `json:"latest"`
	}
	apiGet("/api/protos", &list)
	if len(list) != 1 || list[0].Latest != 3 {
		t.Fatalf("latest must be the head of main: %+v", list)
	}
}

func TestAdminGroupsVersionsByBranch(t *testing.T) {
	app, token := seedTree(t)
	if rec := apiCreateBranch(app, "demo-proto", `{"name":"draft","from":3}`, testToken); rec.Code != http.StatusCreated {
		t.Fatalf("draft: %d %s", rec.Code, rec.Body.String())
	}
	body := getAdmin(t, app)
	want := []string{
		`data-branch="main"`, `data-branch="alt"`, `data-branch="draft"`, "от v2", "версий пока нет",
		`<span class="p-ver mono">v3</span>`, "/c/" + token + "/v3/index.html?preview=1",
		`action="/admin/protos/demo-proto/branches"`, `name="name"`, `name="from"`,
		`<details class="proto">`,
	}
	for n := 1; n <= 5; n++ {
		want = append(want, fmt.Sprintf(`href="/p/%s?v=%d"`, token, n))
	}
	for _, w := range want {
		if !strings.Contains(body, w) {
			t.Fatalf("admin page must contain %s", w)
		}
	}
	if n := strings.Count(body, `class="latest"`); n != 2 {
		t.Fatalf("want two branch heads marked, got %d", n)
	}
	if strings.Contains(body, "/v5/index.html?preview=1") {
		t.Fatal("preview must come from the head of main, not from the latest version")
	}

	if rec := get(app, "/?open=demo-proto", nil); !strings.Contains(rec.Body.String(), `<details class="proto" open>`) {
		t.Fatal("?open= must expand the row")
	}

	if err := app.st.ArchiveProto(mustProto(t, app, "demo-proto").ID); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(getAdmin(t, app), `action="/admin/protos/demo-proto/branches"`) {
		t.Fatal("archived proto must not offer a new branch")
	}
}
