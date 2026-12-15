// Package web serves the small read-only dashboard and JSON API from the same process.
// Handlers only read the shared status cache and SQLite: they never start a Minecraft check.
package web

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"html/template"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"runtime"
	"time"

	"mc-status-bot/internal/discord"
	"mc-status-bot/internal/monitor"
	"mc-status-bot/internal/security"
	"mc-status-bot/internal/status"
	"mc-status-bot/internal/storage"
)

//go:embed templates/*.html static/*
var assets embed.FS

// assetVersion changes whenever a static file changes, so browsers fetch the new CSS/JS
// right after an update instead of serving a cached copy for up to an hour.
var assetVersion = func() string {
	h := sha256.New()
	_ = fs.WalkDir(assets, "static", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := assets.ReadFile(path)
		h.Write([]byte(path))
		h.Write(b)
		return err
	})
	return hex.EncodeToString(h.Sum(nil))[:12]
}()

// Deps are the read-only sources the web UI uses.
type Deps struct {
	Tracker        *status.Tracker
	Store          *storage.Store
	Health         *monitor.Health
	Gateway        func() *discord.GatewayInfo // nil func or nil result: Discord not configured / unknown
	Names          []discord.EditionName
	Addresses      map[status.Edition]string // only filled when WEB_SHOW_ADDRESSES=true
	StaleAfter     time.Duration
	PollInterval   time.Duration
	BasePath       string
	Version        string
	Commit         string
	StorageDropped func() int64
	Now            func() time.Time
	Log            *slog.Logger
}

type Server struct {
	d       Deps
	tmpl    map[lang]*template.Template // one parsed set per dashboard language
	auth    *security.BasicAuth
	srv     *http.Server
	handler http.Handler
}

func New(d Deps, auth *security.BasicAuth) (*Server, error) {
	if d.Now == nil {
		d.Now = time.Now
	}
	s := &Server{d: d, tmpl: map[lang]*template.Template{}, auth: auth}
	for _, l := range langs {
		tmpl, err := template.New("dashboard.html").Funcs(funcsFor(l)).ParseFS(assets, "templates/*.html")
		if err != nil {
			return nil, err
		}
		s.tmpl[l] = tmpl
	}
	s.handler = s.routes()
	return s, nil
}

func (s *Server) Handler() http.Handler { return s.handler }

func (s *Server) routes() http.Handler {
	bp := s.d.BasePath
	mux := http.NewServeMux()
	static, _ := fs.Sub(assets, "static")
	fileServer := http.StripPrefix(bp+"static/", http.FileServer(http.FS(static)))
	mux.Handle("GET "+bp+"static/", cacheControl("private, max-age=3600", fileServer))
	mux.HandleFunc("GET "+bp+"healthz", s.healthz)
	mux.HandleFunc("GET "+bp+"api/v1/status", s.apiStatus)
	mux.HandleFunc("GET "+bp+"api/v1/stats", s.apiStats)
	mux.HandleFunc("GET "+bp+"api/v1/events", s.apiEvents)
	mux.HandleFunc("GET "+bp+"api/v1/series", s.apiSeries)
	mux.HandleFunc("GET "+bp+"{$}", s.page(pageDashboard))
	mux.HandleFunc("GET "+bp+"stats", s.page(pageStats))
	mux.HandleFunc("GET "+bp+"activity", s.page(pageActivity))
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) { writeJSONError(w, http.StatusNotFound, "not found") })

	var h http.Handler = mux
	h = basicAuth(s.auth, map[string]bool{bp + "healthz": true}, s.d.Log, h)
	h = readOnly(h)
	h = securityHeaders(h)
	return recoverer(s.d.Log, h)
}

// Run serves until ctx is cancelled, then shuts down gracefully. A failing web server is logged
// and retried by the supervisor; it never affects Discord or Minecraft monitoring.
func (s *Server) Run(ctx context.Context, addr string) error {
	s.srv = s.httpServer(ctx, addr)
	errCh := make(chan error, 1)
	go func() { errCh <- s.srv.ListenAndServe() }()
	s.d.Log.Info("web interface listening", "address", addr, "base_path", s.d.BasePath, "auth", s.auth != nil)
	select {
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		err := s.srv.Shutdown(shutdownCtx)
		<-errCh
		return err
	}
}

// httpServer sets read, header, write and idle timeouts and a header size limit.
func (s *Server) httpServer(ctx context.Context, addr string) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           s.handler,
		ReadTimeout:       10 * time.Second,
		ReadHeaderTimeout: 5 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    16 << 10,
		ErrorLog:          slog.NewLogLogger(s.d.Log.Handler(), slog.LevelWarn),
		BaseContext:       func(net.Listener) context.Context { return ctx },
	}
}

func cacheControl(v string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", v)
		next.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(true)
	_ = enc.Encode(v)
}

type apiError struct {
	Error string `json:"error"`
}

func writeJSONError(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, apiError{Error: msg})
}

var goVersion = runtime.Version()
