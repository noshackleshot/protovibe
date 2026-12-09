package server

import (
	"bytes"
	"errors"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"
)

var (
	credPasswordRe = regexp.MustCompile(`data-cred="password">([^<]*)<`)
	userIDRe       = regexp.MustCompile(`id="u-([0-9a-f]+)" data-login="([^"]*)"`)
	passwordRe     = regexp.MustCompile(`^[a-km-zA-HJ-NP-Z2-9]{16}$`)
)

func postForm(app *App, path string, form url.Values, cookie *http.Cookie) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	app.routes().ServeHTTP(rec, req)
	return rec
}

func get(app *App, path string, cookie *http.Cookie) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	app.routes().ServeHTTP(rec, req)
	return rec
}

func userForm(name, login string, slugs ...string) url.Values {
	form := url.Values{"name": {name}, "login": {login}}
	for _, slug := range slugs {
		form.Add("proto", slug)
	}
	return form
}

func userIDByLogin(t *testing.T, body, login string) string {
	t.Helper()
	for _, m := range userIDRe.FindAllStringSubmatch(body, -1) {
		if m[2] == login {
			return m[1]
		}
	}
	t.Fatalf("user %s is not on the page", login)
	return ""
}

func createUser(t *testing.T, app *App, name, login string, slugs ...string) (id, password string) {
	t.Helper()
	rec := postForm(app, "/admin/users", userForm(name, login, slugs...), nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("create user %s: %d %s", login, rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	m := credPasswordRe.FindStringSubmatch(body)
	if m == nil {
		t.Fatalf("create user %s: no password on the page", login)
	}
	return userIDByLogin(t, body, login), m[1]
}

func loginAttempt(app *App, login, password, next, remoteAddr string) *httptest.ResponseRecorder {
	form := url.Values{"login": {login}, "password": {password}}
	if next != "" {
		form.Set("next", next)
	}
	req := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if remoteAddr != "" {
		req.RemoteAddr = remoteAddr
	}
	rec := httptest.NewRecorder()
	app.routes().ServeHTTP(rec, req)
	return rec
}

func sessionCookieOf(rec *httptest.ResponseRecorder) *http.Cookie {
	for _, c := range rec.Result().Cookies() {
		if c.Name == sessionCookie {
			return c
		}
	}
	return nil
}

func signIn(t *testing.T, app *App, login, password string) *http.Cookie {
	t.Helper()
	rec := loginAttempt(app, login, password, "", "")
	c := sessionCookieOf(rec)
	if rec.Code != http.StatusSeeOther || c == nil || c.Value == "" {
		t.Fatalf("sign in %s: %d location=%q cookie=%v", login, rec.Code, rec.Header().Get("Location"), c)
	}
	return c
}

func loginRejected(rec *httptest.ResponseRecorder) bool {
	return rec.Code == http.StatusSeeOther && rec.Header().Get("Location") == "/login?error=1" && sessionCookieOf(rec) == nil
}

func sessionRejected(app *App, cookie *http.Cookie) bool {
	rec := get(app, "/my", cookie)
	return rec.Code == http.StatusSeeOther && rec.Header().Get("Location") == "/login?next=/my"
}

func uploadProto(t *testing.T, app *App, slug, project string) Proto {
	t.Helper()
	manifest := `{"project":"` + project + `","title":"Proto ` + slug + `","platform":"web","start":"home","screens":[{"id":"home","title":"Главная"}]}`
	if rec := uploadVersion(t, app, slug, manifest, demoBundle(t)); rec.Code != http.StatusCreated {
		t.Fatalf("upload %s: %d %s", slug, rec.Code, rec.Body.String())
	}
	return mustProto(t, app, slug)
}

func postCommentAs(app *App, token, body string, cookie *http.Cookie) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/p/"+token+"/comments", strings.NewReader(body))
	req.RemoteAddr = "203.0.113.5:1234"
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	app.routes().ServeHTTP(rec, req)
	return rec
}

func countRows(t *testing.T, app *App, query string, args ...any) int {
	t.Helper()
	var n int
	if err := app.st.db.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

func TestGeneratePassword(t *testing.T) {
	seen := map[string]bool{}
	for range 200 {
		p := generatePassword()
		if !passwordRe.MatchString(p) {
			t.Fatalf("password %q: wrong length or alphabet", p)
		}
		if seen[p] {
			t.Fatalf("password %q repeated", p)
		}
		seen[p] = true
	}
}

func TestPasswordHashRoundTrip(t *testing.T) {
	h1, err := hashPassword("x")
	if err != nil {
		t.Fatal(err)
	}
	h2, err := hashPassword("x")
	if err != nil {
		t.Fatal(err)
	}
	if h1 == h2 {
		t.Fatal("two hashes of one password must differ by salt")
	}
	for _, h := range []string{h1, h2} {
		if !strings.HasPrefix(h, "pbkdf2-sha256$") {
			t.Fatalf("hash format: %q", h)
		}
		if !verifyPassword(h, "x") || verifyPassword(h, "y") {
			t.Fatalf("verify is wrong for %q", h)
		}
	}
	for _, junk := range []string{"", "x", "pbkdf2-sha256$abc$AA$AA", "pbkdf2-sha256$1000$!!$!!", "pbkdf2-sha256$1000$AAAA$"} {
		if verifyPassword(junk, "x") {
			t.Fatalf("junk hash %q accepted", junk)
		}
	}
}

func TestAdminUserCreateShowsCredentialsOnce(t *testing.T) {
	app := newTestApp(t)
	app.cfg.BaseURL = "https://proto.example"
	rec := postForm(app, "/admin/users", userForm("Анна", "anna"), nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("Cache-Control = %q", cc)
	}
	body := rec.Body.String()
	m := credPasswordRe.FindStringSubmatch(body)
	if m == nil || !passwordRe.MatchString(m[1]) {
		t.Fatalf("password on the page: %v", m)
	}
	for _, want := range []string{`data-cred="url">https://proto.example/login<`, `data-cred="login">anna<`, "Пользователь создан",
		`data-copy="login"`, `data-copy="password"`, `data-copy="all"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("card missing %q", want)
		}
	}
	signIn(t, app, "anna", m[1])
	if list := get(app, "/admin/users", nil).Body.String(); strings.Contains(list, m[1]) || strings.Contains(list, `id="cred"`) {
		t.Fatal("password must not be shown again")
	}
}

func TestAdminUserCreateStoresNoPlaintext(t *testing.T) {
	app := newTestApp(t)
	var buf bytes.Buffer
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	_, password := createUser(t, app, "Анна", "anna")
	signIn(t, app, "anna", password)
	if rec := loginAttempt(app, "anna", password+"x", "", ""); !loginRejected(rec) {
		t.Fatalf("wrong password accepted: %d", rec.Code)
	}

	for _, path := range []string{app.cfg.DBPath, app.cfg.DBPath + "-wal"} {
		raw, err := os.ReadFile(path)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		if bytes.Contains(raw, []byte(password)) {
			t.Fatalf("plaintext password in %s", path)
		}
	}
	if strings.Contains(buf.String(), password) {
		t.Fatal("plaintext password in the log")
	}
	u, err := app.st.UserByLogin("anna")
	if err != nil || !strings.HasPrefix(u.PasswordHash, "pbkdf2-sha256$") {
		t.Fatalf("stored hash: %q err=%v", u.PasswordHash, err)
	}
}

func TestAdminUserCreateRejectsDuplicateLogin(t *testing.T) {
	app := newTestApp(t)
	createUser(t, app, "Анна", "anna")
	rec := postForm(app, "/admin/users", userForm("Другая Анна", "anna"), nil)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "логин уже занят") {
		t.Fatalf("expected 409 with a message, got %d", rec.Code)
	}
	if strings.Contains(rec.Body.String(), `id="cred"`) {
		t.Fatal("rejected creation must not show credentials")
	}
	if n := countRows(t, app, `SELECT COUNT(*) FROM users`); n != 1 {
		t.Fatalf("users: %d", n)
	}
}

func TestAdminUserCreateValidation(t *testing.T) {
	app := newTestApp(t)
	cases := map[string]url.Values{
		"short login":     userForm("Анна", "ab"),
		"uppercase login": userForm("Анна", "Anna"),
		"space in login":  userForm("Анна", "a b"),
		"long login":      userForm("Анна", strings.Repeat("a", 33)),
		"empty name":      userForm("  ", "anna"),
		"long name":       userForm(strings.Repeat("я", 81), "anna"),
	}
	for name, form := range cases {
		if rec := postForm(app, "/admin/users", form, nil); rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: expected 400, got %d", name, rec.Code)
		}
	}
	if n := countRows(t, app, `SELECT COUNT(*) FROM users`); n != 0 {
		t.Fatalf("users created by invalid forms: %d", n)
	}
	if rec := postForm(app, "/admin/users", userForm(strings.Repeat("я", 80), "a.b_c-1"), nil); rec.Code != http.StatusOK {
		t.Fatalf("boundary values rejected: %d", rec.Code)
	}
}

func userBlock(t *testing.T, body, login string) string {
	t.Helper()
	start := strings.Index(body, `data-login="`+login+`"`)
	if start < 0 {
		t.Fatalf("user %s is not on the page", login)
	}
	end := strings.Index(body[start:], "</summary>")
	return body[start : start+end]
}

func TestAdminUsersListShowsUsers(t *testing.T) {
	app := newTestApp(t)
	a := uploadProto(t, app, "proto-a", "alpha")
	uploadProto(t, app, "proto-b", "beta")
	_, password := createUser(t, app, "Анна", "anna", "proto-a", "proto-b")
	boris, _ := createUser(t, app, "Борис", "boris")
	cookie := signIn(t, app, "anna", password)
	if rec := postCommentAs(app, a.Token, `{"version":1,"screen":"home","x":0.5,"y":10,"text":"t"}`, cookie); rec.Code != http.StatusCreated {
		t.Fatalf("comment: %d %s", rec.Code, rec.Body.String())
	}
	if rec := postForm(app, "/admin/users/"+boris+"/disable", nil, nil); rec.Code != http.StatusSeeOther {
		t.Fatalf("disable: %d", rec.Code)
	}

	body := get(app, "/admin/users", nil).Body.String()
	first := userBlock(t, body, "anna")
	for _, want := range []string{"Анна", "anna", "прототипов: 2", "комментариев: 1"} {
		if !strings.Contains(first, want) {
			t.Fatalf("anna row missing %q: %s", want, first)
		}
	}
	if strings.Contains(first, "не входил") || strings.Contains(first, "отключён") {
		t.Fatalf("anna signed in and is enabled: %s", first)
	}
	second := userBlock(t, body, "boris")
	for _, want := range []string{"Борис", "прототипов: 0", "комментариев: 0", "не входил", "отключён"} {
		if !strings.Contains(second, want) {
			t.Fatalf("boris row missing %q: %s", want, second)
		}
	}
}

func TestAdminUsersCreateFormListsLiveProtosByProject(t *testing.T) {
	app := newTestApp(t)
	uploadProto(t, app, "proto-a", "alpha")
	uploadProto(t, app, "proto-b", "beta")
	gone := uploadProto(t, app, "proto-gone", "alpha")
	if err := app.st.ArchiveProto(gone.ID); err != nil {
		t.Fatal(err)
	}
	body := get(app, "/admin/users", nil).Body.String()
	for _, want := range []string{`<form id="user-create" method="post" action="/admin/users">`,
		`<input type="checkbox" name="proto" value="proto-a">`, `<input type="checkbox" name="proto" value="proto-b">`,
		"<legend>alpha</legend>", "<legend>beta</legend>"} {
		if !strings.Contains(body, want) {
			t.Fatalf("form missing %q", want)
		}
	}
	if strings.Contains(body, "proto-gone") {
		t.Fatal("archived prototype offered in the form")
	}
	if strings.Index(body, "<legend>alpha</legend>") > strings.Index(body, `value="proto-a"`) ||
		strings.Index(body, `value="proto-a"`) > strings.Index(body, "<legend>beta</legend>") {
		t.Fatal("prototypes are not grouped under their project")
	}
}

func TestAdminUsersEmptyState(t *testing.T) {
	rec := get(newTestApp(t), "/admin/users", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Пользователей пока нет.") {
		t.Fatalf("empty state: %d", rec.Code)
	}
}

func TestAdminUserUpdateNameAndAccess(t *testing.T) {
	app := newTestApp(t)
	a := uploadProto(t, app, "proto-a", "alpha")
	b := uploadProto(t, app, "proto-b", "alpha")
	id, password := createUser(t, app, "Анна", "anna", "proto-a")
	cookie := signIn(t, app, "anna", password)

	rec := postForm(app, "/admin/users/"+id+"/update", url.Values{"name": {"Новое"}, "proto": {"proto-b", "no-such"}}, nil)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/admin/users?open="+id {
		t.Fatalf("update: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	u, _ := app.st.User(id)
	access, _ := app.st.UserAccess(id)
	if u.Name != "Новое" || len(access) != 1 || !access[b.ID] || access[a.ID] {
		t.Fatalf("after update: name=%q access=%v", u.Name, access)
	}
	rec = postCommentAs(app, a.Token, `{"version":1,"screen":"home","x":0.5,"y":10,"text":"t"}`, cookie)
	if rec.Code != http.StatusCreated || !strings.Contains(rec.Body.String(), `"author":"Новое"`) {
		t.Fatalf("comment after rename: %d %s", rec.Code, rec.Body.String())
	}
	page := get(app, "/admin/users?open="+id, nil).Body.String()
	if !strings.Contains(page, `data-login="anna" open`) {
		t.Fatal("updated user must be expanded after the redirect")
	}
	// Чекбоксы пользователя: отмечен только открытый ему прототип. В форме создания выше
	// (до первого data-login) ничего не отмечено.
	own := page[strings.Index(page, `data-login="anna"`):]
	if !strings.Contains(own, `name="proto" value="proto-b" checked>`) || !strings.Contains(own, `name="proto" value="proto-a">`) {
		t.Fatal("access checkboxes do not match the stored access")
	}
	if strings.Count(page, " checked>") != 1 {
		t.Fatalf("checked boxes on the page: %d", strings.Count(page, " checked>"))
	}
	if rec := postForm(app, "/admin/users/"+id+"/update", url.Values{"name": {""}}, nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("empty name: %d", rec.Code)
	}
	if rec := postForm(app, "/admin/users/nope/update", url.Values{"name": {"x"}}, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown id: %d", rec.Code)
	}
}

func TestAdminUserResetPasswordRevokesOldPasswordAndSessions(t *testing.T) {
	app := newTestApp(t)
	id, oldPassword := createUser(t, app, "Анна", "anna")
	cookie := signIn(t, app, "anna", oldPassword)

	rec := postForm(app, "/admin/users/"+id+"/reset-password", nil, nil)
	if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("reset: %d cache=%q", rec.Code, rec.Header().Get("Cache-Control"))
	}
	m := credPasswordRe.FindStringSubmatch(rec.Body.String())
	if m == nil || !passwordRe.MatchString(m[1]) || m[1] == oldPassword {
		t.Fatalf("new password: %v", m)
	}
	if !strings.Contains(rec.Body.String(), "Пароль сброшен") {
		t.Fatal("card heading missing")
	}
	if !sessionRejected(app, cookie) {
		t.Fatal("session survived the password reset")
	}
	if rec := loginAttempt(app, "anna", oldPassword, "", ""); !loginRejected(rec) {
		t.Fatalf("old password still works: %d", rec.Code)
	}
	signIn(t, app, "anna", m[1])
}

func TestAdminUserDisableRevokesSessions(t *testing.T) {
	app := newTestApp(t)
	id, password := createUser(t, app, "Анна", "anna")
	cookie := signIn(t, app, "anna", password)

	if rec := postForm(app, "/admin/users/"+id+"/disable", nil, nil); rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/admin/users" {
		t.Fatalf("disable: %d", rec.Code)
	}
	if !sessionRejected(app, cookie) {
		t.Fatal("session survived disabling")
	}
	if rec := loginAttempt(app, "anna", password, "", ""); !loginRejected(rec) {
		t.Fatalf("disabled user signed in: %d", rec.Code)
	}
	if rec := postForm(app, "/admin/users/"+id+"/enable", nil, nil); rec.Code != http.StatusSeeOther {
		t.Fatalf("enable: %d", rec.Code)
	}
	signIn(t, app, "anna", password)
}

func TestAdminUserDeleteKeepsComments(t *testing.T) {
	app := newTestApp(t)
	p := uploadProto(t, app, "proto-a", "alpha")
	id, password := createUser(t, app, "Анна", "anna", "proto-a")
	cookie := signIn(t, app, "anna", password)
	if rec := postCommentAs(app, p.Token, `{"version":1,"screen":"home","x":0.5,"y":10,"text":"останется"}`, cookie); rec.Code != http.StatusCreated {
		t.Fatalf("comment: %d", rec.Code)
	}

	if rec := postForm(app, "/admin/users/"+id+"/delete", nil, nil); rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/admin/users" {
		t.Fatalf("delete: %d", rec.Code)
	}
	left := countRows(t, app, `SELECT (SELECT COUNT(*) FROM users) + (SELECT COUNT(*) FROM user_access) + (SELECT COUNT(*) FROM sessions)`)
	if left != 0 {
		t.Fatalf("%d user/access/session rows left", left)
	}
	if !sessionRejected(app, cookie) {
		t.Fatal("session of a deleted user still works")
	}
	body := get(app, "/p/"+p.Token+"/comments", nil).Body.String()
	if !strings.Contains(body, `"text":"останется"`) || !strings.Contains(body, `"author":"Анна"`) {
		t.Fatalf("comment lost or renamed: %s", body)
	}
	if strings.Contains(body, "user_login") {
		t.Fatalf("comment of a deleted user must look anonymous: %s", body)
	}
}

func TestAdminDeleteProtoDropsAccess(t *testing.T) {
	app := newTestApp(t)
	p := uploadProto(t, app, "proto-a", "alpha")
	uploadProto(t, app, "proto-b", "alpha")
	createUser(t, app, "Анна", "anna", "proto-a", "proto-b")
	if rec := adminDelete(app, "proto-a", nil); rec.Code != http.StatusSeeOther {
		t.Fatalf("delete proto: %d", rec.Code)
	}
	if n := countRows(t, app, `SELECT COUNT(*) FROM user_access WHERE proto_id = ?`, p.ID); n != 0 {
		t.Fatalf("%d access rows to a deleted prototype", n)
	}
	if n := countRows(t, app, `SELECT COUNT(*) FROM user_access`); n != 1 {
		t.Fatalf("access to the other prototype must stay, rows: %d", n)
	}
}

func userSnapshot(t *testing.T, app *App) string {
	t.Helper()
	rows, err := app.st.db.Query(`SELECT id || '|' || name || '|' || password_hash || '|' || disabled ||
		'|' || (SELECT COUNT(*) FROM user_access a WHERE a.user_id = users.id) FROM users ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	return strings.Join(out, "\n")
}

func TestAdminUsersRejectCrossOrigin(t *testing.T) {
	app := newTestApp(t)
	uploadProto(t, app, "proto-a", "alpha")
	id, _ := createUser(t, app, "Анна", "anna", "proto-a")
	before := userSnapshot(t, app)
	posts := 0
	for _, route := range app.userAdminRoutes() {
		method, pattern, _ := strings.Cut(route.Pattern, " ")
		if method != http.MethodPost {
			continue
		}
		posts++
		path := strings.ReplaceAll(pattern, "{id}", id)
		for _, h := range []map[string]string{
			{"Sec-Fetch-Site": "cross-site"},
			{"Origin": "https://evil.example"},
		} {
			req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(userForm("Зло", "evil").Encode()))
			req.Host = "proto.example"
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			for k, v := range h {
				req.Header.Set(k, v)
			}
			rec := httptest.NewRecorder()
			app.routes().ServeHTTP(rec, req)
			if rec.Code != http.StatusForbidden {
				t.Fatalf("%s %v: expected 403, got %d", route.Pattern, h, rec.Code)
			}
		}
	}
	if posts != 6 {
		t.Fatalf("expected 6 changing routes, got %d", posts)
	}
	if after := userSnapshot(t, app); after != before {
		t.Fatalf("cross-origin requests changed users:\n%s\n→\n%s", before, after)
	}
}

func TestUserAdminRoutesOnlyUnderAdmin(t *testing.T) {
	app := newTestApp(t)
	id, _ := createUser(t, app, "Анна", "anna")
	routes := app.userAdminRoutes()
	if len(routes) != 7 {
		t.Fatalf("expected 7 routes, got %d", len(routes))
	}
	for _, route := range routes {
		method, pattern, _ := strings.Cut(route.Pattern, " ")
		if !strings.HasPrefix(pattern, "/admin/users") {
			t.Fatalf("route outside /admin/users: %s", route.Pattern)
		}
		bare := strings.ReplaceAll(strings.TrimPrefix(pattern, "/admin"), "{id}", id)
		req := httptest.NewRequest(method, bare, strings.NewReader(userForm("Зло", "evil").Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		app.routes().ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s %s: expected 404, got %d", method, bare, rec.Code)
		}
	}
	if rec := get(app, "/admin/users", nil); rec.Code != http.StatusOK {
		t.Fatalf("GET /admin/users: %d", rec.Code)
	}
	if n := countRows(t, app, `SELECT COUNT(*) FROM users`); n != 1 {
		t.Fatalf("users after probing bare paths: %d", n)
	}
}
