package server

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestLoginSetsSessionCookie(t *testing.T) {
	app := newTestApp(t)
	id, password := createUser(t, app, "Анна", "anna")
	rec := loginAttempt(app, " Anna ", password, "", "")
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/my" {
		t.Fatalf("login: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	c := sessionCookieOf(rec)
	if c == nil {
		t.Fatal("no session cookie")
	}
	if !c.HttpOnly || c.SameSite != http.SameSiteLaxMode || c.Path != "/" || c.Domain != "" || c.Secure || c.MaxAge != 2592000 {
		t.Fatalf("cookie attributes: %+v", c)
	}
	if len(c.Value) < 43 {
		t.Fatalf("session token shorter than 32 bytes: %d chars", len(c.Value))
	}
	if n := countRows(t, app, `SELECT COUNT(*) FROM sessions WHERE token_hash = ?`, c.Value); n != 0 {
		t.Fatal("session token stored as is")
	}
	if n := countRows(t, app, `SELECT COUNT(*) FROM sessions WHERE token_hash = ? AND user_id = ?`, sessionHash(c.Value), id); n != 1 {
		t.Fatal("session hash not stored")
	}
	if u, _ := app.st.User(id); u.LastLoginAt == nil {
		t.Fatal("last_login_at not set")
	}
}

func TestLoginCookieSecureFollowsBaseURL(t *testing.T) {
	app := newTestApp(t)
	app.cfg.BaseURL = "https://proto.example"
	_, password := createUser(t, app, "Анна", "anna")
	if c := signIn(t, app, "anna", password); !c.Secure {
		t.Fatal("cookie must be Secure when BASE_URL is https")
	}
}

func TestLoginFailuresAreIdentical(t *testing.T) {
	app := newTestApp(t)
	_, password := createUser(t, app, "Анна", "anna")
	off, offPassword := createUser(t, app, "Вера", "vera")
	if rec := postForm(app, "/admin/users/"+off+"/disable", nil, nil); rec.Code != http.StatusSeeOther {
		t.Fatalf("disable: %d", rec.Code)
	}
	attempts := map[string][2]string{
		"wrong password": {"anna", password + "x"},
		"unknown login":  {"nobody", password},
		"disabled user":  {"vera", offPassword},
	}
	for name, a := range attempts {
		rec := loginAttempt(app, a[0], a[1], "", "")
		if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login?error=1" {
			t.Fatalf("%s: %d %q", name, rec.Code, rec.Header().Get("Location"))
		}
		if rec.Body.Len() != 0 {
			t.Fatalf("%s: body %q", name, rec.Body.String())
		}
		if len(rec.Result().Header.Values("Set-Cookie")) != 0 {
			t.Fatalf("%s: Set-Cookie on a failed login", name)
		}
	}
	if n := countRows(t, app, `SELECT COUNT(*) FROM sessions`); n != 0 {
		t.Fatalf("sessions after failed logins: %d", n)
	}
	page := get(app, "/login?error=1", nil).Body.String()
	if !strings.Contains(page, "Неверный логин или пароль") {
		t.Fatal("error text missing")
	}
	if strings.Contains(get(app, "/login", nil).Body.String(), "Неверный логин или пароль") {
		t.Fatal("error text without ?error=1")
	}
}

func TestLoginRateLimitedByLogin(t *testing.T) {
	app := newTestApp(t)
	_, password := createUser(t, app, "Анна", "anna")
	_, other := createUser(t, app, "Борис", "boris")
	for i := range 10 {
		if rec := loginAttempt(app, "anna", "wrong", "", "198.51.100."+strconv.Itoa(i+1)+":1000"); !loginRejected(rec) {
			t.Fatalf("attempt %d: %d", i+1, rec.Code)
		}
	}
	rec := loginAttempt(app, "anna", password, "", "198.51.100.200:1000")
	if rec.Code != http.StatusTooManyRequests || sessionCookieOf(rec) != nil {
		t.Fatalf("11th attempt: %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "Слишком много попыток входа") {
		t.Fatal("limit message missing")
	}
	if rec := loginAttempt(app, "boris", other, "", "198.51.100.200:1000"); rec.Header().Get("Location") != "/my" {
		t.Fatalf("another login must not be limited: %d", rec.Code)
	}
}

func TestLoginRateLimitedByIP(t *testing.T) {
	app := newTestApp(t)
	_, password := createUser(t, app, "Анна", "anna")
	for i := range 30 {
		if rec := loginAttempt(app, "user"+strconv.Itoa(i), "wrong", "", "198.51.100.7:1000"); !loginRejected(rec) {
			t.Fatalf("attempt %d: %d", i+1, rec.Code)
		}
	}
	if rec := loginAttempt(app, "anna", password, "", "198.51.100.7:2000"); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("31st attempt from one IP: %d", rec.Code)
	}
	if rec := loginAttempt(app, "anna", password, "", "198.51.100.8:1000"); rec.Header().Get("Location") != "/my" {
		t.Fatalf("another IP must not be limited: %d", rec.Code)
	}
}

func TestLogoutEndsSession(t *testing.T) {
	app := newTestApp(t)
	_, password := createUser(t, app, "Анна", "anna")
	cookie := signIn(t, app, "anna", password)
	rec := postForm(app, "/logout", nil, cookie)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
		t.Fatalf("logout: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	if c := sessionCookieOf(rec); c == nil || c.MaxAge >= 0 {
		t.Fatalf("cookie not cleared: %+v", c)
	}
	if !sessionRejected(app, cookie) {
		t.Fatal("session works after logout")
	}
}

func TestSessionExpires(t *testing.T) {
	app := newTestApp(t)
	id, _ := createUser(t, app, "Анна", "anna")
	now := time.Now().UTC()
	live, liveHash := newSessionToken()
	if err := app.st.CreateSession(liveHash, id, now, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	old, oldHash := newSessionToken()
	if err := app.st.CreateSession(oldHash, id, now.Add(-2*time.Hour), now.Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	if rec := get(app, "/my", &http.Cookie{Name: sessionCookie, Value: live}); rec.Code != http.StatusOK {
		t.Fatalf("live session: %d", rec.Code)
	}
	if !sessionRejected(app, &http.Cookie{Name: sessionCookie, Value: old}) {
		t.Fatal("expired session accepted")
	}
}

func TestSafeNext(t *testing.T) {
	for _, ok := range []string{"/my", "/p/abc?v=2#/home"} {
		if got := safeNext(ok); got != ok {
			t.Fatalf("safeNext(%q) = %q", ok, got)
		}
	}
	for _, bad := range []string{"https://evil.example", "//evil.example", `/\evil.example`, `\\evil.example`,
		"javascript:alert(1)", "my", "", "/my\r\nSet-Cookie: x=1", "/\t/evil.example"} {
		if got := safeNext(bad); got != "" {
			t.Fatalf("safeNext(%q) = %q", bad, got)
		}
	}
}

func TestLoginIgnoresExternalNext(t *testing.T) {
	app := newTestApp(t)
	_, password := createUser(t, app, "Анна", "anna")
	for next, want := range map[string]string{
		"/p/abc":               "/p/abc",
		"https://evil.example": "/my",
		"//evil.example":       "/my",
		`/\evil.example`:       "/my",
	} {
		rec := loginAttempt(app, "anna", password, next, "")
		if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != want {
			t.Fatalf("next=%q: %d %q", next, rec.Code, rec.Header().Get("Location"))
		}
	}
	if rec := loginAttempt(app, "anna", "wrong", "https://evil.example", ""); rec.Header().Get("Location") != "/login?error=1" {
		t.Fatalf("failed login kept an external next: %q", rec.Header().Get("Location"))
	}
	if rec := loginAttempt(app, "anna", "wrong", "/p/abc", ""); rec.Header().Get("Location") != "/login?error=1&next=%2Fp%2Fabc" {
		t.Fatalf("failed login lost a local next: %q", rec.Header().Get("Location"))
	}
	for _, next := range []string{"https://evil.example", "//evil.example"} {
		if body := get(app, "/login?next="+url.QueryEscape(next), nil).Body.String(); strings.Contains(body, "evil.example") {
			t.Fatalf("external next %q reached the form", next)
		}
	}
	if body := get(app, "/login?next=/p/abc", nil).Body.String(); !strings.Contains(body, `name="next" value="/p/abc"`) {
		t.Fatal("local next must reach the form")
	}
}

func TestMyRedirectsWithoutSession(t *testing.T) {
	app := newTestApp(t)
	for _, cookie := range []*http.Cookie{nil, {Name: sessionCookie, Value: "junk"}} {
		rec := get(app, "/my", cookie)
		if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login?next=/my" {
			t.Fatalf("cookie %v: %d %q", cookie, rec.Code, rec.Header().Get("Location"))
		}
	}
}

func TestMyListsOnlyOpenLiveProtos(t *testing.T) {
	app := newTestApp(t)
	a := uploadProto(t, app, "proto-a", "alpha")
	b := uploadProto(t, app, "proto-b", "beta")
	c := uploadProto(t, app, "proto-c", "beta")
	d := uploadProto(t, app, "proto-d", "beta")
	_, password := createUser(t, app, "Анна", "anna", "proto-a", "proto-b", "proto-c")
	if err := app.st.ArchiveProto(c.ID); err != nil {
		t.Fatal(err)
	}
	if rec := postComment(app, a.Token, `{"version":1,"screen":"home","x":0.5,"y":10,"text":"t","author":"кто-то"}`); rec.Code != http.StatusCreated {
		t.Fatalf("comment: %d", rec.Code)
	}

	rec := get(app, "/my", signIn(t, app, "anna", password))
	if rec.Code != http.StatusOK {
		t.Fatalf("/my: %d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{`href="/p/` + a.Token + `"`, `href="/p/` + b.Token + `"`, "Proto proto-a", "alpha", "web", "v1", "Анна", `action="/logout"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("/my missing %q", want)
		}
	}
	for _, bad := range []string{c.Token, d.Token} {
		if strings.Contains(body, bad) {
			t.Fatal("/my lists an archived or closed prototype")
		}
	}
	if n := strings.Count(body, `<a class="my-item"`); n != 2 {
		t.Fatalf("items: %d", n)
	}
	itemA := body[strings.Index(body, a.Token):]
	itemA = itemA[:strings.Index(itemA, "</a>")]
	if !strings.Contains(itemA, "открытых комментариев: 1") {
		t.Fatalf("open comment count of A: %s", itemA)
	}
}

func TestMyEmptyState(t *testing.T) {
	app := newTestApp(t)
	uploadProto(t, app, "proto-a", "alpha")
	_, password := createUser(t, app, "Анна", "anna")
	body := get(app, "/my", signIn(t, app, "anna", password)).Body.String()
	if !strings.Contains(body, "Вам пока не открыт ни один прототип.") || strings.Contains(body, "my-item") {
		t.Fatal("empty state missing")
	}
}
