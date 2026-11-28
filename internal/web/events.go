package web

import (
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/charmbracelet/log"
	"github.com/gin-gonic/gin"
)

const (
	minPushInterval = 250 * time.Millisecond
	keepAlive       = 30 * time.Second
)

type hub struct {
	mu   sync.Mutex
	subs map[chan struct{}]struct{}
}

func newHub() *hub {
	return &hub{subs: map[chan struct{}]struct{}{}}
}

func (h *hub) subscribe() (<-chan struct{}, func()) {
	c := make(chan struct{}, 1)
	h.mu.Lock()
	h.subs[c] = struct{}{}
	h.mu.Unlock()
	return c, func() {
		h.mu.Lock()
		delete(h.subs, c)
		h.mu.Unlock()
	}
}

func (h *hub) notify() {
	h.mu.Lock()
	defer h.mu.Unlock()
	for c := range h.subs {
		select {
		case c <- struct{}{}:
		default:
		}
	}
}

func (s *Server) events(c *gin.Context) {
	wake, unsubscribe := s.hub.subscribe()
	defer unsubscribe()
	ctx, done := s.requestContext(c)
	defer done()

	w := c.Writer
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	ping := time.NewTicker(keepAlive)
	defer ping.Stop()
	for send := true; ; {
		if send {
			if err := s.pushList(w); err != nil {
				return
			}
			send = false
			select {
			case <-time.After(minPushInterval):
			case <-ctx.Done():
				return
			}
		}
		select {
		case <-wake:
			send = true
		case <-ping.C:
			if _, err := io.WriteString(w, ": ping\n\n"); err != nil {
				return
			}
			w.Flush()
		case <-ctx.Done():
			return
		}
	}
}

func (s *Server) pushList(w gin.ResponseWriter) error {
	v := s.listView(s.jobs.List(), s.state.snapshot())
	v.Next.OOB = true
	var html strings.Builder
	if err := s.tmpl.ExecuteTemplate(&html, "list", v); err != nil {
		log.Error("rendering list failed", "err", err)
		return err
	}
	if _, err := io.WriteString(w, "data: "+strings.ReplaceAll(html.String(), "\n", "\ndata: ")+"\n\n"); err != nil {
		return err
	}
	w.Flush()
	return nil
}
