package web

import (
	"context"
	"errors"
	"io"
	"mime"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"vorleser/internal/jobs"
)

func (s *Server) cover(c *gin.Context) {
	j, ok := s.jobs.Get(c.Param("id"))
	if !ok || !j.HasCover {
		c.Status(http.StatusNotFound)
		return
	}
	c.Header("Cache-Control", "private, max-age=604800, immutable")
	c.File(s.jobs.CoverPath(j.ID))
}

func (s *Server) audio(c *gin.Context) {
	w, r := c.Writer, c.Request
	id, ok := strings.CutSuffix(c.Param("file"), ".mp3")
	if !ok {
		http.NotFound(w, r)
		return
	}
	j, ok := s.jobs.Get(id)
	if !ok || j.Status == jobs.Failed {
		http.NotFound(w, r)
		return
	}
	if r.URL.Query().Has("download") {
		w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": j.FileName()}))
	}
	w.Header().Set("Content-Type", "audio/mpeg")

	if j.Status == jobs.Done {
		http.ServeFile(w, r, s.jobs.AudioPath(id))
		return
	}
	ctx, done := s.requestContext(c)
	defer done()
	s.follow(ctx, w, r, id)
}

func (s *Server) follow(ctx context.Context, w gin.ResponseWriter, r *http.Request, id string) {
	path := s.jobs.AudioPath(id)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")

	var f *os.File
	defer func() {
		if f != nil {
			f.Close()
		}
	}()

	buf := make([]byte, 32<<10)
	for {
		// taken before Get, so an update in between isn't missed
		changed := s.jobs.Changed(id)
		j, ok := s.jobs.Get(id)
		if !ok {
			return
		}

		if f == nil && playable(j.Status) {
			var err error
			if f, err = os.Open(path); err != nil && !errors.Is(err, os.ErrNotExist) {
				return
			}
		}
		if f != nil {
			if _, err := io.CopyBuffer(w, f, buf); err != nil {
				return
			}
			w.Flush()
		}

		if j.Status.Terminal() {
			if !w.Written() {
				http.NotFound(w, r)
			}
			return
		}
		if !waitForChange(ctx, changed) {
			return
		}
	}
}

func waitForChange(ctx context.Context, changed <-chan struct{}) bool {
	t := time.NewTimer(2 * time.Second)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-changed:
	case <-t.C:
	}
	return true
}
