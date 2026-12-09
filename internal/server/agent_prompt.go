package server

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"text/template"
	"time"
)

// Промпт — обычный текст для чужого агента, а не страница: шаблон text/template,
// html/template испортил бы в нём кавычки и угловые скобки.
//
//go:embed templates/agent-prompt.md
var agentPromptText string

var agentPromptTpl = template.Must(template.New("agent-prompt").Parse(agentPromptText))

// agentNotePlaceholder стоит в note манифеста из промпта. Публикация с ним отклоняется:
// заметка — единственное, по чему владелец видит, что пользователь поменял.
const agentNotePlaceholder = "что изменилось"

type agentPromptView struct {
	Title, BaseURL, UserName, Login, Slug string
	Version                               int
	Branch                                string // ветка открытой версии
	Own                                   bool   // открыта голова ветки самого пользователя
	NewBranch                             string // имя для его новой ветки, если Own == false
	Token, Expires, Manifest              string
}

// freeBranchName — свободное имя для новой ветки пользователя: его логин в алфавите веток,
// с номером, если такая ветка уже есть.
func freeBranchName(login string, branches []Branch) string {
	base := strings.TrimLeft(strings.ReplaceAll(login, ".", "-"), "-_")
	if base == "" {
		base = "user"
	}
	if len(base) > 28 {
		base = base[:28]
	}
	taken := map[string]bool{}
	for _, b := range branches {
		taken[b.Name] = true
	}
	name := base
	for i := 2; taken[name]; i++ {
		name = fmt.Sprintf("%s-%d", base, i)
	}
	return name
}

// handleAgentPrompt — POST /p/{token}/agent-prompt: текст для агента пользователя с правом
// публикации. Каждый вызов выдаёт новый личный токен; прежние живут до своего срока, иначе
// повторное открытие окна ломало бы агента, который уже работает со старым.
func (a *App) handleAgentPrompt(w http.ResponseWriter, r *http.Request) {
	proto, ok := a.lookupToken(w, r)
	if !ok {
		return
	}
	user, signed := a.currentUser(r)
	if !signed {
		http.Error(w, "нужен вход", http.StatusUnauthorized)
		return
	}
	// Ответ несёт секрет, а кука уходит и с соседних origin: чужой скрипт его получить не должен.
	if err := a.sameOrigin.Check(r); err != nil {
		http.Error(w, "cross-origin request", http.StatusForbidden)
		return
	}
	can, err := a.st.CanPublish(user.ID, proto.ID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if !can {
		http.Error(w, "нет права публиковать версии этого прототипа", http.StatusForbidden)
		return
	}
	if !a.promptLimiter.Allow(user.ID) {
		http.Error(w, "слишком много запросов промпта за последний час", http.StatusTooManyRequests)
		return
	}

	var in struct {
		Version int `json:"version"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&in); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	version, err := a.st.Version(proto.ID, in.Version)
	if errors.Is(err, errNotFound) {
		http.Error(w, "версия не найдена", http.StatusBadRequest)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	branches, err := a.st.Branches(proto.ID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	view := agentPromptView{
		// Название пишет тот, кто публиковал версию, в том числе другой пользователь. В промпт
		// оно идёт одной короткой строкой: с переводами строк в нём уместились бы свои
		// «разделы» и команды для чужого агента.
		Title:   truncateRunes(strings.Join(strings.Fields(version.Manifest.Title), " "), 120),
		BaseURL: a.baseURL(r), UserName: user.Name, Login: user.Login,
		Slug: proto.Slug, Version: version.N, Branch: version.Branch,
	}
	manifest := version.Manifest
	manifest.Slug, manifest.Note = proto.Slug, agentNotePlaceholder
	// Продолжать можно только голову своей ветки. С любой другой версии — своя новая ветка:
	// иначе правки старой версии легли бы поверх головы, которую агент не скачивал.
	for _, b := range branches {
		if b.Name == version.Branch && b.UserID == user.ID && b.Head == version.N {
			view.Own = true
		}
	}
	manifest.Branch = version.Branch
	if !view.Own {
		view.NewBranch = freeBranchName(user.Login, branches)
		manifest.Branch = view.NewBranch
	}
	// from стоит и при продолжении своей ветки: промпт живёт месяц, и без него правки
	// давно скачанной версии молча легли бы поверх более новой головы.
	manifest.From = &version.N
	var manifestJSON bytes.Buffer
	enc := json.NewEncoder(&manifestJSON)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(manifest); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	view.Manifest = strings.TrimSpace(manifestJSON.String())

	token, hash := newAPIToken()
	now := time.Now().UTC()
	expires := now.Add(apiTokenTTL)
	if err := a.st.CreateAPIToken(hash, user.ID, proto.ID, now, expires); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	view.Token, view.Expires = token, expires.Format("02.01.2006")

	var prompt bytes.Buffer
	if err := agentPromptTpl.Execute(&prompt, view); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"prompt": prompt.String(), "expires_at": expires})
}
