package web

import (
	"errors"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/charmbracelet/log"
	"github.com/gin-gonic/gin"

	"vorleser/internal/article"
	"vorleser/internal/jobs"
)

type langSelect struct {
	Languages []string
	Selected  string
	VoiceID   string
}

func (s *Server) page(c *gin.Context) {
	// from the Telegram "listen live" links
	if j, ok := s.jobs.Get(c.Query("play")); ok && playable(j.Status) {
		s.state.update(func(st *playerState) { st.setCurrent(j.ID) })
	}
	st := s.state.snapshot()
	var hero *heroView
	if j, ok := s.jobs.Get(st.Current); ok && playable(j.Status) {
		hero = s.heroView(j, st, false)
	}
	s.render(c, "page", gin.H{
		"Form": gin.H{
			"Lang":  langSelect{Languages: s.languages, VoiceID: "voice"},
			"Voice": s.voiceSelect(c.Request.Context(), "voice", "", st.Voices[""]),
		},
		"Hero": hero,
		"List": s.listView(s.jobs.List(), st),
	})
}

func (s *Server) answer(c *gin.Context, target string, err error, shown ...error) {
	switch {
	case err == nil:
		s.render(c, "done", nil)
	case slices.ContainsFunc(shown, func(e error) bool { return errors.Is(err, e) }):
		fail(c, target, err.Error())
	default:
		log.Error("job action failed", "path", c.Request.URL.Path, "err", err)
		fail(c, target, "Could not create the job.")
	}
}

func (s *Server) voiceOptions(c *gin.Context) {
	lang, id := c.Query("lang"), c.Query("id")
	if (lang != "" && !slices.Contains(s.languages, lang)) || (id != "voice" && id != "regen-voice") {
		c.Status(http.StatusBadRequest)
		return
	}
	var selected string
	if id == "voice" {
		selected = s.state.snapshot().Voices[lang]
	}
	s.render(c, "voiceSelect", s.voiceSelect(c.Request.Context(), id, lang, selected))
}

func (s *Server) create(c *gin.Context) {
	u, err := article.ParseURL(c.PostForm("url"))
	if err != nil {
		fail(c, "#error", "Please enter a valid http(s) URL.")
		return
	}
	wish, ok := s.wish(c.PostForm("lang"), c.PostForm("voice"))
	if !ok {
		fail(c, "#error", "Unsupported language or voice.")
		return
	}
	_, err = s.jobs.Submit(u.String(), wish, nil)
	if err == nil {
		s.state.update(func(st *playerState) { st.Voices[wish.Lang] = c.PostForm("voice") })
	}
	s.answer(c, "#error", err)
}

func (s *Server) wish(lang, voice string) (jobs.Wish, bool) {
	w := jobs.Wish{Lang: strings.ToLower(strings.TrimSpace(lang))}
	if w.Lang != "" && !slices.Contains(s.languages, w.Lang) {
		return w, false
	}
	if voice != "" {
		l, name, ok := strings.Cut(voice, ":")
		if !ok || !slices.Contains(s.languages, l) || name == "" || len(name) > 100 {
			return w, false
		}
		w.Voices = map[string]string{l: name}
	}
	return w, true
}

func (s *Server) delete(c *gin.Context) {
	s.answer(c, "#error", s.jobs.Delete(c.Param("id")), jobs.ErrNotFound)
}

func (s *Server) retry(c *gin.Context) {
	_, err := s.jobs.Retry(c.Param("id"))
	s.answer(c, "#error", err, jobs.ErrNotFound, jobs.ErrNotFailed)
}

func (s *Server) regenerateDialog(c *gin.Context) {
	j, ok := s.jobs.Get(c.Param("id"))
	if !ok || j.Status != jobs.Done {
		c.Status(http.StatusNotFound)
		return
	}
	selected := ""
	if j.Lang != "" && j.Voice != "" {
		selected = j.Lang + ":" + j.Voice
	}
	s.render(c, "regen", gin.H{
		"ID":    j.ID,
		"Title": j.DisplayTitle(),
		"Lang":  langSelect{Languages: s.languages, Selected: j.Lang, VoiceID: "regen-voice"},
		"Voice": s.voiceSelect(c.Request.Context(), "regen-voice", j.Lang, selected),
	})
}

func (s *Server) regenerate(c *gin.Context) {
	wish, ok := s.wish(c.PostForm("lang"), c.PostForm("voice"))
	if !ok {
		fail(c, "#regen-error", "Unsupported language or voice.")
		return
	}
	_, err := s.jobs.Regenerate(c.Param("id"), wish)
	s.answer(c, "#regen-error", err, jobs.ErrNotFound, jobs.ErrNotFinished)
}

func (s *Server) play(c *gin.Context) {
	j, ok := s.jobs.Get(c.Param("id"))
	if !ok || !playable(j.Status) {
		c.Status(http.StatusNotFound)
		return
	}
	pos, posOK := parsePos(c.PostForm("pos"))
	s.state.update(func(st *playerState) {
		st.setCurrent(j.ID)
		if posOK {
			st.Positions[j.ID] = pos
		}
	})
	s.renderHero(c, j, c.PostForm("autoplay") != "0")
}

func (s *Server) next(c *gin.Context) {
	for _, id := range s.state.snapshot().UpNext {
		if j, ok := s.jobs.Get(id); ok && playable(j.Status) {
			s.state.update(func(st *playerState) { st.setCurrent(j.ID) })
			s.renderHero(c, j, true)
			return
		}
	}
	c.Status(http.StatusNoContent)
}

func (s *Server) renderHero(c *gin.Context, j jobs.Job, autoplay bool) {
	s.render(c, "hero", s.heroView(j, s.state.snapshot(), autoplay))
}

func (s *Server) addUpNext(c *gin.Context) {
	id := c.Param("id")
	if _, ok := s.jobs.Get(id); ok {
		s.state.update(func(st *playerState) {
			if !slices.Contains(st.UpNext, id) && st.Current != id {
				st.UpNext = append(st.UpNext, id)
			}
		})
	}
	s.answer(c, "#error", nil)
}

func (s *Server) removeUpNext(c *gin.Context) {
	id := c.Param("id")
	s.state.update(func(st *playerState) { st.dropUpNext(id) })
	s.answer(c, "#error", nil)
}

func (s *Server) position(c *gin.Context) {
	id := c.Param("id")
	pos, posOK := parsePos(c.PostForm("pos"))
	if _, ok := s.jobs.Get(id); !ok || !posOK {
		c.Status(http.StatusBadRequest)
		return
	}
	s.state.setPosition(id, pos)
	c.Status(http.StatusNoContent)
}

func parsePos(v string) (float64, bool) {
	pos, err := strconv.ParseFloat(v, 64)
	if err != nil || math.IsNaN(pos) || math.IsInf(pos, 0) {
		return 0, false
	}
	return max(pos, 0), true
}
