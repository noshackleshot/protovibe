package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func postComment(app *App, token, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/p/"+token+"/comments", strings.NewReader(body))
	req.RemoteAddr = "203.0.113.5:1234"
	rec := httptest.NewRecorder()
	app.routes().ServeHTTP(rec, req)
	return rec
}

func TestCommentCreateValid(t *testing.T) {
	app, token := setupDemoProto(t)
	rec := postComment(app, token, `{"version":1,"screen":"home","x":0.4,"y":120,"anchor":"content","text":"типографика поехала","author":"катя"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %s", rec.Code, rec.Body.String())
	}
	var c Comment
	if err := json.Unmarshal(rec.Body.Bytes(), &c); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if c.N != 1 || c.Anchor != "content" || c.Status != CommentOpen {
		t.Fatalf("unexpected comment: %+v", c)
	}
	if strings.Contains(rec.Body.String(), `"target"`) {
		t.Fatalf("comment without target must not carry the field: %s", rec.Body.String())
	}
}

func TestCommentDefaultAnchor(t *testing.T) {
	app, token := setupDemoProto(t)
	rec := postComment(app, token, `{"version":1,"screen":"home","x":0.4,"y":120,"text":"x","author":"y"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %s", rec.Code, rec.Body.String())
	}
	var c Comment
	_ = json.Unmarshal(rec.Body.Bytes(), &c)
	if c.Anchor != AnchorContent {
		t.Fatalf("expected default anchor %q, got %q", AnchorContent, c.Anchor)
	}
}

func TestCommentValidation(t *testing.T) {
	app, token := setupDemoProto(t)
	cases := map[string]string{
		"empty text":      `{"version":1,"screen":"home","x":0.5,"y":10,"text":"","author":"a"}`,
		"empty author":    `{"version":1,"screen":"home","x":0.5,"y":10,"text":"t","author":""}`,
		"bad screen":      `{"version":1,"screen":"Not Valid!","x":0.5,"y":10,"text":"t","author":"a"}`,
		"x too big":       `{"version":1,"screen":"home","x":1.5,"y":10,"text":"t","author":"a"}`,
		"x negative":      `{"version":1,"screen":"home","x":-0.1,"y":10,"text":"t","author":"a"}`,
		"y negative":      `{"version":1,"screen":"home","x":0.5,"y":-1,"text":"t","author":"a"}`,
		"y too big":       `{"version":1,"screen":"home","x":0.5,"y":100000,"text":"t","author":"a"}`,
		"bad anchor":      `{"version":1,"screen":"home","x":0.5,"y":10,"anchor":"wat","text":"t","author":"a"}`,
		"missing version": `{"version":99,"screen":"home","x":0.5,"y":10,"text":"t","author":"a"}`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			rec := postComment(app, token, body)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("%s: expected 400, got %d: %s", name, rec.Code, rec.Body.String())
			}
		})
	}
}

func TestCommentTextLengthBoundary(t *testing.T) {
	app, token := setupDemoProto(t)
	longText := strings.Repeat("я", 4001) // 4001 рун — за пределом
	rec := postComment(app, token, `{"version":1,"screen":"home","x":0.5,"y":10,"text":"`+longText+`","author":"a"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for text over 4000 runes, got %d", rec.Code)
	}
}

func TestCommentRateLimited(t *testing.T) {
	app, token := setupDemoProto(t)
	body := `{"version":1,"screen":"home","x":0.5,"y":10,"text":"t","author":"a"}`
	for i := 0; i < 30; i++ {
		rec := postComment(app, token, body)
		if rec.Code != http.StatusCreated {
			t.Fatalf("request %d: expected 201, got %d: %s", i, rec.Code, rec.Body.String())
		}
	}
	rec := postComment(app, token, body)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 after 30 comments/min, got %d", rec.Code)
	}
}

// TestTokenRateLimited бьёт с разных IP (каждый далеко от своего лимита
// 30/мин), чтобы проверить именно потолок 200/час на токен прототипа, а не
// per-IP лимит.
func TestTokenRateLimited(t *testing.T) {
	app, token := setupDemoProto(t)
	body := `{"version":1,"screen":"home","x":0.5,"y":10,"text":"t","author":"a"}`
	for i := 0; i < 200; i++ {
		req := httptest.NewRequest(http.MethodPost, "/p/"+token+"/comments", strings.NewReader(body))
		req.RemoteAddr = fmt.Sprintf("203.0.113.%d:1234", 1+i%250)
		rec := httptest.NewRecorder()
		app.routes().ServeHTTP(rec, req)
		if rec.Code != http.StatusCreated {
			t.Fatalf("request %d: expected 201, got %d: %s", i, rec.Code, rec.Body.String())
		}
	}
	req := httptest.NewRequest(http.MethodPost, "/p/"+token+"/comments", strings.NewReader(body))
	req.RemoteAddr = "203.0.113.99:1234"
	rec := httptest.NewRecorder()
	app.routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 after 200 comments/hour on one token, got %d", rec.Code)
	}
}

func TestPublicCommentsListIncludesVersionAndAnchor(t *testing.T) {
	app, token := setupDemoProto(t)
	rec := postComment(app, token, `{"version":1,"screen":"home","x":0.5,"y":10,"anchor":"fixed","text":"t","author":"a"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("setup comment failed: %d", rec.Code)
	}

	req := httptest.NewRequest(http.MethodGet, "/p/"+token+"/comments", nil)
	rec = httptest.NewRecorder()
	app.routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	var comments []Comment
	if err := json.Unmarshal(rec.Body.Bytes(), &comments); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(comments) != 1 || comments[0].Version != 1 || comments[0].Anchor != "fixed" {
		t.Fatalf("unexpected comments: %+v", comments)
	}
}

const targetJSON = `{"locator":{"v":1,"sel":"button[data-toggle=\"auto1\"]","path":"div:nth-of-type(2)>button:nth-of-type(1)","tag":"button","text":"Остановить"},
	"fx":0.25,"fy":0.5,"element":{"tag":"button","text":"Остановить"},"state":{"mchat":"oleg","auto1":true,"step":2},"viewport":{"w":1440,"h":900}}`

const commentWithTarget = `{"version":1,"screen":"home","x":0.4,"y":120,"anchor":"fixed","text":"кнопка мелкая","author":"катя","target":` + targetJSON + `}`

func checkTarget(t *testing.T, c Comment) {
	t.Helper()
	tg := c.Target
	if tg == nil {
		t.Fatalf("target missing: %+v", c)
	}
	if tg.Element.Tag != "button" || tg.Element.Text != "Остановить" {
		t.Fatalf("element: %+v", tg.Element)
	}
	if tg.Locator.V != 1 || tg.Locator.Sel != `button[data-toggle="auto1"]` || tg.Locator.Path != "div:nth-of-type(2)>button:nth-of-type(1)" || tg.Locator.Text != "Остановить" {
		t.Fatalf("locator: %+v", tg.Locator)
	}
	if tg.FX != 0.25 || tg.FY != 0.5 || tg.Viewport == nil || tg.Viewport.W != 1440 || tg.Viewport.H != 900 {
		t.Fatalf("offset/viewport: %+v", tg)
	}
	if tg.State["mchat"] != "oleg" || tg.State["auto1"] != true || tg.State["step"] != float64(2) {
		t.Fatalf("state: %+v", tg.State)
	}
}

func TestCommentCreateWithTarget(t *testing.T) {
	app, token := setupDemoProto(t)
	rec := postComment(app, token, commentWithTarget)
	if rec.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %s", rec.Code, rec.Body.String())
	}
	var c Comment
	if err := json.Unmarshal(rec.Body.Bytes(), &c); err != nil {
		t.Fatal(err)
	}
	checkTarget(t, c)
	if c.X != 0.4 || c.Y != 120 || c.Anchor != AnchorFixed {
		t.Fatalf("fallback position lost: %+v", c)
	}
}

func TestCommentTargetValidation(t *testing.T) {
	app, token := setupDemoProto(t)
	target := func(locator, rest string) string {
		return `{"version":1,"screen":"home","x":0.5,"y":10,"text":"t","author":"a","target":{"locator":` + locator +
			`,"element":{"tag":"a"}` + rest + `}}`
	}
	const loc = `{"v":1,"path":"a:nth-of-type(1)","tag":"a"}`
	if rec := postComment(app, token, target(loc, `,"fx":1,"fy":0`)); rec.Code != http.StatusCreated {
		t.Fatalf("minimal target must pass: %d %s", rec.Code, rec.Body.String())
	}
	cases := map[string]string{
		"target not object":   `{"version":1,"screen":"home","x":0.5,"y":10,"text":"t","author":"a","target":"button"}`,
		"fx out of range":     target(loc, `,"fx":1.5,"fy":0.5`),
		"fy negative":         target(loc, `,"fx":0.5,"fy":-0.1`),
		"locator version":     target(`{"v":7,"path":"a:nth-of-type(1)","tag":"a"}`, ""),
		"no sel and no path":  target(`{"v":1,"sel":"","path":"","tag":"a"}`, ""),
		"path too long":       target(`{"v":1,"path":"`+strings.Repeat("a", 1025)+`","tag":"a"}`, ""),
		"sel too long":        target(`{"v":1,"sel":"`+strings.Repeat("a", 513)+`","tag":"a"}`, ""),
		"bad locator tag":     target(`{"v":1,"path":"a:nth-of-type(1)","tag":"A onclick"}`, ""),
		"locator text long":   target(`{"v":1,"path":"a:nth-of-type(1)","tag":"a","text":"`+strings.Repeat("я", 201)+`"}`, ""),
		"bad element role":    `{"version":1,"screen":"home","x":0.5,"y":10,"text":"t","author":"a","target":{"locator":` + loc + `,"element":{"tag":"a","role":"Tab 1"}}}`,
		"element text long":   `{"version":1,"screen":"home","x":0.5,"y":10,"text":"t","author":"a","target":{"locator":` + loc + `,"element":{"tag":"a","text":"` + strings.Repeat("я", 201) + `"}}}`,
		"state nested object": target(loc, `,"state":{"a":{"b":1}}`),
		"state null value":    target(loc, `,"state":{"a":null}`),
		"state bad key":       target(loc, `,"state":{"Bad Key":1}`),
		"state string long":   target(loc, `,"state":{"a":"`+strings.Repeat("x", 501)+`"}`),
		"viewport zero":       target(loc, `,"viewport":{"w":0,"h":900}`),
		"viewport huge":       target(loc, `,"viewport":{"w":1440,"h":20001}`),
	}
	big := make([]string, 0, 64)
	for i := 0; i < 64; i++ {
		big = append(big, fmt.Sprintf(`"k%d":"%s"`, i, strings.Repeat("x", 300)))
	}
	cases["target too big"] = target(loc, `,"state":{`+strings.Join(big, ",")+`}`)
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			if rec := postComment(app, token, body); rec.Code != http.StatusBadRequest {
				t.Fatalf("expected 400, got %d: %s", rec.Code, rec.Body.String())
			}
		})
	}
}

func TestPublicCommentsExposeTarget(t *testing.T) {
	app, token := setupDemoProto(t)
	if rec := postComment(app, token, commentWithTarget); rec.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", rec.Code, rec.Body.String())
	}
	rec := httptest.NewRecorder()
	app.routes().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/p/"+token+"/comments", nil))
	var list []Comment
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil || len(list) != 1 {
		t.Fatalf("list: %d %s", rec.Code, rec.Body.String())
	}
	checkTarget(t, list[0])
}

const plainComment = `{"version":1,"screen":"home","x":0.5,"y":10,"text":"t"`

func TestCommentSignedBySessionUser(t *testing.T) {
	app, token := setupDemoProto(t)
	// Доступа к прототипу у пользователя нет: ссылка остаётся capability.
	_, password := createUser(t, app, "Анна Ревьюер", "anna")
	cookie := signIn(t, app, "anna", password)
	for name, body := range map[string]string{
		"forged author": plainComment + `,"author":"Мошенник"}`,
		"no author":     plainComment + `}`,
		"long author":   plainComment + `,"author":"` + strings.Repeat("я", 200) + `"}`,
	} {
		rec := postCommentAs(app, token, body, cookie)
		if rec.Code != http.StatusCreated {
			t.Fatalf("%s: expected 201, got %d: %s", name, rec.Code, rec.Body.String())
		}
		var got map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if got["author"] != "Анна Ревьюер" || got["user_login"] != "anna" {
			t.Fatalf("%s: author=%v user_login=%v", name, got["author"], got["user_login"])
		}
	}
}

func TestCommentAnonymousWithoutSession(t *testing.T) {
	app, token := setupDemoProto(t)
	id, password := createUser(t, app, "Анна", "anna")
	cookie := signIn(t, app, "anna", password)
	if rec := postForm(app, "/admin/users/"+id+"/disable", nil, nil); rec.Code != http.StatusSeeOther {
		t.Fatalf("disable: %d", rec.Code)
	}

	rec := postCommentAs(app, token, plainComment+`,"author":"катя"}`, nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("anonymous comment: %d %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "user_login") || !strings.Contains(rec.Body.String(), `"author":"катя"`) {
		t.Fatalf("anonymous comment body: %s", rec.Body.String())
	}
	if rec := postCommentAs(app, token, plainComment+`}`, nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("anonymous comment without author: %d", rec.Code)
	}
	if rec := postCommentAs(app, token, plainComment+`}`, &http.Cookie{Name: sessionCookie, Value: "junk"}); rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown session without author: %d", rec.Code)
	}
	if rec := postCommentAs(app, token, plainComment+`}`, cookie); rec.Code != http.StatusBadRequest {
		t.Fatalf("disabled user without author: %d", rec.Code)
	}
	rec = postCommentAs(app, token, plainComment+`,"author":"сам"}`, cookie)
	if rec.Code != http.StatusCreated || strings.Contains(rec.Body.String(), "user_login") {
		t.Fatalf("disabled user must comment as anonymous: %d %s", rec.Code, rec.Body.String())
	}
}

func TestCommentsExposeUserLogin(t *testing.T) {
	app, token := setupDemoProto(t)
	_, password := createUser(t, app, "Анна", "anna")
	if rec := postCommentAs(app, token, plainComment+`}`, signIn(t, app, "anna", password)); rec.Code != http.StatusCreated {
		t.Fatalf("user comment: %d", rec.Code)
	}
	if rec := postCommentAs(app, token, plainComment+`,"author":"катя"}`, nil); rec.Code != http.StatusCreated {
		t.Fatalf("anonymous comment: %d", rec.Code)
	}
	api := httptest.NewRequest(http.MethodGet, "/api/protos/demo-proto/comments", nil)
	api.Header.Set("Authorization", "Bearer "+testToken)
	for name, req := range map[string]*http.Request{
		"public": httptest.NewRequest(http.MethodGet, "/p/"+token+"/comments", nil),
		"api":    api,
	} {
		rec := httptest.NewRecorder()
		app.routes().ServeHTTP(rec, req)
		var list []map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil || len(list) != 2 {
			t.Fatalf("%s: %d comments, err=%v: %s", name, len(list), err, rec.Body.String())
		}
		if list[0]["user_login"] != "anna" || list[0]["author"] != "Анна" {
			t.Fatalf("%s: user comment: %v", name, list[0])
		}
		if _, has := list[1]["user_login"]; has {
			t.Fatalf("%s: anonymous comment carries user_login: %v", name, list[1])
		}
		if strings.Contains(rec.Body.String(), "user_id") || strings.Contains(rec.Body.String(), "UserID") {
			t.Fatalf("%s: internal user id leaked: %s", name, rec.Body.String())
		}
	}
}

func TestViewerComposerForUser(t *testing.T) {
	app, token := setupDemoProto(t)
	_, password := createUser(t, app, "Анна Ревьюер", "anna")
	rec := get(app, "/p/"+token, signIn(t, app, "anna", password))
	if rec.Code != http.StatusOK {
		t.Fatalf("viewer: %d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{`id="composerAs">от имени <b>Анна Ревьюер</b>`, `href="/my"`, `id="btnLogout"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("viewer missing %q", want)
		}
	}
	for _, bad := range []string{`id="composerAuthor"`, `id="composerLogin"`} {
		if strings.Contains(body, bad) {
			t.Fatalf("viewer with a session must not have %s", bad)
		}
	}
	if cc := rec.Header().Get("Cache-Control"); !strings.Contains(cc, "no-store") {
		t.Fatalf("Cache-Control = %q", cc)
	}
}

func TestViewerComposerAnonymous(t *testing.T) {
	app, token := setupDemoProto(t)
	rec := get(app, "/p/"+token, nil)
	body := rec.Body.String()
	for _, want := range []string{`id="composerAuthor"`, `id="composerLogin" href="/login?next=/p/` + token + `"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("viewer missing %q", want)
		}
	}
	for _, bad := range []string{"composerAs", "btnLogout", "drawerUser"} {
		if strings.Contains(body, bad) {
			t.Fatalf("viewer without a session must not have %s", bad)
		}
	}
	if cc := rec.Header().Get("Cache-Control"); strings.Contains(cc, "no-store") {
		t.Fatalf("anonymous viewer got Cache-Control %q", cc)
	}
}

// Скрипт с соседнего origin того же сайта (содержимое прототипа знает токен из своего пути)
// не должен оставлять комментарий от имени вошедшего ревьюера: кука Lax с таким запросом уходит.
func TestCommentSignedRejectsCrossOrigin(t *testing.T) {
	app, token := setupDemoProto(t)
	_, password := createUser(t, app, "Анна", "anna")
	cookie := signIn(t, app, "anna", password)
	send := func(c *http.Cookie, headers map[string]string, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/p/"+token+"/comments", strings.NewReader(body))
		req.Host = "proto.example"
		req.Header.Set("Content-Type", "text/plain")
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		if c != nil {
			req.AddCookie(c)
		}
		rec := httptest.NewRecorder()
		app.routes().ServeHTTP(rec, req)
		return rec
	}
	foreign := []map[string]string{
		{"Sec-Fetch-Site": "same-site", "Origin": "https://proto-content.example"},
		{"Sec-Fetch-Site": "cross-site"},
		{"Origin": "https://proto-content.example"},
	}
	for _, h := range foreign {
		if rec := send(cookie, h, plainComment+`}`); rec.Code != http.StatusForbidden {
			t.Fatalf("%v with a session: expected 403, got %d %s", h, rec.Code, rec.Body.String())
		}
	}
	if n := countRows(t, app, `SELECT COUNT(*) FROM comments`); n != 0 {
		t.Fatalf("cross-origin requests left %d comments", n)
	}
	if rec := send(cookie, map[string]string{"Sec-Fetch-Site": "same-origin"}, plainComment+`}`); rec.Code != http.StatusCreated || !strings.Contains(rec.Body.String(), `"user_login":"anna"`) {
		t.Fatalf("same-origin signed comment: %d %s", rec.Code, rec.Body.String())
	}
	// Без сессии ссылка остаётся capability для любого источника, как раньше.
	rec := send(nil, foreign[0], plainComment+`,"author":"катя"}`)
	if rec.Code != http.StatusCreated || strings.Contains(rec.Body.String(), "user_login") {
		t.Fatalf("anonymous cross-origin comment: %d %s", rec.Code, rec.Body.String())
	}
}

func TestViewerDeviceToggleWeb(t *testing.T) {
	app, token := setupDemoProto(t)
	rec := get(app, "/p/"+token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("viewer: %d", rec.Code)
	}
	body := rec.Body.String()
	at := strings.Index(body, `id="btnDevice"`)
	if at < 0 {
		t.Fatalf("web viewer has no device toggle")
	}
	end := strings.Index(body[at:], "</button>")
	if end < 0 {
		t.Fatalf("device toggle is not closed")
	}
	button := body[at : at+end]
	for _, want := range []string{`aria-pressed="false"`, `aria-label="Показать как на телефоне"`, "<svg"} {
		if !strings.Contains(button, want) {
			t.Fatalf("device toggle missing %q: %s", want, button)
		}
	}
	comments, versions := strings.Index(body, `id="btnComments"`), strings.Index(body, `id="versionSelect"`)
	if comments < 0 || comments > at || versions < at {
		t.Fatalf("device toggle must sit between btnComments (%d) and versionSelect (%d), got %d", comments, versions, at)
	}
}

func TestViewerDeviceToggleAbsentOnMobile(t *testing.T) {
	app := newTestApp(t)
	manifest := strings.Replace(basicManifest(), `"platform":"web"`, `"platform":"mobile"`, 1)
	up := uploadVersion(t, app, "demo-mobile", manifest, demoBundle(t))
	if up.Code != http.StatusCreated {
		t.Fatalf("upload: %d %s", up.Code, up.Body.String())
	}
	var out struct{ Token string }
	_ = json.Unmarshal(up.Body.Bytes(), &out)
	rec := get(app, "/p/"+out.Token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("viewer: %d", rec.Code)
	}
	body := rec.Body.String()
	for _, absent := range []string{"btnDevice", "phonePick", "deviceTop", "deviceBottom"} {
		if strings.Contains(body, absent) {
			t.Fatalf("mobile viewer must not have %q", absent)
		}
	}
	if !strings.Contains(body, `id="protoFrame"`) {
		t.Fatalf("mobile viewer lost the prototype frame")
	}
}

func TestViewerPhonePickerWeb(t *testing.T) {
	app, token := setupDemoProto(t)
	rec := get(app, "/p/"+token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("viewer: %d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{`id="phonePick"`, `id="btnIphone"`, `id="btnAndroid"`, `id="deviceScreen"`, `id="deviceTop"`, `id="deviceBottom"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("web viewer missing %s", want)
		}
	}
	if strings.Contains(body, "device-island") {
		t.Fatalf("web viewer still has the old island strip")
	}
	pick, bar := strings.Index(body, `id="phonePick"`), strings.Index(body, `id="toolbar"`)
	if pick > bar {
		t.Fatalf("phone picker (%d) must sit in the stage, before the toolbar (%d)", pick, bar)
	}
}

func TestViewerManifestTheme(t *testing.T) {
	app, token := setupDemoProto(t)
	body := get(app, "/p/"+token, nil).Body.String()
	for _, want := range []string{`data-manifest-theme=""`, `data-theme-color="#000000"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("viewer without manifest theme missing %s", want)
		}
	}

	themed := strings.Replace(basicManifest(), `"platform":"web"`, `"platform":"web","theme_color":"#112233"`, 1)
	up := uploadVersion(t, app, "demo-themed", themed, demoBundle(t))
	if up.Code != http.StatusCreated {
		t.Fatalf("upload: %d %s", up.Code, up.Body.String())
	}
	var out struct{ Token string }
	_ = json.Unmarshal(up.Body.Bytes(), &out)
	body = get(app, "/p/"+out.Token, nil).Body.String()
	if !strings.Contains(body, `data-manifest-theme="#112233"`) {
		t.Fatalf("viewer lost the manifest theme")
	}
}

func TestViewerIframeCacheKey(t *testing.T) {
	app, token := setupDemoProto(t)
	body := get(app, "/p/"+token, nil).Body.String()
	if !strings.Contains(body, "index.html?pl=2.1") {
		t.Fatalf("iframe address must carry the pin layer revision")
	}
}

func TestPublicCommentReplies(t *testing.T) {
	app, token := setupDemoProto(t)

	// Второй прототип для проверки изоляции по токену.
	up2 := uploadVersion(t, app, "other-proto", basicManifest(), demoBundle(t))
	if up2.Code != http.StatusCreated {
		t.Fatalf("upload other: %d %s", up2.Code, up2.Body.String())
	}
	var other struct{ Token string }
	_ = json.Unmarshal(up2.Body.Bytes(), &other)

	rec := postComment(app, token, `{"version":1,"screen":"home","x":0.5,"y":120,"text":"Пробуем тёмную тему?","author":"Алина"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create comment: %d %s", rec.Code, rec.Body.String())
	}
	var c Comment
	_ = json.Unmarshal(rec.Body.Bytes(), &c)

	// Чужой токен не может отвечать в тред другого прототипа.
	req := httptest.NewRequest(http.MethodPost, "/p/"+other.Token+"/comments/"+c.ID+"/replies",
		strings.NewReader(`{"author":"Макс","text":"Чужой тред"}`))
	req.RemoteAddr = "127.0.0.1:9001"
	rec = httptest.NewRecorder()
	app.routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("cross-proto reply: expected 404, got %d: %s", rec.Code, rec.Body.String())
	}

	// Пустой текст отклоняется.
	req = httptest.NewRequest(http.MethodPost, "/p/"+token+"/comments/"+c.ID+"/replies",
		strings.NewReader(`{"author":"Макс","text":"   "}`))
	req.RemoteAddr = "127.0.0.1:9002"
	rec = httptest.NewRecorder()
	app.routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("empty reply: expected 400, got %d", rec.Code)
	}

	// Валидный ответ попадает в тред и возвращается в GET /p/{token}/comments.
	req = httptest.NewRequest(http.MethodPost, "/p/"+token+"/comments/"+c.ID+"/replies",
		strings.NewReader(`{"author":"Макс","text":"Да, делаем Graphite и сравним со светлой."}`))
	req.RemoteAddr = "127.0.0.1:9003"
	rec = httptest.NewRecorder()
	app.routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create reply: expected 201, got %d: %s", rec.Code, rec.Body.String())
	}
	var created CommentReply
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode reply: %v", err)
	}
	if created.CommentID != c.ID || created.Author != "Макс" || created.ID == "" {
		t.Fatalf("unexpected reply: %+v", created)
	}

	listRec := get(app, "/p/"+token+"/comments", nil)
	if listRec.Code != http.StatusOK {
		t.Fatalf("list comments: %d", listRec.Code)
	}
	var list []Comment
	if err := json.Unmarshal(listRec.Body.Bytes(), &list); err != nil || len(list) != 1 {
		t.Fatalf("decode comments: %v (%s)", err, listRec.Body.String())
	}
	if len(list[0].Replies) != 1 || list[0].Replies[0].Text != "Да, делаем Graphite и сравним со светлой." {
		t.Fatalf("expected 1 reply on comment, got %+v", list[0].Replies)
	}
}
