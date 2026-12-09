package server

import (
	"errors"
	"net/http"
)

type adminMapView struct {
	Title         string
	ProtoTitle    string
	Slug          string
	Token         string
	Platform      string
	ContentOrigin string
	Nav           adminNav
}

// handleAdminMap — GET /admin/protos/{slug}/map: карта версий во всю страницу. Дерево карта
// берёт сама из /p/{token}/versions, а он для архивного прототипа закрыт, поэтому архив — 404.
func (a *App) handleAdminMap(w http.ResponseWriter, r *http.Request) {
	p, err := a.st.ProtoBySlug(r.PathValue("slug"))
	if errors.Is(err, errNotFound) || (err == nil && p.Archived) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	open, err := a.st.OpenCommentTotal()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Referrer-Policy", "no-referrer")
	a.render(w, "admin-map.html", adminMapView{
		Title: "Карта версий · " + p.Title, ProtoTitle: p.Title, Slug: p.Slug, Token: p.Token,
		Platform: p.Platform, ContentOrigin: a.contentOrigin(r),
		Nav: adminNav{Active: navProtos, OpenTotal: open},
	})
}
