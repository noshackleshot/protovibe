package server

// Session replay Rybbit для прототипов.
//
// Прототип отдаётся с content-origin в sandbox без allow-same-origin, у документа
// origin "null". Rybbit не отвечает такому origin разрешением CORS, а его скрипт
// первой строкой читает localStorage без try, что в sandbox бросает SecurityError.
// Поэтому скрипт и запись replay идут через этот же content-origin: сервис
// проксирует в Rybbit узкий набор путей одного сайта, а в HTML версии вставляет
// заглушку хранилищ и тег скрипта. Просмотры экранов по-прежнему шлёт сервер
// (analytics.go), клиентские выключены skip-patterns, чтобы не задваивать их.

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"
)

const (
	replayMaxBody = 16 << 20 // первый снимок прототипа с картинками в CSS весит 3–5 МБ
	replayMaxResp = 4 << 20
)

var replayHTTP = &http.Client{Timeout: 30 * time.Second}

func (a *App) replayEnabled() bool {
	return a.cfg.RybbitURL != "" && a.cfg.RybbitSiteID != ""
}

// handleReplayProxy — /rybbit/api/{rest...} на content-origin.
func (a *App) handleReplayProxy(w http.ResponseWriter, r *http.Request) {
	if !a.replayEnabled() {
		http.NotFound(w, r)
		return
	}
	rest := r.PathValue("rest")
	site := a.cfg.RybbitSiteID

	var allowed bool
	switch r.Method {
	case http.MethodOptions:
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
		w.Header().Set("Access-Control-Max-Age", "86400")
		w.WriteHeader(http.StatusNoContent)
		return
	case http.MethodGet:
		allowed = rest == "script.js" || rest == "replay.js" || rest == "site/tracking-config/"+site
	case http.MethodPost:
		allowed = rest == "session-replay/record/"+site
	}
	if !allowed {
		http.NotFound(w, r)
		return
	}

	var body io.Reader
	if r.Method == http.MethodPost {
		body = http.MaxBytesReader(w, r.Body, replayMaxBody)
	}
	req, err := http.NewRequestWithContext(r.Context(), r.Method, a.cfg.RybbitURL+"/api/"+rest, body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if r.Method == http.MethodPost {
		req.Header.Set("Content-Type", "application/json")
	}
	// Rybbit склеивает посетителя из IP и User-Agent: без них все ревьюеры
	// оказались бы одним человеком с IP пода.
	ip := clientIP(r.RemoteAddr, r.Header.Get("X-Forwarded-For"))
	req.Header.Set("X-Forwarded-For", ip)
	req.Header.Set("X-Real-IP", ip)
	req.Header.Set("User-Agent", r.UserAgent())

	resp, err := replayHTTP.Do(req)
	if err != nil {
		http.Error(w, "rybbit unavailable", http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	for _, h := range []string{"Content-Type", "Cache-Control", "ETag", "Last-Modified"} {
		if v := resp.Header.Get(h); v != "" {
			w.Header().Set(h, v)
		}
	}
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, io.LimitReader(resp.Body, replayMaxResp))
}

// replaySnippet — заглушка хранилищ (в sandbox они бросают исключение) и скрипт
// Rybbit с того же origin. skip-patterns гасит клиентские просмотры: их шлёт сервер.
func replaySnippet(siteID string) []byte {
	return []byte(`<script>(function(){function mk(){var m={};return{getItem:function(k){k=String(k);return Object.prototype.hasOwnProperty.call(m,k)?m[k]:null},setItem:function(k,v){m[String(k)]=String(v)},removeItem:function(k){delete m[String(k)]},clear:function(){m={}},key:function(i){return Object.keys(m)[i]||null},get length(){return Object.keys(m).length}}}` +
		`["localStorage","sessionStorage"].forEach(function(n){try{window[n].length}catch(e){try{Object.defineProperty(window,n,{value:mk(),configurable:true})}catch(_){}}})})();</script>` +
		`<script src="/rybbit/api/script.js" data-site-id="` + siteID + `" data-skip-patterns='["/**"]' defer></script>`)
}

var headOpen = regexp.MustCompile(`(?i)<head(\s[^>]*)?>`)

// injectReplay ставит сниппет сразу после <head>, чтобы заглушка хранилищ
// сработала раньше любого кода прототипа.
func injectReplay(doc []byte, siteID string) []byte {
	return injectHead(doc, replaySnippet(siteID))
}

var (
	htmlOpen = regexp.MustCompile(`(?i)<html(\s[^>]*)?>`)
	doctype  = regexp.MustCompile(`(?i)^\s*<!doctype[^>]*>`)
)

// injectHead ставит сниппет сразу после <head>. Без <head> — после <html>, иначе после
// doctype: вставка перед doctype увела бы документ в quirks mode.
func injectHead(doc, snippet []byte) []byte {
	at := 0
	for _, re := range []*regexp.Regexp{headOpen, htmlOpen, doctype} {
		if loc := re.FindIndex(doc); loc != nil {
			at = loc[1]
			break
		}
	}
	out := make([]byte, 0, len(doc)+len(snippet))
	out = append(out, doc[:at]...)
	out = append(out, snippet...)
	return append(out, doc[at:]...)
}

func isHTML(name string) bool {
	n := strings.ToLower(name)
	return strings.HasSuffix(n, ".html") || strings.HasSuffix(n, ".htm")
}

// serveInjectedHTML отдаёт HTML версии со вставленным после <head> сниппетом.
//
// Файл версии не меняется, а вставка меняется с выкладкой сервиса. Поэтому Last-Modified
// не отдаётся вовсе (нулевой modtime), а ETag зависит от сниппета: браузер с копией до
// выкладки по If-Modified-Since получил бы 304 и остался без слоя пинов навсегда.
func serveInjectedHTML(w http.ResponseWriter, r *http.Request, name string, st os.FileInfo, f io.Reader, snippet []byte) {
	doc, err := io.ReadAll(f)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	sum := sha256.Sum256(snippet)
	w.Header().Set("ETag", fmt.Sprintf(`"%x-%x-%x"`, sum[:8], st.ModTime().UnixNano(), st.Size()))
	http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(injectHead(doc, snippet)))
}
