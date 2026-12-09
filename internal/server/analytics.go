package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"time"
)

// rybbitEvent — тело POST /api/track в Rybbit. Путь строится из slug и экрана,
// а не из адреса вьюера: в адресе лежит токен-capability, в аналитику его не отдаём.
type rybbitEvent struct {
	SiteID       string `json:"site_id"`
	Type         string `json:"type"` // pageview|custom_event
	EventName    string `json:"event_name,omitempty"`
	Hostname     string `json:"hostname"`
	Pathname     string `json:"pathname"`
	Querystring  string `json:"querystring,omitempty"`
	PageTitle    string `json:"page_title,omitempty"`
	Referrer     string `json:"referrer,omitempty"`
	Language     string `json:"language,omitempty"`
	ScreenWidth  int    `json:"screenWidth,omitempty"`
	ScreenHeight int    `json:"screenHeight,omitempty"`
	Properties   string `json:"properties,omitempty"` // Rybbit ждёт JSON-строку, не объект
	IPAddress    string `json:"ip_address"`
	UserAgent    string `json:"user_agent"`
}

// track отправляет событие в Rybbit от имени ревьюера. IP и User-Agent из тела
// Rybbit учитывает только с ключом API, иначе все ревьюеры склеились бы в
// одного посетителя с IP пода. Молчит, если Rybbit не настроен.
func (a *App) track(r *http.Request, p Proto, ev rybbitEvent) {
	if a.cfg.RybbitURL == "" || a.cfg.RybbitSiteID == "" || a.cfg.RybbitAPIKey == "" {
		return
	}
	ev.SiteID = a.cfg.RybbitSiteID
	ev.Hostname = hostOnly(r.Host)
	if u, err := url.Parse(a.cfg.BaseURL); a.cfg.BaseURL != "" && err == nil {
		ev.Hostname = u.Hostname()
	}
	ev.Pathname = "/" + p.Slug + ev.Pathname
	ev.IPAddress = clientIP(r.RemoteAddr, r.Header.Get("X-Forwarded-For"))
	ev.UserAgent = r.UserAgent()

	body, err := json.Marshal(ev)
	if err != nil {
		return
	}
	req, err := http.NewRequest(http.MethodPost, a.cfg.RybbitURL+"/api/track", bytes.NewReader(body))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+a.cfg.RybbitAPIKey)
	// Детектор ботов Rybbit смотрит и на заголовки самого запроса.
	req.Header.Set("User-Agent", ev.UserAgent)

	go func() {
		client := &http.Client{Timeout: 10 * time.Second}
		resp, err := client.Do(req)
		if err != nil {
			log.Printf("rybbit: %v", err)
			return
		}
		defer resp.Body.Close()
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			log.Printf("rybbit: неожиданный статус %s", resp.Status)
		}
	}()
}

// ── POST /p/{token}/views ───────────────────────────────────

type viewInput struct {
	Version      int    `json:"version"`
	Screen       string `json:"screen"`
	Referrer     string `json:"referrer"`
	Language     string `json:"language"`
	ScreenWidth  int    `json:"screen_width"`
	ScreenHeight int    `json:"screen_height"`
}

// handlePublicView — просмотр экрана прототипа. Вьюер шлёт его на каждый
// переход, сервис пересылает в Rybbit как pageview /{slug}/{screen}?v={n}.
func (a *App) handlePublicView(w http.ResponseWriter, r *http.Request) {
	proto, ok := a.lookupToken(w, r)
	if !ok {
		return
	}
	if !a.viewLimiter.Allow(clientIP(r.RemoteAddr, r.Header.Get("X-Forwarded-For"))) {
		http.Error(w, "too many views", http.StatusTooManyRequests)
		return
	}

	var in viewInput
	if err := json.NewDecoder(io.LimitReader(r.Body, 8<<10)).Decode(&in); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	if !screenRe.MatchString(in.Screen) {
		http.Error(w, "screen: некорректный id", http.StatusBadRequest)
		return
	}
	v, err := a.st.Version(proto.ID, in.Version)
	if errors.Is(err, errNotFound) {
		http.Error(w, "версия не найдена", http.StatusBadRequest)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	a.track(r, proto, rybbitEvent{
		Type:         "pageview",
		Pathname:     "/" + in.Screen,
		Querystring:  fmt.Sprintf("?v=%d", in.Version),
		PageTitle:    proto.Title + " · " + v.Manifest.screenTitle(in.Screen),
		Referrer:     truncateRunes(in.Referrer, 2048),
		Language:     truncateRunes(in.Language, 35),
		ScreenWidth:  in.ScreenWidth,
		ScreenHeight: in.ScreenHeight,
	})
	w.WriteHeader(http.StatusNoContent)
}

// trackComment — custom_event "comment" на экране, где поставлена метка.
// Текст и автор в аналитику не уходят.
func (a *App) trackComment(r *http.Request, p Proto, c Comment) {
	props, _ := json.Marshal(map[string]any{"version": c.Version, "anchor": c.Anchor})
	a.track(r, p, rybbitEvent{
		Type:        "custom_event",
		EventName:   "comment",
		Pathname:    "/" + c.Screen,
		Querystring: fmt.Sprintf("?v=%d", c.Version),
		Properties:  string(props),
	})
}
