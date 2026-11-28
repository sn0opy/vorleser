package web

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"vorleser/internal/jobs"
)

type card struct {
	ID, URL, Title    string
	Meta              []string
	CoverURL, Initial string
	AudioURL          string
	Duration          float64
}

type rowView struct {
	card
	Status   jobs.Status
	State    string
	Note     string
	Error    string
	Replaces string
	Current  bool
	UpNext   int
	Listened float64
}

func (r rowView) Playable() bool { return playable(r.Status) }

type heroView struct {
	card
	Live     bool
	Pos      float64
	Autoplay bool
	Next     nextView
}

type nextView struct {
	Title string
	More  int
	OOB   bool
}

type listView struct {
	Rows []rowView
	Next nextView
}

type voiceGroup struct {
	Lang   string
	Voices []string
}

type voiceSelect struct {
	ID       string
	Groups   []voiceGroup
	Selected string
}

func (v voiceSelect) Empty() bool {
	return !slices.ContainsFunc(v.Groups, func(g voiceGroup) bool { return len(g.Voices) > 0 })
}

func playable(s jobs.Status) bool { return s == jobs.Speaking || s == jobs.Done }

func newCard(j jobs.Job) card {
	site := j.Site
	if site == "" {
		site = host(j.URL)
	}
	c := card{
		ID:       j.ID,
		URL:      j.URL,
		Title:    j.DisplayTitle(),
		Duration: j.Duration,
		Meta:     nonEmpty(site, strings.ToUpper(cmp.Or(j.Lang, j.LangWish)), formatDate(j.Created)),
	}
	if r, _ := utf8.DecodeRuneInString(site); r != utf8.RuneError {
		c.Initial = strings.ToUpper(string(r))
	}
	if j.HasCover {
		c.CoverURL = "/jobs/" + j.ID + "/cover"
	}
	if playable(j.Status) {
		c.AudioURL = "/audio/" + j.ID + ".mp3"
	}
	return c
}

func (s *Server) listView(all []jobs.Job, st playerData) listView {
	v := listView{Rows: make([]rowView, 0, len(all)), Next: s.nextView(st)}
	for _, j := range all {
		r := rowView{
			card:     newCard(j),
			Status:   j.Status,
			State:    s.stateText(j),
			Note:     j.Note,
			Error:    j.Error,
			Replaces: j.Replaces,
			Current:  j.ID == st.Current,
			UpNext:   slices.Index(st.UpNext, j.ID) + 1,
		}
		if j.Replaces != "" && j.Status != jobs.Done && j.Status != jobs.Failed {
			r.Meta = append(r.Meta, "new version")
		}
		if pos := st.Positions[j.ID]; pos > 5 && j.Status == jobs.Done && j.Duration > 0 {
			r.Listened = math.Min(100, 100*pos/j.Duration)
		}
		v.Rows = append(v.Rows, r)
	}
	return v
}

func (s *Server) stateText(j jobs.Job) string {
	switch j.Status {
	case jobs.Queued:
		if n := s.jobs.QueuePosition(j.ID); n > 0 {
			return fmt.Sprintf("queued #%d", n+1)
		}
		return "queued"
	case jobs.Fetching:
		return "fetching"
	case jobs.Speaking:
		return fmt.Sprintf("%d%%", j.Progress())
	case jobs.Failed:
		return "failed"
	default:
		return formatTime(j.Duration)
	}
}

func (s *Server) nextView(st playerData) nextView {
	if len(st.UpNext) == 0 {
		return nextView{}
	}
	j, ok := s.jobs.Get(st.UpNext[0])
	if !ok {
		return nextView{}
	}
	return nextView{Title: j.DisplayTitle(), More: len(st.UpNext) - 1}
}

func (s *Server) heroView(j jobs.Job, st playerData, autoplay bool) *heroView {
	return &heroView{
		card:     newCard(j),
		Live:     j.Status != jobs.Done,
		Pos:      st.Positions[j.ID],
		Autoplay: autoplay,
		Next:     s.nextView(st),
	}
}

func (s *Server) voiceSelect(ctx context.Context, id, lang, selected string) voiceSelect {
	v := voiceSelect{ID: id, Selected: selected}
	langs := s.languages
	if lang != "" {
		langs = []string{lang}
	}
	for _, l := range langs {
		v.Groups = append(v.Groups, voiceGroup{Lang: l, Voices: s.voices.Alternatives(ctx, l)})
	}
	return v
}

func formatTime(sec float64) string {
	t := int(math.Round(math.Max(sec, 0)))
	h, m, s := t/3600, t%3600/60, t%60
	if h > 0 {
		return fmt.Sprintf("%d:%02d:%02d", h, m, s)
	}
	return fmt.Sprintf("%d:%02d", m, s)
}

func formatDate(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Local().Format("2 Jan 2006, 15:04")
}

func host(u string) string {
	p, err := url.Parse(u)
	if err != nil || p.Hostname() == "" {
		return u
	}
	return strings.TrimPrefix(p.Hostname(), "www.")
}

func nonEmpty(parts ...string) []string {
	return slices.DeleteFunc(parts, func(s string) bool { return s == "" })
}
