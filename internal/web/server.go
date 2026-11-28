package web

import (
	"bytes"
	"context"
	"crypto/subtle"
	"embed"
	"fmt"
	"html"
	"html/template"
	"io/fs"
	"maps"
	"net/http"
	"runtime/debug"
	"slices"
	"strings"
	"time"

	"github.com/charmbracelet/log"
	"github.com/gin-gonic/gin"

	"vorleser/internal/jobs"
	"vorleser/internal/tts"
)

//go:embed static templates
var assets embed.FS

type Options struct {
	User, Password string
	Languages      []string
	StatePath      string
}

type Server struct {
	ctx       context.Context
	stop      context.CancelFunc
	jobs      *jobs.Manager
	voices    *tts.Catalog
	user      string
	password  string
	languages []string
	state     *playerState
	hub       *hub
	tmpl      *template.Template
}

func New(m *jobs.Manager, voices *tts.Catalog, o Options) *Server {
	s := &Server{
		jobs:      m,
		voices:    voices,
		user:      o.User,
		password:  o.Password,
		languages: o.Languages,
		state:     loadState(o.StatePath),
		hub:       newHub(),
		tmpl:      template.Must(template.New("").Funcs(funcs).ParseFS(assets, "templates/*.html")),
	}
	s.ctx, s.stop = context.WithCancel(context.Background())
	s.state.prune(m.List())
	s.state.onChange = s.hub.notify
	m.OnUpdate(func(j jobs.Job) {
		if j.Status == jobs.Failed {
			s.state.update(func(st *playerState) { st.dropUpNext(j.ID) })
			return
		}
		s.hub.notify()
	})
	m.OnDelete(func(old jobs.Job, by *jobs.Job) {
		if by != nil {
			s.state.replace(old, *by)
			return
		}
		s.state.update(func(st *playerState) { st.forget(old.ID) })
	})
	return s
}

func (s *Server) Handler() http.Handler {
	gin.SetMode(gin.ReleaseMode)
	r := gin.New()
	r.Use(logRequests, gin.CustomRecoveryWithWriter(nil, logPanic))

	r.GET("/healthz", func(c *gin.Context) { c.String(http.StatusOK, "ok\n") })

	a := r.Group("/", s.auth)
	a.GET("/", s.page)
	a.GET("/events", s.events)
	a.GET("/voices", s.voiceOptions)
	a.POST("/jobs", s.create)
	a.DELETE("/jobs/:id", s.delete)
	a.POST("/jobs/:id/retry", s.retry)
	a.GET("/jobs/:id/regenerate", s.regenerateDialog)
	a.POST("/jobs/:id/regenerate", s.regenerate)
	a.GET("/jobs/:id/cover", s.cover)
	a.POST("/play/:id", s.play)
	a.POST("/next", s.next)
	a.POST("/upnext/:id", s.addUpNext)
	a.DELETE("/upnext/:id", s.removeUpNext)
	a.POST("/position/:id", s.position)
	a.GET("/audio/:file", s.audio)
	static, _ := fs.Sub(assets, "static")
	a.StaticFS("/static", http.FS(static))
	return r
}

var icons = map[string]string{
	"play":     `<path fill="currentColor" d="M8 5.5v13l10.5-6.5z"/>`,
	"pause":    `<path fill="currentColor" d="M7 5h3.5v14H7zm6.5 0H17v14h-3.5z"/>`,
	"next":     `<path fill="currentColor" d="M6 5.5v13l9-6.5zM16 5.5h2.5v13H16z"/>`,
	"more":     `<g fill="currentColor"><circle cx="5" cy="12" r="1.7"/><circle cx="12" cy="12" r="1.7"/><circle cx="19" cy="12" r="1.7"/></g>`,
	"retry":    `<path fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" d="M4 12a8 8 0 1 0 2.4-5.7M4 4v4h4"/>`,
	"download": `<path fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" d="M12 4v11m-4.5-4.5L12 15l4.5-4.5M5 20h14"/>`,
}

func iconSprite() template.HTML {
	var b strings.Builder
	b.WriteString(`<svg hidden>`)
	for _, name := range slices.Sorted(maps.Keys(icons)) {
		fmt.Fprintf(&b, `<symbol id="i-%s" viewBox="0 0 24 24">%s</symbol>`, name, icons[name])
	}
	b.WriteString(`</svg>`)
	return template.HTML(b.String())
}

var funcs = template.FuncMap{
	"upper":  strings.ToUpper,
	"time":   formatTime,
	"sprite": iconSprite,
	"icon": func(name string) template.HTML {
		return template.HTML(`<svg class="i-` + name + `"><use href="#i-` + name + `"/></svg>`)
	},
	"rates": func() []string { return []string{"1", "1.25", "1.5", "1.75", "2"} },
}

func (s *Server) Shutdown() { s.stop() }

func (s *Server) requestContext(c *gin.Context) (context.Context, func()) {
	ctx, cancel := context.WithCancel(c.Request.Context())
	stop := context.AfterFunc(s.ctx, cancel)
	return ctx, func() { stop(); cancel() }
}

func (s *Server) render(c *gin.Context, name string, data any) {
	var buf bytes.Buffer
	if err := s.tmpl.ExecuteTemplate(&buf, name, data); err != nil {
		log.Error("rendering template failed", "template", name, "err", err)
		c.Status(http.StatusInternalServerError)
		return
	}
	c.Data(http.StatusOK, "text/html; charset=utf-8", buf.Bytes())
}

func fail(c *gin.Context, target, msg string) {
	c.Header("HX-Retarget", target)
	c.Header("HX-Reswap", "innerHTML")
	c.Data(http.StatusUnprocessableEntity, "text/html; charset=utf-8", []byte(html.EscapeString(msg)))
}

func logRequests(c *gin.Context) {
	start := time.Now()
	c.Next()
	status := c.Writer.Status()
	level := log.DebugLevel
	switch {
	case status >= 500:
		level = log.ErrorLevel
	case status >= 400:
		level = log.InfoLevel
	}
	log.Log(level, "http request", "method", c.Request.Method, "path", c.Request.URL.Path,
		"status", status, "took", time.Since(start).Round(time.Microsecond), "client", c.ClientIP())
}

func logPanic(c *gin.Context, rec any) {
	log.Error("panic in http handler", "path", c.Request.URL.Path, "panic", rec, "stack", string(debug.Stack()))
	c.AbortWithStatus(http.StatusInternalServerError)
}

func (s *Server) auth(c *gin.Context) {
	if s.password == "" {
		return
	}
	user, pass, ok := c.Request.BasicAuth()
	if !ok ||
		subtle.ConstantTimeCompare([]byte(user), []byte(s.user)) != 1 ||
		subtle.ConstantTimeCompare([]byte(pass), []byte(s.password)) != 1 {
		c.Header("WWW-Authenticate", `Basic realm="vorleser", charset="UTF-8"`)
		c.AbortWithStatus(http.StatusUnauthorized)
	}
}
