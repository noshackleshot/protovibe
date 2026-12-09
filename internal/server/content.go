package server

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
)

// contentCSP — прототип не должен ходить в сеть и не должен знать, что он
// не единственное на странице: connect-src 'self' режет XHR/fetch наружу,
// frame-ancestors ограничивает встраивание только вьюером.
//
// sandbox без allow-same-origin — отдельная линия защиты: content-origin
// может быть поддоменом основного домена, где живёт сессионная кука SSO/админки. Без этого
// у документа был бы настоящий origin и он мог бы выставить куку на
// родительский домен, подсунув её остальным поддоменам. С sandbox origin документа opaque ("null"), реальных кук у него
// нет вообще — то же самое отражено в атрибуте sandbox на <iframe> вьюера.
func contentCSP(baseURL string) string {
	return "default-src 'self' 'unsafe-inline' data: blob: https://fonts.googleapis.com https://fonts.gstatic.com " +
		"https://cdn.jsdelivr.net https://unpkg.com; connect-src 'self'; form-action 'none'; " +
		"base-uri 'none'; frame-ancestors " + baseURL +
		"; sandbox allow-scripts allow-popups allow-forms"
}

var mimeByExt = map[string]string{
	".html":        "text/html; charset=utf-8",
	".htm":         "text/html; charset=utf-8",
	".css":         "text/css; charset=utf-8",
	".js":          "text/javascript; charset=utf-8",
	".mjs":         "text/javascript; charset=utf-8",
	".json":        "application/json; charset=utf-8",
	".webmanifest": "application/manifest+json",
	".svg":         "image/svg+xml",
	".png":         "image/png",
	".jpg":         "image/jpeg",
	".jpeg":        "image/jpeg",
	".gif":         "image/gif",
	".webp":        "image/webp",
	".ico":         "image/x-icon",
	".woff":        "font/woff",
	".woff2":       "font/woff2",
	".ttf":         "font/ttf",
	".otf":         "font/otf",
	".wasm":        "application/wasm",
	".mp4":         "video/mp4",
	".webm":        "video/webm",
	".txt":         "text/plain; charset=utf-8",
	".map":         "application/json; charset=utf-8",
}

func mimeOf(name string) string {
	if t, ok := mimeByExt[strings.ToLower(filepath.Ext(name))]; ok {
		return t
	}
	return "application/octet-stream"
}

// handleContent — GET /c/{token}/v{n}/{path...} на content-origin.
func (a *App) handleContent(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	rest := r.PathValue("rest")

	vPart, filePath, _ := strings.Cut(rest, "/")
	n, err := strconv.Atoi(strings.TrimPrefix(vPart, "v"))
	if !strings.HasPrefix(vPart, "v") || err != nil || n < 1 {
		http.NotFound(w, r)
		return
	}

	proto, err := a.st.ProtoByToken(token)
	if errors.Is(err, errNotFound) || proto.Archived {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if _, err := a.st.Version(proto.ID, n); errors.Is(err, errNotFound) {
		http.NotFound(w, r)
		return
	} else if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	versionDir := filepath.Join(a.cfg.DataDir, "protos", proto.Slug, fmt.Sprintf("v%d", n))
	clean := path.Clean("/" + filePath)
	if clean == "/" {
		clean = "/index.html"
	}
	full := filepath.Join(versionDir, filepath.FromSlash(strings.TrimPrefix(clean, "/")))

	// Второй рубеж защиты: path.Clean уже убрал "..", но проверяем, что итоговый
	// путь не вырвался за пределы каталога версии.
	if rel, err := filepath.Rel(versionDir, full); err != nil || strings.HasPrefix(rel, "..") {
		http.NotFound(w, r)
		return
	}

	// Многостраничные сборки (Astro, Vite MPA) ссылаются на каталоги: /projects/tuapse/.
	if st, err := os.Stat(full); err == nil && st.IsDir() {
		full = filepath.Join(full, "index.html")
	}

	f, err := os.Open(full)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || st.IsDir() {
		http.NotFound(w, r)
		return
	}

	w.Header().Set("Content-Type", mimeOf(full))
	w.Header().Set("Content-Security-Policy", contentCSP(a.baseURL(r)))
	// Документ в sandbox без allow-same-origin имеет origin "null", и для него любой
	// запрос к этому же хосту кросс-доменный: без ACAO браузер не отдаст ему
	// ES-модули, шрифты и fetch. Кук у content-origin нет, так что открывать нечего.
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	// Версии неизменяемы, но token можно ротировать/архивировать — это должно
	// подействовать в разумный срок, поэтому не immutable и не на год.
	w.Header().Set("Cache-Control", "private, max-age=86400")
	if isHTML(full) && r.URL.Query().Get("preview") != "1" {
		// Слой пинов идёт первым: его слушатели должны встать раньше кода бандла.
		var snippet []byte
		if a.replayEnabled() {
			snippet = replaySnippet(a.cfg.RybbitSiteID)
		}
		serveInjectedHTML(w, r, filepath.Base(full), st, f, append(pinLayerSnippet[:len(pinLayerSnippet):len(pinLayerSnippet)], snippet...))
		return
	}
	http.ServeContent(w, r, filepath.Base(full), st.ModTime(), f)
}
