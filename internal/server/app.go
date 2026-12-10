package server

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"html/template"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

//go:embed templates/*.html
var tplFS embed.FS

//go:embed static/*
var staticFS embed.FS

type Config struct {
	Listen      string
	DBPath      string
	DataDir     string
	BaseURL     string // https://proto.example.com
	ContentURL  string // https://proto-content.example.com
	ContentHost string // proto-content.example.com — по нему разводятся два origin
	IngestToken string
	NtfyURL     string
	NtfyTopic   string
	NtfyToken   string
	MaxBundleMB int64

	RybbitURL    string // http://rybbit:3001 (опционально)
	RybbitSiteID string
	RybbitAPIKey string
}

func loadConfig() Config {
	c := Config{
		Listen:      env("LISTEN", ":8080"),
		DBPath:      env("DB_PATH", "/data/proto.db"),
		DataDir:     env("DATA_DIR", "/data"),
		BaseURL:     strings.TrimRight(os.Getenv("BASE_URL"), "/"),
		ContentURL:  strings.TrimRight(os.Getenv("CONTENT_URL"), "/"),
		IngestToken: os.Getenv("INGEST_TOKEN"),
		NtfyURL:     strings.TrimRight(os.Getenv("NTFY_URL"), "/"),
		NtfyTopic:   env("NTFY_TOPIC", "proto"),
		NtfyToken:   os.Getenv("NTFY_TOKEN"),
		MaxBundleMB: 50,

		RybbitURL:    strings.TrimRight(os.Getenv("RYBBIT_URL"), "/"),
		RybbitSiteID: os.Getenv("RYBBIT_SITE_ID"),
		RybbitAPIKey: os.Getenv("RYBBIT_API_KEY"),
	}
	if v := os.Getenv("MAX_BUNDLE_MB"); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil && n > 0 {
			c.MaxBundleMB = n
		}
	}
	// Сравнивается с hostOnly(r.Host), поэтому без порта.
	if u, err := url.Parse(c.ContentURL); c.ContentURL != "" && err == nil {
		c.ContentHost = u.Hostname()
	}
	return c
}

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

type App struct {
	cfg          Config
	st           *Store
	tpl          *template.Template
	icon192      []byte
	icon512      []byte
	ipLimiter    *rateLimiter // 30/мин на IP ревьюера
	tokenLimiter *rateLimiter // 200/час на прототип — общий потолок независимо от того, сколько разных IP пишут
	viewLimiter  *rateLimiter // 120/мин на IP — просмотры экранов для Rybbit

	loginIPLimiter   *rateLimiter // 30 попыток входа / 10 мин на IP
	loginUserLimiter *rateLimiter // 10 попыток входа / 10 мин на логин

	// Публикации пользователя с личным токеном: версия — до MaxBundleMB на диске, а агент,
	// зациклившийся на публикации, иначе заполнил бы том за ночь.
	publishLimiter    *rateLimiter // 30 версий/час на пользователя
	publishDayLimiter *rateLimiter // 100 версий/сутки на пользователя
	publishing        sync.Map     // user id → идёт загрузка; вторая одновременно не принимается
	promptLimiter     *rateLimiter // 30 промптов/час на пользователя: каждый выдаёт новый токен
	// dummyHash проверяется при входе с неизвестным логином: без него отказ приходил бы
	// быстрее, чем при неверном пароле, и по времени ответа было бы видно, есть ли такой логин.
	dummyHash string
	// sameOrigin отсекает формы и запросы с чужих origin там, где действует кука браузера.
	sameOrigin *http.CrossOriginProtection
}

// newApp собирает приложение: стор, шаблоны, иконки. Общий путь для main()
// и тестов, чтобы они не расходились в настройке.
func newApp(cfg Config) (*App, error) {
	if cfg.IngestToken == "" {
		return nil, errors.New("INGEST_TOKEN обязателен: без него /api открыт всему миру")
	}
	if err := os.MkdirAll(cfg.DataDir, 0o755); err != nil {
		return nil, fmt.Errorf("data dir: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(cfg.DBPath), 0o755); err != nil {
		return nil, fmt.Errorf("db dir: %w", err)
	}

	st, err := openStore(cfg.DBPath)
	if err != nil {
		return nil, fmt.Errorf("store: %w", err)
	}

	tpl, err := template.New("").Funcs(viewFuncs).ParseFS(tplFS, "templates/*.html")
	if err != nil {
		st.Close()
		return nil, fmt.Errorf("templates: %w", err)
	}

	icon192, err := solidPNG(192, iconColor)
	if err != nil {
		st.Close()
		return nil, fmt.Errorf("icon192: %w", err)
	}
	icon512, err := solidPNG(512, iconColor)
	if err != nil {
		st.Close()
		return nil, fmt.Errorf("icon512: %w", err)
	}

	dummyHash, err := hashPassword(generatePassword())
	if err != nil {
		st.Close()
		return nil, fmt.Errorf("dummy hash: %w", err)
	}

	return &App{
		cfg: cfg, st: st, tpl: tpl,
		icon192: icon192, icon512: icon512,
		ipLimiter:    newRateLimiter(30, time.Minute),
		tokenLimiter: newRateLimiter(200, time.Hour),
		viewLimiter:  newRateLimiter(120, time.Minute),

		loginIPLimiter:    newRateLimiter(30, 10*time.Minute),
		loginUserLimiter:  newRateLimiter(10, 10*time.Minute),
		publishLimiter:    newRateLimiter(30, time.Hour),
		publishDayLimiter: newRateLimiter(100, 24*time.Hour),
		promptLimiter:     newRateLimiter(30, time.Hour),
		dummyHash:         dummyHash,
		sameOrigin:        http.NewCrossOriginProtection(),
	}, nil
}

// Run loads configuration from environment variables and starts the HTTP server.
func Run() {
	cfg := loadConfig()
	app, err := newApp(cfg)
	if err != nil {
		log.Fatal(err)
	}
	defer app.st.Close()

	srv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           app.routes(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       120 * time.Second,
		WriteTimeout:      120 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	go func() {
		log.Printf("proto слушает %s (db %s, data %s, content-host %q)", cfg.Listen, cfg.DBPath, cfg.DataDir, cfg.ContentHost)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("listen: %v", err)
		}
	}()

	<-stop
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = srv.Shutdown(ctx)
}

func healthz(w http.ResponseWriter, r *http.Request) { w.Write([]byte("ok")) }

func (a *App) routes() http.Handler {
	app := http.NewServeMux()

	// admin (закрывается на уровне reverse proxy / ingress). Удаление идёт формой из
	// браузера по сессионной куке, поэтому чужие origin отсекаются.
	app.HandleFunc("GET /{$}", a.handleAdminList)
	sameOrigin := a.sameOrigin
	app.Handle("POST /admin/protos/{slug}/delete", sameOrigin.Handler(http.HandlerFunc(a.handleAdminDelete)))
	app.Handle("POST /admin/protos/{slug}/branches", sameOrigin.Handler(http.HandlerFunc(a.handleAdminBranchCreate)))
	app.HandleFunc("GET /admin/protos/{slug}/map", a.handleAdminMap)
	for _, route := range a.userAdminRoutes() {
		if strings.HasPrefix(route.Pattern, "POST ") {
			app.Handle(route.Pattern, sameOrigin.Handler(route.Handler))
		} else {
			app.Handle(route.Pattern, route.Handler)
		}
	}
	app.HandleFunc("GET /healthz", healthz)

	// вход ревьюера и его список: публичные пути, сессия проверяется здесь, а не на ingress
	app.HandleFunc("GET /login", a.handleLoginForm)
	app.Handle("POST /login", sameOrigin.Handler(http.HandlerFunc(a.handleLogin)))
	app.Handle("POST /logout", sameOrigin.Handler(http.HandlerFunc(a.handleLogout)))
	app.HandleFunc("GET /my", a.handleMy)

	// публичные, capability = token
	app.HandleFunc("GET /p/{token}", a.handleViewer)
	app.HandleFunc("GET /p/{token}/manifest.webmanifest", a.handleWebmanifest)
	app.HandleFunc("GET /p/{token}/qr.png", a.handleQR)
	app.HandleFunc("GET /p/{token}/versions", a.handlePublicVersions)
	app.HandleFunc("GET /p/{token}/comments", a.handlePublicComments)
	app.HandleFunc("POST /p/{token}/comments", a.handlePublicCommentCreate)
	app.HandleFunc("POST /p/{token}/comments/{id}/replies", a.handlePublicCommentReply)
	app.HandleFunc("POST /p/{token}/views", a.handlePublicView)
	app.HandleFunc("POST /p/{token}/agent-prompt", a.handleAgentPrompt)

	app.HandleFunc("GET /static/icon-192.png", a.handleIcon(a.icon192))
	app.HandleFunc("GET /static/icon-512.png", a.handleIcon(a.icon512))
	app.Handle("GET /static/", http.FileServerFS(staticFS))

	// API, Bearer INGEST_TOKEN. Маршруты под authAny открыты ещё и личному токену
	// пользователя, в пределах прототипа, на который он выдан.
	app.HandleFunc("POST /api/protos/{slug}/versions", a.authAny(a.handleUploadVersion))
	app.HandleFunc("GET /api/protos/{slug}/versions/{n}/bundle", a.authAny(a.handleDownloadBundle))
	app.HandleFunc("POST /api/protos/{slug}/branches", a.auth(a.handleCreateBranch))
	app.HandleFunc("GET /api/protos", a.auth(a.handleListProtos))
	app.HandleFunc("GET /api/protos/{slug}", a.authAny(a.handleGetProto))
	app.HandleFunc("GET /api/protos/{slug}/comments", a.authAny(a.handleAdminComments))
	app.HandleFunc("POST /api/comments/{id}/replies", a.auth(a.handleAdminCommentReply))
	app.HandleFunc("POST /api/comments/{id}/resolve", a.auth(a.handleResolveComment))
	app.HandleFunc("POST /api/protos/{slug}/rotate", a.auth(a.handleRotateToken))
	app.HandleFunc("DELETE /api/protos/{slug}", a.auth(a.handleArchiveProto))

	// Без отдельного content-домена (локальный запуск) контент отдаёт то же приложение.
	if a.cfg.ContentHost == "" {
		app.HandleFunc("GET /c/{token}/{rest...}", a.handleContent)
		app.HandleFunc("/rybbit/api/{rest...}", a.handleReplayProxy)
	}

	content := http.NewServeMux()
	content.HandleFunc("GET /c/{token}/{rest...}", a.handleContent)
	content.HandleFunc("/rybbit/api/{rest...}", a.handleReplayProxy)
	content.HandleFunc("GET /healthz", healthz)

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if a.cfg.ContentHost != "" && hostOnly(r.Host) == a.cfg.ContentHost {
			content.ServeHTTP(w, r)
			return
		}
		app.ServeHTTP(w, r)
	})
}

func hostOnly(h string) string {
	if i := strings.IndexByte(h, ':'); i >= 0 {
		return h[:i]
	}
	return h
}

// contentOrigin — origin, с которого отдаётся содержимое прототипа: либо
// отдельный CONTENT_URL, либо (локальная разработка) тот же хост, что у вьюера.
func (a *App) contentOrigin(r *http.Request) string {
	if a.cfg.ContentURL != "" {
		return a.cfg.ContentURL
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	if fp := r.Header.Get("X-Forwarded-Proto"); fp != "" {
		scheme = fp
	}
	return scheme + "://" + r.Host
}

func (a *App) baseURL(r *http.Request) string {
	if a.cfg.BaseURL != "" {
		return a.cfg.BaseURL
	}
	return a.contentOrigin(r)
}
