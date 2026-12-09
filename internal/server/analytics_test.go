package server

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type capturedTrack struct {
	auth, ua string
	body     []byte
}

// withFakeRybbit направляет трекинг приложения в тестовый сервер и отдаёт
// канал с принятыми запросами.
func withFakeRybbit(t *testing.T, app *App) chan capturedTrack {
	t.Helper()
	got := make(chan capturedTrack, 8)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/track" {
			t.Errorf("unexpected rybbit path %s", r.URL.Path)
		}
		b, _ := io.ReadAll(r.Body)
		got <- capturedTrack{auth: r.Header.Get("Authorization"), ua: r.Header.Get("User-Agent"), body: b}
		w.Write([]byte(`{"success":true}`))
	}))
	t.Cleanup(srv.Close)
	app.cfg.RybbitURL = srv.URL
	app.cfg.RybbitSiteID = "8"
	app.cfg.RybbitAPIKey = "rybbit-key"
	app.cfg.BaseURL = "https://proto.example"
	return got
}

func waitTrack(t *testing.T, got chan capturedTrack) (capturedTrack, rybbitEvent) {
	t.Helper()
	select {
	case c := <-got:
		var ev rybbitEvent
		if err := json.Unmarshal(c.body, &ev); err != nil {
			t.Fatalf("decode rybbit body: %v", err)
		}
		return c, ev
	case <-time.After(3 * time.Second):
		t.Fatal("rybbit request not sent")
	}
	return capturedTrack{}, rybbitEvent{}
}

func postView(app *App, token, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/p/"+token+"/views", strings.NewReader(body))
	req.RemoteAddr = "10.42.0.9:5555"
	req.Header.Set("X-Forwarded-For", "203.0.113.7")
	req.Header.Set("User-Agent", "Mozilla/5.0 test")
	rec := httptest.NewRecorder()
	app.routes().ServeHTTP(rec, req)
	return rec
}

func TestViewForwardedToRybbitWithoutToken(t *testing.T) {
	app, token := setupDemoProto(t)
	got := withFakeRybbit(t, app)

	rec := postView(app, token, `{"version":1,"screen":"home","language":"ru-RU","screen_width":393,"screen_height":852,"referrer":"https://t.me/"}`)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("expected 204, got %d: %s", rec.Code, rec.Body.String())
	}
	c, ev := waitTrack(t, got)
	if strings.Contains(string(c.body), token) {
		t.Fatalf("token leaked to rybbit: %s", c.body)
	}
	if c.auth != "Bearer rybbit-key" || c.ua != "Mozilla/5.0 test" {
		t.Fatalf("bad headers: auth=%q ua=%q", c.auth, c.ua)
	}
	want := rybbitEvent{
		SiteID: "8", Type: "pageview", Hostname: "proto.example",
		Pathname: "/demo-proto/home", Querystring: "?v=1", PageTitle: "Demo · Главная",
		Referrer: "https://t.me/", Language: "ru-RU", ScreenWidth: 393, ScreenHeight: 852,
		IPAddress: "203.0.113.7", UserAgent: "Mozilla/5.0 test",
	}
	if ev != want {
		t.Fatalf("unexpected event:\n got %+v\nwant %+v", ev, want)
	}
}

func TestCommentForwardedAsCustomEvent(t *testing.T) {
	app, token := setupDemoProto(t)
	got := withFakeRybbit(t, app)

	if rec := postComment(app, token, `{"version":1,"screen":"home","x":0.5,"y":10,"anchor":"fixed","text":"секретный текст","author":"катя"}`); rec.Code != http.StatusCreated {
		t.Fatalf("comment: %d %s", rec.Code, rec.Body.String())
	}
	c, ev := waitTrack(t, got)
	if ev.Type != "custom_event" || ev.EventName != "comment" || ev.Pathname != "/demo-proto/home" {
		t.Fatalf("unexpected event: %+v", ev)
	}
	if ev.Properties != `{"anchor":"fixed","version":1}` {
		t.Fatalf("unexpected properties: %q", ev.Properties)
	}
	if strings.Contains(string(c.body), "секретный") || strings.Contains(string(c.body), "катя") {
		t.Fatalf("comment text or author leaked: %s", c.body)
	}
}

func TestViewValidation(t *testing.T) {
	app, token := setupDemoProto(t)
	for body, code := range map[string]int{
		`{"version":1,"screen":"../x"}`: http.StatusBadRequest,
		`{"version":9,"screen":"home"}`: http.StatusBadRequest,
		`not json`:                      http.StatusBadRequest,
	} {
		if rec := postView(app, token, body); rec.Code != code {
			t.Fatalf("%s: expected %d, got %d", body, code, rec.Code)
		}
	}
	if rec := postView(app, "nope", `{"version":1,"screen":"home"}`); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown token: expected 404, got %d", rec.Code)
	}
}

func TestViewWithoutRybbitIsNoop(t *testing.T) {
	app, token := setupDemoProto(t)
	if rec := postView(app, token, `{"version":1,"screen":"home"}`); rec.Code != http.StatusNoContent {
		t.Fatalf("expected 204, got %d", rec.Code)
	}
}
