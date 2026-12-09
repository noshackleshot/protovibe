package server

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type loginView struct {
	Next  string
	Error string
}

type myItem struct {
	Title, Project, Platform, URL string
	Latest, OpenComments          int
	UpdatedAt                     time.Time
}

type myView struct {
	UserName string
	Items    []myItem
}

const (
	loginErrorText   = "Неверный логин или пароль"
	loginLimitedText = "Слишком много попыток входа. Подождите несколько минут."
)

// accountHeaders — страницы входа и списка: без кеша (на них имя пользователя и
// сообщение об ошибке) и без скриптов.
func accountHeaders(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Security-Policy",
		"default-src 'self'; style-src 'self'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'")
}

func (a *App) handleLoginForm(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	view := loginView{Next: safeNext(q.Get("next"))}
	if q.Get("error") == "1" {
		view.Error = loginErrorText
	}
	accountHeaders(w)
	a.render(w, "login.html", view)
}

func (a *App) handleLogin(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, userFormLimit)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	login := strings.ToLower(strings.TrimSpace(r.PostFormValue("login")))
	password := r.PostFormValue("password")
	next := safeNext(r.PostFormValue("next"))

	// Лимиты стоят до хеширования: перебор не должен занимать процессор PBKDF2.
	limitKey := login
	if len(limitKey) > 64 {
		limitKey = limitKey[:64]
	}
	ip := clientIP(r.RemoteAddr, r.Header.Get("X-Forwarded-For"))
	if !a.loginIPLimiter.Allow(ip) || !a.loginUserLimiter.Allow(limitKey) {
		accountHeaders(w)
		a.renderStatus(w, http.StatusTooManyRequests, "login.html", loginView{Next: next, Error: loginLimitedText})
		return
	}

	// Ровно одна проверка PBKDF2 на любом пути: неизвестный логин, неверный пароль и
	// отключённый пользователь неотличимы ни по ответу, ни по времени.
	user, err := a.st.UserByLogin(login)
	if err != nil && !errors.Is(err, errNotFound) {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	found := err == nil
	hash := a.dummyHash
	if found {
		hash = user.PasswordHash
	}
	if ok := verifyPassword(hash, password); !ok || !found || user.Disabled {
		target := "/login?error=1"
		if next != "" {
			target += "&next=" + url.QueryEscape(next)
		}
		http.Redirect(w, r, target, http.StatusSeeOther)
		return
	}

	now := time.Now().UTC()
	token, tokenHash := newSessionToken()
	if err := a.st.CreateSession(tokenHash, user.ID, now, now.Add(sessionTTL)); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if err := a.st.TouchLogin(user.ID, now); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	a.setSessionCookie(w, token)
	if next == "" {
		next = "/my"
	}
	http.Redirect(w, r, next, http.StatusSeeOther)
}

func (a *App) handleLogout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(sessionCookie); err == nil && c.Value != "" {
		if err := a.st.DeleteSession(sessionHash(c.Value)); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
	}
	a.clearSessionCookie(w)
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

func (a *App) handleMy(w http.ResponseWriter, r *http.Request) {
	user, signed := a.currentUser(r)
	if !signed {
		http.Redirect(w, r, "/login?next=/my", http.StatusSeeOther)
		return
	}
	protos, err := a.st.UserProtos(user.ID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	view := myView{UserName: user.Name}
	for _, p := range protos {
		view.Items = append(view.Items, myItem{
			Title: p.Title, Project: p.Project, Platform: p.Platform,
			URL: "/p/" + p.Token, UpdatedAt: p.UpdatedAt,
			Latest: p.Latest, OpenComments: p.OpenComments,
		})
	}
	accountHeaders(w)
	a.render(w, "my.html", view)
}
