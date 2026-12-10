package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	qrcode "github.com/skip2/go-qrcode"
)

// ── admin: GET /, POST /admin/protos/{slug}/delete ──────────

type adminRow struct {
	Slug         string
	Title        string
	Project      string
	Platform     string
	Latest       int
	OpenComments int
	Archived     bool
	UpdatedAt    time.Time
	ViewerURL    string
	PreviewSrc   string
	Branches     []adminBranch
	BaseOptions  []int // номера всех версий, новые первыми: выбор основания новой ветки
	Open         bool
	Comments     []adminComment
}

type adminBranch struct {
	Name     string
	Base     int
	Owner    string         // логин пользователя, который завёл ветку; пусто у веток владельца
	Versions []adminVersion // от новой к старой
}

type adminVersion struct {
	Version
	URL  string
	Head bool
}

type adminComment struct {
	Comment
	ScreenTitle string
	URL         string
}

type adminView struct {
	Title    string
	Rows     []adminRow
	Live     []adminRow
	Archived []adminRow
	Projects []string
	Nav      adminNav
}

func (a *App) handleAdminList(w http.ResponseWriter, r *http.Request) {
	protos, err := a.st.Protos(true)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	origin := a.contentOrigin(r)
	openSlug := r.URL.Query().Get("open")
	view := adminView{Title: "proto", Rows: make([]adminRow, 0, len(protos))}
	projects := map[string]bool{}
	for _, p := range protos {
		versions, err := a.st.Versions(p.ID)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		comments, err := a.st.Comments(p.ID, CommentFilter{})
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		row := adminRow{
			Slug: p.Slug, Title: p.Title, Project: p.Project, Platform: p.Platform,
			Archived: p.Archived, UpdatedAt: p.UpdatedAt, ViewerURL: "/p/" + p.Token,
			Open: openSlug == p.Slug,
		}
		branches, err := a.st.Branches(p.ID)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		for _, b := range branches {
			ab := adminBranch{Name: b.Name, Base: b.Base, Owner: b.Owner}
			for i := len(versions) - 1; i >= 0; i-- {
				if v := versions[i]; v.Branch == b.Name {
					ab.Versions = append(ab.Versions, adminVersion{
						Version: v, URL: fmt.Sprintf("/p/%s?v=%d", p.Token, v.N), Head: v.N == b.Head,
					})
				}
			}
			if b.Name == mainBranch {
				row.Latest = b.Head
			}
			row.Branches = append(row.Branches, ab)
		}
		for i := len(versions) - 1; i >= 0; i-- {
			row.BaseOptions = append(row.BaseOptions, versions[i].N)
		}
		if !p.Archived && row.Latest > 0 {
			row.PreviewSrc = fmt.Sprintf("%s/c/%s/v%d/index.html?preview=1", origin, p.Token, row.Latest)
		}
		for _, c := range comments {
			if c.Status == CommentOpen {
				row.OpenComments++
			}
			// Экран ищется в манифесте той версии, на которой оставлена метка:
			// в следующих версиях его могли переименовать или убрать.
			title := c.Screen
			for _, v := range versions {
				if v.N == c.Version {
					title = v.Manifest.screenTitle(c.Screen)
				}
			}
			row.Comments = append(row.Comments, adminComment{
				Comment: c, ScreenTitle: title,
				URL: fmt.Sprintf("/p/%s?v=%d#/%s", p.Token, c.Version, c.Screen),
			})
		}
		sort.SliceStable(row.Comments, func(i, j int) bool {
			return row.Comments[i].Status == CommentOpen && row.Comments[j].Status != CommentOpen
		})
		view.Rows = append(view.Rows, row)
		view.Nav.OpenTotal += row.OpenComments
		if row.Archived {
			view.Archived = append(view.Archived, row)
		} else {
			view.Live = append(view.Live, row)
		}
		if p.Project != "" && !projects[p.Project] {
			projects[p.Project] = true
			view.Projects = append(view.Projects, p.Project)
		}
	}
	sort.Strings(view.Projects)
	view.Nav.Active = navProtos
	if len(view.Rows) > 0 {
		view.Nav.Stats = []navStat{
			{Label: "прототипов", Value: len(view.Rows)},
			{Label: "открытых комментариев", Value: view.Nav.OpenTotal, Accent: view.Nav.OpenTotal > 0},
		}
	}
	w.Header().Set("Referrer-Policy", "no-referrer")
	a.render(w, "admin.html", view)
}

// handleAdminDelete стирает прототип целиком: строки в базе и файлы всех
// версий. В отличие от архивации через API, slug после этого снова свободен.
func (a *App) handleAdminDelete(w http.ResponseWriter, r *http.Request) {
	p, err := a.st.ProtoBySlug(r.PathValue("slug"))
	if errors.Is(err, errNotFound) {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if err := a.st.PurgeProto(p.ID); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if err := os.RemoveAll(filepath.Join(a.cfg.DataDir, "protos", p.Slug)); err != nil {
		log.Printf("delete %s: files: %v", p.Slug, err)
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// ── viewer: GET /p/{token} ──────────────────────────────────

type viewerView struct {
	Title         string
	Token         string
	Version       int
	Platform      string
	ThemeColor    string
	ManifestTheme string // тема манифеста без подстановки чёрного: запас цвета зон телефона
	ContentOrigin string
	IframeSrc     string
	ScreensJSON   string
	StartScreen   string
	UserName      string // имя вошедшего пользователя; пусто без сессии
	CanPublish    bool   // вошедший пользователь публикует версии этого прототипа
}

func (a *App) lookupToken(w http.ResponseWriter, r *http.Request) (Proto, bool) {
	proto, err := a.st.ProtoByToken(r.PathValue("token"))
	if errors.Is(err, errNotFound) || proto.Archived {
		http.NotFound(w, r)
		return Proto{}, false
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return Proto{}, false
	}
	return proto, true
}

func (a *App) handleViewer(w http.ResponseWriter, r *http.Request) {
	proto, ok := a.lookupToken(w, r)
	if !ok {
		return
	}
	// ?v= сильнее ?branch=; без обоих (и при нечисловом v) — голова main.
	q := r.URL.Query()
	var version Version
	var err error
	if n, convErr := strconv.Atoi(q.Get("v")); convErr == nil {
		version, err = a.st.Version(proto.ID, n)
	} else {
		branch := q.Get("branch")
		if branch == "" {
			branch = mainBranch
		}
		version, err = a.st.HeadVersion(proto.ID, branch)
	}
	if errors.Is(err, errNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	n := version.N

	theme := version.Manifest.ThemeColor
	if theme == "" {
		theme = proto.ThemeColor
	}
	manifestTheme := theme
	if theme == "" {
		theme = "#000000"
	}

	screensJSON, _ := json.Marshal(version.Manifest.Screens)
	contentOrigin := a.contentOrigin(r)

	view := viewerView{
		Title: version.Manifest.Title, Token: proto.Token, Version: n,
		Platform: version.Manifest.Platform, ThemeColor: theme, ManifestTheme: manifestTheme, ContentOrigin: contentOrigin,
		// pl — ревизия слоя пинов: HTML версии лежит в кеше браузера сутки, и без смены
		// адреса вернувшийся ревьюер открыл бы копию со старым слоем.
		IframeSrc:   fmt.Sprintf("%s/c/%s/v%d/index.html?pl=%s", contentOrigin, proto.Token, n, pinLayerRev),
		ScreensJSON: string(screensJSON), StartScreen: version.Manifest.Start,
	}

	csp := "default-src 'self'; frame-src " + contentOrigin +
		"; img-src 'self' data:; connect-src 'self'; style-src 'self'; script-src 'self'; " +
		"base-uri 'none'; form-action 'none'; frame-ancestors 'none'"
	if user, signed := a.currentUser(r); signed {
		view.UserName = user.Name
		if view.CanPublish, err = a.st.CanPublish(user.ID, proto.ID); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		// Страница с именем пользователя не должна осесть в общем кеше и показаться другому.
		w.Header().Set("Cache-Control", "private, no-store")
	}
	w.Header().Set("Content-Security-Policy", csp)
	w.Header().Set("Referrer-Policy", "no-referrer")
	a.render(w, "viewer.html", view)
}

// ── manifest: GET /p/{token}/manifest.webmanifest ───────────

func (a *App) handleWebmanifest(w http.ResponseWriter, r *http.Request) {
	proto, ok := a.lookupToken(w, r)
	if !ok {
		return
	}
	latest, err := a.st.HeadVersion(proto.ID, mainBranch)
	if errors.Is(err, errNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	title := latest.Manifest.Title
	if title == "" {
		title = proto.Title
	}
	shortRunes := []rune(title)
	if len(shortRunes) > 12 {
		shortRunes = shortRunes[:12]
	}
	theme := latest.Manifest.ThemeColor
	if theme == "" {
		theme = proto.ThemeColor
	}
	if theme == "" {
		theme = "#000000"
	}

	manifest := map[string]any{
		"name":             title,
		"short_name":       string(shortRunes),
		"start_url":        "/p/" + proto.Token,
		"scope":            "/p/" + proto.Token,
		"display":          "standalone",
		"background_color": theme,
		"theme_color":      theme,
		"icons": []map[string]any{
			{"src": "/static/icon-192.png", "sizes": "192x192", "type": "image/png"},
			{"src": "/static/icon-512.png", "sizes": "512x512", "type": "image/png"},
		},
	}
	w.Header().Set("Content-Type", "application/manifest+json")
	_ = json.NewEncoder(w).Encode(manifest)
}

// ── qr: GET /p/{token}/qr.png ───────────────────────────────

func (a *App) handleQR(w http.ResponseWriter, r *http.Request) {
	proto, ok := a.lookupToken(w, r)
	if !ok {
		return
	}
	target := a.baseURL(r) + "/p/" + proto.Token
	png, err := qrcode.Encode(target, qrcode.Medium, 320)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "private, max-age=3600")
	w.Write(png)
}

// ── comments: GET/POST /p/{token}/comments ──────────────────

func (a *App) handlePublicComments(w http.ResponseWriter, r *http.Request) {
	proto, ok := a.lookupToken(w, r)
	if !ok {
		return
	}
	comments, err := a.st.Comments(proto.ID, CommentFilter{})
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, comments)
}

type commentInput struct {
	Version int     `json:"version"`
	Screen  string  `json:"screen"`
	X       float64 `json:"x"`
	Y       float64 `json:"y"`
	Anchor  string  `json:"anchor"`
	Text    string  `json:"text"`
	Author  string  `json:"author"`

	Target *CommentTarget `json:"target"`
}

func (a *App) handlePublicCommentCreate(w http.ResponseWriter, r *http.Request) {
	proto, ok := a.lookupToken(w, r)
	if !ok {
		return
	}

	ip := clientIP(r.RemoteAddr, r.Header.Get("X-Forwarded-For"))
	if !a.ipLimiter.Allow(ip) {
		http.Error(w, "слишком много комментариев, подожди минуту", http.StatusTooManyRequests)
		return
	}
	if !a.tokenLimiter.Allow(proto.Token) {
		http.Error(w, "слишком много комментариев к этому прототипу за последний час", http.StatusTooManyRequests)
		return
	}

	var in commentInput
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&in); err != nil {
		http.Error(w, "bad json: "+err.Error(), http.StatusBadRequest)
		return
	}
	in.Text = strings.TrimSpace(in.Text)
	in.Author = strings.TrimSpace(in.Author)
	// Сессия подписывает комментарий сама: имя из запроса с ней ничего не значит. Доступ
	// пользователя к прототипу не проверяется, ссылка остаётся capability.
	user, signed := a.currentUser(r)
	if signed {
		// Кука SameSite=Lax уходит и с соседних origin того же сайта, в том числе с origin
		// содержимого прототипа: чужой скрипт не должен комментировать от имени вошедшего.
		if err := a.sameOrigin.Check(r); err != nil {
			http.Error(w, "cross-origin request", http.StatusForbidden)
			return
		}
		in.Author = user.Name
	}
	if in.Anchor == "" {
		in.Anchor = AnchorContent
	}

	switch {
	case utf8.RuneCountInString(in.Text) < 1 || utf8.RuneCountInString(in.Text) > 4000:
		http.Error(w, "text: 1..4000 символов", http.StatusBadRequest)
		return
	case utf8.RuneCountInString(in.Author) < 1 || utf8.RuneCountInString(in.Author) > 80:
		http.Error(w, "author: 1..80 символов", http.StatusBadRequest)
		return
	case !screenRe.MatchString(in.Screen):
		http.Error(w, "screen: некорректный id", http.StatusBadRequest)
		return
	case in.X < 0 || in.X > 1:
		http.Error(w, "x должен быть в [0,1]", http.StatusBadRequest)
		return
	case in.Y < 0 || in.Y >= 100000:
		http.Error(w, "y должен быть в [0,100000)", http.StatusBadRequest)
		return
	case !validAnchor(in.Anchor):
		http.Error(w, "anchor должен быть content или fixed", http.StatusBadRequest)
		return
	}

	if in.Target != nil {
		if err := validateTarget(in.Target); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	}

	if _, err := a.st.Version(proto.ID, in.Version); errors.Is(err, errNotFound) {
		http.Error(w, "версия не найдена", http.StatusBadRequest)
		return
	} else if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	c := Comment{
		ID: newCommentID(), ProtoID: proto.ID, Version: in.Version, Screen: in.Screen,
		X: in.X, Y: in.Y, Anchor: in.Anchor, Text: in.Text, Author: in.Author,
		Status: CommentOpen, CreatedAt: time.Now().UTC(),
		Target: in.Target,
	}
	if signed {
		c.UserID, c.UserLogin = user.ID, user.Login
	}
	if err := a.st.CreateComment(&c); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	a.notifyComment(proto, c)
	a.trackComment(r, proto, c)
	writeJSON(w, http.StatusCreated, c)
}

type replyInput struct {
	Author string `json:"author"`
	Text   string `json:"text"`
}

func (a *App) handlePublicCommentReply(w http.ResponseWriter, r *http.Request) {
	proto, ok := a.lookupToken(w, r)
	if !ok {
		return
	}

	ip := clientIP(r.RemoteAddr, r.Header.Get("X-Forwarded-For"))
	if !a.ipLimiter.Allow(ip) {
		http.Error(w, "слишком много комментариев, подожди минуту", http.StatusTooManyRequests)
		return
	}
	if !a.tokenLimiter.Allow(proto.Token) {
		http.Error(w, "слишком много комментариев к этому прототипу за последний час", http.StatusTooManyRequests)
		return
	}

	c, err := a.st.Comment(r.PathValue("id"))
	if errors.Is(err, errNotFound) || (err == nil && c.ProtoID != proto.ID) {
		http.Error(w, "комментарий не найден", http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	var in replyInput
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&in); err != nil {
		http.Error(w, "bad json: "+err.Error(), http.StatusBadRequest)
		return
	}
	in.Text = strings.TrimSpace(in.Text)
	in.Author = strings.TrimSpace(in.Author)
	user, signed := a.currentUser(r)
	if signed {
		if err := a.sameOrigin.Check(r); err != nil {
			http.Error(w, "cross-origin request", http.StatusForbidden)
			return
		}
		in.Author = user.Name
	}

	switch {
	case utf8.RuneCountInString(in.Text) < 1 || utf8.RuneCountInString(in.Text) > 4000:
		http.Error(w, "text: 1..4000 символов", http.StatusBadRequest)
		return
	case utf8.RuneCountInString(in.Author) < 1 || utf8.RuneCountInString(in.Author) > 80:
		http.Error(w, "author: 1..80 символов", http.StatusBadRequest)
		return
	}

	rep := CommentReply{
		ID:        newCommentID(),
		CommentID: c.ID,
		Author:    in.Author,
		Text:      in.Text,
		CreatedAt: time.Now().UTC(),
	}
	if signed {
		rep.UserID, rep.UserLogin = user.ID, user.Login
	}
	if err := a.st.CreateCommentReply(&rep); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	a.notifyReply(proto, c, rep)
	writeJSON(w, http.StatusCreated, rep)
}
