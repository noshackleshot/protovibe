package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// writeInputError отвечает текстом отказа: 400, 409 или 403 для ошибок входных данных, иначе 500.
func writeInputError(w http.ResponseWriter, err error) {
	var in *inputError
	if !errors.As(err, &in) {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	code := http.StatusBadRequest
	switch {
	case in.conflict:
		code = http.StatusConflict
	case in.forbidden:
		code = http.StatusForbidden
	}
	http.Error(w, in.msg, code)
}

// createBranch — общий путь API и формы админки. Статус 0 значит «создана».
func (a *App) createBranch(slug, name string, from int) (Branch, int, error) {
	p, err := a.st.ProtoBySlug(slug)
	if errors.Is(err, errNotFound) {
		return Branch{}, http.StatusNotFound, errors.New("not found")
	}
	if err != nil {
		return Branch{}, http.StatusInternalServerError, err
	}
	switch {
	case p.Archived:
		return Branch{}, http.StatusConflict, errors.New("прототип в архиве")
	case !branchRe.MatchString(name):
		return Branch{}, http.StatusBadRequest, errors.New("name: " + branchNameRule)
	case from < 1:
		return Branch{}, http.StatusBadRequest, errors.New("from: укажи номер версии, от которой отходит ветка")
	}
	b := Branch{Name: name, Base: from, CreatedAt: time.Now().UTC()}
	err = a.st.CreateBranch(p.ID, name, from, b.CreatedAt)
	switch {
	case errors.Is(err, errNotFound):
		return Branch{}, http.StatusBadRequest, fmt.Errorf("from: версии v%d нет", from)
	case errors.Is(err, errBranchTaken):
		return Branch{}, http.StatusConflict, fmt.Errorf("ветка «%s» уже есть", name)
	case err != nil:
		return Branch{}, http.StatusInternalServerError, err
	}
	return b, 0, nil
}

// handleCreateBranch — POST /api/protos/{slug}/branches: пустая ветка от версии from.
func (a *App) handleCreateBranch(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name string `json:"name"`
		From int    `json:"from"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&in); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	b, code, err := a.createBranch(r.PathValue("slug"), in.Name, in.From)
	if err != nil {
		http.Error(w, err.Error(), code)
		return
	}
	writeJSON(w, http.StatusCreated, b)
}

// handleAdminBranchCreate — та же ветка формой из админки.
func (a *App) handleAdminBranchCreate(w http.ResponseWriter, r *http.Request) {
	if !parseUserForm(w, r) {
		return
	}
	from, err := strconv.Atoi(strings.TrimSpace(r.PostFormValue("from")))
	if err != nil {
		http.Error(w, "from: укажи номер версии, от которой отходит ветка", http.StatusBadRequest)
		return
	}
	slug := r.PathValue("slug")
	if _, code, err := a.createBranch(slug, strings.TrimSpace(r.PostFormValue("name")), from); err != nil {
		http.Error(w, err.Error(), code)
		return
	}
	http.Redirect(w, r, "/?open="+slug, http.StatusSeeOther)
}

type publicVersion struct {
	N            int       `json:"n"`
	Branch       string    `json:"branch"`
	Parent       int       `json:"parent"`
	Note         string    `json:"note"`
	CreatedAt    time.Time `json:"created_at"`
	OpenComments int       `json:"open_comments"`
}

// handlePublicVersions — GET /p/{token}/versions: дерево версий для вьюера и карты версий.
// Отдаётся по ссылке без входа, поэтому в ответе нет манифестов, токена и путей файлов.
func (a *App) handlePublicVersions(w http.ResponseWriter, r *http.Request) {
	proto, ok := a.lookupToken(w, r)
	if !ok {
		return
	}
	versions, err := a.st.Versions(proto.ID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	branches, err := a.st.Branches(proto.ID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	open, err := a.st.OpenCommentsByVersion(proto.ID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	out := make([]publicVersion, 0, len(versions))
	for _, v := range versions {
		out = append(out, publicVersion{
			N: v.N, Branch: v.Branch, Parent: v.Parent, Note: v.Note,
			CreatedAt: v.CreatedAt, OpenComments: open[v.N],
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"versions": out, "branches": branches})
}
