package server

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"
	"time"
)

func (a *App) auth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if subtle.ConstantTimeCompare([]byte(tok), []byte(a.cfg.IngestToken)) != 1 {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next(w, r)
	}
}

// apiCaller — кто зовёт API: владелец с INGEST_TOKEN или пользователь с личным токеном,
// выданным на один прототип.
type apiCaller struct {
	// Owner ставит только совпадение с INGEST_TOKEN: запрос, не прошедший через authAny,
	// не владелец и не пользователь, и protoForCaller его не пустит.
	Owner     bool
	User      User
	ProtoID   string
	TokenHash string
}

type apiCallerKey struct{}

func callerOf(r *http.Request) apiCaller {
	c, _ := r.Context().Value(apiCallerKey{}).(apiCaller)
	return c
}

// authAny пропускает и владельца, и пользователя с правом публикации. Что из этого можно
// пользователю, решает обработчик: protoForCaller держит его в пределах своего прототипа.
func (a *App) authAny(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		c := apiCaller{Owner: true}
		if subtle.ConstantTimeCompare([]byte(tok), []byte(a.cfg.IngestToken)) != 1 {
			if !strings.HasPrefix(tok, apiTokenPrefix) {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			c = apiCaller{TokenHash: sessionHash(tok)}
			if !a.userTokenAlive(w, &c) {
				return
			}
		}
		next(w, r.WithContext(context.WithValue(r.Context(), apiCallerKey{}, c)))
	}
}

// userTokenAlive сверяет личный токен с базой и заполняет, чей он и на какой прототип.
// Отвечает сам, если токена нет, он истёк или отозван.
func (a *App) userTokenAlive(w http.ResponseWriter, c *apiCaller) bool {
	user, protoID, err := a.st.APITokenUser(c.TokenHash, time.Now().UTC())
	if errors.Is(err, errNotFound) {
		http.Error(w, "unauthorized: токен не найден, истёк или право публикации снято", http.StatusUnauthorized)
		return false
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return false
	}
	c.User, c.ProtoID = user, protoID
	return true
}

// protoForCaller находит прототип из адреса запроса и отвечает сам: 404, если его нет,
// 403, если личный токен выдан не на него.
func (a *App) protoForCaller(w http.ResponseWriter, r *http.Request) (Proto, bool) {
	p, err := a.st.ProtoBySlug(r.PathValue("slug"))
	if err != nil && !errors.Is(err, errNotFound) {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return Proto{}, false
	}
	if c := callerOf(r); !c.Owner && (err != nil || p.ID != c.ProtoID || p.Archived) {
		http.Error(w, "токен не даёт доступа к этому прототипу", http.StatusForbidden)
		return Proto{}, false
	}
	if err != nil {
		http.Error(w, "not found", http.StatusNotFound)
		return Proto{}, false
	}
	return p, true
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// readMultipartPart читает поле формы, присланное и как файл (-F name=@file),
// и как обычное текстовое значение (-F name=<inline>).
func readMultipartPart(r *http.Request, name string) ([]byte, error) {
	if f, _, err := r.FormFile(name); err == nil {
		defer f.Close()
		return io.ReadAll(io.LimitReader(f, 1<<20))
	}
	if v, ok := r.MultipartForm.Value[name]; ok && len(v) > 0 {
		return []byte(v[0]), nil
	}
	return nil, fmt.Errorf("нет поля %s", name)
}

// handleUploadVersion — POST /api/protos/{slug}/versions. Создаёт прототип,
// если его ещё нет, и добавляет неизменяемую версию поверх него.
func (a *App) handleUploadVersion(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	if !slugRe.MatchString(slug) {
		http.Error(w, "некорректный slug", http.StatusBadRequest)
		return
	}
	caller := callerOf(r)
	if !caller.Owner {
		// До чтения тела: чужой или лишний запрос не должен стоить сервису приёма бандла.
		if _, ok := a.protoForCaller(w, r); !ok {
			return
		}
		// Одна загрузка пользователя за раз: каждая держит в памяти до 32 МБ формы.
		if _, busy := a.publishing.LoadOrStore(caller.User.ID, struct{}{}); busy {
			http.Error(w, "предыдущая публикация ещё идёт, дождись её ответа", http.StatusTooManyRequests)
			return
		}
		defer a.publishing.Delete(caller.User.ID)
		if !a.publishLimiter.Allow(caller.User.ID) || !a.publishDayLimiter.Allow(caller.User.ID) {
			http.Error(w, "слишком много публикаций: не больше 30 в час и 100 в сутки", http.StatusTooManyRequests)
			return
		}
	}

	r.Body = http.MaxBytesReader(w, r.Body, (a.cfg.MaxBundleMB+10)<<20)
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		http.Error(w, "multipart: "+err.Error(), http.StatusBadRequest)
		return
	}
	defer r.MultipartForm.RemoveAll()
	// Тело могло идти минуты: токен, отозванный за это время, публиковать уже не должен.
	if !caller.Owner && !a.userTokenAlive(w, &caller) {
		return
	}

	manifestRaw, err := readMultipartPart(r, "manifest")
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var manifest Manifest
	if err := json.Unmarshal(manifestRaw, &manifest); err != nil {
		http.Error(w, "manifest: bad json: "+err.Error(), http.StatusBadRequest)
		return
	}
	if manifest.Slug != "" && manifest.Slug != slug {
		http.Error(w, "manifest: slug не совпадает с адресом запроса", http.StatusBadRequest)
		return
	}
	if err := validateManifest(manifest); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if !caller.Owner && strings.TrimSpace(manifest.Note) == agentNotePlaceholder {
		http.Error(w, "manifest: note: напиши одной строкой, что изменилось в этой версии", http.StatusBadRequest)
		return
	}

	bundle, _, err := r.FormFile("bundle")
	if err != nil {
		http.Error(w, "нет поля bundle", http.StatusBadRequest)
		return
	}
	defer bundle.Close()

	proto, err := a.st.ProtoBySlug(slug)
	isNew := errors.Is(err, errNotFound)
	if err != nil && !isNew {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if !isNew && proto.Archived {
		http.Error(w, "прототип в архиве: восстановить его нельзя, загрузи под другим slug", http.StatusConflict)
		return
	}

	// Куда ляжет версия, решается до распаковки бандла: отказ не должен оставлять следов.
	branch, from := manifest.Branch, 0
	if branch == "" {
		branch = mainBranch
	}
	if manifest.From != nil {
		from = *manifest.From
	}
	switch {
	case !caller.Owner && (isNew || proto.ID != caller.ProtoID):
		// Пока шло тело, прототип стёрли, а slug мог занять новый: пользователь прототипов
		// не заводит и в чужой не публикует.
		http.Error(w, "токен не даёт доступа к этому прототипу", http.StatusForbidden)
		return
	case isNew && branch != mainBranch:
		// Без версии в main обычная ссылка прототипа отдавала бы 404.
		http.Error(w, "manifest: прототипа ещё нет, первая версия публикуется в main", http.StatusBadRequest)
		return
	case isNew && from != 0:
		http.Error(w, fmt.Sprintf("manifest: from: версии v%d нет", from), http.StatusBadRequest)
		return
	case !isNew:
		if _, err := a.st.ResolvePublish(proto.ID, branch, from, caller.User.ID); err != nil {
			writeInputError(w, err)
			return
		}
	}

	tmpRoot := filepath.Join(a.cfg.DataDir, "tmp")
	if err := os.MkdirAll(tmpRoot, 0o755); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	tmpDir, err := os.MkdirTemp(tmpRoot, "upload-*")
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	defer os.RemoveAll(tmpDir)

	if err := extractBundle(bundle, tmpDir, a.cfg.MaxBundleMB<<20); err != nil {
		http.Error(w, "bundle: "+err.Error(), http.StatusBadRequest)
		return
	}

	now := time.Now().UTC()
	if isNew {
		proto = Proto{
			ID: newID(), Slug: slug, Project: manifest.Project, Title: manifest.Title,
			Platform: manifest.Platform, Token: newToken(), ThemeColor: manifest.ThemeColor,
			CreatedAt: now, UpdatedAt: now,
		}
		if err := a.st.CreateProto(&proto); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
	}

	// Номер версии резервируется атомарно в CreateVersion (одной транзакцией,
	// см. store.go) — только после этого известен n и можно назвать каталог.
	version := Version{
		ProtoID: proto.ID, Manifest: manifest, Note: manifest.Note, CreatedAt: now, Branch: branch,
		UserID: caller.User.ID, Author: caller.User.Name,
	}
	if err := a.st.CreateVersion(&version, from); err != nil {
		if isNew {
			_ = a.st.DeleteProto(proto.ID)
		}
		writeInputError(w, err)
		return
	}

	versionDir := filepath.Join(a.cfg.DataDir, "protos", slug, fmt.Sprintf("v%d", version.N))
	rollback := func() {
		os.RemoveAll(versionDir)
		_ = a.st.DeleteVersion(proto.ID, version.N)
		if isNew {
			_ = a.st.DeleteProto(proto.ID)
		}
	}

	if err := os.MkdirAll(filepath.Dir(versionDir), 0o755); err != nil {
		rollback()
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if err := os.Rename(tmpDir, versionDir); err != nil {
		rollback()
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	if !isNew {
		// Карточка следует за main: превью и номер версии в списках берутся от её головы.
		// Публикация в другую ветку двигает только дату: карточку, прочитанную до распаковки
		// бандла, могла успеть обновить публикация в main.
		if branch == mainBranch {
			err = a.st.UpdateProtoMeta(proto.ID, manifest.Project, manifest.Title, manifest.Platform, manifest.ThemeColor, now)
		} else {
			err = a.st.TouchProto(proto.ID, now)
		}
		if err != nil {
			rollback()
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
	}

	if !caller.Owner {
		a.notifyVersion(proto, version, caller.User)
	}

	base := a.baseURL(r)
	writeJSON(w, http.StatusCreated, map[string]any{
		"slug":        slug,
		"version":     version.N,
		"branch":      version.Branch,
		"parent":      version.Parent,
		"token":       proto.Token,
		"url":         base + "/p/" + proto.Token,
		"version_url": fmt.Sprintf("%s/p/%s?v=%d", base, proto.Token, version.N),
		"content_url": fmt.Sprintf("%s/c/%s/v%d/", a.contentOrigin(r), proto.Token, version.N),
	})
}

func (a *App) handleListProtos(w http.ResponseWriter, r *http.Request) {
	protos, err := a.st.Protos(false)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	base := a.baseURL(r)
	out := make([]map[string]any, 0, len(protos))
	for _, p := range protos {
		latest, _ := a.st.HeadVersion(p.ID, mainBranch)
		openN, err := a.st.OpenCommentCount(p.ID)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		out = append(out, map[string]any{
			"slug": p.Slug, "title": p.Title, "project": p.Project, "platform": p.Platform,
			"latest": latest.N, "open_comments": openN,
			"updated_at": p.UpdatedAt, "url": base + "/p/" + p.Token,
		})
	}
	writeJSON(w, http.StatusOK, out)
}

// handleDownloadBundle — GET /api/protos/{slug}/versions/{n}/bundle: файлы версии тем же
// tar.gz, каким их принимает загрузка. Нужен тому, у кого нет исходников прототипа: скачал
// версию, поправил, опубликовал новой.
func (a *App) handleDownloadBundle(w http.ResponseWriter, r *http.Request) {
	p, ok := a.protoForCaller(w, r)
	if !ok {
		return
	}
	n, err := strconv.Atoi(r.PathValue("n"))
	if err != nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	if _, err := a.st.Version(p.ID, n); errors.Is(err, errNotFound) {
		http.Error(w, "not found", http.StatusNotFound)
		return
	} else if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	dir := filepath.Join(a.cfg.DataDir, "protos", p.Slug, fmt.Sprintf("v%d", n))
	if _, err := os.Stat(filepath.Join(dir, "index.html")); err != nil {
		http.Error(w, "файлов версии нет на диске", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/gzip")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s-v%d.tar.gz"`, p.Slug, n))
	gz := gzip.NewWriter(w)
	tw := tar.NewWriter(gz)
	err = tw.AddFS(os.DirFS(dir))
	if err == nil {
		err = tw.Close()
	}
	if err == nil {
		err = gz.Close()
	}
	if err != nil {
		// Статус 200 уже ушёл. Обрыв соединения — единственный способ не выдать клиенту
		// половину архива за целый.
		log.Printf("bundle %s v%d: %v", p.Slug, n, err)
		panic(http.ErrAbortHandler)
	}
}

func (a *App) handleGetProto(w http.ResponseWriter, r *http.Request) {
	p, ok := a.protoForCaller(w, r)
	if !ok {
		return
	}
	versions, err := a.st.Versions(p.ID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	branches, err := a.st.Branches(p.ID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	base := a.baseURL(r)
	writeJSON(w, http.StatusOK, map[string]any{
		"slug": p.Slug, "title": p.Title, "project": p.Project, "platform": p.Platform,
		"theme_color": p.ThemeColor, "archived": p.Archived,
		"created_at": p.CreatedAt, "updated_at": p.UpdatedAt,
		"token": p.Token, "url": base + "/p/" + p.Token,
		"versions": versions, "branches": branches,
	})
}

func (a *App) handleAdminComments(w http.ResponseWriter, r *http.Request) {
	p, ok := a.protoForCaller(w, r)
	if !ok {
		return
	}
	f := CommentFilter{Status: r.URL.Query().Get("status")}
	if v := r.URL.Query().Get("version"); v != "" {
		fmt.Sscanf(v, "%d", &f.Version)
	}
	comments, err := a.st.Comments(p.ID, f)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, comments)
}

func (a *App) handleResolveComment(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if _, err := a.st.Comment(id); err != nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	var in struct {
		Reply string `json:"reply"`
	}
	if r.ContentLength != 0 {
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&in); err != nil && !errors.Is(err, io.EOF) {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
	}
	if err := a.st.ResolveComment(id, in.Reply, time.Now().UTC()); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	c, err := a.st.Comment(id)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, c)
}

func (a *App) handleAdminCommentReply(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	c, err := a.st.Comment(id)
	if errors.Is(err, errNotFound) {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	var in replyInput
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&in); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	in.Text = strings.TrimSpace(in.Text)
	in.Author = strings.TrimSpace(in.Author)
	if in.Author == "" {
		in.Author = "Автор"
	}
	if utf8.RuneCountInString(in.Text) < 1 || utf8.RuneCountInString(in.Text) > 4000 {
		http.Error(w, "text: 1..4000 символов", http.StatusBadRequest)
		return
	}
	if utf8.RuneCountInString(in.Author) > 80 {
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
	if err := a.st.CreateCommentReply(&rep); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusCreated, rep)
}

func (a *App) handleRotateToken(w http.ResponseWriter, r *http.Request) {
	p, err := a.st.ProtoBySlug(r.PathValue("slug"))
	if errors.Is(err, errNotFound) {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	tok := newToken()
	if err := a.st.RotateToken(p.ID, tok); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	base := a.baseURL(r)
	writeJSON(w, http.StatusOK, map[string]any{"slug": p.Slug, "token": tok, "url": base + "/p/" + tok})
}

func (a *App) handleArchiveProto(w http.ResponseWriter, r *http.Request) {
	p, err := a.st.ProtoBySlug(r.PathValue("slug"))
	if errors.Is(err, errNotFound) {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if err := a.st.ArchiveProto(p.ID); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
