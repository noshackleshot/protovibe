package server

import (
	"net/http"
	"regexp"
	"strings"
	"testing"
)

var (
	navCurrentRe = regexp.MustCompile(`<a class="tab" href="([^"]+)" aria-current="page">`)
	navCountRe   = regexp.MustCompile(`class="tab-count[^>]*>(\d+)<`)
)

func headerHTML(t *testing.T, body string) string {
	t.Helper()
	const open, end = `<header class="topbar">`, `</header>`
	if strings.Count(body, open) != 1 || strings.Count(body, end) != 1 {
		t.Fatalf("expected exactly one topbar header, got %d opening and %d closing tags", strings.Count(body, open), strings.Count(body, end))
	}
	from, to := strings.Index(body, open), strings.Index(body, end)
	if to < from {
		t.Fatal("header closes before it opens")
	}
	return body[from : to+len(end)]
}

func navHTML(t *testing.T, body string) string {
	t.Helper()
	from := strings.Index(body, `<nav class="tabs"`)
	if from < 0 {
		t.Fatal("page has no <nav class=\"tabs\">")
	}
	to := strings.Index(body[from:], `</nav>`)
	if to < 0 {
		t.Fatal("tabs navigation is not closed")
	}
	return body[from : from+to+len(`</nav>`)]
}

func adminPages(t *testing.T, app *App) map[string]string {
	t.Helper()
	rec := get(app, "/admin/users", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("users page: %d", rec.Code)
	}
	return map[string]string{"/": getAdmin(t, app), "/admin/users": rec.Body.String()}
}

func TestAdminNavOnBothPages(t *testing.T) {
	pages := adminPages(t, newTestApp(t))
	for path, body := range pages {
		header := headerHTML(t, body)
		brand := strings.Index(header, `<a class="brand" href="/">`)
		if brand < 0 || brand > strings.Index(header, `<nav`) {
			t.Fatalf("%s: brand link must come before the navigation", path)
		}
		nav := navHTML(t, header)
		if !strings.Contains(nav, `aria-label="Разделы"`) {
			t.Fatalf("%s: navigation has no aria-label", path)
		}
		if n := strings.Count(nav, `<a `); n != 2 {
			t.Fatalf("%s: navigation has %d links, want 2", path, n)
		}
		protos, users := strings.Index(nav, `href="/"`), strings.Index(nav, `href="/admin/users"`)
		if protos < 0 || users < protos {
			t.Fatalf("%s: tabs must link to / and then /admin/users", path)
		}
		if !strings.Contains(nav[protos:users], "Прототипы") || !strings.Contains(nav[users:], "Пользователи") {
			t.Fatalf("%s: tab labels do not match their links: %s", path, nav)
		}
	}
	strip := func(body string) string {
		return strings.ReplaceAll(navHTML(t, body), ` aria-current="page"`, "")
	}
	if strip(pages["/"]) != strip(pages["/admin/users"]) {
		t.Fatal("navigation markup differs between the two pages")
	}
}

func TestAdminNavMarksCurrentSection(t *testing.T) {
	for path, body := range adminPages(t, newTestApp(t)) {
		if n := strings.Count(body, `aria-current="page"`); n != 1 {
			t.Fatalf("%s: %d links marked current, want 1", path, n)
		}
		m := navCurrentRe.FindStringSubmatch(navHTML(t, body))
		if m == nil || m[1] != path {
			t.Fatalf("%s: current tab is %v", path, m)
		}
	}
}

func TestAdminNavOpenCommentCounter(t *testing.T) {
	app, token := setupDemoProto(t)
	expect := func(step, want string) {
		t.Helper()
		for path, body := range adminPages(t, app) {
			nav := navHTML(t, body)
			if want == "" {
				if strings.Contains(body, "tab-count") {
					t.Fatalf("%s, %s: counter shown without open comments", step, path)
				}
				continue
			}
			m := navCountRe.FindAllStringSubmatch(nav, -1)
			if len(m) != 1 || m[0][1] != want {
				t.Fatalf("%s, %s: counter %v, want one with %s", step, path, m, want)
			}
			if strings.Index(nav, "tab-count") > strings.Index(nav, `href="/admin/users"`) {
				t.Fatalf("%s, %s: counter must sit in the prototypes tab", step, path)
			}
		}
	}

	expect("no comments", "")
	for _, text := range []string{"первый", "второй"} {
		if rec := postComment(app, token, `{"version":1,"screen":"home","x":0.5,"y":10,"text":"`+text+`","author":"катя"}`); rec.Code != http.StatusCreated {
			t.Fatalf("comment: %d %s", rec.Code, rec.Body.String())
		}
	}
	expect("two open", "2")

	proto := mustProto(t, app, "demo-proto")
	comments, err := app.st.Comments(proto.ID, CommentFilter{})
	if err != nil || len(comments) != 2 {
		t.Fatalf("comments: %d %v", len(comments), err)
	}
	if err := app.st.ResolveComment(comments[0].ID, "поправил", comments[0].CreatedAt); err != nil {
		t.Fatalf("resolve: %v", err)
	}
	expect("one resolved", "1")

	if err := app.st.ArchiveProto(proto.ID); err != nil {
		t.Fatalf("archive: %v", err)
	}
	expect("archived prototype", "1")

	if err := app.st.ResolveComment(comments[1].ID, "поправил", comments[1].CreatedAt); err != nil {
		t.Fatalf("resolve: %v", err)
	}
	expect("all resolved", "")
}

func TestAdminNavSummary(t *testing.T) {
	empty := adminPages(t, newTestApp(t))
	if strings.Contains(headerHTML(t, empty["/"]), `class="stat`) {
		t.Fatal("empty list must have no summary")
	}
	if !strings.Contains(headerHTML(t, empty["/admin/users"]), `пользователей: <b class="mono">0</b>`) {
		t.Fatal("users page must count zero users")
	}

	app, token := setupDemoProto(t)
	if rec := postComment(app, token, `{"version":1,"screen":"home","x":0.5,"y":10,"text":"открыт","author":"катя"}`); rec.Code != http.StatusCreated {
		t.Fatalf("comment: %d %s", rec.Code, rec.Body.String())
	}
	createUser(t, app, "Анна", "anna")
	pages := adminPages(t, app)
	list := headerHTML(t, pages["/"])
	for _, want := range []string{`прототипов: <b class="mono">1</b>`, `открытых комментариев: <b class="mono">1</b>`, `class="stat accent"`} {
		if !strings.Contains(list, want) {
			t.Fatalf("list summary missing %q: %s", want, list)
		}
	}
	summary := strings.Index(list, `<div class="summary">`)
	if summary < 0 || summary < strings.Index(list, `</nav>`) {
		t.Fatal("summary must follow the navigation")
	}
	if !strings.Contains(headerHTML(t, pages["/admin/users"]), `пользователей: <b class="mono">1</b>`) {
		t.Fatal("users page must count one user")
	}
}

func TestAdminNavIconsInline(t *testing.T) {
	for path, body := range adminPages(t, newTestApp(t)) {
		header := headerHTML(t, body)
		for _, want := range []string{`<svg`, `aria-hidden="true"`, `stroke="currentColor"`} {
			if n := strings.Count(header, want); n != 2 {
				t.Fatalf("%s: %q occurs %d times, want 2", path, want, n)
			}
		}
		for _, banned := range []string{`<img`, `<use`, `http://`, `https://`} {
			if strings.Contains(header, banned) {
				t.Fatalf("%s: header must not contain %q", path, banned)
			}
		}
	}
}
