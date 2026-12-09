package server

import (
	"errors"
	"net/http"
	"sort"
	"strings"
	"time"
)

// Управление пользователями живёт только под /admin/: этот префикс должен быть закрыт
// на уровне reverse proxy / ingress, своей авторизации у админки нет.

type adminRoute struct {
	Pattern string
	Handler http.HandlerFunc
}

func (a *App) userAdminRoutes() []adminRoute {
	return []adminRoute{
		{"GET /admin/users", a.handleUsersList},
		{"POST /admin/users", a.handleUserCreate},
		{"POST /admin/users/{id}/update", a.handleUserUpdate},
		{"POST /admin/users/{id}/reset-password", a.handleUserResetPassword},
		{"POST /admin/users/{id}/disable", a.handleUserDisable},
		{"POST /admin/users/{id}/enable", a.handleUserEnable},
		{"POST /admin/users/{id}/delete", a.handleUserDelete},
	}
}

type protoOption struct {
	Slug, Title, Platform string
	Checked               bool
	Publish               bool // пользователь публикует версии этого прототипа
}

type protoGroup struct {
	Project string
	Protos  []protoOption
}

type userRow struct {
	UserStat
	Groups []protoGroup
	Open   bool
}

type credCard struct {
	Heading, Login, Password, LoginURL string
}

type usersView struct {
	Title               string
	Users               []userRow
	Groups              []protoGroup
	Cred                *credCard
	Error               string
	FormName, FormLogin string
	FormProtos          map[string]bool
	FormPublish         map[string]bool
	Nav                 adminNav

	open string
}

const (
	errUserLogin = "логин: 3–32 символа из a-z, 0-9, точки, дефиса и подчёркивания"
	errUserName  = "имя: 1–80 символов"
	errUserTaken = "логин уже занят"

	userFormLimit = 64 << 10
)

// protoGroups раскладывает живые прототипы по проектам; checked — открытые пользователю,
// publish — те, куда он публикует версии.
func protoGroups(live []Proto, checked, publish func(Proto) bool) []protoGroup {
	byProject := map[string][]protoOption{}
	for _, p := range live {
		byProject[p.Project] = append(byProject[p.Project], protoOption{
			Slug: p.Slug, Title: p.Title, Platform: p.Platform, Checked: checked(p), Publish: publish(p),
		})
	}
	groups := make([]protoGroup, 0, len(byProject))
	for project, protos := range byProject {
		sort.Slice(protos, func(i, j int) bool { return protos[i].Title < protos[j].Title })
		groups = append(groups, protoGroup{Project: project, Protos: protos})
	}
	sort.Slice(groups, func(i, j int) bool { return groups[i].Project < groups[j].Project })
	return groups
}

func (a *App) renderUsers(w http.ResponseWriter, r *http.Request, status int, v usersView) {
	live, err := a.st.Protos(false)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	users, err := a.st.Users()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	access, publish, err := a.st.AllUserAccess()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	open, err := a.st.OpenCommentTotal()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	v.Title = "proto · пользователи"
	v.Nav = adminNav{Active: navUsers, OpenTotal: open, Stats: []navStat{{Label: "пользователей", Value: len(users)}}}
	v.Groups = protoGroups(live,
		func(p Proto) bool { return v.FormProtos[p.Slug] }, func(p Proto) bool { return v.FormPublish[p.Slug] })
	for _, u := range users {
		v.Users = append(v.Users, userRow{
			UserStat: u, Open: u.ID == v.open,
			Groups: protoGroups(live,
				func(p Proto) bool { return access[u.ID][p.ID] }, func(p Proto) bool { return publish[u.ID][p.ID] }),
		})
	}
	w.Header().Set("Referrer-Policy", "no-referrer")
	if v.Cred != nil {
		w.Header().Set("Cache-Control", "no-store")
	}
	a.renderStatus(w, status, "users.html", v)
}

func (a *App) handleUsersList(w http.ResponseWriter, r *http.Request) {
	a.renderUsers(w, r, http.StatusOK, usersView{open: r.URL.Query().Get("open")})
}

// liveProtoIDs переводит slug из формы в id живых прототипов; неизвестные и архивные пропускает.
func (a *App) liveProtoIDs(slugs []string) ([]string, error) {
	live, err := a.st.Protos(false)
	if err != nil {
		return nil, err
	}
	bySlug := map[string]string{}
	for _, p := range live {
		bySlug[p.Slug] = p.ID
	}
	var ids []string
	for _, slug := range slugs {
		if id, ok := bySlug[slug]; ok {
			ids = append(ids, id)
		}
	}
	return ids, nil
}

// formAccess читает отметки доступа из формы. Право публикации без доступа к прототипу не
// бывает, поэтому отмеченное «публикует версии» открывает и сам прототип.
func (a *App) formAccess(r *http.Request) (protoIDs, publishIDs []string, err error) {
	if publishIDs, err = a.liveProtoIDs(r.PostForm["publish"]); err != nil {
		return nil, nil, err
	}
	if protoIDs, err = a.liveProtoIDs(append(r.PostForm["proto"], r.PostForm["publish"]...)); err != nil {
		return nil, nil, err
	}
	return protoIDs, publishIDs, nil
}

func parseUserForm(w http.ResponseWriter, r *http.Request) bool {
	r.Body = http.MaxBytesReader(w, r.Body, userFormLimit)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return false
	}
	return true
}

func (a *App) handleUserCreate(w http.ResponseWriter, r *http.Request) {
	if !parseUserForm(w, r) {
		return
	}
	name := strings.TrimSpace(r.PostFormValue("name"))
	login := strings.TrimSpace(r.PostFormValue("login"))
	form := usersView{FormName: name, FormLogin: login, FormProtos: map[string]bool{}, FormPublish: map[string]bool{}}
	for _, slug := range r.PostForm["proto"] {
		form.FormProtos[slug] = true
	}
	for _, slug := range r.PostForm["publish"] {
		form.FormProtos[slug], form.FormPublish[slug] = true, true
	}
	fail := func(status int, msg string) {
		form.Error = msg
		a.renderUsers(w, r, status, form)
	}
	if !validUserName(name) {
		fail(http.StatusBadRequest, errUserName)
		return
	}
	if !loginRe.MatchString(login) {
		fail(http.StatusBadRequest, errUserLogin)
		return
	}
	ids, publishIDs, err := a.formAccess(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	password := generatePassword()
	hash, err := hashPassword(password)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	u := User{ID: newID(), Login: login, Name: name, PasswordHash: hash, CreatedAt: time.Now().UTC()}
	if err := a.st.CreateUser(&u, ids, publishIDs); errors.Is(err, errLoginTaken) {
		fail(http.StatusConflict, errUserTaken)
		return
	} else if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	// Пароль уходит прямо в ответе на POST: редирект потребовал бы пронести его через URL
	// или сохранить открытым текстом.
	a.renderUsers(w, r, http.StatusOK, usersView{Cred: &credCard{
		Heading: "Пользователь создан", Login: u.Login, Password: password, LoginURL: a.baseURL(r) + "/login",
	}})
}

// userFromPath отвечает 404 сам, если пользователя нет.
func (a *App) userFromPath(w http.ResponseWriter, r *http.Request) (User, bool) {
	u, err := a.st.User(r.PathValue("id"))
	if errors.Is(err, errNotFound) {
		http.Error(w, "not found", http.StatusNotFound)
		return u, false
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return u, false
	}
	return u, true
}

func (a *App) handleUserUpdate(w http.ResponseWriter, r *http.Request) {
	if !parseUserForm(w, r) {
		return
	}
	u, ok := a.userFromPath(w, r)
	if !ok {
		return
	}
	name := strings.TrimSpace(r.PostFormValue("name"))
	if !validUserName(name) {
		a.renderUsers(w, r, http.StatusBadRequest, usersView{Error: errUserName, open: u.ID})
		return
	}
	ids, publishIDs, err := a.formAccess(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if err := a.st.UpdateUser(u.ID, name, ids, publishIDs); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/admin/users?open="+u.ID, http.StatusSeeOther)
}

func (a *App) handleUserResetPassword(w http.ResponseWriter, r *http.Request) {
	u, ok := a.userFromPath(w, r)
	if !ok {
		return
	}
	password := generatePassword()
	hash, err := hashPassword(password)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if err := a.st.SetUserPassword(u.ID, hash); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	a.renderUsers(w, r, http.StatusOK, usersView{Cred: &credCard{
		Heading: "Пароль сброшен", Login: u.Login, Password: password, LoginURL: a.baseURL(r) + "/login",
	}})
}

func (a *App) setUserDisabled(w http.ResponseWriter, r *http.Request, disabled bool) {
	u, ok := a.userFromPath(w, r)
	if !ok {
		return
	}
	if err := a.st.SetUserDisabled(u.ID, disabled); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/admin/users", http.StatusSeeOther)
}

func (a *App) handleUserDisable(w http.ResponseWriter, r *http.Request) {
	a.setUserDisabled(w, r, true)
}

func (a *App) handleUserEnable(w http.ResponseWriter, r *http.Request) {
	a.setUserDisabled(w, r, false)
}

func (a *App) handleUserDelete(w http.ResponseWriter, r *http.Request) {
	u, ok := a.userFromPath(w, r)
	if !ok {
		return
	}
	if err := a.st.DeleteUser(u.ID); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/admin/users", http.StatusSeeOther)
}
